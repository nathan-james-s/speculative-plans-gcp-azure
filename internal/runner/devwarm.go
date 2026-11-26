package runner

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// DevWarm is a workspace's warm runner on the memory host: the dev harness's
// stand-in for the warm instance a real host keeps running. Each instance has its
// own nonce and start time, loads the workspace's registration before it waits
// (as a real instance loads its settings), waits for one offer, claims the run,
// runs the dev harness pipeline in a fresh working directory, and ends; the next
// instance starts after Restart, as the platform replaces a real one. The
// workspace's dispatched runs go through DevHarness.Run, which claims them too
// when DevHarness.RunClaim says so, so the warm path and the job path race for
// every run exactly as they do on a real host.
type DevWarm struct {
	Harness   *DevHarness
	Workspace string
	// Offers is the workspace's offer channel. Offers it holds (Offer.Ack
	// set, as from memory.Queue, the dev host's stand-in for the Azure queue)
	// are acknowledged only once settled, and an instance whose claim of one
	// fails leaves it for the job and ends, as a real instance exits.
	Offers OfferSource
	// Claims, when set, is where instances create their claims instead of
	// Harness.Blobs. Tests use it to make a warm instance's claim fail.
	Claims iface.BlobStore
	// Restart is how long the platform takes to replace an instance that has
	// handled its run.
	Restart time.Duration
	// Before, when set, runs after a claim and before the run's pipeline. Tests
	// use it to hold a run.
	Before func(runID string)

	instances atomic.Int64
}

// Run serves runs until ctx ends, one instance at a time.
func (w *DevWarm) Run(ctx context.Context) {
	for ctx.Err() == nil {
		w.instance(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.Restart):
		}
	}
}

// instance is one warm instance's life: at most one run.
func (w *DevWarm) instance(ctx context.Context) {
	h := w.Harness
	log := h.log()
	n := w.instances.Add(1)
	started := time.Now()
	nonce, err := NewNonce()
	if err != nil {
		log.Error("dev warm runner: claim nonce", "error", err)
		return
	}
	// Settings before the wait: an instance that can't run never claims.
	ws, err := h.Workspace(ctx, w.Workspace)
	if err != nil {
		log.Error("dev warm runner: unknown workspace", "workspace", w.Workspace, "error", err)
		return
	}
	timeout := h.Settings.Timeout
	if ws.RunTimeout > 0 {
		timeout = ws.RunTimeout
	}
	if timeout <= 0 {
		timeout = model.DefaultRunTimeout
	}
	claims := w.Claims
	if claims == nil {
		claims = h.Blobs
	}
	c := &Claimer{
		Blobs:     claims,
		Workspace: w.Workspace,
		Executor:  model.ExecutorWarm,
		Nonce:     nonce,
		Instance:  fmt.Sprintf("dev-warm-%s-%d", w.Workspace, n),
		StartedAt: started,
		// A new instance shares nothing with the last one but the process; the
		// real start-up check is cmd/runner's.
		Fresh: true,
	}
	runID, err := WarmWait{Offers: w.Offers, Claimer: c, MaxAge: timeout, Log: log.With("component", "warm")}.Next(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Info("dev warm runner: the instance ends without a run", "workspace", w.Workspace, "error", err)
		}
		return
	}
	if w.Before != nil {
		w.Before(runID)
	}
	h.execute(ctx, w.Workspace, runID)
}
