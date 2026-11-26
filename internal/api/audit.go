package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Audit decisions besides the check that denied a request.
const decisionAllowed = "allowed"

// decisionRunner is the decision of a run the runner denied without naming a
// check the API knows.
const decisionRunner = "runner"

// audit records one request outcome, including rejected ones (FR-021, research.md
// R30). The structured log line is written first and always, because the host's
// logging service is the copy the API's identity can't alter. A record-store
// failure is logged, never hidden.
func (s *Server) audit(ctx context.Context, rec model.AuditRecord) {
	s.auditStored(ctx, rec)
}

// auditStored is audit, reporting whether the record reached the record store.
func (s *Server) auditStored(ctx context.Context, rec model.AuditRecord) bool {
	markAudited(ctx, rec.Decision != decisionAllowed)
	rec.Time = s.opts.Now().UTC()
	return s.writeAudit(ctx, rec, rec)
}

// writeAudit logs rec as an audit line and appends doc, which is rec or a
// document that embeds it, to the record store. extra are further log fields.
func (s *Server) writeAudit(ctx context.Context, rec model.AuditRecord, doc any, extra ...any) bool {
	// The record's own time is "record_time": the JSON handler writes "time"
	// itself, and a second "time" key made Cloud Logging join the two values
	// into one unparseable string in the audit log copy.
	s.log.InfoContext(ctx, "audit", append([]any{
		"audit", true,
		"record_time", rec.Time,
		"action", string(rec.Action),
		"principal", rec.Principal,
		"caller_type", string(rec.CallerType),
		"issuer", rec.Issuer,
		"workspace", rec.Workspace,
		"operation", string(rec.Operation),
		"scope", rec.Scope,
		"bundle_digest", rec.BundleDigest,
		"source_remote", rec.Source.Remote,
		"source_revision", rec.Source.Revision,
		"source_dirty", rec.Source.Dirty,
		"decision", rec.Decision,
		"run_id", rec.RunID,
		"status", string(rec.Status),
		"exit_code", rec.ExitCode,
		"policy_result", rec.PolicyResult,
		"code_revision", rec.CodeRevision,
		"code_uploaded_by", rec.CodeUploadedBy,
	}, extra...)...)
	if _, err := iface.AppendJSON(context.WithoutCancel(ctx), s.host.Records, iface.KindAudit, doc); err != nil {
		s.log.ErrorContext(ctx, "audit record not stored; the log line above is the only copy", "error", err, "run_id", rec.RunID)
		return false
	}
	return true
}

// readMarkerKey is the dedupe-kind record that says principal's first read of a
// run's output has been audited. Run IDs and escaped principals hold no '~'.
func readMarkerKey(runID, principal string) string {
	return readMarkerPrefix + runID + "~" + authz.PrincipalKey(principal)
}

const readMarkerPrefix = "seen~"

// auditFirstRead writes one audit record the first time c reads run's output
// (its result, through REST or the remote get_result tool, or its plan output on
// the event stream); later reads by the same caller are not audited. It is
// called before any output is sent, and an error means the record could not be
// stored: the caller must not send the output then, so no read goes unrecorded
// in the record store (the log line alone is not enough).
//
// The record is written before the marker that suppresses the next one, so a
// crash or a store failure between the two can only repeat the record, never
// lose it. Two first reads at the same moment on different instances can both
// write one: the duplicates are bounded by how many reads of one run one caller
// sends at once.
func (s *Server) auditFirstRead(ctx context.Context, c authz.Caller, run model.Run) error {
	ctx = context.WithoutCancel(ctx)
	key := readMarkerKey(run.ID, c.Principal)
	_, err := s.host.Records.Get(ctx, iface.KindDedupe, key)
	if err == nil {
		return nil
	}
	if !errors.Is(err, iface.ErrNotFound) {
		s.log.WarnContext(ctx, "checking whether a result read was audited; auditing it again", "run_id", run.ID, "error", err)
	}
	// The caller was allowed to see the output: the action says it was a read.
	rec := model.AuditRecord{
		Action:    model.AuditResultRead,
		Principal: c.Principal, CallerType: c.CallerType(run.Workspace), Issuer: c.Issuer, Workspace: run.Workspace,
		Operation: run.Operation, Scope: run.Scope, BundleDigest: run.BundleDigest, Decision: decisionAllowed,
		RunID: run.ID, Status: run.Status, ExitCode: run.ExitCode, PolicyResult: run.PolicyResult,
	}
	rec.CodeRevision, rec.CodeUploadedBy = s.runCodeOf(ctx, run).auditFields()
	if !s.auditStored(ctx, rec) {
		return errFirstReadNotAudited // no marker: the next read tries again
	}
	_, err = iface.PutJSON(ctx, s.host.Records, iface.KindDedupe, key, readMarker{CreatedAt: s.opts.Now().UTC()}, iface.Precondition{MustNotExist: true})
	if err != nil && !errors.Is(err, iface.ErrConflict) {
		s.log.WarnContext(ctx, "recording that a result read was audited", "run_id", run.ID, "error", err)
	}
	return nil
}

// errFirstReadNotAudited refuses a first read whose audit record was not stored.
var errFirstReadNotAudited = errors.New("the first read of a run's output could not be audited")

// readMarker is the record auditFirstRead leaves behind.
type readMarker struct {
	CreatedAt time.Time `json:"created_at"`
}

// completionDecision is the decision a finished run's audit record states. A run the
// runner denied (source policy, location rule, plan policy) was not allowed, and
// the record says which check denied it, as data-model.md's AuditRecord requires:
// "allowed" or the check that denied it. Every other outcome was allowed to run;
// its status says how it ended.
func completionDecision(run model.Run) string {
	if run.Status != model.StatusDenied {
		return decisionAllowed
	}
	if run.Denial != nil && run.Denial.Check != "" {
		return run.Denial.Check
	}
	return decisionRunner
}

// auditMark follows one request through its handler: whether anything audited it,
// whether a record of a refusal or failure was written, and the check of the
// problem it was answered with. The middleware audits a refusal the handler left
// unaudited, and an internal error (5xx) no failure record covers.
type auditMark struct {
	mu      sync.Mutex
	audited bool
	failure bool
	check   apierr.Check
}

type auditMarkKey struct{}

// markAudited notes that the request has an audit record; failure says the
// record is of a refusal or a failure, not of something allowed.
func markAudited(ctx context.Context, failure bool) {
	if m, ok := ctx.Value(auditMarkKey{}).(*auditMark); ok {
		m.mu.Lock()
		m.audited = true
		m.failure = m.failure || failure
		m.mu.Unlock()
	}
}

// failureAudited reports whether a refusal or failure of the request ctx
// belongs to has been audited (stored, or dealt with by a storage budget).
func failureAudited(ctx context.Context) bool {
	m, ok := ctx.Value(auditMarkKey{}).(*auditMark)
	return ok && m.failureAudited()
}

func (m *auditMark) failureAudited() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failure
}

// auditedAlready reports whether something audited the request ctx belongs to.
func auditedAlready(ctx context.Context) bool {
	m, ok := ctx.Value(auditMarkKey{}).(*auditMark)
	if !ok {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.audited
}

func markProblem(ctx context.Context, check apierr.Check) {
	if m, ok := ctx.Value(auditMarkKey{}).(*auditMark); ok {
		m.mu.Lock()
		m.check = check
		m.mu.Unlock()
	}
}

// unaudited returns the check to audit a request answered with status under,
// and false when the request was audited already.
func (m *auditMark) unaudited(status int) (apierr.Check, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.audited {
		return "", false
	}
	if m.check != "" {
		return m.check, true
	}
	// Answers that didn't come from the API's own problems (the router's).
	switch status {
	case http.StatusTooManyRequests:
		return apierr.CheckRateLimit, true
	case http.StatusNotFound:
		return apierr.CheckNotFound, true
	case http.StatusForbidden:
		return apierr.CheckAuthorization, true
	}
	return apierr.CheckBundleValidation, true
}

// assignedCache remembers, per principal, the caller this instance last loaded.
// A request refused by the per-principal rate limit is refused before assignments
// are read, so a flood costs no store reads; its audit record takes the caller
// type from here. A principal is only rate limited after a burst of allowed
// requests on this instance, each of which loaded its assignments, so the entry
// is fresh when it matters.
type assignedCache struct {
	now func() time.Time

	mu sync.Mutex
	m  map[string]assignedEntry
}

type assignedEntry struct {
	caller authz.Caller
	until  time.Time
}

const (
	assignedTTL     = 10 * time.Minute
	assignedMaxKeys = 20000
)

func newAssignedCache(now func() time.Time) *assignedCache {
	return &assignedCache{now: now, m: map[string]assignedEntry{}}
}

// remember records what a fresh load of the caller's assignments showed.
func (c *assignedCache) remember(caller authz.Caller) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[caller.Principal]; !ok && len(c.m) >= assignedMaxKeys {
		for k, e := range c.m {
			if now.After(e.until) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= assignedMaxKeys {
			return // full of live entries: a refusal records the caller type from the token alone
		}
	}
	c.m[caller.Principal] = assignedEntry{caller: caller, until: now.Add(assignedTTL)}
}

// get returns the principal's last loaded caller, if loaded within the TTL.
func (c *assignedCache) get(principal string) (authz.Caller, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[principal]
	if !ok || now.After(e.until) {
		return authz.Caller{}, false
	}
	return e.caller, true
}

// untrustedAudit bounds the audit records stored for requests refused before the
// caller signed in (no valid token, or the per-address limit before
// authentication), and the extra per-workspace records of one request that names
// workspaces its caller is not assigned to (one rejected run per workspace, up to
// maxTargets per request, would otherwise be stored; the request's first record is
// always stored). A refusal of a signed-in caller with an assignment is always
// stored; one with no assignment is stored within refusalCap.
//
// Every such request is still logged, and the host's logging service, with its
// daily ingestion cap, is the complete copy. Each unauthenticated refusal logs one
// line with refused_unauthenticated=true and audit_stored, so a log-based metric
// counts them in aggregate whatever was stored. What is bounded is the record store:
// anyone on the internet can send such requests from any number of addresses, and
// storing one record each would let them grow the store without limit. The choice
// is a rate limit rather than sampling: a sample of 1 in N still grows with the
// attack, while a token bucket caps stored records at a fixed number a minute per
// instance (times the deployment's maximum instance count), whatever the volume.
// Each client address or principal may use only a fifth of the budget, so one
// noisy source can't keep everyone else's refusals out of the store. Records that
// were not stored are counted, and the count is logged with the next stored one.
type untrustedAudit struct {
	global     *authz.Limiter
	perSource  *authz.Limiter
	suppressed *atomic.Int64
}

func newUntrustedAudit(perMinute int, now func() time.Time) untrustedAudit {
	share := max(perMinute/5, 1)
	return untrustedAudit{
		global:     authz.NewLimiter(perMinute, perMinute, now),
		perSource:  authz.NewLimiter(share, share, now),
		suppressed: &atomic.Int64{},
	}
}

// auditUntrusted stores rec if the budget allows and reports whether it did. The
// caller logs the request either way. source is the client address or principal.
// rec must not hold anything from an unverified token.
func (s *Server) auditUntrusted(ctx context.Context, source string, rec model.AuditRecord) bool {
	if !s.untrustedBudget(ctx, source) {
		return false
	}
	s.audit(ctx, rec)
	return true
}

// untrustedBudget takes one record from the untrusted-request budget for source
// and reports whether the caller may store its records. When it may not, the
// refusal is counted, and the count is logged with the next one stored.
func (s *Server) untrustedBudget(ctx context.Context, source string) bool {
	// The request's refusal has been dealt with, stored or not.
	markAudited(ctx, true)
	if !s.untrusted.perSource.Allow(source) || !s.untrusted.global.Allow("") {
		s.untrusted.suppressed.Add(1)
		return false
	}
	if n := s.untrusted.suppressed.Swap(0); n > 0 {
		s.log.WarnContext(ctx, "audit records of refused untrusted requests were not stored; their log lines are the only copy",
			"audit_suppressed", n)
	}
	return true
}
