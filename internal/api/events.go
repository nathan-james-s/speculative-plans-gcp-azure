package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// GetV1RunsIdEvents streams a run's redacted output chunks as Server-Sent Events
// (T025). Each event's id is the chunk index and its name the chunk kind; data is
// the chunk as JSON. A client resumes with Last-Event-ID. A comment keeps the
// connection alive every KeepAlive. The stream ends after the status event; the
// server also closes it after MaxStream, and the client reconnects.
//
// Who sees the run is checked when the stream opens and again every
// AccessRecheck while it is open, from freshly read assignments: a caller
// removed from the run's workspace (or whose assignments can't be read) has its
// stream closed with nothing more sent, as if the run had gone, and reconnecting
// gets the run's 404. The refusal is audited as any other.
func (s *Server) GetV1RunsIdEvents(w http.ResponseWriter, r *http.Request, id string, params gen.GetV1RunsIdEventsParams) {
	ctx := r.Context()
	c := callerFrom(r)
	if !s.requireAssignmentOrAdmin(w, r, c) {
		return
	}
	run, err := s.visibleRun(ctx, c, id)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	prefix := model.ChunkPrefix(run.Workspace, run.ID)
	after := ""
	if params.LastEventID != nil {
		if *params.LastEventID < 0 || *params.LastEventID > 1e8-1 {
			s.problem(w, r, invalid("Last-Event-ID must be a chunk index from this stream."))
			return
		}
		after = model.ChunkKey(run.Workspace, run.ID, *params.LastEventID)
	}

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	deadline := time.NewTimer(s.opts.MaxStream)
	defer deadline.Stop()
	keepAlive := time.NewTicker(s.opts.KeepAlive)
	defer keepAlive.Stop()
	poll := time.NewTicker(s.opts.PollInterval)
	defer poll.Stop()
	recheck := time.NewTicker(s.opts.AccessRecheck)
	defer recheck.Stop()
	recheckDue := false
	readAudited := false
	// A fresh stream of a run still waiting for its runner says so at once
	// (SC-002): on GCP the job's cold start alone takes from 15 seconds to well
	// over a minute before the runner writes anything.
	announce := params.LastEventID == nil && run.Status == model.StatusQueued && run.OutputChunks == 0

	for {
		if recheckDue {
			recheckDue = false
			if !s.streamStillVisible(ctx, c, run) {
				return
			}
		}
		keys, err := s.host.Blobs.List(ctx, prefix, after)
		if err != nil {
			s.log.ErrorContext(ctx, "listing chunks", "run_id", run.ID, "error", err)
			return
		}
		// The run's claim sorts after every chunk and is never output: without
		// this, a claimed run would never look idle below.
		keys = chunkKeys(prefix, keys)
		if announce {
			announce = false
			if len(keys) == 0 {
				// No id: it is not a chunk, so it is not a resume position.
				if err := writeEvent(w, "", model.OutputChunk{Kind: model.ChunkProgress, Body: waitingForRunner}); err != nil {
					return
				}
				_ = rc.Flush()
			}
		}
		for _, k := range keys {
			idx, ok := chunkIndex(prefix, k)
			if !ok {
				continue
			}
			chunk, err := s.readChunk(ctx, k)
			if err != nil {
				s.log.ErrorContext(ctx, "reading chunk", "run_id", run.ID, "error", err)
				return
			}
			chunk.Index = idx
			if !readAudited && showsOutput(chunk.Kind) {
				// The caller is about to see plan output: audited once per caller
				// and run, as a result read is, before it is sent. When the record
				// can't be stored the stream ends here, without the output; the
				// client reconnects from the last event it got and tries again.
				if err := s.auditFirstRead(ctx, c, run); err != nil {
					s.log.ErrorContext(ctx, "ending an event stream before its output: the read could not be audited", "run_id", run.ID)
					return
				}
				readAudited = true
			}
			if err := writeEvent(w, fmt.Sprint(idx), chunk); err != nil {
				return
			}
			_ = rc.Flush()
			after = k
			if chunk.Kind == model.ChunkStatus {
				// Apply the outcome now rather than on the next status read.
				_, _ = s.currentRun(context.WithoutCancel(ctx), run.ID)
				return
			}
		}
		if len(keys) == 0 {
			cur, err := s.currentRun(ctx, run.ID)
			if err == nil && cur.Status.Terminal() {
				// The status chunk may have landed since the listing above.
				if more, err := s.host.Blobs.List(ctx, prefix, after); err == nil && len(chunkKeys(prefix, more)) > 0 {
					continue
				}
				// Finished without a status chunk: rejected before dispatch or
				// timed out. Send a closing status event with no id, so a client
				// that reconnects still reads every real chunk.
				body, _ := json.Marshal(model.RunOutcome{Status: cur.Status, ExitCode: cur.ExitCode, Denial: cur.Denial, PolicyResult: cur.PolicyResult})
				_ = writeEvent(w, "", model.OutputChunk{Index: cur.OutputChunks, Kind: model.ChunkStatus, Body: string(body)})
				_ = rc.Flush()
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-keepAlive.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			_ = rc.Flush()
		case <-poll.C:
		case <-recheck.C:
			recheckDue = true
		}
	}
}

// streamStillVisible re-checks, for an open event stream, that its caller still
// sees run. When it doesn't, the refusal is audited (the middleware saw a 200
// and can't) and the stream must end.
func (s *Server) streamStillVisible(ctx context.Context, c authz.Caller, run model.Run) bool {
	fresh, ok, err := s.stillSeesRun(ctx, c, run)
	if err != nil {
		if ctx.Err() == nil { // not just the client going away
			s.log.ErrorContext(ctx, "ending an event stream: the caller's assignments could not be re-read", "run_id", run.ID, "error", err)
		}
		return false
	}
	if !ok {
		s.auditCallerRefusal(context.WithoutCancel(ctx), fresh, apierr.CheckNotFound)
		s.log.WarnContext(ctx, "ending an event stream: the caller no longer sees the run", "run_id", run.ID, "principal", c.Principal)
		return false
	}
	return true
}

// waitingForRunner is the progress line a fresh stream of a queued run starts
// with. It states only what the API knows: the run was accepted and its runner
// was asked to start.
const waitingForRunner = "run accepted; waiting for the runner to start (a cold start can take a minute or two)"

// writeEvent writes one SSE event. JSON encoding keeps data on a single line.
func writeEvent(w http.ResponseWriter, id string, c model.OutputChunk) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if id != "" {
		if _, err := fmt.Fprintf(w, "id: %s\n", id); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", sanitizeEventName(c.Kind), data)
	return err
}

// sanitizeEventName keeps a chunk kind from injecting SSE fields.
func sanitizeEventName(k model.ChunkKind) string {
	switch k {
	case model.ChunkProgress, model.ChunkPlanText, model.ChunkSummary, model.ChunkGenerated, model.ChunkPolicy, model.ChunkStatus:
		return string(k)
	}
	return string(model.ChunkProgress)
}

type policyBody struct {
	Result   string   `json:"result"`
	Messages []string `json:"messages"`
}

type unitResult struct {
	Unit      string                   `json:"unit"`
	ExitCode  *int                     `json:"exit_code,omitempty"`
	PlanText  *string                  `json:"plan_text,omitempty"`
	Summary   *model.StructuredSummary `json:"summary,omitempty"`
	Generated *string                  `json:"generated"`
	Policy    *policyBody              `json:"policy,omitempty"`
}

// GetV1RunsIdResult returns the complete redacted result of a finished run.
func (s *Server) GetV1RunsIdResult(w http.ResponseWriter, r *http.Request, id string, _ gen.GetV1RunsIdResultParams) {
	c := callerFrom(r)
	if !s.requireAssignmentOrAdmin(w, r, c) {
		return
	}
	res, err := s.runResult(r.Context(), c, id)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// resultBody is a RunResult as the API sends it.
type resultBody struct {
	Run gen.Run `json:"run"`
	// DriftCode is the commit a drift check ran on (drift.go).
	DriftCode *gen.DriftCode `json:"drift_code,omitempty"`
	Units     []unitResult   `json:"units"`
}

// runResult assembles the redacted result of a finished run visible to c. It is
// shared by GET /v1/runs/{id}/result and the remote get_result tool.
func (s *Server) runResult(ctx context.Context, c authz.Caller, id string) (resultBody, error) {
	run, err := s.visibleRun(ctx, c, id)
	if err != nil {
		return resultBody{}, err
	}
	if !run.Status.Terminal() {
		return resultBody{}, apierr.New(apierr.CheckNotReady, "Run not finished",
			fmt.Sprintf("Run %s is %s. Follow /v1/runs/%s/events or try again later.", run.ID, run.Status, run.ID))
	}
	prefix := model.ChunkPrefix(run.Workspace, run.ID)
	keys, err := s.host.Blobs.List(ctx, prefix, "")
	if err != nil {
		return resultBody{}, err
	}
	var order []string
	units := map[string]*unitResult{}
	unit := func(name string) *unitResult {
		u, ok := units[name]
		if !ok {
			u = &unitResult{Unit: name}
			units[name] = u
			order = append(order, name)
		}
		return u
	}
	for _, k := range keys {
		if _, ok := chunkIndex(prefix, k); !ok {
			continue
		}
		c, err := s.readChunk(ctx, k)
		if err != nil {
			return resultBody{}, err
		}
		switch c.Kind {
		case model.ChunkProgress:
			// The runner's last progress chunk for a unit carries its exit code.
			var p struct {
				Phase    string `json:"phase"`
				ExitCode *int   `json:"exit_code"`
			}
			if c.Unit != "" && json.Unmarshal([]byte(c.Body), &p) == nil && p.Phase == "done" && validExit(p.ExitCode) {
				unit(c.Unit).ExitCode = p.ExitCode
			}
		case model.ChunkPlanText:
			u := unit(c.Unit)
			u.PlanText = ptr(deref(u.PlanText) + c.Body)
		case model.ChunkGenerated:
			u := unit(c.Unit)
			u.Generated = ptr(deref(u.Generated) + c.Body)
		case model.ChunkSummary:
			var sum model.StructuredSummary
			if json.Unmarshal([]byte(c.Body), &sum) == nil {
				unit(c.Unit).Summary = &sum
			}
		case model.ChunkPolicy:
			var p policyBody
			if json.Unmarshal([]byte(c.Body), &p) == nil {
				switch p.Result {
				case "pass", "warn", "fail":
					if p.Messages == nil {
						p.Messages = []string{}
					}
					unit(c.Unit).Policy = &p
				}
			}
		}
	}
	out := make([]unitResult, 0, len(order))
	for _, name := range order {
		u := units[name]
		if u.ExitCode == nil {
			u.ExitCode = unitExitCode(run, u)
		}
		out = append(out, *u)
	}
	// Audited before anything is sent; no record, no result (a 500, which the
	// client retries).
	if err := s.auditFirstRead(ctx, c, run); err != nil {
		return resultBody{}, err
	}
	return resultBody{Run: toAPIRun(run), DriftCode: s.driftCodeOf(ctx, run), Units: out}, nil
}

// showsOutput reports whether a chunk kind carries plan output, as opposed to
// progress and status.
func showsOutput(k model.ChunkKind) bool {
	switch k {
	case model.ChunkPlanText, model.ChunkSummary, model.ChunkGenerated, model.ChunkPolicy:
		return true
	}
	return false
}

// validExit reports whether code is one of the contract's plan exit codes.
func validExit(code *int) bool {
	return code != nil && (*code == model.ExitNoChanges || *code == model.ExitError || *code == model.ExitChanges)
}

// unitExitCode derives a unit's exit code when the runner sent none: 2 when its
// summary has changes, 1 when the run failed and the unit produced no plan, else 0.
func unitExitCode(run model.Run, u *unitResult) *int {
	if u.Summary != nil {
		c := u.Summary.Counts
		if c.Add+c.Change+c.Destroy+c.Import > 0 {
			return ptr(model.ExitChanges)
		}
		return ptr(model.ExitNoChanges)
	}
	if run.Status != model.StatusSucceeded && u.PlanText == nil {
		return ptr(model.ExitError)
	}
	if run.ExitCode != nil {
		return ptr(*run.ExitCode)
	}
	return nil
}
