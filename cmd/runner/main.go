// Command runner handles one run for one workspace, then exits.
// See specs/001-speculative-plan-platform/contracts/runner.md.
//
// Exit status: 0 when the run's status chunk was written (whatever the run's own
// outcome), there was no run to claim, or another runner holds the run's claim;
// 1 when the status could not be written or the run was not executed; 2 for
// invalid configuration. A warm instance also exits 3 when its container is not
// fresh and 124 when its watchdog fires (warm.go).
//
// Warm mode (SPECPLAN_RUNNER_MODE=warm, FR-059) is an optional, per-workspace
// instance that is already running when a run is dispatched. It waits for one
// offer from its workspace's offer channel, claims the run, runs exactly the
// steps a job runs, and exits; the platform replaces it. With SPECPLAN_RUN_CLAIM
// set, which the deployment sets on both the job and the warm instance of such a
// workspace, every runner claims its run (internal/runner, claim.go) before it
// reads the run's request, and only the runner whose claim succeeded executes
// it. With both variables unset the runner behaves exactly as it always has.
//
// The runner takes no command-line arguments and never reads os.Args: on the GCP
// host whoever may execute the job can override the container's arguments, so
// nothing may depend on them (docs/spikes/gcp-job-exec.md).
package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/wire"
)

func main() {
	started := time.Now()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, osProcess(started))
	stop()
	os.Exit(code)
}

// process is what run takes from the operating system and the host, so that
// tests can replace each part.
type process struct {
	getenv  func(string) string
	environ []string
	euid    int
	// started is when the process started, recorded in a run's claim.
	started time.Time
	stdout  io.Writer
	log     *slog.Logger
	// host builds the runner's cloud implementations (wire.RunnerHost).
	host func(ctx context.Context, cfg config.Common) (iface.Host, error)
	// claimMessage receives a dispatch message on the Azure host.
	claimMessage func(cfg config.Runner) claimFunc
	// claimSleep is the wait between attempts of a claim whose state is
	// unknown (runner.Claimer.Sleep), on the job and the warm path; nil waits
	// on a timer.
	claimSleep func(ctx context.Context, d time.Duration) error
	// execute runs steps 0 to 12 of contracts/runner.md for cfg.RunID.
	execute func(ctx context.Context, host iface.Host, s runner.Settings, cfg config.Runner, workDir string, environ []string, log *slog.Logger) (model.RunOutcome, error)
	// hostname names the container instance in a claim when nothing better does.
	hostname func() (string, error)
	warm     warmProcess
}

func osProcess(started time.Time) process {
	return process{
		getenv:       os.Getenv,
		environ:      os.Environ(),
		euid:         os.Geteuid(),
		started:      started,
		stdout:       os.Stdout,
		log:          apierr.NewLogger("runner"),
		host:         wire.RunnerHost,
		claimMessage: azureClaimer,
		execute:      execute,
		hostname:     os.Hostname,
		warm:         osWarm(),
	}
}

// execute is the production pipeline.
func execute(ctx context.Context, host iface.Host, s runner.Settings, cfg config.Runner, workDir string, environ []string, log *slog.Logger) (model.RunOutcome, error) {
	rcfg, deps := runner.Production(host, s, cfg.Catalog, cfg.Workspace, cfg.RunID, workDir, environ, log)
	return runner.Run(ctx, rcfg, deps)
}

func run(ctx context.Context, p process) int {
	log := p.log
	cfg, err := config.LoadRunner(p.getenv)
	if err != nil {
		log.Error("invalid configuration", "error", err)
		return 2
	}
	if err := checkExecution(p.getenv); err != nil {
		log.Error("refusing to run", "error", err)
		return 2
	}
	if cfg.Mode == config.ModeWarm {
		return runWarm(ctx, cfg, p)
	}

	msg, err := resolveRunID(ctx, cfg.Host, cfg.RunID, p.claimMessage(cfg))
	switch {
	case errors.Is(err, errNoRun):
		// Another execution claimed the message first. Nothing to do.
		log.Info("no run to claim")
		return 0
	case errors.Is(err, errClaimedUnusable):
		// The message is gone and no chunk key can be built, so nothing can be
		// reported; the API times the run out.
		log.Error("the claimed run can't be executed", "error", err)
		return 1
	case err != nil:
		log.Error("no run ID", "error", err)
		return 2
	}
	cfg.RunID = msg.RunID

	// consume deletes a held dispatch message this execution will not run
	// because of its own configuration. Settings are read after the message
	// is received on purpose: on the Azure host a message left on the queue
	// would start this job again and again, so a runner with bad settings
	// takes its message and fails once.
	consume := func() {
		if msg.Delete == nil {
			return
		}
		if err := msg.Delete(ctx); err != nil {
			log.Error("deleting the dispatch message failed", "run_id", cfg.RunID, "error", err)
		}
	}
	settings, err := runner.LoadSettings(p.getenv)
	if err != nil {
		consume()
		log.Error("invalid configuration", "error", err)
		return 2
	}
	if err := settings.CheckPrivileges(p.euid); err != nil {
		consume()
		log.Error("refusing to run", "error", err)
		return 2
	}

	host, err := p.host(ctx, cfg.Common)
	if err != nil {
		consume()
		log.Error("cannot start host", "error", err)
		return 2
	}

	if !cfg.RunClaim {
		if msg.Delete != nil {
			// Without claims, deleting the message before the run starts is
			// what keeps it from executing twice.
			if err := msg.Delete(ctx); err != nil {
				log.Error("the run was not executed: its dispatch message could not be deleted", "run_id", cfg.RunID, "error", err)
				return 1
			}
		}
		return executeRun(ctx, cfg, settings, host, p)
	}
	// Before the request or the bundle is read: the warm instance may have
	// the run.
	nonce, err := runner.NewNonce()
	if err != nil {
		// A held message is left for another execution.
		log.Error("the run was not executed", "error", err)
		return 1
	}
	// Either way the claim is retried while its state is unknown, until
	// runner.ClaimDeadline.
	c := &runner.Claimer{Blobs: host.Blobs, Workspace: cfg.Workspace, Executor: model.ExecutorJob,
		Nonce: nonce, Instance: instanceName(p.getenv, p.hostname), StartedAt: p.started, Sleep: p.claimSleep}
	if msg.Delete != nil {
		// A held message (Azure): claim, then delete. A claim that fails is
		// left on the queue for another execution, up to maxDeliveries.
		err = runner.ClaimHeld(ctx, c, cfg.RunID, msg.Delete, 0, log)
	} else {
		// A run ID from the execution (GCP): nothing comes back if the claim
		// fails, so the run is then not executed and the API times it out.
		err = c.Claim(ctx, cfg.RunID)
	}
	switch {
	case errors.Is(err, runner.ErrClaimTaken):
		log.Info("another runner has the run", "run_id", cfg.RunID)
		return 0
	case errors.Is(err, runner.ErrRunLeft) && msg.Deliveries >= maxDeliveries:
		log.Error("the run was not executed: its claim failed, and its dispatch message is dropped after this many deliveries",
			"run_id", cfg.RunID, "deliveries", msg.Deliveries, "error", err)
		consume()
		return 1
	case errors.Is(err, runner.ErrRunLeft):
		log.Error("the run was not executed here: its claim failed; the dispatch message is left on the queue for another execution",
			"run_id", cfg.RunID, "deliveries", msg.Deliveries, "error", err)
		return 1
	case err != nil:
		log.Error("the run was not executed: its claim failed", "run_id", cfg.RunID, "error", err)
		return 1
	}
	return executeRun(ctx, cfg, settings, host, p)
}

// maxDeliveries bounds how many times a held dispatch message whose claim
// keeps failing is left on the queue: the execution that receives it for the
// maxDeliveries-th time deletes it, and the API times the run out. Every
// delivery starts a job execution, and the message would otherwise come back
// every 30 seconds until it expires an hour after it was sent.
const maxDeliveries = 5

// executeRun runs a run this process may execute, in a fresh working directory,
// and returns the exit status: 0 when the status chunk was written.
func executeRun(ctx context.Context, cfg config.Runner, settings runner.Settings, host iface.Host, p process) int {
	log := p.log
	// A fresh, private working directory; everything in it is discarded at exit.
	workDir, err := os.MkdirTemp(cfg.WorkDir, "run-")
	if err != nil {
		log.Error("cannot create the working directory", "error", err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(workDir); err != nil {
			log.Error("removing the working directory", "error", err)
		}
	}()
	// The tool user must be able to enter it; what it may read or write inside is
	// set per subdirectory by the pipeline.
	if err := os.Chmod(workDir, 0o755); err != nil { // #nosec G302 -- a directory, entered by the tool user
		log.Error("cannot prepare the working directory", "error", err)
		return 1
	}

	localDir := p.getenv("SPECPLAN_LOCAL_RUN_DIR")
	if localDir != "" {
		if cfg.Host != config.HostMemory {
			log.Error("SPECPLAN_LOCAL_RUN_DIR is only allowed with SPECPLAN_HOST=memory")
			return 2
		}
		if err := seedLocal(ctx, &host, localDir, cfg.Workspace, cfg.RunID); err != nil {
			log.Error("cannot seed the local run", "error", err)
			return 2
		}
	}

	_, runErr := p.execute(ctx, host, settings, cfg, workDir, p.environ, log)
	if localDir != "" {
		if err := printChunks(context.WithoutCancel(ctx), host.Blobs, cfg.Workspace, cfg.RunID, p.stdout); err != nil {
			log.Error("printing chunks", "error", err)
		}
	}
	if runErr != nil {
		log.Error("the run's status could not be reported", "error", runErr)
		return 1
	}
	return 0
}

// instanceName names this container instance in a claim. It is informative
// only.
func instanceName(getenv func(string) string, hostname func() (string, error)) string {
	if v := getenv("CONTAINER_APP_REPLICA_NAME"); v != "" {
		return v
	}
	if v := getenv("CLOUD_RUN_EXECUTION"); v != "" {
		return v
	}
	if h, err := hostname(); err == nil {
		return h
	}
	return ""
}

// azureClaimer returns the function that receives this workspace's dispatch
// message on the Azure host.
func azureClaimer(cfg config.Runner) claimFunc {
	return queueClaimer(cfg, func(cfg config.Runner) (queueTaker, error) {
		url := cfg.Stores[azure.StoreDispatch]
		if url == "" {
			return nil, errors.New("the dispatch queue endpoint is not configured")
		}
		cred, err := azure.Credential(cfg.Stores[azure.StoreIdentity])
		if err != nil {
			return nil, err
		}
		return azure.NewQueueReceiver(url, cred, cfg.Workspace, nil)
	})
}

// queueTaker is the part of azure.QueueReceiver a job execution uses.
type queueTaker interface {
	Receive(ctx context.Context) (azure.Received, error)
	Hold(ctx context.Context) (azure.Held, error)
}

// queueClaimer receives one message: without claims it deletes the message
// before returning it (azure.QueueReceiver.Receive), which is what keeps a
// run from executing twice; with claims (SPECPLAN_RUN_CLAIM) it holds the
// message (Hold), and the run's claim decides who executes it.
func queueClaimer(cfg config.Runner, build func(config.Runner) (queueTaker, error)) claimFunc {
	return func(ctx context.Context) (claimed, error) {
		q, err := build(cfg)
		if err != nil {
			return claimed{}, err
		}
		if !cfg.RunClaim {
			got, err := q.Receive(ctx)
			if errors.Is(err, azure.ErrNoRun) {
				return claimed{}, errNoRun
			}
			return claimed{RunID: got.RunID, Deliveries: got.Deliveries}, err
		}
		got, err := q.Hold(ctx)
		if errors.Is(err, azure.ErrNoRun) {
			return claimed{}, errNoRun
		}
		if err == nil && got.Delete == nil {
			return claimed{}, errors.New("the dispatch queue returned a held message without a delete")
		}
		return claimed{RunID: got.RunID, Delete: got.Delete, Deliveries: got.Deliveries}, err
	}
}
