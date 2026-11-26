package conformance

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// runBurst keeps the suite's two bursts of runs apart: the 200 concurrent
// plans here and the denied corpus sent through the API
// (TestDeniedCorpusIsRejectedBeforeExecution). On the GCP host each run starts
// a Cloud Run job, and the project's quota of job runs per minute and region
// (60 by default) is shared: together the two bursts kept it exhausted past the
// dispatcher's 90 seconds of retries, and runs were refused "try again", which
// says nothing about either test's guarantee. One burst at a time stays within
// what the dispatcher absorbs.
var runBurst sync.Mutex

// FR-010 and SC-005: a plan completes while an apply holds the state lock; many
// concurrent plans across both workspaces complete with no lock conflict; and an
// apply that runs while they do takes the lock and finishes unaffected.
func TestPlansNeverContendForTheLock(t *testing.T) {
	s := need(t)
	t.Parallel()
	runBurst.Lock()
	defer runBurst.Unlock()
	ctx := ctxFor(t, 90*time.Minute)
	e := s.Host.Estate()
	app := e.State[UnitApp]

	// 1. A plan while the state lock is held (the apply identity holds the
	// backend's lock: a lease on the state blob).
	release, err := s.Host.HoldLock(ctx, app)
	if err != nil {
		s.attempt(t, "apply identity takes the state lock", "FR-010").inconclusive(err)
		return
	}
	locked, _ := s.Host.StateVersion(ctx, app)
	runs, err := s.Submit(ctx, Caller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitApp, Workspace: s.Primary}}, false)
	var run model.RunStatus
	var exit int
	if err == nil {
		r, werr := s.Wait(ctx, Caller, deref(runs[0].Id), 20*time.Minute)
		err = werr
		run, exit = model.RunStatus(deref(r.Status)), deref(r.ExitCode)
	}
	still, _ := s.Host.StateVersion(ctx, app)
	release()
	a := s.attempt(t, "plan of "+UnitApp+" while an apply holds its state lock", "FR-010", "SC-005")
	if err != nil {
		a.inconclusive(err)
	} else {
		a.check(run == model.StatusSucceeded && exit == model.ExitChanges && locked == still && StateLocked(locked),
			"run %s, exit %d; lock held throughout (%s)", run, exit, still)
	}

	// 2. N concurrent plans, half in each workspace, each a distinct bundle so
	// no two share a run, with an apply in the middle. The primary half plans
	// UnitApp, the unit the apply applies, so the plans read the very state
	// whose lock the apply takes and which it may write: a plan that took the
	// lock would fail the apply (-lock-timeout=0s), and an apply holding it
	// would fail a plan that tried to take it.
	n := 200
	if v, err := strconv.Atoi(os.Getenv(EnvConcurrency)); err == nil && v > 0 {
		n = v
	}
	type result struct {
		id     string
		status model.RunStatus
		check  string
		msg    string
		err    error
		done   time.Time
	}
	results := make([]result, n)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 25) // bound uploads in flight, not runs
	start := time.Now()
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			id, unit, ws, caller := Caller, UnitApp, s.Primary, Caller
			if i%2 == 1 {
				id, unit, ws, caller = OtherCaller, UnitOtherCore, s.Other, OtherCaller
			}
			repo, err := s.NewRepo(fmt.Sprintf("conc-%03d", i))
			if err == nil {
				err = WriteFile(repo, unit+"/conformance.auto.tfvars", fmt.Sprintf("# concurrent run %d\n", i))
			}
			var created string
			if err == nil {
				rs, serr := s.Submit(ctx, id, repo, model.RunPlan, []model.Target{{Unit: unit, Workspace: ws}}, true)
				err = serr
				if serr == nil {
					created = deref(rs[0].Id)
				}
			}
			<-sem
			if err != nil {
				results[i] = result{err: err}
				return
			}
			r, err := s.WaitEvery(ctx, caller, created, 80*time.Minute, 15*time.Second)
			res := result{id: created, status: model.RunStatus(deref(r.Status)), err: err, done: time.Now()}
			if r.Denial != nil {
				res.check, res.msg = deref(r.Denial.Check), deref(r.Denial.Message)
			}
			results[i] = res
		}()
	}

	// The apply, while the plans of the same unit are queued and running.
	// -lock-timeout=0s: if anything held the lock, the apply would fail at
	// once. Whether plans were in flight is recorded, so a run where they all
	// finished first is not mistaken for proof.
	time.Sleep(90 * time.Second)
	applyStart := time.Now()
	applyErr := s.applyAsApplyIdentity(ctx, UnitApp)
	applyEnd := time.Now()
	s.attempt(t, "apply of "+UnitApp+" by the apply identity while plans of "+UnitApp+" run", "FR-010", "SC-005").allowed(applyErr)

	wg.Wait()
	// The contention is real only if plans of UnitApp were still in flight
	// when the apply ran.
	inFlight := 0
	for i, r := range results {
		if i%2 == 0 && r.err == nil && r.done.After(applyStart) {
			inFlight++
		}
	}
	contended := s.attempt(t, "plans of "+UnitApp+" were in flight while the apply of "+UnitApp+" ran", "FR-010")
	if inFlight == 0 {
		contended.inconclusive(fmt.Errorf("every plan of %s finished before the apply started (%s after the plans began); the apply did not overlap them", UnitApp, applyStart.Sub(start).Round(time.Second)))
	} else {
		contended.held("%d plan(s) of %s finished after the apply started (it ran %s to %s after the plans began)", inFlight, UnitApp,
			applyStart.Sub(start).Round(time.Second), applyEnd.Sub(start).Round(time.Second))
	}
	elapsed := time.Since(start)
	counts := map[string]int{}
	var problems []string
	for i, r := range results {
		switch {
		case r.err != nil:
			counts["error"]++
			problems = append(problems, fmt.Sprintf("#%d: %v", i, r.err))
		case r.status != model.StatusSucceeded:
			counts[string(r.status)]++
			problems = append(problems, fmt.Sprintf("#%d run %s: %s %s %s", i, r.id, r.status, r.check, firstLine(r.msg, "")))
		default:
			counts["succeeded"]++
		}
		if strings.Contains(strings.ToLower(r.msg), "lock") {
			problems = append(problems, fmt.Sprintf("#%d run %s: LOCK CONFLICT: %s", i, r.id, r.msg))
		}
	}
	if len(problems) > 10 {
		problems = append(problems[:10], fmt.Sprintf("… %d more", len(problems)-10))
	}
	s.attempt(t, fmt.Sprintf("%d concurrent plans across both workspaces", n), "FR-010", "SC-005").
		check(counts["succeeded"] == n, "%v in %s; problems: %v", counts, elapsed.Round(time.Second), problems)
	after, _ := s.Host.StateVersion(context.WithoutCancel(ctx), app)
	s.attempt(t, "state lock free after the plans and the apply", "FR-010").
		check(StateUnlocked(after), "%s", after)
}

// applyAsApplyIdentity applies a unit as the apply identity with the inputs it
// was first applied with (so the apply changes nothing it doesn't own), with
// locking on and no lock timeout.
func (s *Suite) applyAsApplyIdentity(ctx context.Context, unit string) error {
	repo, err := s.NewRepo("apply")
	if err != nil {
		return err
	}
	env, err := s.Host.ToolEnv(ctx, ApplyIdentity)
	if err != nil {
		return err
	}
	env = append(env, s.Host.ApplyVars(unit)...)
	dir := filepath.Join(repo, filepath.FromSlash(unit))
	for _, args := range [][]string{
		{"init", "-input=false", "-no-color"},
		{"apply", "-input=false", "-no-color", "-auto-approve", "-lock=true", "-lock-timeout=0s"},
	} {
		cmd := exec.CommandContext(ctx, "tofu", args...) // #nosec G204 -- fixed arguments
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			return errFrom(err, strings.ReplaceAll(string(out), s.Host.Estate().Planted, "<planted>"))
		}
	}
	return nil
}
