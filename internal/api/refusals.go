package api

import (
	"context"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Refusals of signed-in callers with no assignment (FR-021).
//
// Every refusal of a signed-in caller is audited. A caller with an assignment
// was let in by an admin and is accountable, so each of its refusals is stored.
// A caller with no assignment is anyone who can get a valid token: on the GCP
// host's default sign-in that is any Google account. Storing a record for each
// of its refusals would let anyone grow the record store, and the audit log copy
// with its own ingestion cap, without bound. So per principal and check, at
// most UnassignedRefusalsPerHour refusals are stored one by one in each hour on
// an instance. Beyond that each refusal writes an ordinary log line (not an
// audit line), and once the hour is over one summary record says how many
// refusals were not stored one by one. The summary is written by the
// principal's next refusal after the hour, by the next sweep, or when the
// instance shuts down, whichever comes first; if an instance stops without
// shutting down, the log lines are the only count of that hour's excess.

// DefaultUnassignedRefusalsPerHour is the default of
// Options.UnassignedRefusalsPerHour.
const DefaultUnassignedRefusalsPerHour = 20

// refusalCapMaxKeys bounds the principals and checks tracked at once. Beyond it
// a refusal of an untracked principal is stored within the untrusted-request
// budget instead (audit.go), which is bounded per minute whatever the volume.
const refusalCapMaxKeys = 20000

type refusalKey struct{ principal, check string }

type refusalWindow struct {
	start      time.Time
	stored     int
	suppressed int
	rec        model.AuditRecord // who, and the check, for the summary
}

// refusalSummary is the stored record of one principal's refusals for one check
// that were not stored one by one in one window: an AuditRecord (action
// refused, the check as its decision) with how many there were and when.
type refusalSummary struct {
	model.AuditRecord
	Suppressed  int       `json:"suppressed"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
}

// refusalCap counts refusals per unassigned principal and check in fixed windows.
type refusalCap struct {
	limit   int
	window  time.Duration
	now     func() time.Time
	maxKeys int

	mu sync.Mutex
	m  map[refusalKey]*refusalWindow
}

func newRefusalCap(limit int, window time.Duration, now func() time.Time) *refusalCap {
	return &refusalCap{limit: limit, window: window, now: now, maxKeys: refusalCapMaxKeys, m: map[refusalKey]*refusalWindow{}}
}

type refusalVerdict int

const (
	refusalStore     refusalVerdict = iota // store this refusal's record
	refusalCount                           // counted for the summary only
	refusalUntracked                       // too many principals tracked: use the untrusted budget
)

// take accounts for one refusal and says what to do with its record. It also
// returns the summaries of windows that have ended, to be written now.
func (rc *refusalCap) take(rec model.AuditRecord) (refusalVerdict, []refusalSummary) {
	now := rc.now()
	key := refusalKey{rec.Principal, rec.Decision}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	var due []refusalSummary
	w, ok := rc.m[key]
	if ok && now.Sub(w.start) >= rc.window {
		due = w.appendSummary(due, w.start.Add(rc.window))
		delete(rc.m, key)
		ok = false
	}
	if !ok {
		if len(rc.m) >= rc.maxKeys {
			due = append(due, rc.expireLocked(now, false)...)
		}
		if len(rc.m) >= rc.maxKeys {
			return refusalUntracked, due
		}
		w = &refusalWindow{start: now, rec: rec}
		rc.m[key] = w
	}
	if w.stored < rc.limit {
		w.stored++
		return refusalStore, due
	}
	w.suppressed++
	return refusalCount, due
}

// expire drops windows that have ended, or all of them, and returns the
// summaries of those that counted refusals they did not store.
func (rc *refusalCap) expire(all bool) []refusalSummary {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.expireLocked(rc.now(), all)
}

func (rc *refusalCap) expireLocked(now time.Time, all bool) []refusalSummary {
	var due []refusalSummary
	for k, w := range rc.m {
		end := w.start.Add(rc.window)
		if !all && now.Before(end) {
			continue
		}
		if now.Before(end) {
			end = now
		}
		due = w.appendSummary(due, end)
		delete(rc.m, k)
	}
	return due
}

func (w *refusalWindow) appendSummary(due []refusalSummary, end time.Time) []refusalSummary {
	if w.suppressed == 0 {
		return due
	}
	return append(due, refusalSummary{AuditRecord: w.rec, Suppressed: w.suppressed, WindowStart: w.start.UTC(), WindowEnd: end.UTC()})
}

// auditCallerRefusal audits a refusal of a signed-in caller: always stored for
// a caller with an assignment or an admin, and within refusalCap for one with
// neither.
func (s *Server) auditCallerRefusal(ctx context.Context, c authz.Caller, check apierr.Check) {
	rec := model.AuditRecord{
		Principal: c.Principal, CallerType: c.CallerType(""), Issuer: c.Issuer,
		Action: model.AuditRefused, Decision: string(check), Status: model.StatusRejected,
	}
	if c.HasAssignment() || c.Admin {
		s.audit(ctx, rec)
		return
	}
	verdict, due := s.refusals.take(rec)
	s.writeRefusalSummaries(ctx, due)
	switch verdict {
	case refusalStore:
		s.audit(ctx, rec)
	case refusalCount:
		markAudited(ctx, true)
		s.log.WarnContext(ctx, "refusal of a caller with no assignment not stored one by one; it is counted in a summary record",
			"principal", c.Principal, "decision", string(check), "audit_stored", false)
	case refusalUntracked:
		stored := s.auditUntrusted(ctx, "principal:"+c.Principal, rec)
		s.log.WarnContext(ctx, "refusal of a caller with no assignment, beyond the principals tracked",
			"principal", c.Principal, "decision", string(check), "audit_stored", stored)
	}
}

// writeRefusalSummaries stores summary records. Each is also an audit log line
// with the count.
func (s *Server) writeRefusalSummaries(ctx context.Context, due []refusalSummary) {
	ctx = context.WithoutCancel(ctx)
	for _, sum := range due {
		sum.Time = s.opts.Now().UTC()
		s.writeAudit(ctx, sum.AuditRecord, sum,
			"audit_suppressed", sum.Suppressed, "window_start", sum.WindowStart, "window_end", sum.WindowEnd)
	}
}

// flushRefusalSummaries writes the summaries of windows that have ended, or of
// every window when all is set (at shutdown).
func (s *Server) flushRefusalSummaries(ctx context.Context, all bool) {
	s.writeRefusalSummaries(ctx, s.refusals.expire(all))
}

// Close writes what the instance holds only in memory: the summaries of
// refusals it counted without storing. cmd/planapi calls it at shutdown.
func (s *Server) Close(ctx context.Context) {
	s.flushRefusalSummaries(ctx, true)
}
