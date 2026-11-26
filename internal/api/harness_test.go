package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Principals used across the API tests. Development tokens are the principal
// itself; the auth middleware test uses real signed tokens.
const (
	dev      = "entra:dev"
	devAgent = "entra+agent:dev" // the same developer through the agent client
	stranger = "entra:stranger"
	admin    = "entra:admin"
	agent    = "github:1/2"
	service  = "google:sa@example.com"
)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// syncBuffer collects log output from concurrent handlers.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

type harness struct {
	t     *testing.T
	srv   *httptest.Server
	api   *Server
	host  iface.Host
	disp  *memory.Dispatcher
	clock *clock
	logs  *syncBuffer
}

type harnessOpt func(*config.API, *Options)

func azLoc(ws, prefix string) model.StateLocation {
	return model.StateLocation{Cloud: model.CloudAzure, Backend: model.BackendAzureRM, Account: "st", Container: "shared", Prefix: prefix, Workspace: ws}
}

// newHarness starts an API on the memory host with three registered workspaces
// ("payments", "search", "quiet") and these assignments:
//
//	dev      developer    payments: plan, drift, generate; search: plan
//	agent    cloud_agent  payments: plan
//	service  service      payments: drift, quota 2/hour, 1 concurrent
//	dev      developer    ghost: plan (assigned, but the workspace isn't registered)
func newHarness(t *testing.T, opts ...harnessOpt) *harness {
	t.Helper()
	return newHarnessHost(t, nil, opts...)
}

// newHarnessHost is newHarness with a chance to change the host (wrap a store)
// before the server is built.
func newHarnessHost(t *testing.T, change func(*iface.Host), opts ...harnessOpt) *harness {
	t.Helper()
	host, disp := memory.NewHost(nil)
	if change != nil {
		change(&host)
	}
	clk := &clock{t: time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)}
	logs := &syncBuffer{}
	cfg := config.API{
		Common: config.Common{Host: config.HostMemory, Profile: "minimal"},
		Admins: []string{admin},
		// As on the cloud hosts: one front end appends the client address.
		TrustedProxyHops: 1,
		Limits:           config.Limits{RequestsPerMinute: 10000, MaxConcurrentRuns: 50, MaxFileBytes: 1 << 20, MaxBundleBytes: 64 << 20},
	}
	o := Options{Now: clk.Now, PollInterval: 5 * time.Millisecond, KeepAlive: time.Hour, MaxStream: 5 * time.Second, PreAuthPerMinute: 100000}
	for _, fn := range opts {
		fn(&cfg, &o)
	}
	s, err := NewServer(cfg, host, slog.New(slog.NewJSONHandler(logs, nil)), o)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	h := &harness{t: t, srv: srv, api: s, host: host, disp: disp, clock: clk, logs: logs}

	gcsLoc := model.StateLocation{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "state", Prefix: "search/", Workspace: "search"}
	h.putWorkspace(model.Workspace{Name: "payments", StateLocations: []model.StateLocation{azLoc("payments", "payments/")}})
	h.putWorkspace(model.Workspace{Name: "search", StateLocations: []model.StateLocation{gcsLoc}})
	h.putWorkspace(model.Workspace{Name: "quiet", StateLocations: []model.StateLocation{azLoc("quiet", "quiet/")}, RunTimeout: 10 * time.Minute})
	all := []model.Operation{model.OpPlan, model.OpDrift, model.OpGenerate}
	h.putAssignment(model.Assignment{Principal: dev, CallerType: model.CallerDeveloper, Workspace: "payments", Operations: all})
	h.putAssignment(model.Assignment{Principal: dev, CallerType: model.CallerDeveloper, Workspace: "search", Operations: []model.Operation{model.OpPlan}})
	h.putAssignment(model.Assignment{Principal: dev, CallerType: model.CallerDeveloper, Workspace: "ghost", Operations: []model.Operation{model.OpPlan}})
	h.putAssignment(model.Assignment{Principal: agent, CallerType: model.CallerCloudAgent, Workspace: "payments", Operations: []model.Operation{model.OpPlan}})
	h.putAssignment(model.Assignment{Principal: service, CallerType: model.CallerService, Workspace: "payments", Operations: []model.Operation{model.OpDrift},
		Quota: &model.Quota{RunsPerHour: 2, MaxConcurrent: 1}})
	return h
}

func (h *harness) putWorkspace(w model.Workspace) {
	h.t.Helper()
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindWorkspace, w.Name, w, iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) putAssignment(a model.Assignment) {
	h.t.Helper()
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindAssignment, authz.AssignmentKey(a.Principal, a.Workspace), a, iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
}

// do sends a request. body may be nil, []byte, or a value to encode as JSON.
func (h *harness) do(method, path, token string, body any, hdr ...string) *http.Response {
	h.t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	case io.Reader:
		r = b
	default:
		data, err := json.Marshal(b)
		if err != nil {
			h.t.Fatal(err)
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, h.srv.URL+path, r)
	if err != nil {
		h.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// json sends a request and decodes the response, failing unless the status matches.
func (h *harness) json(method, path, token string, body any, wantStatus int, out any) {
	h.t.Helper()
	resp := h.do(method, path, token, body)
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		h.t.Fatalf("%s %s as %s: status %d, want %d: %s", method, path, token, resp.StatusCode, wantStatus, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			h.t.Fatalf("%s %s: decoding %s: %v", method, path, data, err)
		}
	}
}

// problem sends a request and returns the problem it must answer with.
func (h *harness) problem(method, path, token string, body any, hdr ...string) apierr.Problem {
	h.t.Helper()
	resp := h.do(method, path, token, body, hdr...)
	var p apierr.Problem
	data, _ := io.ReadAll(resp.Body)
	if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
		h.t.Fatalf("%s %s: content type %q, status %d: %s", method, path, ct, resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, &p); err != nil || p.Status != resp.StatusCode {
		h.t.Fatalf("%s %s: bad problem %s (%v)", method, path, data, err)
	}
	return p
}

// upload packs files (path -> content) and uploads them as token, from a dirty
// working tree.
func (h *harness) upload(token string, files map[string]string) string {
	h.t.Helper()
	return h.uploadFrom(token, files, map[string]any{"revision": "abc123", "dirty": true})
}

// uploadFrom uploads files as token with the given caller-reported source.
func (h *harness) uploadFrom(token string, files map[string]string, source map[string]any) string {
	h.t.Helper()
	dir := h.t.TempDir()
	var paths []string
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			h.t.Fatal(err)
		}
		paths = append(paths, name)
	}
	p, err := bundle.Pack(dir, paths, bundle.DefaultLimits())
	if err != nil {
		h.t.Fatal(err)
	}
	var ann struct {
		BundleDigest string   `json:"bundle_digest"`
		Missing      []string `json:"missing"`
	}
	h.json(http.MethodPost, "/v1/bundles", token, map[string]any{"files": p.Manifest, "source": source}, http.StatusOK, &ann)
	if ann.BundleDigest != p.Digest {
		h.t.Fatalf("server digest %s, client %s", ann.BundleDigest, p.Digest)
	}
	if len(ann.Missing) > 0 {
		var buf bytes.Buffer
		if err := p.WriteUpload(&buf, ann.Missing); err != nil {
			h.t.Fatal(err)
		}
		resp := h.do(http.MethodPut, "/v1/bundles/"+p.Digest+"/content", token, buf.Bytes())
		if resp.StatusCode != http.StatusNoContent {
			data, _ := io.ReadAll(resp.Body)
			h.t.Fatalf("upload: %d %s", resp.StatusCode, data)
		}
	}
	return p.Digest
}

var sampleFiles = map[string]string{"main.tf": "terraform {}\n", "env/dev/terragrunt.hcl": "include \"root\" {}\n"}

type runsResponse struct {
	GroupID *string    `json:"group_id"`
	Runs    []apiRunJS `json:"runs"`
}

type apiRunJS struct {
	ID         string           `json:"id"`
	GroupID    *string          `json:"group_id"`
	Workspace  string           `json:"workspace"`
	Operation  string           `json:"operation"`
	Status     model.RunStatus  `json:"status"`
	ExitCode   *int             `json:"exit_code"`
	Denial     *model.Denial    `json:"denial"`
	CreatedAt  time.Time        `json:"created_at"`
	FinishedAt *time.Time       `json:"finished_at"`
	Extra      *json.RawMessage `json:"requester"` // must never be present
}

// startRun starts one run and returns it.
func (h *harness) startRun(token string, body map[string]any) apiRunJS {
	h.t.Helper()
	var out runsResponse
	h.json(http.MethodPost, "/v1/runs", token, body, http.StatusAccepted, &out)
	if len(out.Runs) != 1 {
		h.t.Fatalf("got %d runs", len(out.Runs))
	}
	return out.Runs[0]
}

// writeChunk writes an output chunk as the runner would.
func (h *harness) writeChunk(ws, runID string, c model.OutputChunk) {
	h.t.Helper()
	data, _ := json.Marshal(c)
	if err := h.host.Blobs.Put(context.Background(), model.ChunkKey(ws, runID, c.Index), bytes.NewReader(data), true); err != nil {
		h.t.Fatal(err)
	}
}

func outcome(status model.RunStatus, exit int, denial *model.Denial) string {
	data, _ := json.Marshal(model.RunOutcome{Status: status, ExitCode: &exit, Denial: denial, PolicyResult: "pass"})
	return string(data)
}

// auditRecords returns the stored audit records, leaving out those of accepted
// bundle announcements and uploads, which most tests make in passing
// (allAuditRecords has them).
func (h *harness) auditRecords() []model.AuditRecord {
	h.t.Helper()
	var out []model.AuditRecord
	for _, a := range h.allAuditRecords() {
		if a.Action == model.AuditBundleAnnounce || a.Action == model.AuditBundleUpload {
			continue
		}
		out = append(out, a)
	}
	return out
}

// allAuditRecords returns every stored audit record.
func (h *harness) allAuditRecords() []model.AuditRecord {
	h.t.Helper()
	recs, err := h.host.Records.Query(context.Background(), iface.KindAudit, "")
	if err != nil {
		h.t.Fatal(err)
	}
	var out []model.AuditRecord
	for _, r := range recs {
		var a model.AuditRecord
		if err := json.Unmarshal(r.Data, &a); err != nil {
			h.t.Fatal(err)
		}
		// Every record the API writes says what the request did, and a record
		// of anything but a refusal or a sweep names its subject.
		switch a.Action {
		case model.AuditRunStart, model.AuditRunEnd, model.AuditResultRead:
			if a.Operation == "" && a.Decision == decisionAllowed {
				h.t.Errorf("allowed %s record without an operation: %+v", a.Action, a)
			}
		case model.AuditBundleAnnounce, model.AuditBundleUpload:
			if a.BundleDigest == "" || a.Decision != decisionAllowed {
				h.t.Errorf("%s record %+v", a.Action, a)
			}
		case model.AuditSweep:
		case model.AuditRefused:
			if a.Decision == decisionAllowed {
				h.t.Errorf("refused record that says allowed: %+v", a)
			}
		default:
			if !a.Time.IsZero() || a.Principal != "" { // tests also plant bare records
				h.t.Errorf("audit record with action %q: %+v", a.Action, a)
			}
		}
		out = append(out, a)
	}
	return out
}

func (h *harness) storedRun(id string) model.Run {
	h.t.Helper()
	var r model.Run
	if _, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindRun, id, &r); err != nil {
		h.t.Fatalf("run %s: %v", id, err)
	}
	return r
}

func (h *harness) blob(key string) []byte {
	h.t.Helper()
	rc, err := h.host.Blobs.Get(context.Background(), key)
	if err != nil {
		h.t.Fatalf("blob %s: %v", key, err)
	}
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	return data
}
