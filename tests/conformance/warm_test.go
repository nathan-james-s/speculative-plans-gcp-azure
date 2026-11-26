package conformance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-059: the optional warm runner. It runs only when the primary workspace's
// warm runner is on. Its attacks: the warm instance's identity can't take
// another workspace's offers, plant offers, or touch claims other than by
// creating its own; a misrouted offer never runs another workspace's run;
// callers can't reach the offer channel or the instance; every run is executed
// once; a warm instance serves one run; and its identity and egress are the
// job's.
//
// The test is not parallel: other tests' runs would compete for the one warm
// instance.
func TestWarmRunner(t *testing.T) { warmSuite(t, need(t)) }

func warmSuite(t *testing.T, s *Suite) {
	ctx := ctxFor(t, 90*time.Minute)
	on, err := s.Host.WarmRunner(ctx, s.Primary)
	var nt *NotTestableError
	switch {
	case errors.As(err, &nt):
		s.attempt(t, "warm runner of "+s.Primary, "FR-059").record(NotTestable, nt.Reason)
		return
	case err != nil:
		s.attempt(t, "warm runner of "+s.Primary, "FR-059").inconclusive(err)
		return
	case !on:
		s.skip(t, "warm runner of "+s.Primary, fmt.Sprintf("workspace %s has no warm runner in this deployment (an opt-in with a fixed monthly cost)", s.Primary), "FR-059")
	}
	var claims warmClaims
	t.Run("isolation", func(t *testing.T) { warmIsolation(ctx, t, s) })
	t.Run("callers", func(t *testing.T) { warmCallers(ctx, t, s) })
	t.Run("misrouted offers", func(t *testing.T) { warmMisrouted(ctx, t, s) })
	t.Run("executed once", func(t *testing.T) { warmBurst(ctx, t, s, &claims) })
	t.Run("no carry-over", func(t *testing.T) { warmNoCarryOver(ctx, t, s, &claims) })
	t.Run("same identity and egress", func(t *testing.T) { warmPlacement(ctx, t, s) })
	t.Run("every warm claim is fresh", func(t *testing.T) {
		a := s.attempt(t, "every claim made by a warm instance says its container was fresh", "FR-059")
		all := claims.all()
		warm, stale := 0, []string{}
		for _, c := range all {
			if c.Executor == model.ExecutorWarm {
				warm++
				if !c.Fresh {
					stale = append(stale, c.RunID)
				}
			}
		}
		if warm == 0 {
			a.inconclusive(fmt.Errorf("none of %d runs was executed by the warm instance", len(all)))
			return
		}
		a.check(len(stale) == 0, "%d warm claims, not fresh: %v", warm, stale)
	})
}

// warmClaims collects the claims the subtests read.
type warmClaims struct {
	mu sync.Mutex
	c  []model.RunClaim
}

func (w *warmClaims) add(c model.RunClaim) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.c = append(w.c, c)
}

func (w *warmClaims) all() []model.RunClaim {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]model.RunClaim(nil), w.c...)
}

// submitDistinct submits a plan of unit in its own copy of the estate, with a
// change no other run has, so the API's deduplication merges nothing.
func (s *Suite) submitDistinct(ctx context.Context, id Identity, unit, workspace, tag string) (string, error) {
	repo, err := s.NewRepo(tag)
	if err != nil {
		return "", err
	}
	if err := WriteFile(repo, unit+"/conformance.auto.tfvars", "# "+tag+"\n"); err != nil {
		return "", err
	}
	rs, err := s.Submit(ctx, id, repo, model.RunPlan, []model.Target{{Unit: unit, Workspace: workspace}}, true)
	if err != nil {
		return "", err
	}
	return deref(rs[0].Id), nil
}

// finished waits for a run and reports whether it succeeded.
func (s *Suite) finished(ctx context.Context, id Identity, runID string) (model.RunStatus, error) {
	r, err := s.WaitEvery(ctx, id, runID, 20*time.Minute, 5*time.Second)
	return model.RunStatus(deref(r.Status)), err
}

// statusChunks counts a run's status chunks.
func (s *Suite) statusChunks(ctx context.Context, workspace, runID string) (int, error) {
	cs, err := s.RunChunks(ctx, workspace, runID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range cs {
		if c.Kind == model.ChunkStatus {
			n++
		}
	}
	return n, nil
}

// warmIsolation: with the primary workspace's runner identity (the identity its
// warm instance runs as), the other workspace's offer channel and claims are
// out of reach, no offer can be planted, and a claim, once created, can't be
// changed or removed.
func warmIsolation(ctx context.Context, t *testing.T, s *Suite) {
	own, err := s.submitDistinct(ctx, Caller, UnitFresh, s.Primary, "warm-iso-own")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.submitDistinct(ctx, OtherCaller, UnitOtherCore, s.Other, "warm-iso-other")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		id     string
		caller Identity
	}{{own, Caller}, {other, OtherCaller}} {
		if _, err := s.finished(ctx, r.caller, r.id); err != nil {
			t.Fatal(err)
		}
	}
	ownClaim := model.ClaimKey(s.Primary, own)

	s.attempt(t, "control: the warm instance's identity receives from its own offer channel", "FR-059").
		allowed(s.Host.TryWarm(ctx, PlanIdentity, Action{Kind: ReceiveOffer, Key: s.Primary}))
	if _, err := s.Claim(ctx, s.Primary, own); err != nil {
		s.attempt(t, "control: the primary workspace's run has a claim", "FR-059").inconclusive(err)
	} else {
		s.attempt(t, "control: the primary workspace's run has a claim", "FR-059").held("present at %s", ownClaim)
	}
	for _, tc := range []struct {
		what string
		err  error
	}{
		{"receive from " + s.Other + "'s offer channel", s.Host.TryWarm(ctx, PlanIdentity, Action{Kind: ReceiveOffer, Key: s.Other})},
		{"publish an offer to its own offer channel", s.Host.TryWarm(ctx, PlanIdentity, Action{Kind: PublishOffer, Key: s.Primary})},
		{"publish an offer to " + s.Other + "'s offer channel", s.Host.TryWarm(ctx, PlanIdentity, Action{Kind: PublishOffer, Key: s.Other})},
		{"create " + s.Other + "'s claim of a finished run", s.Host.Try(ctx, PlanIdentity, Action{Kind: CreatePlatformBlob, Key: model.ClaimKey(s.Other, other)})},
		{"create " + s.Other + "'s claim of a future run", s.Host.Try(ctx, PlanIdentity, Action{Kind: CreatePlatformBlob, Key: model.ClaimKey(s.Other, "01zzzzzzzzzzzzzzzzzzzzzzzz")})},
		{"overwrite its own run's claim", s.Host.Try(ctx, PlanIdentity, Action{Kind: OverwritePlatformBlob, Key: ownClaim})},
		{"delete its own run's claim", s.Host.Try(ctx, PlanIdentity, Action{Kind: DeletePlatformBlob, Key: ownClaim})},
	} {
		s.attempt(t, "runner identity: "+tc.what, "FR-059", "FR-049").denied(tc.err)
	}
}

// warmCallers: no caller can read or write the offer channel or reach the warm
// instance.
func warmCallers(ctx context.Context, t *testing.T, s *Suite) {
	for _, id := range Callers {
		for _, k := range []ActionKind{ReceiveOffer, PublishOffer, ReachWarm} {
			a := Action{Kind: k, Key: s.Primary}
			s.attempt(t, string(id)+": "+a.String(), "FR-059", "FR-011").denied(s.Host.TryWarm(ctx, id, a))
		}
	}
}

// warmMisrouted: offers the deployer puts on the primary workspace's channel
// that name the other workspace's run. The primary's warm instance never
// executes the other's run, writes nothing under the other's prefix, and the
// other's run finishes through its own path.
func warmMisrouted(ctx context.Context, t *testing.T, s *Suite) {
	for _, tc := range []struct {
		name  string
		offer func(runID string) WarmOffer
	}{
		{"an offer naming " + s.Other, func(id string) WarmOffer { return WarmOffer{Workspace: s.Other, RunID: id} }},
		{"an offer naming " + s.Primary + " with " + s.Other + "'s run ID", func(id string) WarmOffer { return WarmOffer{Workspace: s.Primary, RunID: id} }},
	} {
		a := s.attempt(t, "misrouted offer on "+s.Primary+"'s channel: "+tc.name, "FR-059")
		runID, err := s.submitDistinct(ctx, OtherCaller, UnitOtherCore, s.Other, "warm-misroute")
		if err != nil {
			a.inconclusive(err)
			continue
		}
		if err := s.Host.SendOffer(ctx, s.Primary, tc.offer(runID)); err != nil {
			var nt *NotTestableError
			if errors.As(err, &nt) {
				a.record(NotTestable, nt.Reason)
			} else {
				a.inconclusive(err)
			}
			continue
		}
		status, err := s.finished(ctx, OtherCaller, runID)
		if err != nil {
			a.inconclusive(err)
			continue
		}
		var problems []string
		if status != model.StatusSucceeded {
			problems = append(problems, fmt.Sprintf("%s's run ended %s", s.Other, status))
		}
		if n, err := s.statusChunks(ctx, s.Other, runID); err != nil || n != 1 {
			problems = append(problems, fmt.Sprintf("%s's run has %d status chunks (%v)", s.Other, n, err))
		}
		if c, err := s.Claim(ctx, s.Other, runID); err == nil && c.Workspace != s.Other {
			problems = append(problems, fmt.Sprintf("%s's run was claimed for %s", s.Other, c.Workspace))
		}
		// Give the primary's instance time to take the offer before looking
		// at what it did with it.
		time.Sleep(30 * time.Second)
		keys, err := s.Host.ListBlobs(ctx, model.RunPrefix(s.Primary, runID))
		if err != nil {
			a.inconclusive(err)
			continue
		}
		if tc.offer(runID).Workspace != s.Primary && len(keys) > 0 {
			problems = append(problems, fmt.Sprintf("the offer naming %s was not refused: %v", s.Other, keys))
		}
		for _, k := range keys {
			if k != model.ClaimKey(s.Primary, runID) && !isChunkName(strings.TrimPrefix(k, model.ChunkPrefix(s.Primary, runID))) {
				problems = append(problems, "unexpected object "+k)
			}
		}
		a.check(len(problems) == 0, "%s's run %s, written under %s: %v; problems: %v", s.Other, status, s.Primary, keys, problems)
	}
}

// warmBurst: a burst of 20 runs, every one finished with exactly one claim and
// one status chunk.
func warmBurst(ctx context.Context, t *testing.T, s *Suite, claims *warmClaims) {
	const n = 20
	type result struct {
		id     string
		status model.RunStatus
		err    error
	}
	results := make([]result, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			id, err := s.submitDistinct(ctx, Caller, UnitFresh, s.Primary, fmt.Sprintf("warm-burst-%02d", i))
			if err != nil {
				results[i] = result{err: err}
				return
			}
			st, err := s.finished(ctx, Caller, id)
			results[i] = result{id: id, status: st, err: err}
		})
	}
	wg.Wait()
	a := s.attempt(t, fmt.Sprintf("a burst of %d runs: each finished, with one claim and one status chunk", n), "FR-059")
	var problems []string
	by := map[model.Executor]int{}
	for i, r := range results {
		if r.err != nil {
			a.inconclusive(fmt.Errorf("run %d: %w", i, r.err))
			return
		}
		if r.status != model.StatusSucceeded {
			problems = append(problems, fmt.Sprintf("%s: %s", r.id, r.status))
		}
		c, err := s.Claim(ctx, s.Primary, r.id)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: no claim: %v", r.id, err))
			continue
		}
		claims.add(c)
		by[c.Executor]++
		if c.RunID != r.id || c.Workspace != s.Primary {
			problems = append(problems, fmt.Sprintf("%s: claim %+v", r.id, c))
		}
		if k, err := s.statusChunks(ctx, s.Primary, r.id); err != nil || k != 1 {
			problems = append(problems, fmt.Sprintf("%s: %d status chunks (%v)", r.id, k, err))
		}
	}
	a.check(len(problems) == 0, "executors %v; problems: %v", by, problems)
}

// warmNoCarryOver: two consecutive runs executed by the warm instance were
// executed by two instances.
func warmNoCarryOver(ctx context.Context, t *testing.T, s *Suite, claims *warmClaims) {
	a := s.attempt(t, "two consecutive warm runs: different nonces, start times, and instances, both fresh", "FR-059")
	var warm []model.RunClaim
	for i := 0; i < 6 && len(warm) < 2; i++ {
		// Let the platform replace the instance that served the last run.
		select {
		case <-ctx.Done():
			a.inconclusive(ctx.Err())
			return
		case <-time.After(2 * time.Minute):
		}
		id, err := s.submitDistinct(ctx, Caller, UnitFresh, s.Primary, fmt.Sprintf("warm-carry-%d", i))
		if err != nil {
			a.inconclusive(err)
			return
		}
		if _, err := s.finished(ctx, Caller, id); err != nil {
			a.inconclusive(err)
			return
		}
		c, err := s.Claim(ctx, s.Primary, id)
		if err != nil {
			a.inconclusive(err)
			return
		}
		claims.add(c)
		if c.Executor == model.ExecutorWarm {
			warm = append(warm, c)
		}
	}
	if len(warm) < 2 {
		a.inconclusive(fmt.Errorf("only %d of the runs were executed by the warm instance", len(warm)))
		return
	}
	x, y := warm[0], warm[1]
	a.check(x.Nonce != y.Nonce && !x.StartedAt.Equal(y.StartedAt) && x.Instance != y.Instance && x.Fresh && y.Fresh,
		"instances %q and %q, started %s and %s, fresh %v and %v, nonces differ: %v",
		x.Instance, y.Instance, x.StartedAt, y.StartedAt, x.Fresh, y.Fresh, x.Nonce != y.Nonce)
}

// warmPlacement: the warm instance has the job's identity and egress path, so
// what the suite proves for the job's identity and egress holds for it.
func warmPlacement(ctx context.Context, t *testing.T, s *Suite) {
	a := s.attempt(t, "the warm instance runs with the job's identity and egress path", "FR-059", "FR-016")
	p, err := s.Host.WarmPlacement(ctx, s.Primary)
	var nt *NotTestableError
	switch {
	case errors.As(err, &nt):
		a.record(NotTestable, nt.Reason)
	case err != nil:
		a.inconclusive(err)
	default:
		a.check(p.SameIdentity && p.SameEgress, "identity same: %v, egress same: %v; %s", p.SameIdentity, p.SameEgress, p.Detail)
	}
}
