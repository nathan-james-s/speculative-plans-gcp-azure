package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// Message is the body of a dispatch message. It carries identifiers only; the
// runner reads everything else from the run's request blob.
type Message struct {
	Workspace string `json:"workspace"`
	RunID     string `json:"run_id"`
}

// messageTTL bounds how long an undelivered dispatch waits. The API marks a run
// whose status chunk never arrives as failed or timed out, so a stale message
// must not start a run hours later.
const messageTTL = 60 * 60 // seconds

// runIDPattern is a conservative check on a run ID from a queue message before
// it is used to build a blob key.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// Dispatcher is iface.Dispatcher on per-workspace Storage Queues. Each
// workspace's event-driven Container Apps job (replicaRetryLimit 0, queueLength
// 1) starts one execution per message. A runner that does not claim runs
// deletes the message before it uses it, so a dispatch runs at most once; one
// that claims runs holds the message, claims the run, and then deletes it, and
// the claim keeps the run from executing twice (receive.go).
type Dispatcher struct {
	svc *azqueue.ServiceClient
}

// NewDispatcher returns a dispatcher on the queue service at serviceURL.
func NewDispatcher(serviceURL string, cred azcore.TokenCredential) (*Dispatcher, error) {
	return newDispatcher(serviceURL, cred, nil)
}

// newDispatcher takes the client's transport from opts when it is set (tests).
func newDispatcher(serviceURL string, cred azcore.TokenCredential, opts *azqueue.ClientOptions) (*Dispatcher, error) {
	if opts == nil {
		opts = &azqueue.ClientOptions{}
	}
	// MaxRetries -1 turns off the SDK's transport retries: a retried enqueue
	// whose first attempt had succeeded would start a second execution. With
	// one attempt, an answer from the queue is the answer to this request.
	opts.Retry = policy.RetryOptions{MaxRetries: -1}
	if cred != nil {
		cred = tokenMarker{cred}
	}
	svc, err := azqueue.NewServiceClient(strings.TrimRight(serviceURL, "/"), cred, opts)
	if err != nil {
		return nil, err
	}
	return &Dispatcher{svc: svc}, nil
}

// Dispatch implements iface.Dispatcher. It returns once the queue has accepted
// the message. It never retries (see NewDispatcher). An error wraps
// iface.ErrNotStarted only when no message can have been enqueued
// (notEnqueued); after any other error the message may be on the queue.
func (d *Dispatcher) Dispatch(ctx context.Context, workspace, runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("azure dispatch: %w: invalid run ID %q", iface.ErrNotStarted, runID)
	}
	body, err := json.Marshal(Message{Workspace: workspace, RunID: runID})
	if err != nil {
		return fmt.Errorf("azure dispatch: %w: %w", iface.ErrNotStarted, err)
	}
	q := d.svc.NewQueueClient(QueueName(workspace))
	_, err = q.EnqueueMessage(ctx, string(body), &azqueue.EnqueueMessageOptions{TimeToLive: to.Ptr(int32(messageTTL))})
	if err != nil {
		if notEnqueued(err) {
			return fmt.Errorf("azure dispatch to %s: %w: %w", QueueName(workspace), iface.ErrNotStarted, err)
		}
		return fmt.Errorf("azure dispatch to %s: %w", QueueName(workspace), err)
	}
	return nil
}

// notEnqueued reports whether an enqueue error means the message was not
// enqueued:
//
//   - The request's token could not be obtained. The credential is asked
//     before the request is sent, and there are no retries, so nothing was
//     sent.
//   - Queue Storage answered with a 4xx status: it refused the request and
//     carried out nothing (for example 403 for a missing role, 404 for a
//     missing queue, 400 or 413 for a malformed request). 408 is left out: the
//     service gave up reading the request, and that is not counted on.
//
// A 5xx answer may follow a write that took effect, and a timeout, a cancelled
// request, or a broken connection says nothing about what the queue did; none
// of them counts.
func notEnqueued(err error) bool {
	var te *tokenError
	if errors.As(err, &te) {
		return true
	}
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		return re.StatusCode >= 400 && re.StatusCode < 500 && re.StatusCode != http.StatusRequestTimeout
	}
	return false
}

// tokenMarker marks its credential's errors, so that a dispatch can tell a
// request that was never sent for want of a token.
type tokenMarker struct{ cred azcore.TokenCredential }

func (m tokenMarker) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	tok, err := m.cred.GetToken(ctx, opts)
	if err != nil {
		return tok, &tokenError{err}
	}
	return tok, nil
}

// tokenError is an error from the dispatcher's credential.
type tokenError struct{ err error }

func (e *tokenError) Error() string { return "getting a token: " + e.err.Error() }
func (e *tokenError) Unwrap() error { return e.err }

// ErrNoRun means the runner's queue had no message to claim. Another execution
// may have claimed it first; the runner exits without doing anything.
var ErrNoRun = errors.New("no run to claim")

// ClaimRun is called by a job execution at start on the Azure host, where the
// run ID arrives as a queue message rather than an environment variable, when
// the workspace's runners do not claim runs. It receives one message from the
// workspace's queue and deletes it before returning, so the run is never
// delivered twice even if the runner then fails. It rejects a message for
// another workspace or with a malformed run ID. A runner that claims runs uses
// QueueReceiver.Hold instead.
//
// serviceURL is config.Common.Stores[StoreDispatch]; the runner identity holds
// Storage Queue Data Message Processor on its own queue only.
func ClaimRun(ctx context.Context, serviceURL string, cred azcore.TokenCredential, workspace string) (string, error) {
	r, err := NewQueueReceiver(serviceURL, cred, workspace, nil)
	if err != nil {
		return "", err
	}
	got, err := r.Receive(ctx)
	if err != nil {
		return "", err
	}
	return got.RunID, nil
}
