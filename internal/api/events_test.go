package api

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

type sseEvent struct {
	id, event, data string
	comment         bool
}

// readEvents parses an SSE stream until it ends.
func readEvents(t *testing.T, body io.Reader) []sseEvent {
	t.Helper()
	var out []sseEvent
	var cur sseEvent
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur != (sseEvent{}) {
				out = append(out, cur)
			}
			cur = sseEvent{}
		case strings.HasPrefix(line, ":"):
			cur.comment = true
		case strings.HasPrefix(line, "id: "):
			cur.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			cur.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if cur.data != "" {
				t.Fatalf("multi-line data in %q", line)
			}
			cur.data = strings.TrimPrefix(line, "data: ")
		default:
			t.Fatalf("unexpected SSE line %q", line)
		}
	}
	return out
}

func TestEventStream(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: "init"})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkPlanText, Unit: "env/dev", Body: "line one\nline two\n\nid: 99\nevent: status"})

	// The runner finishes while a client is connected.
	done := make(chan []sseEvent)
	go func() {
		resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil)
		if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Errorf("content type %q", ct)
		}
		done <- readEvents(t, resp.Body)
	}()
	time.Sleep(50 * time.Millisecond)
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 2, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 3, Kind: model.ChunkProgress, Body: "after the end"})

	var events []sseEvent
	select {
	case events = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end after the status event")
	}
	if len(events) != 3 {
		t.Fatalf("events %+v", events)
	}
	for i, want := range []string{"progress", "plan_text", "status"} {
		if events[i].event != want || events[i].id != []string{"0", "1", "2"}[i] {
			t.Errorf("event %d: %+v", i, events[i])
		}
	}
	var c model.OutputChunk
	if err := json.Unmarshal([]byte(events[1].data), &c); err != nil || !strings.Contains(c.Body, "id: 99") || c.Unit != "env/dev" {
		t.Errorf("plan text chunk %+v %v", c, err)
	}
	// The stream applied the outcome to the record.
	if st := h.storedRun(run.ID); st.Status != model.StatusSucceeded || *st.ExitCode != 2 {
		t.Errorf("stored %+v", st)
	}

	// Resume after event 0.
	resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil, "Last-Event-ID", "0")
	resumed := readEvents(t, resp.Body)
	if len(resumed) != 2 || resumed[0].id != "1" || resumed[1].event != "status" {
		t.Errorf("resumed %+v", resumed)
	}
	for _, bad := range []string{"-1", "abc", "100000000"} {
		resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil, "Last-Event-ID", bad)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("Last-Event-ID %q: status %d", bad, resp.StatusCode)
		}
	}
}

func TestEventStreamKeepAliveAndLimit(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) {
		o.KeepAlive = 20 * time.Millisecond
		o.MaxStream = 150 * time.Millisecond
	})
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	start := time.Now()
	resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil)
	events := readEvents(t, resp.Body)
	if time.Since(start) > 3*time.Second {
		t.Fatal("stream outlived MaxStream")
	}
	// The queued run's stream opens with the waiting line, then keeps alive.
	if len(events) < 2 || events[0].event != "progress" || !events[1].comment {
		t.Errorf("no keep-alive comments: %+v", events)
	}
}

// A fresh stream of a run still waiting for its runner starts with a progress
// line at once (SC-002), without an id, so the runner's own chunks still start at
// id 0 and a resumed stream doesn't repeat it.
func TestFreshStreamOfAQueuedRunStartsAtOnce(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.MaxStream = 300 * time.Millisecond })
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil)
	r := bufio.NewReader(resp.Body)
	var first []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before its first event: %v", err)
		}
		if line == "\n" {
			break
		}
		first = append(first, strings.TrimSpace(line))
	}
	if len(first) != 2 || first[0] != "event: progress" || !strings.Contains(first[1], waitingForRunner) {
		t.Fatalf("first event %q", first)
	}
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: `{"phase":"start"}`})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	rest := readEvents(t, r)
	if len(rest) < 2 || rest[len(rest)-2].id != "0" || rest[len(rest)-1].id != "1" {
		t.Errorf("runner chunks after the waiting line: %+v", rest)
	}

	// Resuming, or a run that has output already, gets no waiting line.
	again := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "search"))
	resumed := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+again.ID+"/events", dev, nil, "Last-Event-ID", "0").Body)
	for _, e := range resumed {
		if strings.Contains(e.data, waitingForRunner) {
			t.Errorf("a resumed stream repeated the waiting line")
		}
	}
	done := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body)
	if strings.Contains(done[0].data, waitingForRunner) {
		t.Error("a finished run's stream started with the waiting line")
	}
}

// A run that ends without a status chunk (rejected, timed out) still ends its
// stream with a status event, which has no id so resuming loses nothing.
func TestEventStreamForRunWithoutStatusChunk(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	h.clock.Add(time.Hour)
	resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil)
	events := readEvents(t, resp.Body)
	if len(events) != 1 || events[0].event != "status" || events[0].id != "" {
		t.Fatalf("events %+v", events)
	}
	var c model.OutputChunk
	var o model.RunOutcome
	_ = json.Unmarshal([]byte(events[0].data), &c)
	if json.Unmarshal([]byte(c.Body), &o) != nil || o.Status != model.StatusTimedOut {
		t.Errorf("closing status %+v", c)
	}
}

func TestResult(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	if p := h.problem(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil); p.Check != "not_ready" || p.Status != http.StatusConflict {
		t.Fatalf("unfinished result: %+v", p)
	}
	sum, _ := json.Marshal(model.StructuredSummary{Counts: model.SummaryCounts{Add: 1},
		Resources: []model.ResourceChange{{Address: "a.b", Action: "create", ChangedAttributes: []string{}}}})
	for i, c := range []model.OutputChunk{
		{Kind: model.ChunkProgress, Body: "x"},
		{Kind: model.ChunkPlanText, Unit: "u1", Body: "part one, "},
		{Kind: model.ChunkPlanText, Unit: "u1", Body: "part two"},
		{Kind: model.ChunkSummary, Unit: "u1", Body: string(sum)},
		{Kind: model.ChunkPolicy, Unit: "u1", Body: `{"result":"warn","messages":["tag missing"]}`},
		{Kind: model.ChunkPlanText, Unit: "u2", Body: "no changes"},
		{Kind: model.ChunkSummary, Unit: "u2", Body: `{"counts":{},"resources":[]}`},
		{Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)},
	} {
		c.Index = i
		h.writeChunk("payments", run.ID, c)
	}
	var res struct {
		Run   apiRunJS
		Units []struct {
			Unit      string
			ExitCode  *int   `json:"exit_code"`
			PlanText  string `json:"plan_text"`
			Generated *string
			Summary   model.StructuredSummary
			Policy    struct {
				Result   string
				Messages []string
			}
		}
	}
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, &res)
	if res.Run.Status != model.StatusSucceeded || len(res.Units) != 2 {
		t.Fatalf("result %+v", res)
	}
	u1, u2 := res.Units[0], res.Units[1]
	if u1.Unit != "u1" || u1.PlanText != "part one, part two" || *u1.ExitCode != 2 || u1.Summary.Counts.Add != 1 || u1.Policy.Result != "warn" {
		t.Errorf("u1 %+v", u1)
	}
	if u2.Unit != "u2" || *u2.ExitCode != 0 || u2.Generated != nil {
		t.Errorf("u2 %+v", u2)
	}
}
