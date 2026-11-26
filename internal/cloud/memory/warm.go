package memory

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Offer is one run offered to a workspace's warm runner.
type Offer struct {
	Workspace string
	RunID     string
	Sent      time.Time
}

// offerBuffer is how many offers a workspace's channel holds. An offer that
// doesn't fit is dropped: the job is the fallback.
const offerBuffer = 256

// Offers holds one offer channel per workspace whose warm runner is on: the
// memory host's stand-in for the workspace's queue on Azure or its warm
// subscription on GCP.
type Offers struct {
	mu sync.Mutex
	ch map[string]chan Offer
	// now is the clock that stamps offers.
	now func() time.Time
}

// NewOffers returns offer channels for the given workspaces.
func NewOffers(workspaces ...string) *Offers {
	o := &Offers{ch: map[string]chan Offer{}, now: time.Now}
	for _, w := range workspaces {
		o.ch[w] = make(chan Offer, offerBuffer)
	}
	return o
}

// On reports whether workspace has a warm runner.
func (o *Offers) On(workspace string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.ch[workspace] != nil
}

// Send puts an offer on channel's queue without waiting. It reports false when
// the workspace has no channel or the channel is full. The offer may name a
// workspace other than channel's own: tests use that to misroute one.
func (o *Offers) Send(channel string, offer Offer) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	ch := o.ch[channel]
	o.mu.Unlock()
	if ch == nil {
		return false
	}
	if offer.Sent.IsZero() {
		offer.Sent = o.now()
	}
	select {
	case ch <- offer:
		return true
	default:
		return false
	}
}

// Receive takes the next offer off workspace's channel, waiting until there is
// one or ctx ends.
func (o *Offers) Receive(ctx context.Context, workspace string) (Offer, error) {
	o.mu.Lock()
	ch := o.ch[workspace]
	o.mu.Unlock()
	if ch == nil {
		// No channel: wait for nothing, as an instance with an empty queue does.
		<-ctx.Done()
		return Offer{}, ctx.Err()
	}
	select {
	case <-ctx.Done():
		return Offer{}, ctx.Err()
	case off := <-ch:
		return off, nil
	}
}

// Queue is the memory host's stand-in for a workspace's dispatch queue on
// Azure, where the job and the warm runner take runs from the same queue. A
// job execution takes a message (Take) and deletes it at once, or, where
// runners claim runs (Dispatcher.SetJobHold), holds it as a warm instance
// does. A warm instance holds one hidden (Hold) while it claims the run, and
// deletes it after; a message it does not delete comes back when the hold
// ends, and the job's scaler (Dispatcher.SetQueue) starts an execution for it.
type Queue struct {
	mu   sync.Mutex
	msgs map[string][]*queued
	next int64
	// now is the clock that stamps and hides messages.
	now func() time.Time
}

type queued struct {
	offer     Offer
	visibleAt time.Time
	receipt   int64
}

// ErrNotHeld means a held message's delete came too late: the message was
// deleted already, or its hold ended and it was received again.
var ErrNotHeld = errors.New("memory: the message is no longer held")

// queuePoll is how often Hold looks for a visible message.
const queuePoll = 5 * time.Millisecond

// NewQueue returns dispatch queues for the given workspaces.
func NewQueue(workspaces ...string) *Queue {
	q := &Queue{msgs: map[string][]*queued{}, now: time.Now}
	for _, w := range workspaces {
		q.msgs[w] = []*queued{}
	}
	return q
}

// On reports whether workspace has a queue.
func (q *Queue) On(workspace string) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.msgs[workspace] != nil
}

// Send puts an offer on channel's queue, visible at once. It reports false
// when the workspace has no queue. The offer may name another workspace.
func (q *Queue) Send(channel string, offer Offer) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.msgs[channel] == nil {
		return false
	}
	if offer.Sent.IsZero() {
		offer.Sent = q.now()
	}
	q.msgs[channel] = append(q.msgs[channel], &queued{offer: offer})
	return true
}

// firstVisible returns the oldest visible message on workspace's queue; the
// caller holds q.mu.
func (q *Queue) firstVisible(workspace string) *queued {
	now := q.now()
	for _, m := range q.msgs[workspace] {
		if !now.Before(m.visibleAt) {
			return m
		}
	}
	return nil
}

func (q *Queue) remove(workspace string, m *queued) {
	list := q.msgs[workspace]
	for i, x := range list {
		if x == m {
			q.msgs[workspace] = append(list[:i:i], list[i+1:]...)
			return
		}
	}
}

// Take removes the oldest visible message from workspace's queue, as a job
// execution does. It reports false when no message is visible.
func (q *Queue) Take(workspace string) (Offer, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	m := q.firstVisible(workspace)
	if m == nil {
		return Offer{}, false
	}
	q.remove(workspace, m)
	return m.offer, true
}

// Hold waits until a message is visible on workspace's queue, or ctx ends, and
// hides it from every other receiver for hide. Delete removes it for good; it
// returns ErrNotHeld once the hold has ended and the message was taken or held
// again, or was deleted. A message not deleted is visible again after hide.
func (q *Queue) Hold(ctx context.Context, workspace string, hide time.Duration) (Offer, func() error, error) {
	t := time.NewTicker(queuePoll)
	defer t.Stop()
	for {
		if offer, del, ok := q.TryHold(workspace, hide); ok {
			return offer, del, nil
		}
		select {
		case <-ctx.Done():
			return Offer{}, nil, ctx.Err()
		case <-t.C:
		}
	}
}

// TryHold is Hold without the wait: it reports false when no message is
// visible.
func (q *Queue) TryHold(workspace string, hide time.Duration) (Offer, func() error, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	m := q.firstVisible(workspace)
	if m == nil {
		return Offer{}, nil, false
	}
	q.next++
	receipt := q.next
	m.receipt, m.visibleAt = receipt, q.now().Add(hide)
	return m.offer, func() error { return q.deleteHeld(workspace, m, receipt) }, true
}

func (q *Queue) deleteHeld(workspace string, m *queued, receipt int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, x := range q.msgs[workspace] {
		if x == m {
			if m.receipt != receipt || !q.now().Before(m.visibleAt) {
				return ErrNotHeld
			}
			q.remove(workspace, m)
			return nil
		}
	}
	return ErrNotHeld
}

// Len reports how many messages, visible or hidden, are on workspace's queue.
func (q *Queue) Len(workspace string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.msgs[workspace])
}

func (q *Queue) visible(workspace string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	now, n := q.now(), 0
	for _, m := range q.msgs[workspace] {
		if !now.Before(m.visibleAt) {
			n++
		}
	}
	return n
}

func (q *Queue) workspaces() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, 0, len(q.msgs))
	for w := range q.msgs {
		out = append(out, w)
	}
	return out
}

// SetQueue makes the dispatcher put each run of a workspace that has a queue
// on that queue, the way the Azure host dispatches, instead of starting its
// execution directly. A scaler then looks at the queues every poll and, for
// each visible message beyond the executions already starting, starts an
// execution that waits jobDelay (its container start) and takes one message
// off the queue, if one is still visible, as a job execution does; an
// execution that finds none ends. Workspaces without a queue are dispatched as
// before. The returned function stops the scaler; executions it started are
// waited for by Wait.
func (d *Dispatcher) SetQueue(q *Queue, jobDelay, poll time.Duration) (stop func()) {
	d.mu.Lock()
	d.queue = q
	h := d.handler
	d.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	starting := map[string]int{}
	var mu sync.Mutex
	go func() {
		defer close(done)
		t := time.NewTicker(poll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			for _, ws := range q.workspaces() {
				mu.Lock()
				n := q.visible(ws) - starting[ws]
				starting[ws] += max(n, 0)
				mu.Unlock()
				for range n {
					d.wg.Go(func() {
						time.Sleep(jobDelay)
						d.mu.Lock()
						hold := d.jobHold
						d.mu.Unlock()
						if hold.handler != nil && hold.on(ws) {
							o, del, ok := q.TryHold(ws, hold.hide)
							mu.Lock()
							starting[ws]--
							mu.Unlock()
							switch {
							case !ok:
							case o.Workspace != ws:
								// Refused, and deleted at once
								// (azure.QueueReceiver.Hold).
								_ = del()
							default:
								hold.handler(context.Background(), ws, o.RunID, func(context.Context) error { return del() })
							}
							return
						}
						o, ok := q.Take(ws)
						mu.Lock()
						starting[ws]--
						mu.Unlock()
						// A job execution refuses a message for another
						// workspace (azure.QueueReceiver).
						if ok && h != nil && o.Workspace == ws {
							h(context.Background(), ws, o.RunID)
						}
					})
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// HeldRunHandler executes a run whose dispatch message a job execution holds:
// del deletes the message for good, and a message it does not delete comes
// back when its hold ends, for another execution.
type HeldRunHandler func(ctx context.Context, workspace, runID string, del func(context.Context) error)

type jobHold struct {
	on      func(workspace string) bool
	hide    time.Duration
	handler HeldRunHandler
}

// SetJobHold makes the job executions SetQueue starts for a workspace for
// which on reports true hold their message hidden for hide, instead of taking
// it, and pass it to h, the way an Azure job execution whose runners claim
// runs does: it deletes the message only once the run is claimed. Other
// workspaces' executions take their message as before.
func (d *Dispatcher) SetJobHold(on func(workspace string) bool, hide time.Duration, h HeldRunHandler) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.jobHold = jobHold{on: on, hide: hide, handler: h}
}

// SetWarm makes the dispatcher offer each run of a workspace with a warm runner
// to that runner's channel, then start the run's execution (the "job") after
// jobDelay, the way a real host starts a job while the warm instance is already
// running. The two race for the run's claim. Workspaces without a warm runner
// are dispatched as before.
func (d *Dispatcher) SetWarm(offers *Offers, jobDelay time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.offers, d.jobDelay = offers, jobDelay
}
