package memory

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestDispatcherOffersThenStartsTheJobLate(t *testing.T) {
	var mu sync.Mutex
	started := map[string]time.Time{}
	d := NewDispatcher(func(_ context.Context, _, runID string) {
		mu.Lock()
		started[runID] = time.Now()
		mu.Unlock()
	})
	offers := NewOffers("warm-ws")
	const delay = 200 * time.Millisecond
	d.SetWarm(offers, delay)

	at := time.Now()
	if err := d.Dispatch(context.Background(), "warm-ws", "run-warm"); err != nil {
		t.Fatal(err)
	}
	if err := d.Dispatch(context.Background(), "cold-ws", "run-cold"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	o, err := offers.Receive(ctx, "warm-ws")
	if err != nil || o.Workspace != "warm-ws" || o.RunID != "run-warm" || o.Sent.IsZero() {
		t.Fatalf("offer %+v, %v", o, err)
	}
	d.Wait()
	if s := started["run-warm"].Sub(at); s < delay {
		t.Errorf("the job of a warm workspace started after %s, want at least %s", s, delay)
	}
	if s := started["run-cold"].Sub(at); s >= delay {
		t.Errorf("a workspace without a warm runner waited %s", s)
	}
	if offers.On("cold-ws") || !offers.On("warm-ws") {
		t.Error("On is wrong")
	}
	short, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if _, err := offers.Receive(short, "cold-ws"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a workspace without a channel: %v", err)
	}
}

func TestOffersAreBestEffort(t *testing.T) {
	var none *Offers
	if none.On("w") || none.Send("w", Offer{}) {
		t.Error("nil offers accepted an offer")
	}
	o := NewOffers("a")
	if o.Send("b", Offer{Workspace: "b", RunID: "r"}) {
		t.Error("an offer to a workspace without a channel was accepted")
	}
	// A misrouted offer is delivered as it is: the warm runner checks it.
	if !o.Send("a", Offer{Workspace: "b", RunID: "r"}) {
		t.Fatal("misrouted offer refused")
	}
	got, err := o.Receive(context.Background(), "a")
	if err != nil || got.Workspace != "b" {
		t.Fatalf("got %+v, %v", got, err)
	}
	for i := range offerBuffer {
		if !o.Send("a", Offer{Workspace: "a", RunID: "r"}) {
			t.Fatalf("offer %d refused", i)
		}
	}
	if o.Send("a", Offer{Workspace: "a", RunID: "r"}) {
		t.Error("a full channel accepted an offer")
	}
	// A full channel never blocks or fails a dispatch.
	d := NewDispatcher(nil)
	d.SetWarm(o, time.Hour)
	if err := d.Dispatch(context.Background(), "a", "r2"); err != nil {
		t.Fatal(err)
	}
}

// A held message is hidden from everyone until its hold ends; deleted while
// held, it is gone; not deleted, it comes back, and a late delete fails.
func TestQueueHoldHidesUntilDeletedOrTheHoldEnds(t *testing.T) {
	ctx := context.Background()
	q := NewQueue("a")
	if !q.On("a") || q.On("b") || q.Send("b", Offer{RunID: "x"}) {
		t.Fatal("On or Send is wrong")
	}
	q.Send("a", Offer{Workspace: "a", RunID: "r1"})
	o, del, err := q.Hold(ctx, "a", time.Hour)
	if err != nil || o.RunID != "r1" || o.Sent.IsZero() {
		t.Fatalf("held %+v, %v", o, err)
	}
	if _, ok := q.Take("a"); ok {
		t.Fatal("a held message was taken")
	}
	if err := del(); err != nil || q.Len("a") != 0 {
		t.Fatalf("delete: %v, %d left", err, q.Len("a"))
	}
	if err := del(); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("second delete: %v", err)
	}

	q.Send("a", Offer{Workspace: "a", RunID: "r2"})
	if _, del, err = q.Hold(ctx, "a", 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if err := del(); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("a delete after the hold ended: %v", err)
	}
	if o, ok := q.Take("a"); !ok || o.RunID != "r2" {
		t.Fatalf("the message did not come back: %+v %v", o, ok)
	}

	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, _, err := q.Hold(short, "a", time.Hour); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an empty queue: %v", err)
	}
}

// With a queue, a dispatch only enqueues; the scaler starts an execution for
// each visible message, after the job's delay. A message held by the warm
// runner starts nothing that runs it until its hold ends without a delete:
// then the job runs it, once.
func TestDispatcherQueueRunsEachVisibleMessageOnce(t *testing.T) {
	var mu sync.Mutex
	ran := map[string]int{}
	d := NewDispatcher(func(_ context.Context, ws, runID string) {
		mu.Lock()
		ran[ws+"/"+runID]++
		mu.Unlock()
	})
	q := NewQueue("a")
	stop := d.SetQueue(q, 20*time.Millisecond, 5*time.Millisecond)
	ctx := context.Background()

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Held at once, as by a warm runner whose claim then fails.
	q.Send("a", Offer{Workspace: "a", RunID: "held"})
	if _, _, err := q.Hold(ctx, "a", 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	must(d.Dispatch(ctx, "a", "plain"))
	must(d.Dispatch(ctx, "cold", "direct"))
	q.Send("a", Offer{Workspace: "other", RunID: "misrouted"})
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if ran["a/held"] != 0 || ran["a/plain"] != 1 || ran["cold/direct"] != 1 || ran["a/misrouted"] != 0 {
		t.Errorf("before the hold ended: %v", ran)
	}
	mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	stop()
	d.Wait()
	if ran["a/held"] != 1 || ran["a/plain"] != 1 || q.Len("a") != 0 {
		t.Errorf("after the hold ended: %v, %d left", ran, q.Len("a"))
	}
}

// With SetJobHold, a job execution holds its message and hands its delete to
// the handler: a message the handler leaves comes back when the hold ends and
// starts another execution; one it deletes is gone. A misrouted message is
// deleted without reaching the handler, and workspaces SetJobHold does not
// cover take their message as before.
func TestDispatcherQueueJobHold(t *testing.T) {
	var mu sync.Mutex
	held, taken := map[string]int{}, map[string]int{}
	d := NewDispatcher(func(_ context.Context, ws, runID string) {
		mu.Lock()
		taken[ws+"/"+runID]++
		mu.Unlock()
	})
	d.SetJobHold(func(ws string) bool { return ws == "a" }, 40*time.Millisecond, func(ctx context.Context, ws, runID string, del func(context.Context) error) {
		mu.Lock()
		held[ws+"/"+runID]++
		n := held[ws+"/"+runID]
		mu.Unlock()
		if n > 1 { // the first execution's claim "fails"
			if err := del(ctx); err != nil {
				t.Errorf("delete: %v", err)
			}
		}
	})
	q := NewQueue("a", "b")
	stop := d.SetQueue(q, 5*time.Millisecond, 5*time.Millisecond)
	ctx := context.Background()
	if err := d.Dispatch(ctx, "a", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := d.Dispatch(ctx, "b", "r2"); err != nil {
		t.Fatal(err)
	}
	q.Send("a", Offer{Workspace: "other", RunID: "misrouted"})
	deadline := time.Now().Add(5 * time.Second)
	for q.Len("a")+q.Len("b") != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d and %d messages left", q.Len("a"), q.Len("b"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	d.Wait()
	mu.Lock()
	defer mu.Unlock()
	if held["a/r1"] != 2 || len(held) != 1 || taken["b/r2"] != 1 || len(taken) != 1 {
		t.Errorf("held %v, taken %v", held, taken)
	}
}
