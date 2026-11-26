package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Finalizing runs nobody reads (FR-021).
//
// A run's status is reconciled from what its runner wrote whenever the API looks
// at the run (status.go), and only the API writes records (Principle IV). A run
// that nobody asks about again would stay queued or running in the records, and
// its end would never be audited. So the API keeps a marker for every run it
// creates, and a sweep brings each marked run up to date:
//
//	runs  act~<run id>  -> activeMarker
//
// Run IDs never contain '~', so markers can't collide with runs or index entries
// ("idx~"). The marker is written before the run record and deleted only after
// the run's final audit record is stored, so every run is either marked or
// finished and audited. A sweep reads the markers, refreshes each run (which
// applies its status chunk, or times it out once its deadline has passed), and
// for a run that is terminal but still marked (an instance stopped between
// writing the status and auditing it) writes the completion record again. The
// completion record is therefore written at least once; it is repeated only if
// an instance stops in that window.
//
// Sweeps are safe on any number of instances: every status change is a
// conditional write, and only the instance whose write wins audits it.
//
// When sweeps run: while an instance is alive, every SweepInterval (Run); and
// when the host's scheduled trigger calls POST /internal/sweep, because the API
// scales to zero and an in-process timer alone stops with the last instance. The
// trigger's identity is listed in SPECPLAN_SWEEP_PRINCIPALS (admins may call it
// too). A sweep also runs a retention pass when one is due (prune.go).

const (
	activePrefix = "act~"
	// finalizeGrace is how long a terminal run may stay marked before a sweep
	// audits its end again: the instance that finished it is writing the record.
	finalizeGrace = 2 * time.Minute
	// maxFinalizePerPass bounds the runs one sweep refreshes.
	maxFinalizePerPass = 200
	// sweepTimeout bounds one sweep.
	sweepTimeout = 2 * time.Minute
)

type activeMarker struct {
	Workspace string    `json:"workspace"`
	CreatedAt time.Time `json:"created_at"`
}

func activeKey(runID string) string { return activePrefix + runID }

// markActive records that run exists and has not yet been audited as finished.
func (s *Server) markActive(ctx context.Context, run model.Run) error {
	_, err := iface.PutJSON(ctx, s.host.Records, iface.KindRun, activeKey(run.ID),
		activeMarker{Workspace: run.Workspace, CreatedAt: run.CreatedAt}, iface.Precondition{})
	return err
}

// unmarkActive drops a run's marker once its end is on record. A failure leaves
// the marker for the next sweep, which audits the end again.
func (s *Server) unmarkActive(ctx context.Context, runID string) {
	if err := s.host.Records.Delete(context.WithoutCancel(ctx), iface.KindRun, activeKey(runID), iface.Precondition{}); err != nil {
		s.log.WarnContext(ctx, "removing a finished run's marker", "run_id", runID, "error", err)
	}
}

// SweepReport says what one sweep did.
type SweepReport struct {
	// Checked is how many marked runs were looked at, Finalized how many of them
	// reached a terminal status in this sweep, Reaudited how many terminal runs
	// had their end audited again, and Errors how many could not be checked.
	Checked   int `json:"checked"`
	Finalized int `json:"finalized"`
	Reaudited int `json:"reaudited"`
	Errors    int `json:"errors"`
	// Pruned is the retention pass's report, when one ran.
	Pruned *PruneReport `json:"pruned,omitempty"`
}

// Sweep finalizes the runs nobody has read and, when one is due, runs a retention
// pass. One sweep at a time runs on an instance.
func (s *Server) Sweep(ctx context.Context) SweepReport {
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sweepTimeout)
	defer cancel()
	rep := s.finalize(ctx)
	// Summaries of refusals this instance counted without storing (refusals.go).
	s.flushRefusalSummaries(ctx, false)
	if p, ran := s.pruneIfDue(ctx); ran {
		rep.Pruned = &p
	}
	if rep.Finalized > 0 || rep.Reaudited > 0 || rep.Errors > 0 || rep.Pruned != nil {
		s.log.InfoContext(ctx, "sweep", "checked", rep.Checked, "finalized", rep.Finalized, "reaudited", rep.Reaudited,
			"errors", rep.Errors, "pruned", rep.Pruned != nil)
	}
	return rep
}

func (s *Server) finalize(ctx context.Context) SweepReport {
	var rep SweepReport
	markers, err := s.host.Records.Query(ctx, iface.KindRun, activePrefix)
	if err != nil {
		s.log.ErrorContext(ctx, "listing unfinished runs", "error", err)
		rep.Errors++
		return rep
	}
	now := s.opts.Now()
	for _, m := range markers[:min(len(markers), maxFinalizePerPass)] {
		if ctx.Err() != nil {
			break
		}
		rep.Checked++
		id := strings.TrimPrefix(m.Key, activePrefix)
		run, ver, err := s.loadRun(ctx, id)
		switch {
		case errors.Is(err, iface.ErrNotFound):
			// The run record was never written (the instance stopped first), or a
			// malformed key. Wait out an instance that is writing it now.
			var am activeMarker
			if jsonUnmarshal(m.Data, &am) != nil || now.Sub(am.CreatedAt) > inFlightAge {
				_ = s.host.Records.Delete(ctx, iface.KindRun, m.Key, iface.Precondition{IfVersion: m.Version})
			}
			continue
		case err != nil:
			s.log.WarnContext(ctx, "sweep: reading a run", "run_id", id, "error", err)
			rep.Errors++
			continue
		}
		if run.Status.Terminal() {
			if run.FinishedAt == nil || now.Sub(*run.FinishedAt) >= finalizeGrace {
				s.reaudit(ctx, run)
				rep.Reaudited++
			}
			continue
		}
		next, err := s.refresh(ctx, run, ver) // audits and unmarks a run that ends
		if err != nil {
			s.log.WarnContext(ctx, "sweep: refreshing a run", "run_id", id, "error", err)
			rep.Errors++
			continue
		}
		if next.Status.Terminal() {
			rep.Finalized++
		}
	}
	return rep
}

// reaudit writes the end of a terminal run that is still marked: its final audit
// record may never have been stored.
func (s *Server) reaudit(ctx context.Context, run model.Run) {
	if run.Status != model.StatusRejected {
		s.finished(ctx, run)
		return
	}
	// A run rejected after it was created (its dispatch failed).
	e, err := authz.MarkFinished(ctx, s.host.Records, run.Requester.Principal,
		authz.IndexEntry{RunID: run.ID, Workspace: run.Workspace, CreatedAt: run.CreatedAt}, true)
	if err != nil {
		s.log.ErrorContext(ctx, "marking run finished in index", "run_id", run.ID, "error", err)
	}
	decision := string(apierr.CheckNotReady)
	if run.Denial != nil && run.Denial.Check != "" {
		decision = run.Denial.Check
	}
	rev, by := s.runCodeOf(ctx, run).auditFields()
	if s.auditStored(ctx, model.AuditRecord{
		Action:    model.AuditRunEnd,
		Principal: run.Requester.Principal, CallerType: run.Requester.CallerType, Issuer: e.Issuer, Workspace: run.Workspace,
		Operation: run.Operation, Scope: run.Scope, BundleDigest: run.BundleDigest, Source: e.Source,
		Decision: decision, RunID: run.ID, Status: run.Status, CodeRevision: rev, CodeUploadedBy: by,
	}) {
		s.unmarkActive(ctx, run.ID)
	}
}

// Run sweeps every SweepInterval until ctx ends, starting at once. cmd/planapi
// runs it beside the HTTP server. On a host that scales to zero it stops with the
// last instance, which is why the scheduled trigger exists too.
func (s *Server) Run(ctx context.Context) {
	if s.opts.SweepInterval < 0 {
		return
	}
	t := time.NewTicker(s.opts.SweepInterval)
	defer t.Stop()
	for {
		s.Sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sweepCallerType is the caller type a sweep's audit record names. The host's
// scheduled trigger is a platform service identity with no assignment, which
// CallerType would record as a developer (its fallback for a caller with no
// assignment); it is recorded as a service. An admin, or a sweep principal that
// is also assigned somewhere, keeps its own type.
func sweepCallerType(c authz.Caller, sweepPrincipals []string) model.CallerType {
	if c.Identity.CallerType == "" && len(c.Assignments) == 0 && slices.Contains(sweepPrincipals, c.Principal) {
		return model.CallerService
	}
	return c.CallerType("")
}

// postSweep is POST /internal/sweep, for the host's scheduled trigger. It is not
// part of the Plan API contract: only admins and the configured sweep principals
// may call it, and it takes no input. It runs a sweep synchronously, so the
// request keeps the instance (and, on Cloud Run, its CPU) for the sweep's
// duration, and answers with the sweep's report.
func (s *Server) postSweep(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r)
	if !c.Admin && !slices.Contains(s.cfg.SweepPrincipals, c.Principal) {
		s.problem(w, r, apierr.New(apierr.CheckAuthorization, "Not allowed",
			"Only the platform's scheduled trigger and admins may start a sweep."))
		return
	}
	rep := s.Sweep(r.Context())
	// The sweep changes records, so the request is audited like any change. The
	// record has no operation, run, or bundle; what each finalized run did is in
	// its own completion record.
	s.audit(r.Context(), model.AuditRecord{
		Action: model.AuditSweep, Principal: c.Principal, CallerType: sweepCallerType(c, s.cfg.SweepPrincipals), Issuer: c.Issuer, Decision: decisionAllowed,
	})
	writeJSON(w, http.StatusOK, rep)
}
