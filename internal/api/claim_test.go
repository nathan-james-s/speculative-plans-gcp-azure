package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// writeClaim creates a run's claim object as the runner that claims it would.
func (h *harness) writeClaim(ws, runID string) {
	h.t.Helper()
	data, _ := json.Marshal(model.RunClaim{RunID: runID, Workspace: ws, Executor: model.ExecutorWarm,
		Nonce: "0123456789abcdef", Instance: "warm-1", Fresh: true, StartedAt: h.clock.Now(), ClaimedAt: h.clock.Now()})
	if err := h.host.Blobs.Put(context.Background(), model.ClaimKey(ws, runID), bytes.NewReader(data), true); err != nil {
		h.t.Fatal(err)
	}
}

// A run's claim sits under out/ next to its chunks and sorts after all of them.
// It is not output: it doesn't move a run to running, isn't counted, streamed,
// or put in the result, and can't stand in for the status chunk.
func TestClaimIsNotOutput(t *testing.T) {
	h := newHarness(t)
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeClaim("payments", run.ID)

	var r apiRunJS
	h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, &r)
	if r.Status != model.StatusQueued {
		t.Errorf("a claim alone moved the run to %s", r.Status)
	}
	if st := h.storedRun(run.ID); st.OutputChunks != 0 {
		t.Errorf("the claim was counted as a chunk: %d", st.OutputChunks)
	}

	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkPlanText, Unit: "env/dev", Body: "plan"})
	h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, &r)
	if r.Status != model.StatusRunning {
		t.Errorf("status %s after the first chunk", r.Status)
	}
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)})

	events := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body)
	if len(events) != 2 || events[0].id != "0" || events[1].id != "1" || events[1].event != "status" {
		t.Fatalf("events %+v", events)
	}
	for _, e := range events {
		if strings.Contains(e.data, "nonce") || strings.Contains(e.data, "warm-1") {
			t.Errorf("the claim was streamed: %+v", e)
		}
	}
	st := h.storedRun(run.ID)
	if st.Status != model.StatusSucceeded || st.OutputChunks != 2 {
		t.Errorf("stored %+v", st)
	}

	resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil)
	var body bytes.Buffer
	_, _ = body.ReadFrom(resp.Body)
	if resp.StatusCode != http.StatusOK || strings.Contains(body.String(), "nonce") || !strings.Contains(body.String(), "plan") {
		t.Errorf("result %d: %s", resp.StatusCode, body.String())
	}

	// Resuming after the last chunk sees only the claim, which ends nothing
	// and repeats nothing.
	resumed := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil, "Last-Event-ID", "1").Body)
	for _, e := range resumed {
		if e.id != "" {
			t.Errorf("a resumed stream repeated or invented a chunk: %+v", e)
		}
	}
}

// A run whose claim was written but whose runner died before its status chunk
// times out as before, and its stream ends at once with the closing status,
// rather than waiting on the claim until the stream's limit.
func TestClaimedRunThatTimesOutEndsItsStream(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.MaxStream = 30 * time.Second })
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeClaim("payments", run.ID)
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: `{"phase":"start"}`})
	h.clock.Add(time.Hour)

	start := time.Now()
	events := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body)
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the stream of a timed-out, claimed run stayed open %s", d)
	}
	if len(events) != 2 || events[0].id != "0" || events[1].event != "status" || events[1].id != "" {
		t.Fatalf("events %+v", events)
	}
	var c model.OutputChunk
	var o model.RunOutcome
	_ = json.Unmarshal([]byte(events[1].data), &c)
	if json.Unmarshal([]byte(c.Body), &o) != nil || o.Status != model.StatusTimedOut {
		t.Errorf("closing status %+v", c)
	}
	if st := h.storedRun(run.ID); st.Status != model.StatusTimedOut || st.OutputChunks != 1 {
		t.Errorf("stored %+v", st)
	}

	// The same with no chunk at all: the claim is the only object under out/.
	bare := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "search"))
	h.writeClaim("search", bare.ID)
	h.clock.Add(time.Hour)
	start = time.Now()
	events = readEvents(t, h.do(http.MethodGet, "/v1/runs/"+bare.ID+"/events", dev, nil).Body)
	if d := time.Since(start); d > 10*time.Second || len(events) != 1 || events[0].event != "status" {
		t.Fatalf("after %s: events %+v", d, events)
	}
}

// A fresh stream of a queued run whose runner has claimed it but written
// nothing yet still opens with the waiting line, once.
func TestFreshStreamOfAClaimedRunStartsAtOnce(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.MaxStream = 200 * time.Millisecond })
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeClaim("payments", run.ID)
	events := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body)
	n := 0
	for _, e := range events {
		if strings.Contains(e.data, waitingForRunner) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("waiting line sent %d times: %+v", n, events)
	}
}

// Retention: run output is deleted by the hosts' lifecycle rules on the ws/
// prefix, which holds the claim too.
func TestClaimIsUnderTheWorkspacePrefix(t *testing.T) {
	k := model.ClaimKey("payments", "01jd3k8v2m4n6p8q0r2s4t6v8w")
	if !strings.HasPrefix(k, "ws/") || !strings.HasPrefix(k, model.ChunkPrefix("payments", "01jd3k8v2m4n6p8q0r2s4t6v8w")) {
		t.Errorf("claim key %q", k)
	}
	if _, ok := chunkIndex(model.ChunkPrefix("payments", "01jd3k8v2m4n6p8q0r2s4t6v8w"), k); ok {
		t.Error("the claim parses as a chunk")
	}
}
