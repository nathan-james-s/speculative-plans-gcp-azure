package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// jobQueue is one workspace's dispatch queue as job executions see it: a
// message is received deleted (Receive) or held (Hold); a held message not
// deleted comes back when expire ends its hold.
type jobQueue struct {
	mu         sync.Mutex
	runID      string
	present    bool
	held       bool
	deliveries int64
	receives   int
	holds      int
	deletes    int
	deleteErr  error
}

func newJobQueue(runID string) *jobQueue { return &jobQueue{runID: runID, present: true} }

func (q *jobQueue) take() (azure.Received, error) {
	if !q.present || q.held {
		return azure.Received{}, azure.ErrNoRun
	}
	q.deliveries++
	return azure.Received{Workspace: ws, RunID: q.runID, Deliveries: q.deliveries}, nil
}

func (q *jobQueue) Receive(context.Context) (azure.Received, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.receives++
	got, err := q.take()
	if err == nil {
		q.present = false
	}
	return got, err
}

func (q *jobQueue) Hold(context.Context) (azure.Held, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.holds++
	got, err := q.take()
	if err != nil {
		return azure.Held{}, err
	}
	q.held = true
	return azure.Held{Received: got, Delete: func(context.Context) error {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.deletes++
		if q.deleteErr != nil {
			return q.deleteErr
		}
		q.present, q.held = false, false
		return nil
	}}, nil
}

// expire ends a hold: a message not deleted is back on the queue.
func (q *jobQueue) expire() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.held = false
}

func (q *jobQueue) onQueue() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.present
}

// azureJob is a job execution on the Azure host (runFrom gives it its queue).
func azureJob(t *testing.T, claims bool) *testProc {
	p := newTestProc(t, config.ModeJob)
	p.env["SPECPLAN_HOST"] = "azure"
	p.env["SPECPLAN_STORES"] = `{"dispatch":"https://acct.queue.core.windows.net"}`
	if claims {
		p.env["SPECPLAN_RUN_CLAIM"] = "true"
	}
	return p
}

func (p *testProc) runFrom(q *jobQueue) int {
	proc := p.process()
	proc.claimMessage = func(cfg config.Runner) claimFunc {
		return queueClaimer(cfg, func(config.Runner) (queueTaker, error) { return q, nil })
	}
	return run(context.Background(), proc)
}

// With claims on, a job execution holds its message, claims the run, and only
// then deletes the message.
func TestAzureJobWithClaimsHoldsClaimsThenDeletes(t *testing.T) {
	q := newJobQueue(runA)
	p := azureJob(t, true)
	if code := p.runFrom(q); code != 0 || len(p.executed) != 1 {
		t.Fatalf("exit %d executed %v", code, p.executed)
	}
	if q.holds != 1 || q.receives != 0 || q.deletes != 1 || q.onQueue() {
		t.Errorf("holds %d receives %d deletes %d on queue %v", q.holds, q.receives, q.deletes, q.onQueue())
	}
	if c := p.claimSeen[0]; c.Executor != model.ExecutorJob || c.RunID != runA {
		t.Errorf("claim %+v", c)
	}
}

// A claim that fails for a reason other than "taken" leaves the message on
// the queue: the next execution, once the hold ends, claims and executes the
// run. The run is executed exactly once.
func TestAzureJobFailedClaimLeavesTheRunForTheNextExecution(t *testing.T) {
	q := newJobQueue(runA)
	first := azureJob(t, true)
	first.blobs.putErr = errors.New("storage unavailable")
	if code := first.runFrom(q); code != 1 {
		t.Fatalf("failed claim: exit %d, want 1", code)
	}
	if len(first.executed) != 0 || first.blobs.readRunInput(runA) {
		t.Fatal("a run whose claim failed was executed or read")
	}
	if n := len(first.claims()); n < 2 || first.slept != runner.ClaimDeadline {
		t.Errorf("%d claim attempts over %s, want retries until %s", n, first.slept, runner.ClaimDeadline)
	}
	if q.deletes != 0 || !q.onQueue() {
		t.Fatalf("deletes %d, on queue %v: the message must be left", q.deletes, q.onQueue())
	}
	// While held, another execution finds nothing.
	idle := azureJob(t, true)
	if code := idle.runFrom(q); code != 0 || len(idle.executed) != 0 {
		t.Fatalf("while held: exit %d executed %v", code, idle.executed)
	}
	q.expire()
	second := azureJob(t, true)
	second.blobs = first.blobs
	second.blobs.putErr = nil
	if code := second.runFrom(q); code != 0 {
		t.Fatalf("second execution: exit %d", code)
	}
	if total := len(first.executed) + len(idle.executed) + len(second.executed); total != 1 || len(second.executed) != 1 {
		t.Fatalf("executed %v, %v, %v; want the run once, by the second execution", first.executed, idle.executed, second.executed)
	}
	if q.onQueue() || q.deletes != 1 {
		t.Errorf("deletes %d, on queue %v", q.deletes, q.onQueue())
	}
	// The message that comes back again (its delete had failed) runs nothing.
	q2 := newJobQueue(runA)
	third := azureJob(t, true)
	third.blobs = first.blobs
	if code := third.runFrom(q2); code != 0 || len(third.executed) != 0 || q2.deletes != 1 || q2.onQueue() {
		t.Fatalf("claimed run delivered again: exit %d executed %v deletes %d", code, third.executed, q2.deletes)
	}
}

// Every claim attempt reports an error, and the third was written (its answer
// was lost). The execution reads the claim back, finds its own, and executes
// the run. If it left the message instead, the run would be lost:
// the next execution finds a claim that is not its own, deletes the message,
// and executes nothing. The run is executed exactly once.
func TestAzureJobClaimThatLandedOnTheLastAttemptIsExecutedOnce(t *testing.T) {
	q := newJobQueue(runA)
	first := azureJob(t, true)
	first.blobs.putErr, first.blobs.landOn = errors.New("connection reset"), 3
	code := first.runFrom(q)
	if n := len(first.claims()); n != 3 {
		t.Errorf("%d claim attempts, want 3", n)
	}
	// Whatever the first execution did, the message's later deliveries are
	// played out, as the queue would.
	q.expire()
	second := azureJob(t, true)
	second.blobs = first.blobs
	second.blobs.putErr = nil
	second.runFrom(q)
	if total := len(first.executed) + len(second.executed); total != 1 {
		t.Fatalf("the run was executed %d times (first %v, second %v), want exactly once", total, first.executed, second.executed)
	}
	if code != 0 || len(first.executed) != 1 {
		t.Errorf("first execution: exit %d executed %v, want it to execute the run its claim holds", code, first.executed)
	}
	if q.onQueue() {
		t.Error("the message is still on the queue")
	}
}

// The claim's retries outlast the message's 30-second hold: the message comes
// back mid-retry and a second execution takes it. Whichever execution's nonce
// is in the claim executes the run, and only that one: exactly once, whether
// the first execution's create landed (it wins on a later read-back) or not
// (the second wins, and the first then finds the run taken).
func TestAzureJobMessageBackDuringClaimRetriesRunsOnce(t *testing.T) {
	for name, landed := range map[string]bool{"first create landed": true, "first create lost": false} {
		t.Run(name, func(t *testing.T) {
			q := newJobQueue(runA)
			first := azureJob(t, true)
			first.blobs.putErr, first.blobs.getFails = errors.New("connection reset"), 2
			if landed {
				first.blobs.landOn = 1
			}
			second := azureJob(t, true)
			second.blobs = &spyBlobs{BlobStore: first.blobs.BlobStore}
			secondCode := -1
			proc := first.process()
			proc.claimMessage = func(cfg config.Runner) claimFunc {
				return queueClaimer(cfg, func(config.Runner) (queueTaker, error) { return q, nil })
			}
			proc.claimSleep = func(ctx context.Context, d time.Duration) error {
				if secondCode == -1 {
					// The hold ends while the first execution waits to retry.
					q.expire()
					secondCode = second.runFrom(q)
				}
				return ctx.Err()
			}
			code := run(context.Background(), proc)
			if total := len(first.executed) + len(second.executed); total != 1 {
				t.Fatalf("executed by the first %v and the second %v, want exactly once", first.executed, second.executed)
			}
			if code != 0 || secondCode != 0 {
				t.Errorf("exit codes %d, %d, want 0 and 0", code, secondCode)
			}
			winner := second
			if landed {
				winner = first
			}
			if len(winner.executed) != 1 {
				t.Errorf("the wrong execution ran the run (first %v, second %v)", first.executed, second.executed)
			}
			if q.onQueue() {
				t.Error("the message is still on the queue")
			}
		})
	}
}

// A claimed run whose message can't be deleted is still executed: the claim
// keeps the message, when it comes back, from running it again.
func TestAzureJobClaimedRunWithAFailedDeleteRuns(t *testing.T) {
	q := newJobQueue(runA)
	q.deleteErr = errors.New("pop receipt mismatch")
	p := azureJob(t, true)
	if code := p.runFrom(q); code != 0 || len(p.executed) != 1 {
		t.Fatalf("exit %d executed %v", code, p.executed)
	}
}

// A message whose claim keeps failing is dropped on its maxDeliveries-th
// delivery, so it does not start executions until it expires.
func TestAzureJobDropsAMessageAfterMaxDeliveries(t *testing.T) {
	q := newJobQueue(runA)
	for i := int64(1); i <= maxDeliveries; i++ {
		p := azureJob(t, true)
		p.blobs.putErr = errors.New("storage unavailable")
		if code := p.runFrom(q); code != 1 || len(p.executed) != 0 {
			t.Fatalf("delivery %d: exit %d executed %v", i, code, p.executed)
		}
		if on := q.onQueue(); on != (i < maxDeliveries) {
			t.Fatalf("delivery %d: on queue %v", i, on)
		}
		q.expire()
	}
}

// Another runner has the run: the message is deleted and nothing is read.
func TestAzureJobFindsTheRunTaken(t *testing.T) {
	q := newJobQueue(runA)
	p := azureJob(t, true)
	if err := (&runner.Claimer{Blobs: p.blobs.BlobStore, Workspace: ws, Executor: model.ExecutorWarm, Nonce: "warm"}).Claim(context.Background(), runA); err != nil {
		t.Fatal(err)
	}
	if code := p.runFrom(q); code != 0 || len(p.executed) != 0 || p.blobs.readRunInput(runA) {
		t.Fatalf("exit %d executed %v", code, p.executed)
	}
	if q.deletes != 1 || q.onQueue() {
		t.Errorf("deletes %d, on queue %v", q.deletes, q.onQueue())
	}
}

// A job with bad settings still takes its message and fails once, as before.
func TestAzureJobWithBadSettingsConsumesTheMessage(t *testing.T) {
	q := newJobQueue(runA)
	p := azureJob(t, true)
	p.env["SPECPLAN_RUN_TIMEOUT"] = "forever"
	if code := p.runFrom(q); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if q.deletes != 1 || q.onQueue() || len(p.claims()) != 0 {
		t.Errorf("deletes %d, on queue %v, claims %v", q.deletes, q.onQueue(), p.claims())
	}
}

// Without claims a job execution deletes its message as it receives it,
// before anything else: that is its only protection against running a run
// twice. It writes no claim.
func TestAzureJobWithoutClaimsDeletesFirst(t *testing.T) {
	q := newJobQueue(runA)
	p := azureJob(t, false)
	p.runErr = errors.New("status chunk not written")
	if code := p.runFrom(q); code != 1 || len(p.executed) != 1 {
		t.Fatalf("exit %d executed %v", code, p.executed)
	}
	if q.receives != 1 || q.holds != 0 || q.onQueue() || len(p.claims()) != 0 {
		t.Errorf("receives %d holds %d on queue %v claims %v", q.receives, q.holds, q.onQueue(), p.claims())
	}
	// A held message given to a job without claims (never done by the Azure
	// receiver) is deleted before the run starts, and not run if that fails.
	held := newJobQueue(runB)
	held.deleteErr = errors.New("delete refused")
	h := azureJob(t, false)
	proc := h.process()
	proc.claimMessage = func(config.Runner) claimFunc {
		return func(ctx context.Context) (claimed, error) {
			got, err := held.Hold(ctx)
			return claimed{RunID: got.RunID, Delete: got.Delete}, err
		}
	}
	if code := run(context.Background(), proc); code != 1 || len(h.executed) != 0 || held.deletes != 1 {
		t.Fatalf("exit %d executed %v deletes %d", code, h.executed, held.deletes)
	}
}
