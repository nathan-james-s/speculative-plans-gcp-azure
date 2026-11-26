package authz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Run index. Each run the API creates is also indexed per requester in the runs kind,
// so quotas and "my runs" don't scan every run:
//
//	runs  idx~<PrincipalKey(principal)>~<yyyymmdd>~<run id>  -> IndexEntry
//
// Run IDs never contain '~', so index keys and run keys can't collide.
const indexPrefix = "idx~"

// IndexEntry is one run in a requester's index.
type IndexEntry struct {
	RunID     string    `json:"run_id"`
	Workspace string    `json:"workspace"`
	CreatedAt time.Time `json:"created_at"`
	// Finished is set once the run is known to be terminal, so quota checks don't
	// have to read it again.
	Finished bool `json:"finished,omitempty"`
	// Rejected runs were never dispatched and don't count toward any quota.
	Rejected bool `json:"rejected,omitempty"`
	// Issuer and Source are what the run's submission audit record said about the
	// request and that the run record has no field for. The completion audit
	// record repeats them, so every record of a run carries the same provenance.
	Issuer string             `json:"issuer,omitempty"`
	Source model.BundleSource `json:"source"`
}

// IsIndexKey reports whether a runs-kind key is an index entry rather than a run.
func IsIndexKey(key string) bool { return strings.HasPrefix(key, indexPrefix) }

func indexKey(principal string, created time.Time, runID string) string {
	return indexDayPrefix(principal, created) + runID
}

// IndexKey is the key of a run's index entry, for removing it with the run.
func IndexKey(principal string, created time.Time, runID string) string {
	return indexKey(principal, created, runID)
}

func indexDayPrefix(principal string, day time.Time) string {
	return indexPrefix + PrincipalKey(principal) + "~" + day.UTC().Format("20060102") + "~"
}

// IndexAll is the key prefix of every index entry of a principal.
func IndexAll(principal string) string { return indexPrefix + PrincipalKey(principal) + "~" }

// Index records a new run under its requester.
func Index(ctx context.Context, rs iface.RecordStore, principal string, e IndexEntry) error {
	_, err := iface.PutJSON(ctx, rs, iface.KindRun, indexKey(principal, e.CreatedAt, e.RunID), e, iface.Precondition{})
	return err
}

// MarkFinished flags a run's index entry as terminal; rejected says the run was
// never dispatched. What the entry already holds (issuer, source) is kept, and the
// entry is returned so the caller can audit with it. An entry that is missing or
// unreadable is rewritten from e.
func MarkFinished(ctx context.Context, rs iface.RecordStore, principal string, e IndexEntry, rejected bool) (IndexEntry, error) {
	key := indexKey(principal, e.CreatedAt, e.RunID)
	var cur IndexEntry
	if _, err := iface.GetJSON(ctx, rs, iface.KindRun, key, &cur); err == nil && cur.RunID == e.RunID {
		e.Issuer, e.Source = cur.Issuer, cur.Source
	} else if err != nil && !errors.Is(err, iface.ErrNotFound) {
		return e, err
	}
	e.Finished, e.Rejected = true, rejected
	_, err := iface.PutJSON(ctx, rs, iface.KindRun, key, e, iface.Precondition{})
	return e, err
}

// Entries returns a principal's index entries, oldest first.
func Entries(ctx context.Context, rs iface.RecordStore, prefix string) ([]IndexEntry, error) {
	recs, err := rs.Query(ctx, iface.KindRun, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]IndexEntry, 0, len(recs))
	for _, r := range recs {
		var e IndexEntry
		if err := json.Unmarshal(r.Data, &e); err == nil {
			out = append(out, e)
		}
	}
	return out, nil
}

// StatusFunc returns a run's current status, applying any outcome or time-out the
// record doesn't show yet. The API supplies it.
type StatusFunc func(ctx context.Context, runID string) (model.RunStatus, error)

// Quotas enforces runs per hour and concurrent runs from the record store, so the
// limits hold across API instances.
type Quotas struct {
	Records iface.RecordStore
	// MaxConcurrent caps a caller's unfinished runs across all workspaces.
	MaxConcurrent int
	Now           func() time.Time
}

// activeWindow bounds how far back unfinished runs are counted. Runs older than
// this have passed any time limit and are being marked timed_out.
const activeWindow = 24 * time.Hour

// Quota reservations. Each caller has one record listing the runs that count
// against its quotas:
//
//	dedupe  quota~<PrincipalKey(principal)>  -> quotaRecord
//
// (Dedupe keys are hex digests, and "slot~", "own~", "seen~", and "prune~" are
// other prefixes, so the key can't collide.) A new run is checked against the
// record and added to it in one conditional write, so requests racing at a limit
// on any number of API instances can't both pass: the loser re-reads and is
// checked again. The record keeps a run while it can still count: for an hour
// (the hourly quota) and while it is not known to be finished, at most
// activeWindow. A run is looked up, and marked finished, only when the caller is
// at a limit or has more than maxUnchecked such runs, so the record holds at most
// the caller's concurrency (or maxUnchecked) plus its hourly quotas' worth of
// runs.

// QuotaPrefix starts every quota record's key.
const QuotaPrefix = "quota~"

// QuotaKey is the record key of principal's quota reservations.
func QuotaKey(principal string) string { return QuotaPrefix + PrincipalKey(principal) }

// QuotaRecord is a caller's reservations.
type QuotaRecord struct {
	Runs []QuotaEntry `json:"runs"`
}

// QuotaEntry is one reserved run. Finished is set once the run is known to be
// terminal, so it isn't looked up again.
type QuotaEntry struct {
	RunID     string    `json:"run_id"`
	Workspace string    `json:"workspace"`
	CreatedAt time.Time `json:"created_at"`
	Finished  bool      `json:"finished,omitempty"`
}

// Expired reports whether every run in the record is past counting at now, so
// the record can be deleted.
func (r QuotaRecord) Expired(now time.Time) bool {
	for _, e := range r.Runs {
		if now.Sub(e.CreatedAt) <= activeWindow {
			return false
		}
	}
	return true
}

// reserveAttempts bounds the conditional-write retries of a release. Only one
// caller's own concurrent requests contend for its record.
const reserveAttempts = 50

// reserveTimeout bounds one reservation's retries in time rather than in
// attempts: a burst of one caller's requests (the GCP validation started 200 at
// once, as one principal) all write the same record, only one write wins each
// round, and each round on Firestore takes tens of milliseconds, so a fixed 50
// attempts with waits of a few milliseconds left the last requests refused with
// "quota unavailable". It stays well inside the CLI's two-minute request
// timeout.
const reserveTimeout = 60 * time.Second

// maxContentionWait caps the growing wait between a reservation's attempts.
const maxContentionWait = 400 * time.Millisecond

// maxUnchecked is how many runs not known to be finished a caller's record may
// hold before Reserve looks them up even below every limit.
const maxUnchecked = 500

// Reserve refuses a new run in workspace when the caller is at a limit: the
// assignment's runs per hour or concurrent runs in that workspace, or the global
// concurrent-run cap. Otherwise it reserves runID against them, atomically with
// the check. A service caller must have a quota (FR-026); one without is refused
// rather than left unlimited. A reservation whose run is never created must be
// given back with Release; if it isn't, it counts toward the hourly quota for an
// hour and toward concurrency only for slotGrace, while no run with its ID exists.
func (q *Quotas) Reserve(ctx context.Context, principal, workspace, runID string, ct model.CallerType, quota *model.Quota, status StatusFunc) *apierr.Problem {
	if ct == model.CallerService && (quota == nil || quota.RunsPerHour <= 0 || quota.MaxConcurrent <= 0) {
		return apierr.New(apierr.CheckQuota, "No quota configured",
			fmt.Sprintf("Service callers need a quota, and your assignment for workspace %q has none. Ask a platform admin to set runs_per_hour and max_concurrent.", workspace))
	}
	key := QuotaKey(principal)
	// A run's status is looked up once per reservation, not once per attempt:
	// under contention the record is re-read many times, and with a hundred
	// unfinished runs each attempt would otherwise read a hundred runs. A run
	// that ends during the reservation still counts as active, the safe side.
	known := map[string]runLookup{}
	lookup := func(id string) runLookup {
		if l, ok := known[id]; ok {
			return l
		}
		st, err := status(ctx, id)
		l := runLookup{status: st, err: err}
		known[id] = l
		return l
	}
	deadline := time.Now().Add(reserveTimeout)
	for attempt := 0; ; attempt++ {
		now := q.Now()
		var rec QuotaRecord
		ver, err := iface.GetJSON(ctx, q.Records, iface.KindDedupe, key, &rec)
		cond := iface.Precondition{IfVersion: ver}
		switch {
		case errors.Is(err, iface.ErrNotFound):
			cond = iface.Precondition{MustNotExist: true}
		case err != nil:
			return quotaUnavailable()
		}
		// Count every run not yet known to be finished as unfinished. That is an
		// upper bound, so a run under it is under the limit and its runs need no
		// look-up. Only at a limit are the unfinished runs looked up, since some may
		// have ended. Looking up every run on every request made one caller's
		// concurrent requests each read all of its runs, again on each retry: on a
		// live deployment 100 concurrent submissions per caller took over two
		// minutes and the API missed its health probes.
		// With no limit at all, maxUnchecked bounds the runs the record keeps.
		kept, lastHour, activeHere, activeAll := countRuns(rec.Runs, workspace, now)
		p := q.limits(workspace, quota, lastHour, activeHere, activeAll)
		if p != nil || activeAll > maxUnchecked {
			for i := range rec.Runs {
				e := &rec.Runs[i]
				age := now.Sub(e.CreatedAt)
				if e.Finished || age > activeWindow {
					continue
				}
				l := lookup(e.RunID)
				switch {
				case errors.Is(l.err, iface.ErrNotFound):
					// Reserved but not (yet) created: the claimant may be writing it.
					e.Finished = age >= slotGrace
				case l.err != nil:
					// Unknown: count it, the safe side of a limit.
				default:
					e.Finished = l.status.Terminal()
				}
			}
			kept, lastHour, activeHere, activeAll = countRuns(rec.Runs, workspace, now)
			if p := q.limits(workspace, quota, lastHour, activeHere, activeAll); p != nil {
				return p
			}
		}
		rec.Runs = append(kept, QuotaEntry{RunID: runID, Workspace: workspace, CreatedAt: now})
		_, err = iface.PutJSON(ctx, q.Records, iface.KindDedupe, key, rec, cond)
		if err == nil {
			return nil
		}
		if !errors.Is(err, iface.ErrConflict) {
			return quotaUnavailable()
		}
		// Another request of this caller reserved first: check again, after a
		// random wait that grows with each lost round so racing requests spread
		// out, until the reservation's time is up.
		if time.Now().After(deadline) || backoffWait(ctx, attempt) != nil {
			return quotaUnavailable()
		}
	}
}

// runLookup is one run's status as a reservation read it.
type runLookup struct {
	status model.RunStatus
	err    error
}

// backoffWait sleeps a random time up to 10 ms doubled per lost round (capped at
// maxContentionWait), or until ctx ends.
func backoffWait(ctx context.Context, attempt int) error {
	limit := min(10*time.Millisecond<<min(attempt, 6), maxContentionWait)
	t := time.NewTimer(time.Millisecond + time.Duration(rand.Int64N(int64(limit)))) // #nosec G404 -- jitter, not a secret
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// countRuns returns the entries that still count toward something at now, and
// the counts the limits need: runs started in workspace within the hour, and runs
// not known to be finished in workspace and in all workspaces.
func countRuns(runs []QuotaEntry, workspace string, now time.Time) (kept []QuotaEntry, lastHour, activeHere, activeAll int) {
	kept = make([]QuotaEntry, 0, len(runs)+1)
	for _, e := range runs {
		age := now.Sub(e.CreatedAt)
		if age > activeWindow || (e.Finished && age >= time.Hour) {
			continue // counts toward nothing any more
		}
		kept = append(kept, e)
		if e.Workspace == workspace && age < time.Hour {
			lastHour++
		}
		if !e.Finished {
			activeAll++
			if e.Workspace == workspace {
				activeHere++
			}
		}
	}
	return kept, lastHour, activeHere, activeAll
}

// contentionWait sleeps 1-20 ms, or until ctx ends.
func contentionWait(ctx context.Context) error {
	t := time.NewTimer(time.Duration(1+rand.IntN(20)) * time.Millisecond) // #nosec G404 -- jitter, not a secret
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (q *Quotas) limits(workspace string, quota *model.Quota, lastHour, activeHere, activeAll int) *apierr.Problem {
	if quota != nil {
		if quota.RunsPerHour > 0 && lastHour >= quota.RunsPerHour {
			return apierr.New(apierr.CheckQuota, "Hourly run quota reached",
				fmt.Sprintf("You started %d runs in workspace %q in the last hour; the limit is %d. Try again later.", lastHour, workspace, quota.RunsPerHour))
		}
		if quota.MaxConcurrent > 0 && activeHere >= quota.MaxConcurrent {
			return apierr.New(apierr.CheckQuota, "Concurrent run quota reached",
				fmt.Sprintf("You have %d unfinished runs in workspace %q; the limit is %d. Wait for one to finish.", activeHere, workspace, quota.MaxConcurrent))
		}
	}
	if q.MaxConcurrent > 0 && activeAll >= q.MaxConcurrent {
		return apierr.New(apierr.CheckQuota, "Concurrent run limit reached",
			fmt.Sprintf("You have %d unfinished runs; the limit is %d. Wait for one to finish.", activeAll, q.MaxConcurrent))
	}
	return nil
}

// Release gives back the reservation of a run that was not started: refused
// after the reservation, attached to an identical run, or never dispatched. Such
// a run counts toward no quota.
func (q *Quotas) Release(ctx context.Context, principal, runID string) error {
	key := QuotaKey(principal)
	for range reserveAttempts {
		var rec QuotaRecord
		ver, err := iface.GetJSON(ctx, q.Records, iface.KindDedupe, key, &rec)
		if errors.Is(err, iface.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		i := slices.IndexFunc(rec.Runs, func(e QuotaEntry) bool { return e.RunID == runID })
		if i < 0 {
			return nil
		}
		rec.Runs = slices.Delete(rec.Runs, i, i+1)
		_, err = iface.PutJSON(ctx, q.Records, iface.KindDedupe, key, rec, iface.Precondition{IfVersion: ver})
		if !errors.Is(err, iface.ErrConflict) {
			return err
		}
		if err := contentionWait(ctx); err != nil {
			return err
		}
	}
	return errors.New("quota release: too much contention")
}

func quotaUnavailable() *apierr.Problem {
	return apierr.New(apierr.CheckQuota, "Quota unavailable", "Your quota could not be checked. Try again shortly.")
}

// ServicePool keeps scheduled load from starving interactive use (US9, FR-026).
//
// Each service caller has its own quota, but many service callers together could
// still fill a workspace's runner, whose concurrent executions are bounded by the
// host, and interactive runs would wait behind them. So all service callers of a
// workspace share Size run slots. Developers, local agents, and cloud agents never
// take a slot and are never refused by the pool, so with Size below the runner's
// limit there is always room for them.
//
// A slot is a record holding the run that occupies it:
//
//	dedupe  slot~<workspace>~<n>  -> slotRecord      (n = 0 .. Size-1)
//
// Dedupe keys are hex digests, so slot keys can't collide with them. A slot is
// taken with a conditional write (create if absent, or replace the version that
// was read), so across any number of API instances at most Size service runs hold
// a slot at once: the pool has no check-then-act race. A slot is free when it is
// empty, when its run has finished, or when its run was never created and the
// claim is older than a short grace period (an instance that stopped half way).
type ServicePool struct {
	Records iface.RecordStore
	// Size is the number of concurrent service-caller runs per workspace. Zero
	// turns the pool off.
	Size int
	Now  func() time.Time
}

type slotRecord struct {
	RunID     string    `json:"run_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// slotGrace is how long a claimed slot whose run record doesn't exist yet is held:
// the claimant is writing the run.
const slotGrace = 30 * time.Second

func slotKey(workspace string, n int) string { return fmt.Sprintf("slot~%s~%d", workspace, n) }

// Acquire claims a slot in workspace for runID, or refuses with a quota problem
// when every slot is held by an unfinished service run.
func (p *ServicePool) Acquire(ctx context.Context, workspace, runID string, status StatusFunc) *apierr.Problem {
	if p == nil || p.Size <= 0 {
		return nil
	}
	now := p.Now()
	claim := slotRecord{RunID: runID, CreatedAt: now}
	for n := range p.Size {
		key := slotKey(workspace, n)
		var cur slotRecord
		ver, err := iface.GetJSON(ctx, p.Records, iface.KindDedupe, key, &cur)
		cond := iface.Precondition{IfVersion: ver}
		switch {
		case errors.Is(err, iface.ErrNotFound):
			cond = iface.Precondition{MustNotExist: true}
		case err != nil:
			return quotaUnavailable()
		default:
			free, err := p.free(ctx, cur, now, status)
			if err != nil {
				return quotaUnavailable()
			}
			if !free {
				continue
			}
		}
		_, err = iface.PutJSON(ctx, p.Records, iface.KindDedupe, key, claim, cond)
		if err == nil {
			return nil
		}
		if !errors.Is(err, iface.ErrConflict) {
			return quotaUnavailable()
		}
		// Another instance took this slot first; try the next one.
	}
	return apierr.New(apierr.CheckQuota, "Workspace busy with scheduled runs",
		fmt.Sprintf("Workspace %q already has %d unfinished service-caller runs, the most it allows at once so that interactive plans are never starved. Try again when one finishes.", workspace, p.Size))
}

func (p *ServicePool) free(ctx context.Context, s slotRecord, now time.Time, status StatusFunc) (bool, error) {
	if s.RunID == "" {
		return true, nil
	}
	st, err := status(ctx, s.RunID)
	switch {
	case errors.Is(err, iface.ErrNotFound):
		return now.Sub(s.CreatedAt) >= slotGrace, nil
	case err != nil:
		return false, err
	}
	return st.Terminal(), nil
}

// Release empties the slot runID holds in workspace, for a claim whose run was
// never created (the request was refused after the claim, or attached to an
// identical run). A finished run needs no release: its slot is free once the run is
// terminal. Releasing a slot that has moved on to another run does nothing.
func (p *ServicePool) Release(ctx context.Context, workspace, runID string) error {
	if p == nil || p.Size <= 0 {
		return nil
	}
	for n := range p.Size {
		key := slotKey(workspace, n)
		var cur slotRecord
		ver, err := iface.GetJSON(ctx, p.Records, iface.KindDedupe, key, &cur)
		if errors.Is(err, iface.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if cur.RunID != runID {
			continue
		}
		_, err = iface.PutJSON(ctx, p.Records, iface.KindDedupe, key, slotRecord{CreatedAt: p.Now()}, iface.Precondition{IfVersion: ver})
		if errors.Is(err, iface.ErrConflict) {
			return nil // taken over meanwhile: it isn't ours any more
		}
		return err
	}
	return nil
}
