package api

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// reads returns the result_read records of principal for run.
func reads(recs []model.AuditRecord, principal, runID string) []model.AuditRecord {
	var out []model.AuditRecord
	for _, a := range recs {
		if a.Action == model.AuditResultRead && a.Principal == principal && a.RunID == runID {
			out = append(out, a)
		}
	}
	return out
}

// doneRun starts a run as dev and writes its output and status.
func (h *harness) doneRun(scope string) apiRunJS {
	h.t.Helper()
	digest := h.upload(dev, sampleFiles)
	body := planBody(digest, "payments")
	body["scope"] = scope
	run := h.startRun(dev, body)
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkPlanText, Unit: "a", Body: "~ change"})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)})
	return run
}

// The first read of a run's result by each caller is audited once, over REST and
// the remote get_result tool alike; later reads, status polls, and unit listings
// are not.
func TestFirstResultReadIsAuditedOnce(t *testing.T) {
	h := newHarness(t)
	run := h.doneRun("env/dev")
	for range 3 {
		h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, nil) // status polls
	}
	if n := len(reads(h.auditRecords(), dev, run.ID)); n != 0 {
		t.Fatalf("status polls wrote %d read records", n)
	}
	for range 3 {
		h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, nil)
	}
	cs := h.mustMCP(dev)
	call(t, cs, mcp.ToolGetResult, map[string]any{"run_id": run.ID})
	got := reads(h.auditRecords(), dev, run.ID)
	if len(got) != 1 {
		t.Fatalf("%d read records for dev's reads, want 1", len(got))
	}
	a := got[0]
	if a.Workspace != "payments" || a.Operation != model.RunPlan || a.Status != model.StatusSucceeded || a.CallerType != model.CallerDeveloper || a.Issuer == "" {
		t.Errorf("read record %+v", a)
	}

	// Another caller (an admin) reading the same run gets its own record.
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", admin, nil, http.StatusOK, nil)
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", admin, nil, http.StatusOK, nil)
	if n := len(reads(h.auditRecords(), admin, run.ID)); n != 1 {
		t.Errorf("%d read records for the admin, want 1", n)
	}

	// Through the remote tool first, a REST read after it adds nothing.
	other := h.doneRun("env/other")
	call(t, cs, mcp.ToolGetResult, map[string]any{"run_id": other.ID})
	call(t, cs, mcp.ToolGetResult, map[string]any{"run_id": other.ID})
	h.json(http.MethodGet, "/v1/runs/"+other.ID+"/result", dev, nil, http.StatusOK, nil)
	if n := len(reads(h.auditRecords(), dev, other.ID)); n != 1 {
		t.Errorf("%d read records for reads through get_result then REST, want 1", n)
	}

	// A refused read is a refusal, not a read.
	h.problem(http.MethodGet, "/v1/runs/"+run.ID+"/result", agent, nil)
	if n := len(reads(h.auditRecords(), agent, run.ID)); n != 0 {
		t.Errorf("a refused read was audited as a read")
	}
	if countDecisions(h.auditRecords(), agent, "not_found") != 1 {
		t.Error("the refused read was not audited as a refusal")
	}
	// An unfinished run's result is "not ready", neither a read nor a refusal.
	running := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "search"))
	before := len(h.auditRecords())
	h.problem(http.MethodGet, "/v1/runs/"+running.ID+"/result", dev, nil)
	if n := len(h.auditRecords()) - before; n != 0 {
		t.Errorf("a not-ready answer wrote %d audit records", n)
	}
}

// Plan output seen on the event stream counts as the caller's first read; the
// result fetch that follows doesn't add another record.
func TestEventStreamOutputIsAFirstRead(t *testing.T) {
	h := newHarness(t)
	run := h.doneRun("env/dev")
	readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body)
	readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body)
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, nil)
	if n := len(reads(h.auditRecords(), dev, run.ID)); n != 1 {
		t.Errorf("%d read records, want 1", n)
	}

	// A stream that showed only progress is not a read.
	quiet := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "search"))
	h.writeChunk("search", quiet.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: "planning"})
	h.writeChunk("search", quiet.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusFailed, 1, nil)})
	readEvents(t, h.do(http.MethodGet, "/v1/runs/"+quiet.ID+"/events", dev, nil).Body)
	if n := len(reads(h.auditRecords(), dev, quiet.ID)); n != 0 {
		t.Errorf("%d read records for a stream without plan output", n)
	}
}

// The record is written before the output is sent and before the marker that
// suppresses the next one: when the record can't be stored the result is not
// sent (500), and when the marker can't be written (as after a crash between
// the two) the next read is audited, so a read is never left without a record.
func TestFirstReadRecordIsNeverLost(t *testing.T) {
	h, hr := newHookedHarness(t)
	run := h.doneRun("env/dev")

	hr.set(func(hr *hookedRecords) {
		hr.appendErr = func(kind string) error {
			if kind == iface.KindAudit {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	if p := h.problem(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil); p.Status != http.StatusInternalServerError {
		t.Fatalf("a result whose read could not be audited was answered: %+v", p)
	}
	if strings.Contains(h.logs.String(), `"action":"result_read"`) == false {
		t.Error("the unstored read record was not even logged")
	}
	hr.set(func(hr *hookedRecords) {
		hr.appendErr = nil
		hr.putErr = func(kind, key string) error {
			if kind == iface.KindDedupe && strings.HasPrefix(key, readMarkerPrefix) {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, nil)
	if n := len(reads(h.auditRecords(), dev, run.ID)); n != 1 {
		t.Fatalf("after a lost record and a lost marker: %d read records, want 1", n)
	}
	hr.set(func(hr *hookedRecords) { hr.putErr = nil })
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, nil) // no marker yet: audited again
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, nil) // marker now: not audited
	if n := len(reads(h.auditRecords(), dev, run.ID)); n != 2 {
		t.Errorf("%d read records, want 2 (one repeated after the lost marker, then none)", n)
	}
}

// Several API instances serving the same caller's concurrent first reads write at
// least one record and at most one per concurrent read; later reads write none.
func TestFirstReadAcrossInstances(t *testing.T) {
	h := newHarness(t)
	run := h.doneRun("env/dev")
	second, err := NewServer(config.API{Common: config.Common{Host: config.HostMemory, Profile: "minimal"}, Admins: []string{admin},
		Limits: config.Limits{RequestsPerMinute: 10000, MaxConcurrentRuns: 50, MaxFileBytes: 1 << 20, MaxBundleBytes: 64 << 20}},
		h.host, slog.New(slog.NewJSONHandler(h.logs, nil)), Options{Now: h.clock.Now, PreAuthPerMinute: 100000})
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(second.Handler())
	t.Cleanup(srv2.Close)

	const perInstance = 4
	var wg sync.WaitGroup
	for _, base := range []string{h.srv.URL, srv2.URL} {
		for range perInstance {
			wg.Go(func() {
				req, _ := http.NewRequest(http.MethodGet, base+"/v1/runs/"+run.ID+"/result", nil)
				req.Header.Set("Authorization", "Bearer "+dev)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("status %d", resp.StatusCode)
				}
			})
		}
	}
	wg.Wait()
	n := len(reads(h.auditRecords(), dev, run.ID))
	if n < 1 || n > 2*perInstance {
		t.Fatalf("%d read records for %d concurrent first reads", n, 2*perInstance)
	}
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, nil)
	if m := len(reads(h.auditRecords(), dev, run.ID)); m != n {
		t.Errorf("a later read added %d records", m-n)
	}
}
