package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// completions returns the completion audit records of a run: those written when
// it reached a terminal status.
func completions(recs []model.AuditRecord, runID string) []model.AuditRecord {
	var out []model.AuditRecord
	for _, a := range recs {
		if a.RunID == runID && a.Status.Terminal() && a.Action == model.AuditRunEnd {
			out = append(out, a)
		}
	}
	return out
}

func (h *harness) marked(runID string) bool {
	h.t.Helper()
	_, err := h.host.Records.Get(context.Background(), iface.KindRun, activeKey(runID))
	if err != nil && !errors.Is(err, iface.ErrNotFound) {
		h.t.Fatal(err)
	}
	return err == nil
}

// A run whose runner reported but which nobody reads again reaches its terminal
// status and its completion audit record through a sweep alone.
func TestUnreadRunIsFinalizedBySweep(t *testing.T) {
	h := newHarness(t)
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	if !h.marked(run.ID) {
		t.Fatal("a new run has no marker")
	}
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: "planning"})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)})
	if got := h.storedRun(run.ID); got.Status != model.StatusQueued {
		t.Fatalf("stored status %s before any sweep", got.Status)
	}

	rep := h.api.Sweep(context.Background())
	if rep.Finalized != 1 {
		t.Errorf("report %+v", rep)
	}
	got := h.storedRun(run.ID)
	if got.Status != model.StatusSucceeded || got.FinishedAt == nil || got.ExitCode == nil || *got.ExitCode != 2 {
		t.Errorf("stored run %+v", got)
	}
	recs := completions(h.auditRecords(), run.ID)
	if len(recs) != 1 || recs[0].Status != model.StatusSucceeded || recs[0].Decision != decisionAllowed || recs[0].Principal != dev {
		t.Fatalf("completion records %+v", recs)
	}
	if h.marked(run.ID) {
		t.Error("the marker outlived the completion record")
	}
	h.api.Sweep(context.Background())
	if n := len(completions(h.auditRecords(), run.ID)); n != 1 {
		t.Errorf("a second sweep wrote %d completion records in all", n)
	}
}

// A run that never reports is timed out by a sweep once its deadline (time limit
// plus grace) has passed, and not before.
func TestSilentRunIsTimedOutBySweep(t *testing.T) {
	h := newHarness(t)
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.clock.Add(model.DefaultRunTimeout + time.Minute) // inside the grace period
	h.api.Sweep(context.Background())
	if got := h.storedRun(run.ID); got.Status.Terminal() || !h.marked(run.ID) {
		t.Fatalf("finalized before its deadline: %+v", got)
	}
	h.clock.Add(5 * time.Minute)
	h.api.Sweep(context.Background())
	if got := h.storedRun(run.ID); got.Status != model.StatusTimedOut {
		t.Fatalf("status %s after the deadline", got.Status)
	}
	recs := completions(h.auditRecords(), run.ID)
	if len(recs) != 1 || recs[0].Status != model.StatusTimedOut {
		t.Errorf("completion records %+v", recs)
	}
	if h.marked(run.ID) {
		t.Error("marker kept")
	}
}

// Several instances sweeping at once audit each run's end exactly once.
func TestConcurrentSweepsAuditOnce(t *testing.T) {
	h := newHarness(t)
	var ids []string
	for i := range 5 {
		body := planBody(h.upload(dev, sampleFiles), "payments")
		body["scope"] = "s" + string(rune('a'+i))
		run := h.startRun(dev, body)
		h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusFailed, 1, nil)})
		ids = append(ids, run.ID)
	}
	var servers []*Server
	for range 4 {
		s, err := NewServer(config.API{Common: config.Common{Host: config.HostMemory, Profile: "minimal"},
			Limits: config.Limits{RequestsPerMinute: 100, MaxConcurrentRuns: 5, MaxFileBytes: 1, MaxBundleBytes: 1}},
			h.host, slog.New(slog.NewJSONHandler(h.logs, nil)), Options{Now: h.clock.Now})
		if err != nil {
			t.Fatal(err)
		}
		servers = append(servers, s)
	}
	var wg sync.WaitGroup
	for _, s := range servers {
		wg.Go(func() { s.Sweep(context.Background()) })
	}
	wg.Wait()
	for _, id := range ids {
		if n := len(completions(h.auditRecords(), id)); n != 1 {
			t.Errorf("run %s: %d completion records", id, n)
		}
		if h.storedRun(id).Status != model.StatusFailed || h.marked(id) {
			t.Errorf("run %s not finalized", id)
		}
	}
}

// A run that reached its terminal status but whose completion record was never
// stored (the store failed, or the instance stopped) keeps its marker, and a
// later sweep audits its end.
func TestLostCompletionRecordIsWrittenBySweep(t *testing.T) {
	h, hr := newHookedHarness(t)
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	hr.set(func(hr *hookedRecords) {
		hr.appendErr = func(kind string) error {
			if kind == iface.KindAudit {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, nil) // finishes the run; its record is lost
	hr.set(func(hr *hookedRecords) { hr.appendErr = nil })
	if h.storedRun(run.ID).Status != model.StatusSucceeded || !h.marked(run.ID) {
		t.Fatal("expected a terminal run that is still marked")
	}
	h.api.Sweep(context.Background())
	if n := len(completions(h.auditRecords(), run.ID)); n != 0 {
		t.Fatalf("re-audited inside the grace period (%d records)", n)
	}
	h.clock.Add(finalizeGrace)
	if rep := h.api.Sweep(context.Background()); rep.Reaudited != 1 {
		t.Errorf("report %+v", rep)
	}
	if n := len(completions(h.auditRecords(), run.ID)); n != 1 || h.marked(run.ID) {
		t.Errorf("%d completion records, marked %v", n, h.marked(run.ID))
	}
}

// A marker whose run record was never written is dropped once no instance can
// still be writing it.
func TestOrphanMarkerIsDropped(t *testing.T) {
	h := newHarness(t)
	const id = "01m7mp1ng0zzzzzzzzzzzzzzzz"
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindRun, activeKey(id),
		activeMarker{Workspace: "payments", CreatedAt: h.clock.Now()}, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	h.api.Sweep(context.Background())
	if !h.marked(id) {
		t.Fatal("a marker whose run may still be being written was dropped")
	}
	h.clock.Add(inFlightAge + time.Second)
	h.api.Sweep(context.Background())
	if h.marked(id) {
		t.Error("orphan marker kept")
	}
}

// A run whose dispatch failed is rejected and audited at once, and unmarked.
func TestDispatchFailureLeavesNoMarker(t *testing.T) {
	h := newHarness(t)
	h.api.host.Dispatcher = failingDispatcher{}
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	if run.Status != model.StatusRejected || h.marked(run.ID) {
		t.Errorf("run %+v, marked %v", run, h.marked(run.ID))
	}
}

// POST /internal/sweep is for admins and the configured sweep principals only;
// a refusal and a sweep are both audited.
func TestSweepEndpoint(t *testing.T) {
	const sweeper = "google:sweeper@example.com"
	h := newHarness(t, func(c *config.API, _ *Options) { c.SweepPrincipals = []string{sweeper} })
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})

	if p := h.problem(http.MethodPost, "/internal/sweep", dev, nil); p.Check != "authorization" {
		t.Errorf("developer: %+v", p)
	}
	if countDecisions(h.auditRecords(), dev, "authorization") != 1 {
		t.Error("the refused sweep was not audited")
	}
	if p := h.problem(http.MethodPost, "/internal/sweep", "", nil); p.Check != "authentication" {
		t.Errorf("no token: %+v", p)
	}
	if h.storedRun(run.ID).Status.Terminal() {
		t.Fatal("a refused sweep finalized a run")
	}
	var rep SweepReport
	h.json(http.MethodPost, "/internal/sweep", sweeper, nil, http.StatusOK, &rep)
	if rep.Finalized != 1 || h.storedRun(run.ID).Status != model.StatusSucceeded {
		t.Errorf("report %+v", rep)
	}
	h.json(http.MethodPost, "/internal/sweep", admin, nil, http.StatusOK, nil)
	n := 0
	for _, a := range h.auditRecords() {
		if (a.Principal == sweeper || a.Principal == admin) && a.Decision == decisionAllowed && a.RunID == "" {
			n++
			// The trigger has no assignment; it was recorded as a developer on a
			// live deployment. It is the platform's own service.
			if a.Principal == sweeper && (a.Action != model.AuditSweep || a.CallerType != model.CallerService) {
				t.Errorf("the trigger's sweep is audited as %s by a %s, want sweep by a service", a.Action, a.CallerType)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d audit records for two sweeps", n)
	}
}

// The background loop finalizes an unread run with no request at all.
func TestRunLoopFinalizes(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.SweepInterval = 5 * time.Millisecond })
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.api.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	// The run's end is audited just after its record is stored, so wait for
	// both.
	deadline := time.Now().Add(5 * time.Second)
	for !h.storedRun(run.ID).Status.Terminal() || len(completions(h.auditRecords(), run.ID)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the loop never finalized the run")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(completions(h.auditRecords(), run.ID)); n != 1 {
		t.Errorf("%d completion records", n)
	}
}
