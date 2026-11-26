package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Claims (contracts/runner.md, "Warm mode"). When a workspace's warm runner is
// on, its job and its warm instance may both learn of the same run. Each of them,
// as soon as it knows the run ID and before it reads the run's request or
// bundle, creates the run's claim object (model.ClaimKey) with ifAbsent. Only the
// runner whose create succeeded executes the run. Nothing untrusted has run
// before the claim, so a warm instance that loses one is still clean and keeps
// waiting.

// ErrClaimTaken means another runner holds the run's claim: this runner must
// not read the run's request or bundle, and must not start any tool.
var ErrClaimTaken = errors.New("another runner has claimed the run")

// maxClaimBytes caps a claim read back after ErrExists.
const maxClaimBytes = 16 << 10

// Claimer claims runs for one runner process.
type Claimer struct {
	Blobs     iface.BlobStore
	Workspace string
	Executor  model.Executor
	// Nonce is random per process (NewNonce). A create the blob store retried
	// after it had already succeeded comes back as ErrExists; the claim read
	// back then carries this nonce, and the run is this process's.
	Nonce string
	// Instance names the container instance; StartedAt is the process start.
	// Both are informative only.
	Instance  string
	StartedAt time.Time
	// Fresh is the warm instance's start-up check result.
	Fresh bool
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// NewNonce returns a random per-process claim nonce.
func NewNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("claim nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// Claim creates runID's claim. It returns nil when this process owns the run,
// ErrClaimTaken when another runner does, and any other error when the claim's
// state is unknown: then the run is not executed here, and the API times it out
// as it does when an execution dies.
func (c *Claimer) Claim(ctx context.Context, runID string) error {
	if !ValidRunID(runID) {
		return fmt.Errorf("claim: invalid run ID %q", runID)
	}
	if c.Blobs == nil || c.Workspace == "" || c.Nonce == "" {
		return errors.New("claim: the claimer is not configured")
	}
	switch c.Executor {
	case model.ExecutorJob, model.ExecutorWarm:
	default:
		return fmt.Errorf("claim: unknown executor %q", c.Executor)
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	claim := model.RunClaim{
		RunID:     runID,
		Workspace: c.Workspace,
		Executor:  c.Executor,
		Nonce:     c.Nonce,
		Instance:  c.Instance,
		StartedAt: c.StartedAt.UTC(),
		Fresh:     c.Fresh,
		ClaimedAt: now().UTC(),
	}
	data, err := json.Marshal(claim)
	if err != nil {
		return err
	}
	key := model.ClaimKey(c.Workspace, runID)
	err = c.Blobs.Put(ctx, key, bytes.NewReader(data), true)
	if err == nil {
		return nil
	}
	if !errors.Is(err, iface.ErrExists) {
		return fmt.Errorf("claim: %w", err)
	}
	held, err := ReadClaim(ctx, c.Blobs, c.Workspace, runID)
	if err != nil {
		if errors.Is(err, errMalformedClaim) {
			// Whoever wrote it, it is not this process's own claim, which is
			// always well formed.
			return ErrClaimTaken
		}
		return fmt.Errorf("claim: reading back the existing claim: %w", err)
	}
	if held.Nonce == c.Nonce {
		// This process's own create, retried by the blob store after it had
		// succeeded.
		return nil
	}
	return ErrClaimTaken
}

// ErrRunLeft means a runner that holds a run's dispatch message could not
// claim the run, for a reason other than another runner holding the claim,
// and left the message on its queue: it comes back when its hold ends, for
// another execution. Nothing of the run was read.
var ErrRunLeft = errors.New("the claim failed; the dispatch message is left on the queue")

// ClaimHeld claims the run of a dispatch message the runner holds but has not
// deleted (on Azure, a job execution of a workspace whose runners claim runs:
// contracts/runner.md, "Warm mode"). del deletes the message for good.
//
// The run is claimed up to three times while the claim's state is unknown,
// waiting retryWait (zero means one second) before the second attempt and
// doubling after. Then:
//
//   - nil: the run is this runner's. The message is deleted; a failed delete is
//     only logged, because the claim keeps any runner that takes the message
//     when it comes back from executing the run.
//   - ErrClaimTaken: another runner has the run. The message is deleted (a
//     failure is logged), and nothing of the run may be read.
//   - an error wrapping ErrRunLeft: the message is not deleted, so the run is
//     not lost: another execution takes it when its hold ends.
func ClaimHeld(ctx context.Context, c *Claimer, runID string, del func(context.Context) error, retryWait time.Duration, log *slog.Logger) error {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if del == nil {
		return errors.New("claim: a held run needs its message's delete")
	}
	err := claimRetrying(ctx, c, runID, retryWait)
	if err != nil && !errors.Is(err, ErrClaimTaken) {
		return fmt.Errorf("%w: %w", ErrRunLeft, err)
	}
	if derr := del(ctx); derr != nil {
		log.Warn("deleting the dispatch message failed; it will come back, and the run's claim keeps it from being executed twice",
			"run_id", runID, "error", derr)
	}
	return err
}

var errMalformedClaim = errors.New("malformed claim")

// ReadClaim reads a run's claim.
func ReadClaim(ctx context.Context, blobs iface.BlobStore, workspace, runID string) (model.RunClaim, error) {
	var claim model.RunClaim
	rc, err := blobs.Get(ctx, model.ClaimKey(workspace, runID))
	if err != nil {
		return claim, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxClaimBytes+1))
	if err != nil {
		return claim, err
	}
	if len(data) > maxClaimBytes || json.Unmarshal(data, &claim) != nil || claim.Nonce == "" {
		return model.RunClaim{}, errMalformedClaim
	}
	return claim, nil
}
