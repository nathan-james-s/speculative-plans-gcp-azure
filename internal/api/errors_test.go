package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// hookedRecords wraps a record store so a test can fail or intercept calls.
type hookedRecords struct {
	iface.RecordStore

	mu        sync.Mutex
	query     func(kind, prefix string) error
	appendErr func(kind string) error
	putErr    func(kind, key string) error
	beforeDo  func(op, kind, key string)
}

func (h *hookedRecords) hook(op, kind, key string) {
	h.mu.Lock()
	f := h.beforeDo
	h.mu.Unlock()
	if f != nil {
		f(op, kind, key)
	}
}

func (h *hookedRecords) Query(ctx context.Context, kind, prefix string) ([]iface.Record, error) {
	h.mu.Lock()
	f := h.query
	h.mu.Unlock()
	if f != nil {
		if err := f(kind, prefix); err != nil {
			return nil, err
		}
	}
	return h.RecordStore.Query(ctx, kind, prefix)
}

func (h *hookedRecords) Append(ctx context.Context, kind string, data []byte) (string, error) {
	h.mu.Lock()
	f := h.appendErr
	h.mu.Unlock()
	if f != nil {
		if err := f(kind); err != nil {
			return "", err
		}
	}
	return h.RecordStore.Append(ctx, kind, data)
}

func (h *hookedRecords) Put(ctx context.Context, kind, key string, data []byte, cond iface.Precondition) (string, error) {
	h.mu.Lock()
	f := h.putErr
	h.mu.Unlock()
	if f != nil {
		if err := f(kind, key); err != nil {
			return "", err
		}
	}
	return h.RecordStore.Put(ctx, kind, key, data, cond)
}

func (h *hookedRecords) Delete(ctx context.Context, kind, key string, cond iface.Precondition) error {
	h.hook("delete", kind, key)
	return h.RecordStore.Delete(ctx, kind, key, cond)
}

func (h *hookedRecords) set(f func(*hookedRecords)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

// newHookedHarness starts a harness whose record store is wrapped by hr.
func newHookedHarness(t *testing.T, opts ...harnessOpt) (*harness, *hookedRecords) {
	t.Helper()
	var hr *hookedRecords
	h := newHarnessHost(t, func(host *iface.Host) {
		hr = &hookedRecords{RecordStore: host.Records}
		host.Records = hr
	}, opts...)
	return h, hr
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestUsageErrorsAre400AndChecksStay422(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)

	for name, body := range map[string]any{
		"not JSON":           []byte("{"),
		"unknown operation":  map[string]any{"operation": "apply", "bundle_digest": digest},
		"bad digest":         map[string]any{"operation": "plan", "bundle_digest": "xyz"},
		"ambiguous target":   map[string]any{"operation": "plan", "bundle_digest": digest},
		"bad target name":    planBody(digest, "Not_A_Workspace"),
		"scope outside repo": map[string]any{"operation": "plan", "bundle_digest": digest, "scope": "../x"},
	} {
		p := h.problem(http.MethodPost, "/v1/runs", dev, body)
		if p.Status != http.StatusBadRequest || p.Check != "bundle_validation" {
			t.Errorf("%s: %+v, want 400 bundle_validation", name, p)
		}
	}
	// A bundle the checks refuse is a denial, not a usage error.
	if p := h.problem(http.MethodPost, "/v1/bundles", dev, map[string]any{"files": []any{}}); p.Status != http.StatusUnprocessableEntity {
		t.Errorf("empty manifest: %+v, want 422", p)
	}
	if p := h.problem(http.MethodPut, "/v1/bundles/"+digest+"/content", dev, []byte("not a tar")); p.Status != http.StatusUnprocessableEntity {
		t.Errorf("bad upload: %+v, want 422", p)
	}
}

func TestInternalErrorsNameACheckAndHideTheCause(t *testing.T) {
	h, hr := newHookedHarness(t)
	hr.set(func(hr *hookedRecords) {
		hr.query = func(kind, _ string) error {
			if kind == iface.KindRun || kind == iface.KindRevision {
				return errors.New("firestore: secret-ish internal detail")
			}
			return nil
		}
	})
	resp := h.do(http.MethodGet, "/v1/runs", dev, nil)
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var p apierr.Problem
	if err := json.Unmarshal([]byte(body), &p); err != nil || p.Status != resp.StatusCode {
		t.Fatalf("bad problem %s", body)
	}
	if p.Check != apierr.CheckInternal || strings.Contains(body, "secret-ish") || strings.Contains(body, "firestore") {
		t.Errorf("internal error answered %s", body)
	}
	if !strings.Contains(h.logs.String(), "secret-ish internal detail") {
		t.Error("the cause of an internal error was not logged")
	}

	// The remote tools answer an internal error the same way: check internal,
	// status 500, no cause.
	r := call(t, h.mustMCP(dev), "list_units", map[string]any{"workspace": "payments", "revision": "0123abcd"})
	tp := toolProblemOf(t, r)
	if tp.Check != apierr.CheckInternal || tp.Status != http.StatusInternalServerError {
		t.Errorf("tool internal error: %+v", tp)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "secret-ish") {
		t.Errorf("tool error leaks the cause: %s", raw)
	}
}

// The internal check is its own check with status 500, never not_ready, which
// tells a client to wait.
func TestInternalCheckIsAProblemCheck(t *testing.T) {
	if p := apierr.New(apierr.CheckInternal, "x", ""); p.Status != http.StatusInternalServerError {
		t.Errorf("internal check status %d", p.Status)
	}
	if p := internalProblem(); p.Check != apierr.CheckInternal || p.Status != http.StatusInternalServerError || p.Detail == "" {
		t.Errorf("internalProblem %+v", p)
	}
}
