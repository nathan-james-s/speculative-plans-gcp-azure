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
// runner whose nonce is in the claim executes the run (FR-059: never twice).
// Nothing untrusted has run before the claim, so a warm instance that loses one
// is still clean and keeps waiting.

// ErrClaimTaken means another runner holds the run's claim: this runner must
// not read the run's request or bundle, and must not start any tool.
var ErrClaimTaken = errors.New("another runner has claimed the run")

// maxClaimBytes caps a claim read back after ErrExists.
const maxClaimBytes = 16 << 10

// ClaimDeadline bounds how long Claim keeps trying to settle a claim whose
// state is unknown (a create that reported an error, followed by a read-back
// that found nothing or could not read the claim). Retrying never risks a
// second execution, whatever the deadline: the claim is created only if absent
// and never overwritten or deleted while a runner may still be claiming it, so
// at most one nonce is ever in storage, and only the runner whose nonce it is
// executes the run. The deadline is set by what a late claim delays instead:
//
//   - Every runner's time limit is the run's time limit (the pipeline's own
//     timeout) plus five minutes: the job's execution timeout on both hosts,
//     and the warm instance's watchdog, which is armed only after the claim.
//     Two minutes of claiming leave three for the container to start before a
//     job is stopped.
//   - The API times a run out at its time limit plus a five-minute grace,
//     counted from the run's creation, so a run claimed within two minutes of
//     its runner's start still finishes and reports before that.
//   - A message held while claiming (Azure, 30 seconds) comes back during the
//     retries and starts another execution, which competes for the same claim
//     and loses or wins it as any runner does. The fifth delivery whose claim
//     also fails drops the message.
//
// After the deadline the state is unknown, and the run is not executed here.
const ClaimDeadline = 2 * time.Minute

// claimFirstWait is the default wait before a claim's second attempt; the wait
// doubles after each attempt, up to claimMaxWait.
const (
	claimFirstWait = time.Second
	claimMaxWait   = 15 * time.Second
)

// Claimer claims runs for one runner process.
type Claimer struct {
	Blobs     iface.BlobStore
	Workspace string
	Executor  model.Executor
	// Nonce is random per process (NewNonce). A create that succeeded may
	// still report ErrExists (the blob store retried it) or another error (its
	// answer was lost); the claim read back then carries this nonce, and the
	// run is this process's.
	Nonce string
	// Instance names the container instance; StartedAt is the process start.
	// Both are informative only.
	Instance  string
	StartedAt time.Time
	// Fresh is the warm instance's start-up check result.
	Fresh bool
	// Now is the clock; nil means time.Now. It dates the claim and, with the
	// waits, measures ClaimDeadline.
	Now func() time.Time
	// RetryWait is the wait before the second attempt of a claim whose state
	// is unknown, doubling up to 15 seconds; zero means one second.
	RetryWait time.Duration
	// Sleep waits d, or until ctx ends and then returns ctx's error; nil uses
	// a timer. Tests replace it so that retries take no time.
	Sleep func(ctx context.Context, d time.Duration) error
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
// as it does when an execution dies. When the create does not report success,
// the claim is read back, and the claim found there decides: this process's
// own nonce means the run is its own, even though the create reported an
// error; another nonce, or a claim that is not well formed, means another
// runner has it.
//
// When neither settles it (no claim was found, or the claim could not be
// read), the create and the read-back are tried again, with waits from
// RetryWait doubling up to 15 seconds, until ClaimDeadline has passed or ctx
// ends. A create of this process's that landed although it reported an error
// is found on a later attempt: the create reports that the claim exists and
// the read-back finds this nonce. Giving up at once would lose such a run,
// because every later runner finds a claim that is not its own. A claim that
// can't be read is never taken for this process's own.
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
	sleep := c.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	wait := c.RetryWait
	if wait <= 0 {
		wait = claimFirstWait
	}
	// A storage call that hangs is cut off soon after the deadline.
	ctx, cancel := context.WithTimeout(ctx, ClaimDeadline+claimMaxWait)
	defer cancel()
	start := now()
	var waited time.Duration
	for attempt := 1; ; attempt++ {
		err := c.attempt(ctx, runID, data)
		if err == nil || errors.Is(err, ErrClaimTaken) {
			return err
		}
		// The state is unknown. The time spent is the clock's, or the waits'
		// when the clock says less, so that a clock that stands still can't
		// keep the retries going.
		elapsed := max(now().Sub(start), waited)
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("claim: state unknown after %d attempts: %w", attempt, errors.Join(cerr, err))
		}
		if elapsed >= ClaimDeadline {
			return fmt.Errorf("claim: state unknown after %d attempts: %w", attempt, err)
		}
		d := min(wait, ClaimDeadline-elapsed)
		if serr := sleep(ctx, d); serr != nil {
			return fmt.Errorf("claim: state unknown after %d attempts: %w", attempt, errors.Join(serr, err))
		}
		waited += d
		wait = min(2*wait, claimMaxWait)
	}
}

// attempt creates the claim once and, unless the create succeeded, reads it
// back. It returns nil when the claim is this process's, ErrClaimTaken when
// it is another runner's, and any other error when this attempt could not
// tell.
func (c *Claimer) attempt(ctx context.Context, runID string, data []byte) error {
	putErr := c.Blobs.Put(ctx, model.ClaimKey(c.Workspace, runID), bytes.NewReader(data), true)
	if putErr == nil {
		return nil
	}
	// Whatever the create reported, the claim that is in storage decides. A
	// create that reports ErrExists may be this process's own, retried by the
	// blob store after it had succeeded, or one of its earlier attempts. A
	// create that reports any other error may have been written all the same
	// (its answer was lost).
	held, err := ReadClaim(ctx, c.Blobs, c.Workspace, runID)
	switch {
	case err == nil && held.Nonce == c.Nonce:
		return nil
	case err == nil, errors.Is(err, errMalformedClaim):
		// Another process's claim. A malformed one is not this process's
		// own, which is always well formed.
		return ErrClaimTaken
	case errors.Is(putErr, iface.ErrExists):
		return fmt.Errorf("reading back the existing claim: %w", err)
	case errors.Is(err, iface.ErrNotFound):
		// Nothing in storage yet; the create may still land.
		return fmt.Errorf("creating the claim: %w", putErr)
	default:
		return fmt.Errorf("creating the claim: %w; reading it back: %w", putErr, err)
	}
}

// sleepCtx waits d, or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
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
// The run is claimed as Claim does, retrying while the claim's state is
// unknown until ClaimDeadline; retryWait, when positive, replaces the
// claimer's RetryWait. The message's hold may end during the retries: it then
// starts another execution, which competes for the same claim. Then:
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
	if retryWait > 0 {
		cc := *c
		cc.RetryWait = retryWait
		c = &cc
	}
	err := c.Claim(ctx, runID)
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
