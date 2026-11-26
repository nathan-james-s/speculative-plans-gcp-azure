package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// claimed is the run of a dispatch message this execution received.
type claimed struct {
	RunID string
	// Delete is nil when the message was deleted as it was received. When it
	// is set the message is held: hidden from every other receiver for a
	// while, and back on the queue when the hold ends unless Delete removes it.
	Delete func(ctx context.Context) error
	// Deliveries is how many times the message has been received; zero when
	// unknown.
	Deliveries int64
}

// claimFunc receives one dispatch message and returns its run: deleted, or
// held (claimed.Delete). It returns errNoRun when the queue is empty.
type claimFunc func(ctx context.Context) (claimed, error)

var (
	// errNoRun means there was no dispatch message to claim; the runner exits 0.
	errNoRun = errors.New("no run to claim")
	// errClaimedUnusable means a message was claimed (and is gone) but the run
	// can't be executed.
	errClaimedUnusable = errors.New("claimed run is unusable")
)

// resolveRunID returns the run this execution handles (contracts/runner.md,
// "Inputs"). The GCP host passes the run ID as an execution override in
// SPECPLAN_RUN_ID, so on GCP and on the memory host it is required. On the Azure
// host it arrives as a queue message: when the variable is unset the runner claims
// one. Whatever the source, the ID is validated before it is used in a blob key.
// A held message whose run ID is malformed is deleted: no runner may use it.
func resolveRunID(ctx context.Context, host config.HostKind, fromEnv string, claim claimFunc) (claimed, error) {
	if fromEnv != "" {
		if !runner.ValidRunID(fromEnv) {
			return claimed{}, errors.New("SPECPLAN_RUN_ID is not a valid run ID")
		}
		return claimed{RunID: fromEnv}, nil
	}
	if host != config.HostAzure {
		return claimed{}, errors.New("SPECPLAN_RUN_ID is required")
	}
	got, err := claim(ctx)
	if errors.Is(err, errNoRun) {
		return claimed{}, errNoRun
	}
	if err != nil {
		// The message may or may not have been deleted; either way there is no
		// run ID to report against.
		return claimed{}, fmt.Errorf("%w: %w", errClaimedUnusable, err)
	}
	if !runner.ValidRunID(got.RunID) {
		err := fmt.Errorf("%w: the dispatch message's run ID is malformed", errClaimedUnusable)
		if got.Delete != nil {
			if derr := got.Delete(ctx); derr != nil {
				err = fmt.Errorf("%w (deleting the message: %w)", err, derr)
			}
		}
		return claimed{}, err
	}
	return got, nil
}

// checkExecution refuses execution shapes the platform never asks for. On Cloud
// Run whoever may execute the job with overrides can raise the task count, which
// would start parallel copies of one run; the platform always dispatches exactly
// one task (docs/spikes/gcp-job-exec.md). The variables are unset on other hosts.
func checkExecution(getenv func(string) string) error {
	if v := strings.TrimSpace(getenv("CLOUD_RUN_TASK_COUNT")); v != "" && v != "1" {
		return fmt.Errorf("CLOUD_RUN_TASK_COUNT is %q; a run is exactly one task", v)
	}
	if v := strings.TrimSpace(getenv("CLOUD_RUN_TASK_INDEX")); v != "" && v != "0" {
		return fmt.Errorf("CLOUD_RUN_TASK_INDEX is %q; a run is exactly one task", v)
	}
	return nil
}
