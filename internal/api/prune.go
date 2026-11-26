package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/runid"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Retention (FR-052): the API deletes records older than the configured
// retention, so the record store doesn't grow forever.
//
//   - Runs (SPECPLAN_RETENTION_OUTPUT_DAYS, default 30): a terminal run that
//     finished before the cutoff, with its index entry, its dedupe key when it
//     still holds it, its marker, and its result-read markers. A run that is not
//     terminal is never deleted; the pass refreshes it instead, so a run past its
//     deadline is timed out and audited first and deleted by a later pass.
//   - Audit records (SPECPLAN_RETENTION_AUDIT_DAYS, default 365): those whose own
//     time is before the cutoff. The record's time is read from the record, never
//     inferred from its key.
//   - Bundle records, possession records, dedupe keys, and result-read markers
//     (output retention): those created before the cutoff. A dedupe key whose run
//     is still active is kept.
//   - Revision records (drift.go; output retention): a workspace's record of a
//     commit (ws~<workspace>~c~<commit>) uploaded before the cutoff, unless it is
//     the commit the workspace's latest pointer names; and a drift run's commit
//     (run~<run id>), with its run. The latest pointer (ws~<workspace>~latest)
//     is never deleted, so a workspace never loses its latest recorded commit to
//     retention. Its files can still expire: a drift check of it then answers
//     that they are no longer stored and must be uploaded again.
//
// Zero or a negative number of days turns that pruning off.
//
// The blobs those records point at (uploaded content, per-run inputs, and output
// chunks) are deleted by the storage account's or bucket's lifecycle rules, set
// by the deployment with the same output retention; the API never deletes a
// blob. A record outliving its blobs is harmless: content whose blob is gone
// counts as missing and is uploaded again, and a run's output is past retention
// anyway.
//
// A pass is bounded: at most PruneBatch deletes and a fixed number of pages read
// per kind. Passes are spread across instances by a claim on one record, so only
// one instance prunes per PruneInterval, and every delete is conditional on the
// version the pass read, so a record changed meanwhile is kept. Kinds whose keys
// don't follow time (bundles, dedupe, revisions) are walked with a cursor kept in
// the claim record, so successive passes cover the whole kind.

const (
	pruneStateKey = "prune~state"
	prunePage     = 50
	pruneMaxPages = 10
)

// PruneReport counts what one retention pass deleted, and the old runs it kept
// because they were not terminal.
type PruneReport struct {
	Runs       int `json:"runs"`
	Audit      int `json:"audit"`
	Bundles    int `json:"bundles"`
	Dedupe     int `json:"dedupe"`
	Revisions  int `json:"revisions"`
	KeptActive int `json:"kept_active"`
	Errors     int `json:"errors"`
}

type pruneState struct {
	LastStarted time.Time         `json:"last_started"`
	Cursors     map[string]string `json:"cursors,omitempty"`
}

// pruneIfDue runs a retention pass when retention is on and no instance has
// started one within PruneInterval. It reports whether it ran one.
func (s *Server) pruneIfDue(ctx context.Context) (PruneReport, bool) {
	ret := s.cfg.Retention
	if ret.Output <= 0 && ret.Audit <= 0 {
		return PruneReport{}, false
	}
	now := s.opts.Now().UTC()
	var st pruneState
	ver, err := iface.GetJSON(ctx, s.host.Records, iface.KindDedupe, pruneStateKey, &st)
	cond := iface.Precondition{IfVersion: ver}
	switch {
	case errors.Is(err, iface.ErrNotFound):
		cond = iface.Precondition{MustNotExist: true}
	case err != nil:
		s.log.WarnContext(ctx, "retention: reading the pass record", "error", err)
		return PruneReport{}, false
	case now.Sub(st.LastStarted) < s.opts.PruneInterval:
		return PruneReport{}, false
	}
	st.LastStarted = now
	if _, err := iface.PutJSON(ctx, s.host.Records, iface.KindDedupe, pruneStateKey, st, cond); err != nil {
		return PruneReport{}, false // another instance claimed this pass
	}
	if st.Cursors == nil {
		st.Cursors = map[string]string{}
	}
	rep := s.prune(ctx, &st)
	if _, err := iface.PutJSON(ctx, s.host.Records, iface.KindDedupe, pruneStateKey, st, iface.Precondition{}); err != nil {
		s.log.WarnContext(ctx, "retention: saving the pass record", "error", err)
	}
	s.log.InfoContext(ctx, "retention pass", "runs", rep.Runs, "audit", rep.Audit, "bundles", rep.Bundles,
		"dedupe", rep.Dedupe, "revisions", rep.Revisions, "kept_active", rep.KeptActive, "errors", rep.Errors)
	return rep, true
}

// prune runs one bounded retention pass.
func (s *Server) prune(ctx context.Context, st *pruneState) PruneReport {
	var rep PruneReport
	now := s.opts.Now().UTC()
	if out := s.cfg.Retention.Output; out > 0 {
		cutoff := now.Add(-out)
		s.pruneRuns(ctx, cutoff, &rep)
		s.pruneWalk(ctx, iface.KindBundle, st, &rep.Bundles, &rep, func(rec iface.Record) bool {
			var b model.Bundle
			return jsonUnmarshal(rec.Data, &b) == nil && !b.CreatedAt.IsZero() && b.CreatedAt.Before(cutoff)
		})
		s.pruneWalk(ctx, iface.KindDedupe, st, &rep.Dedupe, &rep, func(rec iface.Record) bool {
			return s.dedupeExpired(ctx, rec, cutoff)
		})
		s.pruneWalk(ctx, iface.KindRevision, st, &rep.Revisions, &rep, func(rec iface.Record) bool {
			return s.revisionExpired(ctx, rec, cutoff)
		})
	}
	if a := s.cfg.Retention.Audit; a > 0 {
		s.pruneAudit(ctx, now.Add(-a), &rep)
	}
	return rep
}

// pruneRuns deletes terminal runs that finished before cutoff, oldest first. Run
// IDs sort by creation time, so the walk stops at the first run created after
// the cutoff, or at the first key that isn't a run (markers and index entries
// sort after every run ID).
func (s *Server) pruneRuns(ctx context.Context, cutoff time.Time, rep *PruneReport) {
	after := ""
	for range pruneMaxPages {
		page, err := s.host.Records.Scan(ctx, iface.KindRun, after, prunePage)
		if err != nil {
			s.log.WarnContext(ctx, "retention: listing runs", "error", err)
			rep.Errors++
			return
		}
		for _, rec := range page {
			if rep.Runs >= s.opts.PruneBatch || ctx.Err() != nil || !runid.Valid(rec.Key) {
				return
			}
			var run model.Run
			if jsonUnmarshal(rec.Data, &run) != nil || run.ID != rec.Key {
				continue // never delete what can't be read
			}
			if !run.CreatedAt.Before(cutoff) {
				return
			}
			if !run.Status.Terminal() {
				// Never deleted. Bring it up to date: past its deadline it is
				// timed out and audited now, and deleted by a later pass.
				rep.KeptActive++
				if _, err := s.refresh(ctx, run, rec.Version); err != nil {
					rep.Errors++
				}
				continue
			}
			if run.FinishedAt != nil && !run.FinishedAt.Before(cutoff) {
				continue
			}
			if s.deleteRun(ctx, run, rec.Version) {
				rep.Runs++
			}
		}
		if len(page) < prunePage {
			return
		}
		after = page[len(page)-1].Key
	}
}

// deleteRun removes a terminal run and what belongs to it. The run record goes
// last and only if unchanged since it was read, so a failure part way leaves the
// run to be found and finished by the next pass.
func (s *Server) deleteRun(ctx context.Context, run model.Run, version string) bool {
	rs := s.host.Records
	del := func(kind, key string, cond iface.Precondition) {
		if err := rs.Delete(ctx, kind, key, cond); err != nil && !errors.Is(err, iface.ErrConflict) {
			s.log.WarnContext(ctx, "retention: deleting a run's record", "kind", kind, "run_id", run.ID, "error", err)
		}
	}
	del(iface.KindRun, authz.IndexKey(run.Requester.Principal, run.CreatedAt, run.ID), iface.Precondition{})
	del(iface.KindRun, activeKey(run.ID), iface.Precondition{})
	if run.DedupeKey != "" {
		var d dedupeRecord
		if ver, err := iface.GetJSON(ctx, rs, iface.KindDedupe, run.DedupeKey, &d); err == nil && d.RunID == run.ID {
			del(iface.KindDedupe, run.DedupeKey, iface.Precondition{IfVersion: ver})
		}
	}
	if seen, err := rs.Query(ctx, iface.KindDedupe, readMarkerPrefix+run.ID+"~"); err == nil {
		for _, m := range seen {
			del(iface.KindDedupe, m.Key, iface.Precondition{IfVersion: m.Version})
		}
	}
	if err := rs.Delete(ctx, iface.KindRun, run.ID, iface.Precondition{IfVersion: version}); err != nil {
		if !errors.Is(err, iface.ErrConflict) {
			s.log.WarnContext(ctx, "retention: deleting a run", "run_id", run.ID, "error", err)
		}
		return false
	}
	// A drift run's commit goes after the run, so a run that is kept always
	// keeps it; one left behind by a failure here is found by the revisions walk.
	if isDriftOp(run.Operation) {
		del(iface.KindRevision, runCodeKey(run.ID), iface.Precondition{})
	}
	return true
}

// revisionExpired decides for one revision record (drift.go). The latest pointer
// is never deleted. A workspace's record of a commit expires once it was
// uploaded before cutoff, unless it is the commit the latest pointer names, or
// the pointer can't be read (fail closed). A drift run's commit expires when its
// run is gone: it is deleted with the run, and this only catches one left behind.
func (s *Server) revisionExpired(ctx context.Context, rec iface.Record, cutoff time.Time) bool {
	if id, ok := strings.CutPrefix(rec.Key, "run~"); ok {
		_, _, err := s.loadRun(ctx, id)
		return errors.Is(err, iface.ErrNotFound) && runid.Valid(id)
	}
	rest, ok := strings.CutPrefix(rec.Key, "ws~")
	if !ok {
		return false // not a record this pass knows
	}
	ws, rev, ok := strings.Cut(rest, "~c~")
	if !ok || strings.Contains(ws, "~") {
		return false // the latest pointer, or a key this pass doesn't know
	}
	var code driftCode
	if jsonUnmarshal(rec.Data, &code) != nil || code.UploadedAt.IsZero() || !code.UploadedAt.Before(cutoff) ||
		code.Workspace != ws || code.Revision != rev {
		return false // never delete what can't be read or dated
	}
	var latest driftCode
	_, err := iface.GetJSON(ctx, s.host.Records, iface.KindRevision, latestKey(ws), &latest)
	switch {
	case errors.Is(err, iface.ErrNotFound):
		return true
	case err != nil:
		s.log.WarnContext(ctx, "retention: reading a workspace's latest recorded commit; keeping its commits", "workspace", ws, "error", err)
		return false
	}
	// The commit record is deleted only if unchanged since it was read: an upload
	// that makes it the latest writes it again first, so the delete then fails.
	return latest.Revision != rev
}

// pruneAudit deletes audit records whose time is before cutoff, oldest first.
// Append keys follow time, so the walk stops at the first record at or after
// the cutoff; each record's own time decides, so clock skew between instances
// can only keep a record longer, never delete one early.
func (s *Server) pruneAudit(ctx context.Context, cutoff time.Time, rep *PruneReport) {
	after := ""
	for range pruneMaxPages {
		page, err := s.host.Records.Scan(ctx, iface.KindAudit, after, prunePage)
		if err != nil {
			s.log.WarnContext(ctx, "retention: listing audit records", "error", err)
			rep.Errors++
			return
		}
		for _, rec := range page {
			if rep.Audit >= s.opts.PruneBatch || ctx.Err() != nil {
				return
			}
			var a model.AuditRecord
			if jsonUnmarshal(rec.Data, &a) != nil || a.Time.IsZero() {
				continue // never delete what can't be dated
			}
			if !a.Time.Before(cutoff) {
				return
			}
			if err := s.host.Records.Delete(ctx, iface.KindAudit, rec.Key, iface.Precondition{IfVersion: rec.Version}); err == nil {
				rep.Audit++
			} else if !errors.Is(err, iface.ErrConflict) {
				rep.Errors++
			}
		}
		if len(page) < prunePage {
			return
		}
		after = page[len(page)-1].Key
	}
}

// pruneWalk continues the cursor walk of a kind whose keys don't follow time,
// deleting each record expired says is past retention. The cursor wraps to the
// start after the last page.
func (s *Server) pruneWalk(ctx context.Context, kind string, st *pruneState, count *int, rep *PruneReport, expired func(iface.Record) bool) {
	after := st.Cursors[kind]
	defer func() { st.Cursors[kind] = after }()
	for range pruneMaxPages {
		page, err := s.host.Records.Scan(ctx, kind, after, prunePage)
		if err != nil {
			s.log.WarnContext(ctx, "retention: listing records", "kind", kind, "error", err)
			rep.Errors++
			return
		}
		for _, rec := range page {
			if *count >= s.opts.PruneBatch || ctx.Err() != nil {
				return
			}
			after = rec.Key
			if !expired(rec) {
				continue
			}
			if err := s.host.Records.Delete(ctx, kind, rec.Key, iface.Precondition{IfVersion: rec.Version}); err == nil {
				*count++
			} else if !errors.Is(err, iface.ErrConflict) {
				rep.Errors++
			}
		}
		if len(page) < prunePage {
			after = "" // the end: the next pass starts over
			return
		}
	}
}

// dedupeExpired decides for one dedupe-kind record. Service-pool slots and the
// pass record are kept; possession records, result-read markers, and dedupe keys
// expire with output retention, a dedupe key only once its run is gone or
// finished.
func (s *Server) dedupeExpired(ctx context.Context, rec iface.Record, cutoff time.Time) bool {
	var created struct {
		RunID     string    `json:"run_id"`
		CreatedAt time.Time `json:"created_at"`
	}
	switch {
	case strings.HasPrefix(rec.Key, "slot~"), rec.Key == pruneStateKey:
		return false
	case strings.HasPrefix(rec.Key, quotaPrefix):
		return s.quotaRecordExpired(rec)
	}
	if jsonUnmarshal(rec.Data, &created) != nil || created.CreatedAt.IsZero() || !created.CreatedAt.Before(cutoff) {
		return false
	}
	if strings.HasPrefix(rec.Key, "own~") || strings.HasPrefix(rec.Key, readMarkerPrefix) {
		return true
	}
	if created.RunID == "" {
		return false // not a record this pass knows
	}
	run, err := s.currentRun(ctx, created.RunID)
	return errors.Is(err, iface.ErrNotFound) || (err == nil && run.Status.Terminal())
}
