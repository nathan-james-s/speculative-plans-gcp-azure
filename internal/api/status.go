package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/runid"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Run status is reconciled by the API from what the runner wrote, because the
// runner has no access to records (FR-049, research.md R28): the first chunk moves a
// run to running, the final status chunk carries its outcome, and a run with no
// status chunk after its time limit is marked timed_out.

const (
	maxChunkBytes   = 4 << 20
	maxDenialLength = 2000
	statusLookback  = 4
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

// loadRun reads a run record and its version.
func (s *Server) loadRun(ctx context.Context, id string) (model.Run, string, error) {
	var run model.Run
	if !runid.Valid(id) {
		return run, "", fmt.Errorf("run %q: %w", id, iface.ErrNotFound)
	}
	ver, err := iface.GetJSON(ctx, s.host.Records, iface.KindRun, id, &run)
	return run, ver, err
}

// currentRun loads a run and brings its status up to date.
func (s *Server) currentRun(ctx context.Context, id string) (model.Run, error) {
	run, ver, err := s.loadRun(ctx, id)
	if err != nil {
		return run, err
	}
	return s.refresh(ctx, run, ver)
}

// runStatus is the authz.StatusFunc used by quota checks.
func (s *Server) runStatus(ctx context.Context, id string) (model.RunStatus, error) {
	run, err := s.currentRun(ctx, id)
	return run.Status, err
}

// visibleRun is the only way a route or a remote tool reads a run by its ID. It
// returns the run only when the caller sees it (authz.Caller.SeesRun: an admin,
// or the requester while assigned to the run's workspace, FR-020). Anyone else
// gets the same not-found answer as for a run that doesn't exist, which the
// middleware (or, for a tool, toolProblem) audits as a refusal.
func (s *Server) visibleRun(ctx context.Context, c authz.Caller, id string) (model.Run, error) {
	run, ver, err := s.loadRun(ctx, id)
	if errors.Is(err, iface.ErrNotFound) {
		return run, runNotFound(id)
	}
	if err != nil {
		return run, err
	}
	if !c.SeesRun(run) {
		return model.Run{}, runNotFound(id)
	}
	return s.refresh(ctx, run, ver)
}

// runNotFound is the answer for a run that does not exist or that the caller
// does not see: the two are indistinguishable.
func runNotFound(id string) *apierr.Problem {
	return notFound("Run " + fmt.Sprintf("%.40q", id))
}

// stillSeesRun re-reads the caller's assignments and reports whether it still
// sees run. An open event stream calls it every AccessRecheck, so removing a
// caller from a workspace also ends a stream it already has open there. An
// error is reported as such; the stream treats it as not seeing (fail closed).
func (s *Server) stillSeesRun(ctx context.Context, c authz.Caller, run model.Run) (authz.Caller, bool, error) {
	fresh, err := s.authorizer.Load(ctx, c.Identity)
	if err != nil {
		return c, false, err
	}
	return fresh, fresh.SeesRun(run), nil
}

// refresh applies what the runner has written since the record was last updated.
// Concurrent refreshes from several API instances are safe: each update is a
// conditional write, and the loser re-reads.
func (s *Server) refresh(ctx context.Context, run model.Run, ver string) (model.Run, error) {
	for range 5 {
		if run.Status.Terminal() {
			return run, nil
		}
		next, changed, err := s.observe(ctx, run)
		if err != nil || !changed {
			return run, err
		}
		_, err = iface.PutJSON(context.WithoutCancel(ctx), s.host.Records, iface.KindRun, run.ID, next, iface.Precondition{IfVersion: ver})
		if errors.Is(err, iface.ErrConflict) {
			if run, ver, err = s.loadRun(ctx, run.ID); err != nil {
				return run, err
			}
			continue
		}
		if err != nil {
			return run, err
		}
		if next.Status.Terminal() {
			s.finished(ctx, next)
		}
		return next, nil
	}
	return run, nil
}

// observe computes a run's next state from its chunks and the clock.
func (s *Server) observe(ctx context.Context, run model.Run) (model.Run, bool, error) {
	prefix := model.ChunkPrefix(run.Workspace, run.ID)
	after := ""
	if run.OutputChunks > 0 {
		after = model.ChunkKey(run.Workspace, run.ID, run.OutputChunks-1)
	}
	keys, err := s.host.Blobs.List(ctx, prefix, after)
	if err != nil {
		return run, false, err
	}
	next := run
	now := s.opts.Now().UTC()
	var fresh []string
	for _, k := range keys {
		if i, ok := chunkIndex(prefix, k); ok && i+1 > next.OutputChunks {
			next.OutputChunks = i + 1
			fresh = append(fresh, k)
		}
	}
	if next.OutputChunks > 0 && next.Status == model.StatusQueued {
		next.Status, next.StartedAt = model.StatusRunning, &now
	}
	// The status chunk is the runner's last write. Look for it from the end, a few
	// chunks deep, so a stray chunk after it can't hide the outcome.
	for i := len(fresh) - 1; i >= 0 && i >= len(fresh)-statusLookback; i-- {
		chunk, err := s.readChunk(ctx, fresh[i])
		if err != nil {
			return run, false, err
		}
		if chunk.Kind == model.ChunkStatus {
			applyOutcome(&next, chunk.Body, now)
			break
		}
	}
	if !next.Status.Terminal() && now.After(run.CreatedAt.Add(s.timeout(ctx, run.Workspace)+s.opts.TimeoutGrace)) {
		if next.Status == model.StatusQueued {
			next.Status, next.StartedAt = model.StatusRunning, &now
		}
		next.Status, next.FinishedAt = model.StatusTimedOut, &now
		next.Denial = &model.Denial{Check: "timeout", Message: "The run reported no result within its time limit."}
	}
	changed := next.Status != run.Status || next.OutputChunks != run.OutputChunks
	return next, changed, nil
}

func (s *Server) timeout(ctx context.Context, workspace string) time.Duration {
	byName, _, err := s.workspaces.get(ctx)
	if err == nil {
		if w, ok := byName[workspace]; ok {
			return w.Timeout()
		}
	}
	return model.DefaultRunTimeout
}

// chunkIndex parses the index from a chunk key. Anything else under the prefix is
// ignored.
func chunkIndex(prefix, key string) (int, bool) {
	s := strings.TrimPrefix(key, prefix)
	if len(s) != 8 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// chunkKeys returns the chunk keys among keys, in order. A run's out/ prefix
// also holds its claim (model.ClaimKey) when the workspace's warm runner is on;
// the claim is not output.
func chunkKeys(prefix string, keys []string) []string {
	out := keys[:0:0]
	for _, k := range keys {
		if _, ok := chunkIndex(prefix, k); ok {
			out = append(out, k)
		}
	}
	return out
}

// readChunk reads one output chunk.
func (s *Server) readChunk(ctx context.Context, key string) (model.OutputChunk, error) {
	var c model.OutputChunk
	rc, err := s.host.Blobs.Get(ctx, key)
	if err != nil {
		return c, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxChunkBytes+1))
	if err != nil {
		return c, err
	}
	if len(data) > maxChunkBytes || json.Unmarshal(data, &c) != nil {
		// A malformed chunk is reported as such rather than passed on.
		return model.OutputChunk{Kind: model.ChunkProgress, Body: "(an output chunk was malformed and was skipped)"}, nil
	}
	return c, nil
}

var checkValues = map[string]bool{}

func init() {
	for _, c := range []apierr.Check{
		apierr.CheckAuthentication, apierr.CheckAuthorization, apierr.CheckOperationNotAllowed, apierr.CheckQuota,
		apierr.CheckRateLimit, apierr.CheckBundleValidation, apierr.CheckNotOnboarded, apierr.CheckSourcePolicy,
		apierr.CheckLocationRule, apierr.CheckPlanPolicy, apierr.CheckNotFound, apierr.CheckNotReady,
	} {
		checkValues[string(c)] = true
	}
}

// applyOutcome applies the RunOutcome in a status chunk. The runner is platform
// code processing untrusted input, so its outcome is checked like any input: an
// outcome that isn't a valid finishing state marks the run failed.
func applyOutcome(run *model.Run, body string, now time.Time) {
	var o model.RunOutcome
	bad := json.Unmarshal([]byte(body), &o) != nil
	switch o.Status {
	case model.StatusSucceeded, model.StatusFailed, model.StatusDenied, model.StatusTimedOut:
	default:
		bad = true
	}
	if run.Status == model.StatusQueued {
		run.Status, run.StartedAt = model.StatusRunning, &now
	}
	run.FinishedAt = &now
	if bad {
		run.Status = model.StatusFailed
		run.ExitCode = ptr(model.ExitError)
		run.Denial = nil
		return
	}
	if !model.CanTransition(run.Status, o.Status) {
		return
	}
	run.Status = o.Status
	run.ExitCode = nil
	if o.ExitCode != nil && *o.ExitCode >= model.ExitNoChanges && *o.ExitCode <= model.ExitChanges {
		run.ExitCode = ptr(*o.ExitCode)
	}
	run.Denial = nil
	if o.Denial != nil {
		d := *o.Denial
		if !checkValues[d.Check] {
			d.Check = "runner"
		}
		if len(d.Message) > maxDenialLength {
			d.Message = d.Message[:maxDenialLength]
		}
		run.Denial = &d
	}
	switch o.PolicyResult {
	case "", "pass", "warn", "fail":
		run.PolicyResult = o.PolicyResult
	}
}

// finished records a run's end: its index entry stops counting toward concurrency,
// and an audit record carries the final status. The record states the same
// provenance as the run's submission record (token issuer, source revision and
// dirty flag), which the index entry kept, and a run the runner denied is recorded
// with the check that denied it, not as allowed.
func (s *Server) finished(ctx context.Context, run model.Run) {
	ctx = context.WithoutCancel(ctx)
	e, err := authz.MarkFinished(ctx, s.host.Records, run.Requester.Principal,
		authz.IndexEntry{RunID: run.ID, Workspace: run.Workspace, CreatedAt: run.CreatedAt}, false)
	if err != nil {
		s.log.ErrorContext(ctx, "marking run finished in index", "run_id", run.ID, "error", err)
	}
	rev, by := s.runCodeOf(ctx, run).auditFields()
	stored := s.auditStored(ctx, model.AuditRecord{
		Action:    model.AuditRunEnd,
		Principal: run.Requester.Principal, CallerType: run.Requester.CallerType, Issuer: e.Issuer, Workspace: run.Workspace,
		Operation: run.Operation, Scope: run.Scope, BundleDigest: run.BundleDigest, Source: e.Source,
		Decision: completionDecision(run), RunID: run.ID, Status: run.Status, ExitCode: run.ExitCode, PolicyResult: run.PolicyResult,
		CodeRevision: rev, CodeUploadedBy: by,
	})
	if stored {
		// Only now is the run's end on record; until then the sweeper finds the
		// marker and audits it again.
		s.unmarkActive(ctx, run.ID)
	}
}
