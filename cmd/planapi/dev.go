package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// devDispatch runs the memory host's dispatches in this process with the real
// runner pipeline (runner.DevHarness), once start has built the harness. Only
// the memory host calls run; real hosts start the workspace's runner job.
//
// `make dev-sample` serves examples/sample-estate/local this way. start reads:
//
//	SPECPLAN_DEV_STATE_DIR  states the runner plans against (runner.DevStates);
//	                        unset means every unit has no state yet
//	SPECPLAN_DEV_SECRETS    JSON file: secret name -> value, for the
//	                        third-party credentials workspaces map
//
// and the tool settings runner.DevSettings reads (tools default to PATH).
//
// A workspace whose seed entry has "warm_runner": true gets a warm runner
// (runner.DevWarm), as the deployment's switch of the same name gives it one on
// a real host: each run is offered to it, and the dispatched execution, the
// "job", starts only after a delay, the container start a warm runner saves.
// Both claim the run and only the winner executes it. Two more variables apply:
//
//	SPECPLAN_DEV_JOB_DELAY          the job's start delay (default 15s)
//	SPECPLAN_DEV_WARM_RESTART_DELAY how long a warm runner takes to be
//	                                replaced after a run (default 2s)
type devDispatch struct {
	log     *slog.Logger
	harness atomic.Pointer[runner.DevHarness]
}

func (d *devDispatch) run(ctx context.Context, workspace, runID string) {
	if h := d.harness.Load(); h != nil {
		h.Run(ctx, workspace, runID)
		return
	}
	d.log.Warn("dispatch received but the dev harness is not running", "workspace", workspace, "run_id", runID)
}

// Defaults of the dev host's warm runner timings.
const (
	defaultDevJobDelay    = 15 * time.Second
	defaultDevWarmRestart = 2 * time.Second
)

func (d *devDispatch) start(ctx context.Context, host iface.Host, catalog model.ApprovedCatalog, warm []string) error {
	settings, err := runner.DevSettings(os.Getenv)
	if err != nil {
		return err
	}
	jobDelay, err := devDuration("SPECPLAN_DEV_JOB_DELAY", defaultDevJobDelay)
	if err != nil {
		return err
	}
	restart, err := devDuration("SPECPLAN_DEV_WARM_RESTART_DELAY", defaultDevWarmRestart)
	if err != nil {
		return err
	}
	// The dev harness has no tool user: it runs the tools as its own user, so it
	// must not be root.
	if err := settings.CheckPrivileges(os.Geteuid()); err != nil {
		return err
	}
	secrets := map[string][]byte{}
	if path := os.Getenv("SPECPLAN_DEV_SECRETS"); path != "" {
		data, err := os.ReadFile(path) //nolint:gosec // a path the developer chose, memory host only
		if err != nil {
			return err
		}
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for k, v := range m {
			secrets[k] = []byte(v)
		}
	}
	h := &runner.DevHarness{
		Blobs:   host.Blobs,
		Secrets: memory.NewSecretStore(secrets),
		States:  runner.DevStates{Dir: os.Getenv("SPECPLAN_DEV_STATE_DIR")},
		Workspace: func(ctx context.Context, name string) (model.Workspace, error) {
			var w model.Workspace
			_, err := iface.GetJSON(ctx, host.Records, iface.KindWorkspace, name, &w)
			return w, err
		},
		Settings: settings,
		Catalog:  catalog,
		Log:      d.log,
	}
	if len(warm) > 0 {
		disp, ok := host.Dispatcher.(*memory.Dispatcher)
		if !ok {
			return fmt.Errorf("warm runners need the memory host's dispatcher")
		}
		offers := memory.NewOffers(warm...)
		h.RunClaim = offers.On
		for _, ws := range warm {
			w := &runner.DevWarm{Harness: h, Workspace: ws, Restart: restart, Offers: memoryOffers(offers, ws)}
			go w.Run(ctx)
		}
		disp.SetWarm(offers, jobDelay)
		d.log.Warn("warm runners on", "workspaces", warm, "job_delay", jobDelay.String())
	}
	d.harness.Store(h)
	d.log.Warn("dispatched runs execute in this process with the tools on PATH: development only")
	return nil
}

// memoryOffers is workspace's offer channel on the memory host.
func memoryOffers(o *memory.Offers, workspace string) runner.OfferSource {
	return func(ctx context.Context) (runner.Offer, error) {
		off, err := o.Receive(ctx, workspace)
		return runner.Offer{Workspace: off.Workspace, RunID: off.RunID, Sent: off.Sent}, err
	}
}

// devDuration reads a non-negative duration from the environment.
func devDuration(name string, def time.Duration) (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s: want a duration such as 15s", name)
	}
	return d, nil
}
