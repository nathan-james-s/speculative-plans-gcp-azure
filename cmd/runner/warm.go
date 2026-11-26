package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// Warm mode (contracts/runner.md, "Warm mode"; FR-059). The deployment keeps one
// instance of a workspace's runner waiting, under the workspace's own identity
// and on its job's network path, when the workspace's warm_runner switch is on.
// The instance:
//
//  1. refuses a run ID in its environment, and refuses to start when its
//     container has started a warm instance before (the reuse marker) or when
//     the IPC namespace it may share with an earlier container can't be emptied
//     (fresh.go);
//  2. loads its settings and builds its host before it waits, so a
//     misconfigured instance crash-loops without ever claiming a run;
//  3. writes the reuse marker and waits for an offer from its host's source;
//  4. drops an offer for another workspace, with a malformed run ID, or older
//     than the run time limit, and claims any other (runner.WarmWait); when
//     another runner has the run, it keeps waiting, still clean; when the
//     claim of an offer it holds (Azure) fails otherwise, it leaves the offer
//     to come back for the job and exits;
//  5. arms a watchdog that ends the process at the run's time limit plus
//     watchdogGrace, then runs exactly what a job runs, and exits.
//
// It never handles a second run: the platform replaces it.

// Exit codes particular to warm mode.
const (
	// exitNotFresh: the container is not fresh, so the instance never claims.
	exitNotFresh = 3
	// exitWatchdog: the run outlived its time limit plus watchdogGrace.
	exitWatchdog = 124
)

// watchdogGrace is how long past the run's time limit the watchdog waits. The
// pipeline's own timeout ends the tools first; the watchdog is for a process
// that is stuck anyway.
const watchdogGrace = 5 * time.Minute

// warmSource is one warm instance's connection to its workspace's offer
// channel.
type warmSource struct {
	// Next blocks until it has one offer from the channel and returns it, with
	// Sent set when the host knows when it was sent. Azure holds the queue
	// message hidden and sets the offer's Ack to its delete, which the
	// instance calls once the run is claimed; GCP pulls and acknowledges the
	// Pub/Sub message at once, because a job is started for every run anyway.
	// It returns ctx's error when ctx ends. The instance validates the offer
	// (runner.WarmWait).
	Next runner.OfferSource
	// Instance names this container instance in the claim (informative only);
	// empty uses the replica or host name.
	Instance string
	// Close, when set, releases the source when the instance exits.
	Close func() error
}

// warmFactory builds a host's warm source from the runner's configuration. It
// runs before the instance waits, so a source that can't be built stops the
// instance before it could claim anything.
type warmFactory func(ctx context.Context, cfg config.Runner) (warmSource, error)

// warmSources holds each host's factory. A host registers its own from an init
// function in its own file (warm_azure.go, warm_gcp.go). The memory host has
// none: its warm runner runs in the Plan API's process (runner.DevWarm).
var warmSources = map[config.HostKind]warmFactory{}

// warmProcess is what warm mode takes from the operating system, so that tests
// can replace each part.
type warmProcess struct {
	sources map[config.HostKind]warmFactory
	fresh   freshCheck
	// afterFunc runs f after d unless stop is called first (time.AfterFunc).
	afterFunc func(d time.Duration, f func()) (stop func() bool)
	// exit ends the process (os.Exit).
	exit func(code int)
	// now is the clock that judges an offer's age.
	now func() time.Time
	// pause waits d, or less if ctx ends first.
	pause func(ctx context.Context, d time.Duration)
	// claimRetry is runner.WarmWait's RetryWait; zero uses its default.
	claimRetry time.Duration
}

// failedStartPause is how long an instance that could not start waiting for a
// run stays up before it exits. The platform replaces an exited instance, on
// some hosts within seconds and without backing off, so an instance that
// fails at once (a wrong setting, a missing grant) would otherwise restart
// many times a minute for as long as the fault lasts.
const failedStartPause = time.Minute

// runWarm runs one warm instance. An instance that fails before it has
// claimed a run pauses before exiting; one that served a run, or was stopped,
// exits at once so its replacement is not delayed.
func runWarm(ctx context.Context, cfg config.Runner, p process) int {
	code, claimed := runWarmOnce(ctx, cfg, p)
	if !claimed && code != 0 && p.warm.pause != nil {
		p.log.Info("pausing before exit so a failing instance is not restarted in a tight loop", "pause", failedStartPause.String(), "exit_code", code)
		p.warm.pause(ctx, failedStartPause)
	}
	return code
}

// runWarmOnce returns the exit code and whether the instance claimed a run.
func runWarmOnce(ctx context.Context, cfg config.Runner, p process) (int, bool) {
	log := p.log.With("mode", string(config.ModeWarm))
	w := p.warm

	// Step 1: refusals, and the fresh-start check, before anything else.
	if cfg.RunID != "" || !cfg.RunClaim {
		// config.LoadRunner refuses both; this is the last line.
		log.Error("refusing to run: warm mode needs SPECPLAN_RUN_CLAIM=true and no SPECPLAN_RUN_ID")
		return 2, false
	}
	if p.getenv("SPECPLAN_LOCAL_RUN_DIR") != "" {
		log.Error("refusing to run: SPECPLAN_LOCAL_RUN_DIR is not allowed in warm mode")
		return 2, false
	}
	if err := w.fresh.check(); err != nil {
		log.Error("refusing to run: the container is not fresh", "error", err)
		return exitNotFresh, false
	}

	// Step 2: everything the run needs, before waiting.
	settings, err := runner.LoadSettings(p.getenv)
	if err != nil {
		log.Error("invalid configuration", "error", err)
		return 2, false
	}
	if err := settings.CheckPrivileges(p.euid); err != nil {
		log.Error("refusing to run", "error", err)
		return 2, false
	}
	host, err := p.host(ctx, cfg.Common)
	if err != nil {
		log.Error("cannot start host", "error", err)
		return 2, false
	}
	factory := w.sources[cfg.Host]
	if factory == nil {
		log.Error("invalid configuration: this host has no warm offer source", "host", string(cfg.Host))
		return 2, false
	}
	src, err := factory(ctx, cfg)
	if err == nil && src.Next == nil {
		err = fmt.Errorf("host %s returned an empty offer source", cfg.Host)
	}
	if err != nil {
		log.Error("cannot connect to the offer channel", "error", err)
		return 2, false
	}
	if src.Close != nil {
		defer func() {
			if err := src.Close(); err != nil {
				log.Error("closing the offer channel", "error", err)
			}
		}()
	}
	nonce, err := runner.NewNonce()
	if err != nil {
		log.Error("cannot make a claim nonce", "error", err)
		return 2, false
	}
	instance := src.Instance
	if instance == "" {
		instance = instanceName(p.getenv, p.hostname)
	}

	// Step 3: from here on this container has been used.
	if err := w.fresh.mark(); err != nil {
		log.Error("refusing to run: cannot write the reuse marker", "error", err)
		return exitNotFresh, false
	}
	log.Info("waiting for a run", "workspace", cfg.Workspace)

	// Steps 4 and 5: one valid offer, claimed.
	claimer := &runner.Claimer{Blobs: host.Blobs, Workspace: cfg.Workspace, Executor: model.ExecutorWarm,
		Nonce: nonce, Instance: instance, StartedAt: p.started, Fresh: true, Now: w.now}
	runID, err := runner.WarmWait{Offers: src.Next, Claimer: claimer, MaxAge: settings.Timeout, Now: w.now, RetryWait: w.claimRetry, Log: log}.Next(ctx)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			// Stopped or replaced while waiting: nothing was claimed. An offer
			// held at that moment comes back for the job.
			log.Info("stopped while waiting; no run was claimed")
			return 0, false
		case errors.Is(err, runner.ErrOfferLeft):
			// Exit rather than take the same offer again: the job runs it.
			log.Error("a claim failed; the run is left for the job, and this instance exits", "error", err)
		default:
			log.Error("the offer channel failed; no run was claimed", "error", err)
		}
		return 1, false
	}

	// Step 6: the watchdog.
	limit := settings.Timeout + watchdogGrace
	stop := w.afterFunc(limit, func() {
		log.Error("watchdog: the run outlived its time limit; exiting", "run_id", runID, "limit", limit.String())
		w.exit(exitWatchdog)
	})
	defer stop()

	// Step 7: exactly what a job runs.
	cfg.RunID = runID
	return executeRun(ctx, cfg, settings, host, p), true
}
