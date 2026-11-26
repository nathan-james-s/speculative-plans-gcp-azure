package runner

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// offerList is an OfferSource that hands out offers in order, then the error
// end (or waits for ctx when end is nil).
func offerList(end error, offers ...Offer) (OfferSource, *int) {
	n := 0
	return func(ctx context.Context) (Offer, error) {
		if n < len(offers) {
			n++
			return offers[n-1], nil
		}
		if end != nil {
			return Offer{}, end
		}
		<-ctx.Done()
		return Offer{}, ctx.Err()
	}, &n
}

var warmNow = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

// Offers for another workspace, with a malformed run ID, or older than the run
// time limit are dropped without a claim; the first valid one is claimed.
func TestWarmWaitDropsBadOffers(t *testing.T) {
	spy := &spyBlobs{BlobStore: memory.NewBlobStore()}
	const other = "01jd3k8v2m4n6p8q0r2s4t6v8x"
	src, taken := offerList(nil,
		Offer{Workspace: "network-prod", RunID: other, Sent: warmNow},
		Offer{Workspace: "", RunID: other},
		Offer{Workspace: "payments-dev", RunID: "../network-prod/runs/" + other},
		Offer{Workspace: "payments-dev", RunID: ""},
		Offer{Workspace: "payments-dev", RunID: "x"},
		Offer{Workspace: "payments-dev", RunID: other, Sent: warmNow.Add(-31 * time.Minute)},
		Offer{Workspace: "payments-dev", RunID: claimRunID, Sent: warmNow.Add(-time.Second)},
		Offer{Workspace: "payments-dev", RunID: other, Sent: warmNow},
	)
	w := WarmWait{Offers: src, Claimer: newClaimer(spy, model.ExecutorWarm, "w1"), MaxAge: 30 * time.Minute, Now: func() time.Time { return warmNow }}
	id, err := w.Next(context.Background())
	if err != nil || id != claimRunID {
		t.Fatalf("Next = %q, %v", id, err)
	}
	if *taken != 7 {
		t.Errorf("took %d offers, want 7: it must stop at the first claim", *taken)
	}
	puts, gets := spy.calls()
	if len(puts) != 1 || puts[0] != model.ClaimKey("payments-dev", claimRunID) || len(gets) != 0 {
		t.Errorf("puts %v gets %v: only the valid offer may be claimed, and nothing read", puts, gets)
	}
}

// Losing a claim (or failing one) keeps the instance waiting, without reading
// anything of that run; it then claims the next run it wins.
func TestWarmWaitKeepsWaitingAfterALostClaim(t *testing.T) {
	const second = "01jd3k8v2m4n6p8q0r2s4t6v8y"
	const third = "01jd3k8v2m4n6p8q0r2s4t6v8z"
	spy := &spyBlobs{BlobStore: memory.NewBlobStore()}
	if err := newClaimer(spy, model.ExecutorJob, "job").Claim(context.Background(), claimRunID); err != nil {
		t.Fatal(err)
	}
	src, _ := offerList(nil,
		Offer{Workspace: "payments-dev", RunID: claimRunID},
		Offer{Workspace: "payments-dev", RunID: second},
		Offer{Workspace: "payments-dev", RunID: third})
	c := newClaimer(spy, model.ExecutorWarm, "warm")
	failing := true
	w := WarmWait{Offers: func(ctx context.Context) (Offer, error) {
		o, err := src(ctx)
		spy.mu.Lock()
		if o.RunID == second {
			spy.putErr = errors.New("storage unavailable")
		} else {
			spy.putErr = nil
		}
		spy.mu.Unlock()
		if o.RunID == third {
			failing = false
		}
		return o, err
	}, Claimer: c}
	id, err := w.Next(context.Background())
	if err != nil || id != third || failing {
		t.Fatalf("Next = %q, %v", id, err)
	}
	// Only the claims of the lost and the failed run are read back, never a
	// run's request or bundle.
	_, gets := spy.calls()
	for _, g := range gets {
		if g != model.ClaimKey("payments-dev", claimRunID) && g != model.ClaimKey("payments-dev", second) {
			t.Errorf("read %s while waiting", g)
		}
	}
	if held, _ := ReadClaim(context.Background(), spy, "payments-dev", claimRunID); held.Nonce != "job" {
		t.Errorf("the job's claim changed: %+v", held)
	}
}

func TestWarmWaitEnds(t *testing.T) {
	boom := errors.New("subscription deleted")
	src, _ := offerList(boom)
	if _, err := (WarmWait{Offers: src, Claimer: newClaimer(memory.NewBlobStore(), model.ExecutorWarm, "w")}).Next(context.Background()); !errors.Is(err, boom) {
		t.Errorf("source error: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	src, _ = offerList(nil)
	if _, err := (WarmWait{Offers: src, Claimer: newClaimer(memory.NewBlobStore(), model.ExecutorWarm, "w")}).Next(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if _, err := (WarmWait{}).Next(context.Background()); err == nil {
		t.Error("an unconfigured wait returned no error")
	}
}

// heldOffers is an OfferSource of held offers (Offer.Ack set), like the
// Azure queue's: it records which run IDs were acknowledged, and fails each
// acknowledgement while ackErr is set.
type heldOffers struct {
	mu     sync.Mutex
	offers []Offer
	acked  []string
	ackErr error
}

func (h *heldOffers) source(ctx context.Context) (Offer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.offers) == 0 {
		return Offer{}, errors.New("no more offers")
	}
	o := h.offers[0]
	h.offers = h.offers[1:]
	id := o.RunID
	o.Ack = func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.ackErr != nil {
			return h.ackErr
		}
		h.acked = append(h.acked, id)
		return nil
	}
	return o, ctx.Err()
}

func (h *heldOffers) ackedIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.acked...)
}

// A held offer is acknowledged once it has been dropped, found claimed by
// another runner, or claimed here, and only then; the claimed run is returned.
func TestWarmWaitAcknowledgesHeldOffersOnceSettled(t *testing.T) {
	const second = "01jd3k8v2m4n6p8q0r2s4t6v8y"
	blobs := memory.NewBlobStore()
	if err := newClaimer(blobs, model.ExecutorJob, "job").Claim(context.Background(), claimRunID); err != nil {
		t.Fatal(err)
	}
	h := &heldOffers{offers: []Offer{
		{Workspace: "network-prod", RunID: second},
		{Workspace: "payments-dev", RunID: "x"},
		{Workspace: "payments-dev", RunID: claimRunID}, // the job's
		{Workspace: "payments-dev", RunID: second},
	}}
	id, err := WarmWait{Offers: h.source, Claimer: newClaimer(blobs, model.ExecutorWarm, "warm")}.Next(context.Background())
	if err != nil || id != second {
		t.Fatalf("Next = %q, %v", id, err)
	}
	if got := h.ackedIDs(); !slices.Equal(got, []string{second, "x", claimRunID, second}) {
		t.Errorf("acknowledged %v, want every offer, in order", got)
	}
	if held, _ := ReadClaim(context.Background(), blobs, "payments-dev", second); held.Nonce != "warm" {
		t.Errorf("claim %+v", held)
	}
}

// A claim that fails for any reason other than "taken" leaves a held offer
// unacknowledged, so that it comes back for the job, after claimAttempts
// tries; nothing of the run but its (absent) claim is read, and the wait ends
// with ErrOfferLeft so that the instance stops taking offers.
func TestWarmWaitLeavesAHeldOfferWhenTheClaimFails(t *testing.T) {
	spy := &spyBlobs{BlobStore: memory.NewBlobStore(), putErr: errors.New("storage unavailable")}
	h := &heldOffers{offers: []Offer{{Workspace: "payments-dev", RunID: claimRunID}, {Workspace: "payments-dev", RunID: claimRunID}}}
	_, err := WarmWait{Offers: h.source, Claimer: newClaimer(spy, model.ExecutorWarm, "warm"), RetryWait: time.Millisecond}.Next(context.Background())
	if !errors.Is(err, ErrOfferLeft) {
		t.Fatalf("err = %v, want ErrOfferLeft", err)
	}
	if got := h.ackedIDs(); len(got) != 0 {
		t.Errorf("acknowledged %v after a failed claim", got)
	}
	// Each failed create is followed by one read of the claim itself, which
	// finds none; nothing else of the run is read.
	puts, gets := spy.calls()
	if len(puts) != claimAttempts || len(gets) != claimAttempts {
		t.Errorf("puts %v gets %v, want %d claim attempts, each read back", puts, gets, claimAttempts)
	}
	for _, g := range gets {
		if g != model.ClaimKey("payments-dev", claimRunID) {
			t.Errorf("read %s after a failed claim", g)
		}
	}
	if len(h.offers) != 1 {
		t.Errorf("%d offers left, want 1: the instance must stop taking offers", len(h.offers))
	}
}

// partlyFailingBlobs creates the first blob it is asked to and then reports
// an error, as when a create succeeds but its response is lost.
type partlyFailingBlobs struct {
	iface.BlobStore
	failed bool
}

func (p *partlyFailingBlobs) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	if err := p.BlobStore.Put(ctx, key, r, ifAbsent); err != nil || p.failed {
		return err
	}
	p.failed = true
	return errors.New("connection reset")
}

// A claim whose state was unknown is settled by the next attempt: it finds
// this instance's own claim, so the run is this instance's.
func TestWarmWaitRetrySettlesAnUnknownClaim(t *testing.T) {
	blobs := &partlyFailingBlobs{BlobStore: memory.NewBlobStore()}
	h := &heldOffers{offers: []Offer{{Workspace: "payments-dev", RunID: claimRunID}}}
	id, err := WarmWait{Offers: h.source, Claimer: newClaimer(blobs, model.ExecutorWarm, "warm"), RetryWait: time.Millisecond}.Next(context.Background())
	if err != nil || id != claimRunID || !blobs.failed {
		t.Fatalf("Next = %q, %v", id, err)
	}
	if got := h.ackedIDs(); !slices.Equal(got, []string{claimRunID}) {
		t.Errorf("acknowledged %v", got)
	}
}

// After a successful claim, a failed acknowledgement does not stop the run:
// the offer comes back, and the claim keeps any other runner from executing
// it (TestWarmWaitAcknowledgesHeldOffersOnceSettled, the job's claim).
func TestWarmWaitRunsAClaimedRunWhoseAckFails(t *testing.T) {
	h := &heldOffers{offers: []Offer{{Workspace: "payments-dev", RunID: claimRunID}}, ackErr: errors.New("pop receipt mismatch")}
	blobs := memory.NewBlobStore()
	id, err := WarmWait{Offers: h.source, Claimer: newClaimer(blobs, model.ExecutorWarm, "warm")}.Next(context.Background())
	if err != nil || id != claimRunID {
		t.Fatalf("Next = %q, %v", id, err)
	}
	// The offer comes back to a runner of the same workspace: its claim is
	// taken.
	if err := newClaimer(blobs, model.ExecutorJob, "job").Claim(context.Background(), claimRunID); !errors.Is(err, ErrClaimTaken) {
		t.Errorf("the job's claim of the returning offer: %v, want ErrClaimTaken", err)
	}
}

// An instance stopped between taking a held offer and claiming its run
// neither claims nor acknowledges it: the offer comes back for the job.
func TestWarmWaitStoppedBeforeTheClaimLeavesTheOffer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := &heldOffers{offers: []Offer{{Workspace: "payments-dev", RunID: claimRunID}}}
	spy := &spyBlobs{BlobStore: memory.NewBlobStore()}
	src := func(c context.Context) (Offer, error) {
		o, err := h.source(c)
		cancel() // stopped right after the receive
		return o, err
	}
	if _, err := (WarmWait{Offers: src, Claimer: newClaimer(spy, model.ExecutorWarm, "warm")}).Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := h.ackedIDs(); len(got) != 0 {
		t.Errorf("acknowledged %v", got)
	}
	if puts, _ := spy.calls(); len(puts) != 0 {
		t.Errorf("claimed %v after the stop", puts)
	}
}

// A held offer whose every claim attempt reports an error, the last of which
// was written all the same, is this instance's: the claim read back carries
// its nonce. Without the read-back the offer would be left for the job, which
// would find a claim that is not its own and execute nothing.
func TestWarmWaitOwnsAClaimThatLandedOnTheLastAttempt(t *testing.T) {
	blobs := &landedButErrored{BlobStore: memory.NewBlobStore(), landOn: claimAttempts}
	h := &heldOffers{offers: []Offer{{Workspace: "payments-dev", RunID: claimRunID}}}
	id, err := WarmWait{Offers: h.source, Claimer: newClaimer(blobs, model.ExecutorWarm, "warm"), RetryWait: time.Millisecond}.Next(context.Background())
	if err != nil || id != claimRunID {
		t.Fatalf("Next = %q, %v: the instance's own claim landed, so the run is its own", id, err)
	}
	if blobs.tries != claimAttempts {
		t.Errorf("%d claim attempts, want %d", blobs.tries, claimAttempts)
	}
	if got := h.ackedIDs(); !slices.Equal(got, []string{claimRunID}) {
		t.Errorf("acknowledged %v", got)
	}
}

// The same for an offer that is not held (one attempt, as on GCP).
func TestWarmWaitOwnsAnUnheldClaimThatLandedButErrored(t *testing.T) {
	blobs := &landedButErrored{BlobStore: memory.NewBlobStore(), landOn: 1}
	src, _ := offerList(nil, Offer{Workspace: "payments-dev", RunID: claimRunID})
	// An instance that does not own the run keeps waiting, so the wait is bounded.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := WarmWait{Offers: src, Claimer: newClaimer(blobs, model.ExecutorWarm, "warm")}.Next(ctx)
	if err != nil || id != claimRunID {
		t.Fatalf("Next = %q, %v: the instance's own claim landed, so the run is its own", id, err)
	}
}
