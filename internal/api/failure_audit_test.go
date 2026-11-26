package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/runid"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Audit on failure paths: every internal error is audited, a run is never left
// without its start on record, a dispatch whose outcome is unknown leaves the
// run queued, and output is sent only after its first read is on record.

// runStarts returns the run_start records of principal.
func runStarts(recs []model.AuditRecord, principal string) []model.AuditRecord {
	var out []model.AuditRecord
	for _, a := range recs {
		if a.Action == model.AuditRunStart && a.Principal == principal {
			out = append(out, a)
		}
	}
	return out
}

// A failed index write after the run's record is stored: the run is rejected
// with not_ready ("try again"), its start is audited with that outcome, it has
// an index entry after all, and it holds no quota.
func TestIndexWriteFailureRejectsAndAuditsTheRun(t *testing.T) {
	h, hr := newHookedHarness(t)
	digest := h.upload(dev, sampleFiles)
	fail := true
	hr.set(func(hr *hookedRecords) {
		hr.putErr = func(kind, key string) error {
			if fail && kind == iface.KindRun && strings.HasPrefix(key, "idx~") {
				fail = false // the first index write fails; rejecting the run rewrites it
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	run := h.startRun(dev, planBody(digest, "payments"))
	if run.Status != model.StatusRejected || run.Denial == nil || run.Denial.Check != "not_ready" {
		t.Fatalf("run %+v", run)
	}
	if st := h.storedRun(run.ID); st.Status != model.StatusRejected {
		t.Errorf("stored run %s", st.Status)
	}
	starts := runStarts(h.auditRecords(), dev)
	if len(starts) != 1 || starts[0].RunID != run.ID || starts[0].Decision != "not_ready" || starts[0].Status != model.StatusRejected {
		t.Fatalf("run_start records %+v", starts)
	}
	if h.marked(run.ID) {
		t.Error("a rejected, audited run is still marked")
	}
	if len(h.disp.Seen()) != 0 {
		t.Error("a run whose index write failed was dispatched")
	}
	var list struct{ Runs []apiRunJS }
	h.json(http.MethodGet, "/v1/runs", dev, nil, http.StatusOK, &list)
	if len(list.Runs) != 1 || list.Runs[0].ID != run.ID {
		t.Errorf("the caller's run list %+v", list.Runs)
	}
	// The service caller's quota is one concurrent run: a rejected run holds none.
	hr.set(func(hr *hookedRecords) {
		hr.putErr = func(kind, key string) error {
			if kind == iface.KindRun && strings.HasPrefix(key, "idx~") {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	svc := h.withCode(service, map[string]any{"operation": "drift_refresh"})
	h.startRun(service, svc)
	hr.set(func(hr *hookedRecords) { hr.putErr = nil })
	svc["scope"] = "other"
	if r := h.startRun(service, svc); r.Status != model.StatusQueued {
		t.Errorf("after a rejected run: %+v", r)
	}
}

// A failed write of the run record itself is a 500, and the attempt is still
// on record as the run's start, once, with its run ID.
func TestRunRecordWriteFailureIsAudited(t *testing.T) {
	h, hr := newHookedHarness(t)
	digest := h.upload(dev, sampleFiles)
	hr.set(func(hr *hookedRecords) {
		hr.putErr = func(kind, key string) error {
			if kind == iface.KindRun && runid.Valid(key) {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	if p := h.problem(http.MethodPost, "/v1/runs", dev, planBody(digest, "payments")); p.Status != http.StatusInternalServerError {
		t.Fatalf("answer %+v", p)
	}
	recs := h.auditRecords()
	starts := runStarts(recs, dev)
	if len(starts) != 1 || starts[0].RunID == "" || starts[0].Decision != "not_ready" || starts[0].Status != model.StatusRejected ||
		starts[0].Workspace != "payments" {
		t.Fatalf("run_start records %+v", starts)
	}
	if n := countDecisions(recs, dev, "internal"); n != 0 {
		t.Errorf("the failure was audited twice (%d more records)", n)
	}
	if len(h.disp.Seen()) != 0 {
		t.Error("dispatched")
	}
	// The marker, with no run behind it, is cleared by the sweep in time.
	h.clock.Add(inFlightAge + time.Second)
	h.api.Sweep(context.Background())
	if h.marked(starts[0].RunID) {
		t.Error("the marker of a run that was never stored was kept")
	}
}

// ambiguousDispatcher passes the dispatch on, so a runner starts, and then
// fails the call the way a timeout after the host accepted it would.
type ambiguousDispatcher struct {
	inner iface.Dispatcher
	start bool
}

func (d ambiguousDispatcher) Dispatch(ctx context.Context, ws, id string) error {
	if d.start {
		if err := d.inner.Dispatch(ctx, ws, id); err != nil {
			return err
		}
	}
	return errors.New("read tcp: connection reset by peer")
}

// A dispatch error that may have come after the host accepted the request
// leaves the run queued, audited as started: if its runner did start, the run
// finishes normally; if not, the sweep times it out and audits its end.
func TestAmbiguousDispatchLeavesTheRunQueued(t *testing.T) {
	h := newHarness(t)
	h.api.host.Dispatcher = ambiguousDispatcher{inner: h.disp, start: true}
	started := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	if started.Status != model.StatusQueued || started.Denial != nil {
		t.Fatalf("run %+v", started)
	}
	starts := runStarts(h.auditRecords(), dev)
	if len(starts) != 1 || starts[0].Decision != decisionAllowed || starts[0].Status != model.StatusQueued {
		t.Fatalf("run_start records %+v", starts)
	}
	if !h.marked(started.ID) {
		t.Fatal("a queued run is not marked for the sweep")
	}
	// The runner was started after all, and reports.
	h.writeChunk("payments", started.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	var got apiRunJS
	h.json(http.MethodGet, "/v1/runs/"+started.ID, dev, nil, http.StatusOK, &got)
	if got.Status != model.StatusSucceeded {
		t.Errorf("a run whose runner ran ended %s", got.Status)
	}

	// No runner started: the sweep times the run out once its deadline passes.
	h.api.host.Dispatcher = ambiguousDispatcher{}
	body := planBody(h.upload(dev, sampleFiles), "payments")
	body["scope"] = "other"
	lost := h.startRun(dev, body)
	if lost.Status != model.StatusQueued {
		t.Fatalf("run %+v", lost)
	}
	h.api.Sweep(context.Background())
	if st := h.storedRun(lost.ID); st.Status != model.StatusQueued {
		t.Fatalf("timed out early: %s", st.Status)
	}
	h.clock.Add(model.DefaultRunTimeout + 5*time.Minute + time.Second)
	h.api.Sweep(context.Background())
	if st := h.storedRun(lost.ID); st.Status != model.StatusTimedOut {
		t.Errorf("after its deadline: %s", st.Status)
	}
	var ends int
	for _, a := range h.auditRecords() {
		if a.Action == model.AuditRunEnd && a.RunID == lost.ID && a.Status == model.StatusTimedOut {
			ends++
		}
	}
	if ends != 1 || h.marked(lost.ID) {
		t.Errorf("%d run_end records, marked %v", ends, h.marked(lost.ID))
	}
}

// Every 5xx answer to a signed-in caller is audited: from the middleware (the
// assignments can't be read), from a handler, and on a run request, as a
// run_start record of the request.
func TestInternalErrorsAreAudited(t *testing.T) {
	h, hr := newHookedHarness(t)
	digest := h.upload(dev, sampleFiles)
	failKind := ""
	hr.set(func(hr *hookedRecords) {
		hr.query = func(kind, _ string) error {
			if kind == failKind {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	for _, tc := range []struct {
		kind, method, path string
		body               any
		action             model.AuditAction
	}{
		{iface.KindAssignment, http.MethodGet, "/v1/whoami", nil, model.AuditRefused},
		{iface.KindRun, http.MethodGet, "/v1/runs", nil, model.AuditRefused},
		{iface.KindWorkspace, http.MethodPost, "/v1/runs", planBody(digest, "payments"), model.AuditRunStart},
	} {
		before := len(h.auditRecords())
		hr.set(func(*hookedRecords) { failKind = tc.kind })
		h.api.workspaces.mu.Lock()
		h.api.workspaces.byName = nil // not cached
		h.api.workspaces.mu.Unlock()
		p := h.problem(tc.method, tc.path, dev, tc.body)
		hr.set(func(*hookedRecords) { failKind = "" })
		if p.Status != http.StatusInternalServerError {
			t.Errorf("%s %s: %+v", tc.method, tc.path, p)
			continue
		}
		recs := h.auditRecords()[before:]
		if len(recs) != 1 || recs[0].Action != tc.action || recs[0].Decision != "internal" || recs[0].Principal != dev ||
			recs[0].Status != model.StatusRejected {
			t.Errorf("%s %s: records %+v", tc.method, tc.path, recs)
		}
		if tc.action == model.AuditRunStart && recs[0].Operation != model.RunPlan {
			t.Errorf("run request's record does not say what it asked for: %+v", recs[0])
		}
	}
}

// The first read on the event stream is on record before any output is sent:
// with the audit store failing, the stream ends before the first output chunk
// and sends none; once the store works, a reconnect sends it, audited.
func TestStreamSendsNoOutputBeforeItsReadIsAudited(t *testing.T) {
	h, hr := newHookedHarness(t)
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: "planning"})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkPlanText, Unit: "env/dev", Body: "~ secret-free plan"})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 2, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)})
	hr.set(func(hr *hookedRecords) {
		hr.appendErr = func(kind string) error {
			if kind == iface.KindAudit {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	events := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body)
	for _, e := range events {
		if e.event != string(model.ChunkProgress) {
			t.Errorf("sent %s before the read was on record", e.event)
		}
	}
	if len(events) != 1 {
		t.Errorf("%d events, want the progress chunk only", len(events))
	}
	hr.set(func(hr *hookedRecords) { hr.appendErr = nil })
	if n := len(reads(h.auditRecords(), dev, run.ID)); n != 0 {
		t.Fatalf("%d read records while the store failed", n)
	}
	events = readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil, "Last-Event-ID", "0").Body)
	if len(events) != 2 || events[0].event != string(model.ChunkPlanText) {
		t.Errorf("after the store recovered: %+v", events)
	}
	if n := len(reads(h.auditRecords(), dev, run.ID)); n != 1 {
		t.Errorf("%d read records, want 1", n)
	}
}
