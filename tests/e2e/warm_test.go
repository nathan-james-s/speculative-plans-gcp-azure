package e2e

// The optional warm runner (FR-059, SC-002) on the dev host: the memory
// dispatcher offers each payments-dev run to the workspace's warm runner
// (runner.DevWarm) and starts the job only after a delay, the container start a
// warm runner saves. Both claim the run; only the winner executes it. The real
// pipeline and the real tools run either way.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// warmHarness is the dev harness with payments-dev's warm runner on.
type warmHarness struct {
	*devHarness
	offers   *memory.Offers
	jobDelay time.Duration
	stopOnce sync.Once
	stopFn   func()

	mu   sync.Mutex
	hold func(runID string)
}

func newWarmHarness(t *testing.T, jobDelay, restart time.Duration) *warmHarness {
	t.Helper()
	offers := memory.NewOffers("payments-dev")
	var dh *runner.DevHarness
	// Bursts come from one address; the per-address limit is not under test.
	h := newDevHarnessWith(t, func(_ *config.API, o *api.Options) { o.PreAuthPerMinute = 1 << 20 }, func(x *runner.DevHarness) {
		dh = x
		x.RunClaim = offers.On
	})
	h.dispatcher.SetWarm(offers, jobDelay)
	w := &warmHarness{devHarness: h, offers: offers, jobDelay: jobDelay}
	dw := &runner.DevWarm{
		Harness:   dh,
		Workspace: "payments-dev",
		Restart:   restart,
		Offers: func(ctx context.Context) (runner.Offer, error) {
			o, err := offers.Receive(ctx, "payments-dev")
			return runner.Offer{Workspace: o.Workspace, RunID: o.RunID, Sent: o.Sent}, err
		},
		Before: func(id string) {
			w.mu.Lock()
			hold := w.hold
			w.mu.Unlock()
			if hold != nil {
				hold(id)
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		dw.Run(ctx)
		close(done)
	}()
	w.stopFn = func() { cancel(); <-done }
	// Registered after newDevHarness's cleanups, so it runs before them.
	t.Cleanup(w.stop)
	return w
}

// stop ends the warm runner once it has finished what it is doing.
func (w *warmHarness) stop() { w.stopOnce.Do(w.stopFn) }

// queueWarm is the dev harness with payments-dev's runners taking runs the way
// the Azure host's do when they claim runs: from the workspace's dispatch
// queue (memory.Queue), holding a message hidden for hide while they claim the
// run, and deleting it only after the claim. The job's scaler starts an
// execution for every visible message; the warm runner (newQueueWarm) polls
// the queue.
type queueWarm struct {
	*warmHarness
	queue *memory.Queue
	hide  time.Duration
	dev   *runner.DevHarness
	// failClaims makes every claim the warm runner creates fail.
	failClaims atomic.Bool
	// failJobClaims is how many more claim creates of job executions fail.
	failJobClaims atomic.Int32
	// stopAfterHold makes the next warm instance stop right after it holds a
	// message, before it claims the run: it neither claims nor deletes it.
	stopAfterHold atomic.Bool
	// failDeletes makes the warm runner's deletes fail, leaving the message.
	failDeletes atomic.Bool
}

// failingClaims fails the claims of the warm runner while fail is set.
type failingClaims struct {
	iface.BlobStore
	fail *atomic.Bool
}

func (f failingClaims) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	if f.fail.Load() && strings.HasSuffix(key, "/out/claim") {
		return errors.New("storage unavailable")
	}
	return f.BlobStore.Put(ctx, key, r, ifAbsent)
}

// countedFailures fails the next claim creates while *n is positive.
type countedFailures struct {
	iface.BlobStore
	n *atomic.Int32
}

func (f countedFailures) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	if strings.HasSuffix(key, "/out/claim") && f.n.Add(-1) >= 0 {
		return errors.New("storage unavailable")
	}
	return f.BlobStore.Put(ctx, key, r, ifAbsent)
}

// newQueueJobs is the queue harness without a warm runner: only job
// executions take runs, holding each message while they claim its run.
func newQueueJobs(t *testing.T, jobDelay, hide time.Duration) *queueWarm {
	t.Helper()
	queue := memory.NewQueue("payments-dev")
	var dh *runner.DevHarness
	h := newDevHarnessWith(t, func(_ *config.API, o *api.Options) { o.PreAuthPerMinute = 1 << 20 }, func(x *runner.DevHarness) {
		dh = x
		x.RunClaim = queue.On
		x.ClaimRetry = 10 * time.Millisecond
	})
	q := &queueWarm{warmHarness: &warmHarness{devHarness: h, jobDelay: jobDelay}, queue: queue, hide: hide, dev: dh}
	dh.JobClaims = countedFailures{BlobStore: dh.Blobs, n: &q.failJobClaims}
	h.dispatcher.SetJobHold(queue.On, hide, func(ctx context.Context, ws, runID string, del func(context.Context) error) {
		h.mu.Lock()
		h.dispatched[runID] = time.Now()
		h.mu.Unlock()
		dh.RunHeld(ctx, ws, runID, del)
	})
	stopScaler := h.dispatcher.SetQueue(queue, jobDelay, 20*time.Millisecond)
	q.stopFn = stopScaler
	t.Cleanup(q.stop)
	return q
}

func newQueueWarm(t *testing.T, jobDelay, restart, hide time.Duration) *queueWarm {
	t.Helper()
	q := newQueueJobs(t, jobDelay, hide)
	queue, dh, stopScaler := q.queue, q.dev, q.stopFn
	dw := &runner.DevWarm{
		Harness:   dh,
		Workspace: "payments-dev",
		Restart:   restart,
		Claims:    failingClaims{BlobStore: dh.Blobs, fail: &q.failClaims},
		Offers: func(ctx context.Context) (runner.Offer, error) {
			o, del, err := queue.Hold(ctx, "payments-dev", hide)
			if err != nil {
				return runner.Offer{}, err
			}
			if q.stopAfterHold.CompareAndSwap(true, false) {
				return runner.Offer{}, errors.New("the instance stopped")
			}
			return runner.Offer{Workspace: o.Workspace, RunID: o.RunID, Sent: o.Sent, Ack: func(context.Context) error {
				if q.failDeletes.Load() {
					return errors.New("delete failed")
				}
				return del()
			}}, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		dw.Run(ctx)
		close(done)
	}()
	q.stopFn = func() { cancel(); <-done; stopScaler() }
	// Registered after newDevHarness's cleanups, so it runs before them.
	t.Cleanup(q.stop)
	return q
}

// waitEmpty waits until the dispatch queue holds no message.
func (q *queueWarm) waitEmpty() {
	q.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for q.queue.Len("payments-dev") != 0 {
		if time.Now().After(deadline) {
			q.t.Fatalf("%d messages still on the queue", q.queue.Len("payments-dev"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (q *queueWarm) logged(msg, runID string) bool {
	for _, m := range q.logLines() {
		if m["msg"] == msg && (runID == "" || m["run_id"] == runID) {
			return true
		}
	}
	return false
}

// On the queue path the warm runner holds the message, claims the run, and
// only then deletes the message; the job's scaler, which sees the message
// only while it is visible, never runs it.
func TestWarmQueueRunsOnTheWarmPath(t *testing.T) {
	q := newQueueWarm(t, 2*time.Second, 10*time.Second, 5*time.Second)
	res := q.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	q.waitEmpty()
	q.finish(res)
	if c := q.exactlyOnce(q.onlyRun()); c.Executor != model.ExecutorWarm {
		t.Errorf("claimed by %s, want the warm runner", c.Executor)
	}
}

// A warm claim that fails for a reason other than "taken" leaves the message
// on the queue: it comes back when its hold ends, and the job runs the run,
// exactly once. The warm instance ends rather than take it again.
func TestWarmQueueFailedClaimLeavesTheRunForTheJob(t *testing.T) {
	q := newQueueWarm(t, 200*time.Millisecond, time.Minute, time.Second)
	q.failClaims.Store(true)
	start := time.Now()
	res := q.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	run := q.onlyRun()
	if c := q.exactlyOnce(run); c.Executor != model.ExecutorJob {
		t.Fatalf("claimed by %s, want the job", c.Executor)
	}
	q.devHarness.mu.Lock()
	jobAt := q.dispatched[run.ID]
	q.devHarness.mu.Unlock()
	if d := jobAt.Sub(start); d < q.hide {
		t.Errorf("the job started %s after the command, before the message's hold of %s ended", d, q.hide)
	}
	q.waitEmpty()
	// The warm runner retries its claim until the claim deadline. Each failed
	// try reads the claim back, so a later try finds the job's claim (the
	// message's hold has ended by then) and reports the run as taken; had the
	// deadline come first, it would report leaving the run. Either way it
	// never executes the run, which exactlyOnce checks.
	deadline := time.Now().Add(time.Minute)
	for !q.logged("warm: the claim failed; the run is left for the job", run.ID) &&
		!q.logged("warm: another runner has the run; waiting for the next", run.ID) {
		if time.Now().After(deadline) {
			t.Fatal("the warm runner did not report leaving the run")
		}
		time.Sleep(50 * time.Millisecond)
	}
	q.finish(res)
	q.exactlyOnce(run)
}

// A job execution whose claim creates fail a few times keeps retrying while
// it holds the message, and its retry creates the claim: it executes the run
// itself, exactly once, without waiting for the message to come back.
func TestQueueJobClaimRetriedUntilItSucceeds(t *testing.T) {
	q := newQueueJobs(t, 100*time.Millisecond, 5*time.Second)
	q.failJobClaims.Store(3)
	start := time.Now()
	res := q.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	run := q.onlyRun()
	q.waitEmpty()
	q.finish(res)
	if c := q.exactlyOnce(run); c.Executor != model.ExecutorJob {
		t.Errorf("claimed by %s, want the job", c.Executor)
	}
	if q.logged("dev harness: the claim failed; the message is left on the queue", run.ID) {
		t.Error("the execution left the message although its retry created the claim")
	}
	if n := q.failJobClaims.Load(); n >= 0 {
		t.Errorf("the job claim failures were not all used (%d left)", n)
	}
	q.devHarness.mu.Lock()
	ranAt := q.dispatched[run.ID]
	q.devHarness.mu.Unlock()
	if d := ranAt.Sub(start); d >= q.hide {
		t.Errorf("the execution that ran the run started %s after the command, after the hold of %s ended", d, q.hide)
	}
}

// lossyClaims is the job's view of claim storage that loses answers: the
// first claim create is written but reported as failed, and the next
// *getFails reads of a claim fail.
type lossyClaims struct {
	iface.BlobStore
	lost     atomic.Bool
	getFails *atomic.Int32
}

func (l *lossyClaims) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	if strings.HasSuffix(key, "/out/claim") && l.lost.CompareAndSwap(false, true) {
		if err := l.BlobStore.Put(ctx, key, r, ifAbsent); err != nil {
			return err
		}
		return errors.New("connection reset")
	}
	return l.BlobStore.Put(ctx, key, r, ifAbsent)
}

func (l *lossyClaims) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasSuffix(key, "/out/claim") && l.getFails.Add(-1) >= 0 {
		return nil, errors.New("storage unavailable")
	}
	return l.BlobStore.Get(ctx, key)
}

// The job path of a host that starts a job per run (GCP): the job's claim
// create lands but reports an error, and its read-backs fail at first. The job
// retries, finds its own claim, and executes the run: it succeeds, with
// exactly one executor. Before, the claim's state was "unknown", the job
// walked away, and the run stayed queued until it timed out.
func TestJobClaimLostAnswerAndFlakyReadsRunsOnce(t *testing.T) {
	var getFails atomic.Int32
	getFails.Store(2)
	h := newDevHarnessWith(t, nil, func(x *runner.DevHarness) {
		x.RunClaim = func(ws string) bool { return ws == "payments-dev" }
		x.JobClaims = &lossyClaims{BlobStore: x.Blobs, getFails: &getFails}
	})
	w := &warmHarness{devHarness: h, stopFn: func() {}}
	res := w.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	w.finish(res)
	run := w.onlyRun()
	if run.Status != model.StatusSucceeded {
		t.Errorf("status %s, want succeeded", run.Status)
	}
	if c := w.exactlyOnce(run); c.Executor != model.ExecutorJob {
		t.Errorf("claimed by %s, want the job", c.Executor)
	}
	if n := getFails.Load(); n >= 0 {
		t.Errorf("the read failures were not all used (%d left)", n)
	}
}

// The queue path (Azure): the same lost answer, with read-backs that fail for
// longer than the message's hold. The message comes back mid-retry and a
// second execution takes it; it finds the first execution's claim and runs
// nothing, and the first, once its read-back works, executes the run. The run
// succeeds, with exactly one executor.
func TestQueueJobClaimRetriesOutlastingTheHoldRunOnce(t *testing.T) {
	q := newQueueJobs(t, 100*time.Millisecond, time.Second)
	var getFails atomic.Int32
	// With waits of 10 ms doubling, eight failed reads span about 2.5 s.
	getFails.Store(8)
	q.dev.JobClaims = &lossyClaims{BlobStore: q.dev.Blobs, getFails: &getFails}
	res := q.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	run := q.onlyRun()
	q.waitEmpty()
	q.finish(res)
	if got := q.runByID(run.ID); got.Status != model.StatusSucceeded {
		t.Errorf("status %s, want succeeded", got.Status)
	}
	if c := q.exactlyOnce(run); c.Executor != model.ExecutorJob {
		t.Errorf("claimed by %s, want the job", c.Executor)
	}
	if !q.logged("dev harness: another runner has the run", run.ID) {
		t.Error("no second execution found the run claimed: the message did not come back during the retries")
	}
	if q.logged("dev harness: the claim failed; the message is left on the queue", run.ID) {
		t.Error("an execution left the message")
	}
}

// A warm instance stopped between holding a message and claiming its run
// neither claims nor deletes it: the message comes back and the job runs the
// run, exactly once.
func TestWarmQueueStoppedInstanceLeavesTheRunForTheJob(t *testing.T) {
	q := newQueueWarm(t, 200*time.Millisecond, time.Minute, time.Second)
	q.stopAfterHold.Store(true)
	res := q.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	q.waitEmpty()
	q.finish(res)
	if c := q.exactlyOnce(q.onlyRun()); c.Executor != model.ExecutorJob {
		t.Errorf("claimed by %s, want the job", c.Executor)
	}
	if q.stopAfterHold.Load() {
		t.Error("the warm runner never held the message")
	}
}

// A message whose delete failed after its run was claimed comes back, and the
// job takes it, finds the run claimed, and executes nothing: still exactly
// once, by the warm runner.
func TestWarmQueueMessageBackAfterTheClaimIsHarmless(t *testing.T) {
	q := newQueueWarm(t, 200*time.Millisecond, time.Minute, time.Second)
	q.failDeletes.Store(true)
	res := q.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	run := q.onlyRun()
	q.waitEmpty() // the job took the message that came back
	q.finish(res)
	if c := q.exactlyOnce(run); c.Executor != model.ExecutorWarm {
		t.Errorf("claimed by %s, want the warm runner", c.Executor)
	}
	if !q.logged("dev harness: another runner has the run", run.ID) {
		t.Error("the job did not find the run claimed")
	}
}

// finish stops the warm runner, then checks the harness's invariants, which
// include that no run directory is left.
func (w *warmHarness) finish(outputs ...cliResult) {
	w.t.Helper()
	w.stop()
	w.checkInvariants(outputs...)
}

func (w *warmHarness) claim(run model.Run) model.RunClaim {
	w.t.Helper()
	c, err := runner.ReadClaim(context.Background(), w.blobs, run.Workspace, run.ID)
	if err != nil {
		w.t.Fatalf("run %s has no claim: %v", run.ID, err)
	}
	if c.RunID != run.ID || c.Workspace != run.Workspace {
		w.t.Errorf("claim %+v for run %s", c, run.ID)
	}
	return c
}

// logLines returns the API and runner log, one decoded JSON object per line.
func (h *devHarness) logLines() []map[string]any {
	h.logMu.Lock()
	text := h.apiLog.String()
	h.logMu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(text, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// executions counts the pipeline executions of a run: every execution logs
// "run started" once (internal/runner, pipeline.go).
func (h *devHarness) executions(runID string) int {
	n := 0
	for _, m := range h.logLines() {
		if m["msg"] == "run started" && m["run_id"] == runID {
			n++
		}
	}
	return n
}

func statusCount(cs []storedChunk) int {
	n := 0
	for _, c := range cs {
		if c.Kind == model.ChunkStatus {
			n++
		}
	}
	return n
}

// exactlyOnce checks that a finished run has one claim, one pipeline
// execution, and one status chunk, and returns the claim.
func (w *warmHarness) exactlyOnce(run model.Run) model.RunClaim {
	w.t.Helper()
	c := w.claim(run)
	if n := w.executions(run.ID); n != 1 {
		w.t.Errorf("run %s: %d pipeline executions, want 1", run.ID, n)
	}
	if n := statusCount(w.chunks(run)); n != 1 {
		w.t.Errorf("run %s: %d status chunks, want 1", run.ID, n)
	}
	return c
}

func (h *devHarness) runByID(id string) model.Run {
	h.t.Helper()
	for _, r := range h.runs() {
		if r.ID == id {
			return r
		}
	}
	h.t.Fatalf("no run %s", id)
	return model.Run{}
}

// SC-002: with the warm runner on, the first output arrives without the job's
// start delay. The job, when it starts, finds the run claimed and executes
// nothing.
func TestWarmRunnerFirstOutputWithoutJobDelay(t *testing.T) {
	w := newWarmHarness(t, 10*time.Second, 50*time.Millisecond)
	start := time.Now()
	res := w.iac(alice, "plan", "live/network")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("exit %d, want %d", res.code, cli.ExitNoChanges)
	}
	run := w.onlyRun()
	c := w.claim(run)
	if c.Executor != model.ExecutorWarm || !c.Fresh {
		t.Fatalf("claim %+v, want the warm runner's", c)
	}
	cs := w.chunks(run)
	if len(cs) == 0 {
		t.Fatal("no output")
	}
	if d := cs[0].written.Sub(start); d >= w.jobDelay || d > 60*time.Second {
		t.Errorf("first output %s after the command; the job starts after %s", d, w.jobDelay)
	}
	if !strings.Contains(res.both, "[live/network]") {
		t.Errorf("no output reached the caller:\n%s", res.both)
	}
	w.finish(res)

	// The job has now started and lost.
	w.devHarness.mu.Lock()
	jobStarted := !w.dispatched[run.ID].IsZero()
	w.devHarness.mu.Unlock()
	if !jobStarted {
		t.Error("the job never started")
	}
	w.exactlyOnce(run)
	lost := false
	for _, m := range w.logLines() {
		if m["msg"] == "dev harness: another runner has the run" && m["run_id"] == run.ID {
			lost = true
		}
	}
	if !lost {
		t.Error("the job did not report the run as another runner's")
	}
}

// No carry-over: two back-to-back warm runs are two instances, with different
// nonces, start times, and names, each fresh.
func TestWarmRunsAreSeparateInstances(t *testing.T) {
	w := newWarmHarness(t, 10*time.Second, 50*time.Millisecond)
	a := w.iac(alice, "plan", "live/network")
	b := w.iac(alice, "plan", "live/network")
	if a.code != cli.ExitNoChanges || b.code != cli.ExitNoChanges {
		t.Fatalf("exit %d, %d", a.code, b.code)
	}
	w.finish(a, b)
	runs := w.runs()
	if len(runs) != 2 {
		t.Fatalf("%d runs", len(runs))
	}
	c0, c1 := w.exactlyOnce(runs[0]), w.exactlyOnce(runs[1])
	for _, c := range []model.RunClaim{c0, c1} {
		if c.Executor != model.ExecutorWarm || !c.Fresh {
			t.Fatalf("claim %+v, want a fresh warm runner's", c)
		}
	}
	if c0.Nonce == c1.Nonce || c0.Instance == c1.Instance || c0.StartedAt.Equal(c1.StartedAt) {
		t.Errorf("one instance served two runs: %+v %+v", c0, c1)
	}
}

// While the warm runner is busy, the next run goes through the job, and the
// warm runner drops its offer when it comes back.
func TestWarmSlowRunSendsTheNextToTheJob(t *testing.T) {
	w := newWarmHarness(t, time.Second, 50*time.Millisecond)
	claimed := make(chan string, 1)
	release := make(chan struct{})
	var once sync.Once
	w.mu.Lock()
	w.hold = func(id string) {
		once.Do(func() {
			claimed <- id
			<-release
		})
	}
	w.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	first := make(chan cliResult, 1)
	go func() { first <- w.iac(alice, "plan", "live/network") }()
	var slowID string
	select {
	case slowID = <-claimed:
	case <-time.After(time.Minute):
		t.Fatal("the warm runner claimed nothing")
	}
	second := w.iac(alice, "plan", "live/app")
	if second.code != cli.ExitNoChanges && second.code != cli.ExitChanges {
		t.Fatalf("second run: exit %d\n%s", second.code, second.both)
	}
	close(release)
	r1 := <-first
	if r1.code != cli.ExitNoChanges {
		t.Fatalf("first run: exit %d", r1.code)
	}
	w.finish(r1, second)

	slow := w.runByID(slowID)
	if c := w.exactlyOnce(slow); c.Executor != model.ExecutorWarm {
		t.Errorf("slow run claimed by %s", c.Executor)
	}
	for _, r := range w.runs() {
		if r.ID == slowID {
			continue
		}
		if c := w.exactlyOnce(r); c.Executor != model.ExecutorJob {
			t.Errorf("the run behind the slow one was claimed by %s, want the job", c.Executor)
		}
		if r.Status != model.StatusSucceeded {
			t.Errorf("status %s", r.Status)
		}
	}
}

// A burst of 50 concurrent runs: every run ends with exactly one claim, one
// pipeline execution, and one status chunk, whichever runner won it.
func TestWarmBurstRunsEachRunOnce(t *testing.T) {
	const n = 50
	w := newWarmHarness(t, 300*time.Millisecond, 20*time.Millisecond)
	// Each run plans different code, so the API's deduplication of identical
	// active runs does not merge them.
	units := make([]string, n)
	for i := range n {
		repo := w.newRepo()
		units[i] = filepath.Join(repo, "live", "network")
		main := filepath.Join(units[i], "main.tf")
		data, err := os.ReadFile(main) // #nosec G304 -- the test's own repository
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(main, fmt.Appendf(data, "\n# burst %d\n", i), 0o600); err != nil { // #nosec G703 -- the test's own repository
			t.Fatal(err)
		}
	}
	results := make([]cliResult, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { results[i] = w.iac(alice, "plan", units[i]) })
	}
	wg.Wait()
	for i, r := range results {
		if r.code != cli.ExitNoChanges {
			t.Errorf("run %d: exit %d\n%s", i, r.code, r.both)
		}
	}
	w.finish(results...)
	runs := w.runs()
	if len(runs) != n {
		t.Fatalf("%d runs, want %d", len(runs), n)
	}
	by := map[model.Executor]int{}
	for _, r := range runs {
		if r.Status != model.StatusSucceeded {
			t.Errorf("run %s: %s", r.ID, r.Status)
		}
		by[w.exactlyOnce(r).Executor]++
	}
	if by[model.ExecutorWarm] == 0 || by[model.ExecutorWarm]+by[model.ExecutorJob] != n {
		t.Errorf("executors %v", by)
	}
	t.Logf("executors: %v", by)
}

// The planted secret is redacted on the warm path exactly as on the job path:
// checkInvariants looks for it, in every encoding, in every chunk (the claim
// too), in the CLI's output, and in the log.
func TestWarmPlantedSecretIsRedacted(t *testing.T) {
	w := newWarmHarness(t, 10*time.Second, 50*time.Millisecond)
	w.edit("live/app/main.tf", `default = "orders"`, `default = "orders-v2"`)
	res := w.iac(alice, "plan", "live/app")
	if res.code != cli.ExitChanges {
		t.Fatalf("exit %d\n%s", res.code, res.both)
	}
	run := w.onlyRun()
	if c := w.claim(run); c.Executor != model.ExecutorWarm {
		t.Fatalf("claimed by %s, want the warm runner", c.Executor)
	}
	text := planText(w.chunks(run), "live/app")
	if !strings.Contains(text, "terraform_data.db will be updated in-place") || !strings.Contains(text, "(sensitive value)") {
		t.Errorf("plan text:\n%s", text)
	}
	w.finish(res)
}

// Quotas and audit records do not depend on which runner executed a run: the
// same requests give the same records on the warm path and the job path.
func TestWarmQuotasAndAuditMatchTheJob(t *testing.T) {
	scenario := func(h *devHarness, settle func()) ([]string, []int) {
		h.assign(model.Assignment{Principal: alice, CallerType: model.CallerDeveloper, Workspace: "payments-dev",
			Operations: []model.Operation{model.OpPlan, model.OpDrift, model.OpGenerate},
			Quota:      &model.Quota{RunsPerHour: 2, MaxConcurrent: 1}})
		h.applied()
		var codes []int
		var outs []cliResult
		for _, unit := range []string{"live/network", "live/app", "live/network"} {
			r := h.iac(alice, "plan", unit)
			codes = append(codes, r.code)
			outs = append(outs, r)
		}
		settle()
		h.checkInvariants(outs...)
		var recs []string
		for _, a := range h.audits() {
			exit := "-"
			if a.ExitCode != nil {
				exit = fmt.Sprint(*a.ExitCode)
			}
			recs = append(recs, strings.Join([]string{string(a.Action), a.Principal, string(a.CallerType), a.Workspace,
				string(a.Operation), a.Scope, a.Decision, string(a.Status), exit, a.PolicyResult}, "|"))
		}
		sort.Strings(recs)
		return recs, codes
	}

	job := newDevHarness(t)
	jobAudit, jobCodes := scenario(job, func() {})

	w := newWarmHarness(t, 10*time.Second, 50*time.Millisecond)
	warmAudit, warmCodes := scenario(w.devHarness, w.stop)
	dispatched := w.dispatcher.Seen()
	if len(dispatched) != 2 {
		t.Fatalf("%d runs dispatched, want 2", len(dispatched))
	}
	for _, d := range dispatched {
		if c := w.exactlyOnce(w.runByID(d.RunID)); c.Executor != model.ExecutorWarm {
			t.Errorf("run %s claimed by %s: the scenario must run on the warm path", d.RunID, c.Executor)
		}
	}

	if !slices.Equal(jobCodes, warmCodes) || warmCodes[2] == cli.ExitNoChanges {
		t.Errorf("exit codes: job %v, warm %v (the third run must be refused by the hourly quota)", jobCodes, warmCodes)
	}
	if !slices.Equal(jobAudit, warmAudit) {
		t.Errorf("audit records differ:\njob:  %v\nwarm: %v", jobAudit, warmAudit)
	}
	quota := false
	for _, r := range warmAudit {
		if strings.Contains(r, "|"+"quota"+"|") {
			quota = true
		}
	}
	if !quota {
		t.Errorf("no quota refusal was audited: %v", warmAudit)
	}
}
