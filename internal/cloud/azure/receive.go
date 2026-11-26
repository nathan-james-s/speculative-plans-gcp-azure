package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
)

// Taking dispatch messages off a workspace's queue. A job execution of a
// workspace whose runners do not claim runs takes one message when it starts
// (Receive, ClaimRun), deleting it before it uses it: that is what keeps a run
// from executing twice. Where runners claim runs (SPECPLAN_RUN_CLAIM), a job
// execution and a warm instance (contracts/runner.md, "Warm mode"; a
// QueuePoller) both hold a message hidden (Hold), claim the run, and only then
// delete the message; the claim keeps a run from executing twice, and a
// message whose claim failed comes back for another runner. Whichever runner
// creates the run's claim executes it.

// visibilityTimeout hides a received message from every other receiver while
// it is deleted. It is far longer than a delete takes, so a message deleted
// right after it is received is never seen by anyone else.
const visibilityTimeout = 300 // seconds

// holdTimeout hides a message a runner holds while it claims the run:
// long enough for a claim and a delete, short enough that a message whose
// claim failed, or whose instance stopped before claiming, is soon back on the
// queue for the job. The runner identity may not change a message's
// visibility, so a hold always runs to its end unless the message is deleted.
// A message that comes back after its run was claimed finds the claim taken.
const holdTimeout = 30 // seconds

// ErrMessageRefused means a message was taken off the queue (and deleted) but is
// not a run this runner may execute: it is malformed, names another workspace,
// or carries a malformed run ID.
var ErrMessageRefused = errors.New("dispatch message refused")

// Received is a dispatch message taken off a workspace's queue and validated.
type Received struct {
	Workspace string
	RunID     string
	// Inserted is when the message was put on the queue; zero when the queue
	// did not say.
	Inserted time.Time
	// Deliveries is how many times the message has been received, this time
	// included; zero when the queue did not say.
	Deliveries int64
}

// QueueReceiver takes dispatch messages off one workspace's queue. The runner
// identity holds Storage Queue Data Message Processor on that queue only.
type QueueReceiver struct {
	q         *azqueue.QueueClient
	workspace string
}

// NewQueueReceiver returns a receiver on workspace's queue in the queue service
// at serviceURL (config.Common.Stores[StoreDispatch]). opts may be nil.
func NewQueueReceiver(serviceURL string, cred azcore.TokenCredential, workspace string, opts *azqueue.ClientOptions) (*QueueReceiver, error) {
	if workspace == "" {
		return nil, errors.New("azure: the queue receiver needs a workspace")
	}
	svc, err := azqueue.NewServiceClient(strings.TrimRight(serviceURL, "/"), cred, opts)
	if err != nil {
		return nil, err
	}
	return &QueueReceiver{q: svc.NewQueueClient(QueueName(workspace)), workspace: workspace}, nil
}

// Receive takes one message off the queue: it receives it, hidden from every
// other receiver, and deletes it before validating or returning it, so a message
// is used at most once even if what follows fails. It returns ErrNoRun when the
// queue is empty, and an error wrapping ErrMessageRefused for a message it took
// but may not use. Any other error leaves the message's fate unknown: it was
// not received, or it reappears on the queue when its visibility timeout ends.
func (r *QueueReceiver) Receive(ctx context.Context) (Received, error) {
	m, err := r.dequeue(ctx, visibilityTimeout)
	if err != nil {
		return Received{}, err
	}
	// Delete first: at most once, even if what follows fails.
	if err := r.delete(ctx, m); err != nil {
		return Received{}, err
	}
	return r.validate(m)
}

// Held is a dispatch message a runner holds: received, validated, and
// hidden from every other receiver for holdTimeout, but still on the queue.
type Held struct {
	Received
	// Delete removes the message from the queue for good. Until it is called
	// the message comes back when the hold ends. A message already gone counts
	// as deleted; any other error (for example a hold that had already ended
	// and was taken by another receiver) leaves the message to whoever has it.
	Delete func(ctx context.Context) error
}

// Hold receives one message hidden for holdTimeout and validates it, without
// deleting it: the runner deletes it (Held.Delete) only once the run is
// claimed, so a message whose claim fails, or whose runner stops first, comes
// back for another runner. A message it may not use is deleted at once and
// refused with ErrMessageRefused, as Receive does: no runner may use it. It
// returns ErrNoRun when the queue is empty.
func (r *QueueReceiver) Hold(ctx context.Context) (Held, error) {
	m, err := r.dequeue(ctx, holdTimeout)
	if err != nil {
		return Held{}, err
	}
	got, err := r.validate(m)
	if err != nil {
		if derr := r.delete(ctx, m); derr != nil {
			return Held{}, derr
		}
		return Held{}, err
	}
	return Held{Received: got, Delete: func(ctx context.Context) error { return r.delete(ctx, m) }}, nil
}

// dequeue receives one message hidden for visibility seconds.
func (r *QueueReceiver) dequeue(ctx context.Context, visibility int32) (*azqueue.DequeuedMessage, error) {
	resp, err := r.q.DequeueMessage(ctx, &azqueue.DequeueMessageOptions{VisibilityTimeout: to.Ptr(visibility)})
	if err != nil {
		return nil, fmt.Errorf("azure claim run: %w", err)
	}
	if len(resp.Messages) == 0 {
		return nil, ErrNoRun
	}
	m := resp.Messages[0]
	if m == nil || m.MessageID == nil || m.PopReceipt == nil || m.MessageText == nil {
		return nil, errors.New("azure claim run: incomplete message")
	}
	return m, nil
}

// delete deletes a received message with its pop receipt.
func (r *QueueReceiver) delete(ctx context.Context, m *azqueue.DequeuedMessage) error {
	if _, err := r.q.DeleteMessage(ctx, *m.MessageID, *m.PopReceipt, nil); err != nil && !messageGone(err) {
		return fmt.Errorf("azure claim run: delete message: %w", err)
	}
	return nil
}

// validate reads a message: it must name this receiver's workspace and a
// well-formed run ID.
func (r *QueueReceiver) validate(m *azqueue.DequeuedMessage) (Received, error) {
	var msg Message
	if err := json.Unmarshal([]byte(*m.MessageText), &msg); err != nil {
		return Received{}, fmt.Errorf("azure claim run: %w: malformed message: %w", ErrMessageRefused, err)
	}
	if msg.Workspace != r.workspace {
		return Received{}, fmt.Errorf("azure claim run: %w: message is for workspace %q, not %q", ErrMessageRefused, msg.Workspace, r.workspace)
	}
	if !runIDPattern.MatchString(msg.RunID) {
		return Received{}, fmt.Errorf("azure claim run: %w: invalid run ID %q", ErrMessageRefused, msg.RunID)
	}
	got := Received{Workspace: msg.Workspace, RunID: msg.RunID}
	if m.InsertionTime != nil {
		got.Inserted = m.InsertionTime.UTC()
	}
	if m.DequeueCount != nil {
		got.Deliveries = *m.DequeueCount
	}
	return got, nil
}

// messageGone reports whether a delete failed because the message no longer
// exists. The message was hidden from everyone else by this receiver's own
// receive, so it was deleted by an earlier attempt of the same delete (the
// client retries a request whose response was lost) or it expired; either way
// it is gone, which is what the delete was for.
func messageGone(err error) bool {
	var re *azcore.ResponseError
	return errors.As(err, &re) && re.StatusCode == http.StatusNotFound
}

// QueuePoller waits for a run on a workspace's queue, for a warm instance.
type QueuePoller struct {
	// Receive holds one message of the queue (QueueReceiver.Hold).
	Receive func(ctx context.Context) (Held, error)
	// Interval is how long to wait after finding the queue empty.
	Interval time.Duration
	// MaxFailures is how many receives in a row may fail before Next gives up;
	// zero means defaultMaxFailures. Failures back off from Interval, doubling,
	// to maxFailureBackoff.
	MaxFailures int
	Log         *slog.Logger
	// Sleep waits for d or until ctx ends; nil uses a timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

const (
	defaultMaxFailures = 10
	maxFailureBackoff  = 30 * time.Second
)

// Next blocks until it holds a usable message of the queue and returns it; the
// caller deletes it (Held.Delete) once the run is claimed. It polls at
// Interval while the queue is empty, drops (with a log line) any message it
// took but may not use, and retries a failed receive with backoff. It returns
// ctx's error when ctx ends, and the last error after MaxFailures failed
// receives in a row, so an instance that can't reach its queue exits and is
// restarted rather than waiting forever.
func (p *QueuePoller) Next(ctx context.Context) (Held, error) {
	if p.Receive == nil || p.Interval <= 0 {
		return Held{}, errors.New("azure: the queue poller is not configured")
	}
	log := p.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	sleep := p.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	limit := p.MaxFailures
	if limit <= 0 {
		limit = defaultMaxFailures
	}
	failures := 0
	backoff := p.Interval
	for {
		if err := ctx.Err(); err != nil {
			return Held{}, err
		}
		got, err := p.Receive(ctx)
		switch {
		case err == nil:
			return got, nil
		case ctx.Err() != nil:
			return Held{}, ctx.Err()
		case errors.Is(err, ErrNoRun):
			failures, backoff = 0, p.Interval
			if err := sleep(ctx, p.Interval); err != nil {
				return Held{}, err
			}
		case errors.Is(err, ErrMessageRefused):
			// Taken and deleted; nothing of it is used.
			failures, backoff = 0, p.Interval
			log.Warn("warm: dropped a dispatch message", "error", err)
		default:
			failures++
			if failures >= limit {
				return Held{}, fmt.Errorf("%d receives in a row failed: %w", failures, err)
			}
			log.Warn("warm: receiving from the dispatch queue failed; retrying", "error", err, "retry_in", backoff.String())
			if err := sleep(ctx, backoff); err != nil {
				return Held{}, err
			}
			backoff = min(2*backoff, maxFailureBackoff)
		}
	}
}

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
