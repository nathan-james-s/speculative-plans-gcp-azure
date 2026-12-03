package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Warm mode (contracts/runner.md, "Warm mode"; FR-059). A workspace may keep one
// warm instance of its runner waiting, under the workspace's own identity, so a
// run starts without the container start delay. The instance waits for one
// offer, claims the run (claim.go), runs exactly the steps a job runs, and exits;
// the platform replaces it. It never handles a second run. The job stays the
// fallback: it competes for the same claim and wins whenever the instance is
// busy, starting, or gone.
//
// WarmWait is the host-neutral part of the wait: which offers are dropped and
// when a claim is made. The process around it (cmd/runner, warm.go) checks that
// its container is fresh, loads its settings before waiting, and arms the
// watchdog; the dev harness (DevWarm) does the same in process.

// Offer is one run offered to a workspace's warm instance.
type Offer struct {
	Workspace string
	RunID     string
	// Sent is when the platform sent the offer (a queue message's insertion
	// time, a Pub/Sub message's publish time); zero when the source can't say.
	Sent time.Time
	// Ack, when set, means the offer is held, not yet taken: it stays on the
	// channel, hidden from every other receiver for a while (Azure: a queue
	// message received with a visibility timeout), until Ack removes it for
	// good. An offer that is not acknowledged comes back when the hold ends,
	// for the job. Nil means the source removed the offer as it took it (GCP:
	// pulled and acknowledged, because a job is started for every run anyway).
	Ack func(ctx context.Context) error
}

// OfferSource blocks until it has taken or held one offer from the
// workspace's offer channel and returns it. It returns ctx's error when ctx
// ends. An offer it took (Ack nil) is never offered again; one it holds is
// offered again unless it is acknowledged (Offer.Ack).
type OfferSource func(ctx context.Context) (Offer, error)

// ErrOfferLeft means a warm instance could not claim the run of an offer it
// held, for a reason other than another runner holding the claim, and left
// the offer on its channel for the job. The instance must stop taking offers,
// so that it does not take that one again, and exit.
var ErrOfferLeft = errors.New("warm: the claim failed; the offer is left for the job")

// WarmWait waits for one run a warm instance may execute.
type WarmWait struct {
	Offers OfferSource
	// Claimer claims each run; it retries a claim whose state is unknown
	// until ClaimDeadline (Claimer.Claim).
	Claimer *Claimer
	// MaxAge drops an offer sent longer ago than this: by then the API has
	// timed its run out. Zero keeps every offer.
	MaxAge time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// Next waits until it has claimed a run and returns the run's ID. It drops,
// without claiming, an offer for another workspace, an offer whose run ID is
// malformed, and an offer older than MaxAge. When another runner holds a run's
// claim, nothing of the run has been read and it keeps waiting. Every offer
// held for it is acknowledged (removed from its channel) once it has been
// dropped, claimed here, or found claimed by another runner; a claimed run
// whose acknowledgement fails is still executed here, because its claim keeps
// any other runner from executing it when the offer comes back.
//
// Every claim, of an offer held or taken, retries while its state is unknown,
// until ClaimDeadline (Claimer.Claim): a create of this instance's that landed
// although it reported an error makes the run this instance's, and a claim of
// another runner's that appears meanwhile makes it taken. When the state is
// still unknown after that (an error other than ErrClaimTaken): an offer that
// was taken off its channel is lost to this instance, which keeps waiting (the
// job is started for it anyway); an offer that is held is left
// unacknowledged, to come back for the job, and Next returns ErrOfferLeft.
//
// It returns an error only when the offer source fails, an offer is left, or
// ctx ends; the caller then exits without having claimed anything. An offer
// held when ctx ends is not acknowledged.
func (w WarmWait) Next(ctx context.Context) (string, error) {
	if w.Offers == nil || w.Claimer == nil {
		return "", errors.New("warm: no offer source or claimer")
	}
	log := w.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	for {
		o, err := w.Offers(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", err
		}
		if err := ctx.Err(); err != nil {
			// Stopped: a held offer comes back for the job.
			return "", err
		}
		switch {
		case o.Workspace != w.Claimer.Workspace:
			// Never a run of another workspace (FR-059). The names are the
			// platform's own, not secrets, and say where the misrouting is.
			log.Warn("warm: dropped an offer for another workspace", "offer_workspace", o.Workspace)
			w.ack(ctx, log, o)
			continue
		case !ValidRunID(o.RunID):
			log.Warn("warm: dropped an offer with a malformed run ID")
			w.ack(ctx, log, o)
			continue
		case w.MaxAge > 0 && !o.Sent.IsZero() && now().Sub(o.Sent) > w.MaxAge:
			log.Info("warm: dropped a stale offer", "run_id", o.RunID, "age", now().Sub(o.Sent).Round(time.Second).String())
			w.ack(ctx, log, o)
			continue
		}
		err = w.Claimer.Claim(ctx, o.RunID)
		switch {
		case err == nil:
			log.Info("warm: claimed a run", "run_id", o.RunID)
			w.ack(ctx, log, o)
			return o.RunID, nil
		case errors.Is(err, ErrClaimTaken):
			log.Info("warm: another runner has the run; waiting for the next", "run_id", o.RunID)
			w.ack(ctx, log, o)
		case ctx.Err() != nil:
			return "", ctx.Err()
		case o.Ack != nil:
			// Nothing of the run was read, so this instance is still clean.
			// The offer comes back when its hold ends, for the job.
			log.Error("warm: the claim failed; the run is left for the job", "run_id", o.RunID, "error", err)
			return "", fmt.Errorf("%w: %w", ErrOfferLeft, err)
		default:
			// The run is not executed here. Nothing of it was read, so this
			// instance is still clean.
			log.Error("warm: the claim failed; the run is not executed here", "run_id", o.RunID, "error", err)
		}
	}
}

// ack removes a held offer from its channel. A failure leaves the offer to
// come back: once its run is claimed (by this or another runner), the claim
// keeps any runner from executing it again; a dropped offer is only looked at
// again.
func (w WarmWait) ack(ctx context.Context, log *slog.Logger, o Offer) {
	if o.Ack == nil {
		return
	}
	if err := o.Ack(ctx); err != nil {
		log.Warn("warm: removing the offer from its channel failed; it will be offered again, and its run's claim keeps it from being executed twice",
			"run_id", o.RunID, "error", err)
	}
}
