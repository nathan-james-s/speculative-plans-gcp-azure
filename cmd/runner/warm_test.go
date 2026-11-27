package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

const (
	ws       = "payments-dev"
	runA     = "01jd3k8v2m4n6p8q0r2s4t6v8a"
	runB     = "01jd3k8v2m4n6p8q0r2s4t6v8b"
	runOther = "01jd3k8v2m4n6p8q0r2s4t6v8c"
)

// spyBlobs records every call and can fail or misbehave on Put.
type spyBlobs struct {
	iface.BlobStore
	mu      sync.Mutex
	puts    []string
	gets    []string
	putErr  error
	retried bool // Put writes, then reports ErrExists
	// landOn, with putErr set, makes the Put with this number (from 1) write
	// before it reports putErr, as when a create succeeds and its answer is
	// lost.
	landOn int
	// getFails makes the next that many reads of a claim fail.
	getFails int
}

func (s *spyBlobs) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	s.mu.Lock()
	s.puts = append(s.puts, key)
	putErr, retried := s.putErr, s.retried
	land := s.landOn == len(s.puts)
	s.mu.Unlock()
	if putErr != nil {
		if land {
			if err := s.BlobStore.Put(ctx, key, r, ifAbsent); err != nil {
				return err
			}
		}
		return putErr
	}
	if err := s.BlobStore.Put(ctx, key, r, ifAbsent); err != nil {
		return err
	}
	if retried {
		return iface.ErrExists
	}
	return nil
}

func (s *spyBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	s.gets = append(s.gets, key)
	fail := strings.HasSuffix(key, "/out/claim") && s.getFails > 0
	if fail {
		s.getFails--
	}
	s.mu.Unlock()
	if fail {
		return nil, errors.New("storage unavailable")
	}
	return s.BlobStore.Get(ctx, key)
}

func (s *spyBlobs) calls() (puts, gets []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.puts...), append([]string(nil), s.gets...)
}

// readsOf reports whether any read touched a run's request or bundle.
func (s *spyBlobs) readRunInput(runID string) bool {
	_, gets := s.calls()
	for _, g := range gets {
		if g == model.RequestKey(ws, runID) || g == model.BundleKey(ws, runID) {
			return true
		}
	}
	return false
}

// fakeSysV is a System V IPC namespace.
type fakeSysV struct {
	objects   []string
	stuck     bool // RemoveAll removes nothing
	listErr   error
	removeErr error
}

func (f *fakeSysV) RemoveAll() error {
	if !f.stuck {
		f.objects = nil
	}
	return f.removeErr
}
func (f *fakeSysV) List() ([]string, error) { return f.objects, f.listErr }

// testProc is a runner process with every part replaced.
type testProc struct {
	t       *testing.T
	env     map[string]string
	blobs   *spyBlobs
	offers  chan runner.Offer
	sysv    *fakeSysV
	shm     string
	mqueue  string // absent unless a test creates it
	marker  string
	hostErr error

	mu        sync.Mutex
	executed  []string
	claimSeen []model.RunClaim
	sourceN   int
	runErr    error
	pauses    []time.Duration
	duringRun func()
	watchdog  time.Duration
	fire      func()
	stopped   bool
	exits     []int
	// slept is the total of the claim's waits, which take no time.
	slept time.Duration
}

func newTestProc(t *testing.T, mode config.RunnerMode) *testProc {
	t.Helper()
	dir := t.TempDir()
	p := &testProc{
		t: t,
		env: map[string]string{
			"SPECPLAN_HOST":            "memory",
			"SPECPLAN_WORKSPACE":       ws,
			"SPECPLAN_STATE_LOCATIONS": `[{"cloud":"gcp","backend":"gcs","bucket":"state","prefix":"payments-dev/","workspace":"payments-dev"}]`,
			"SPECPLAN_RUN_TIMEOUT":     "10m",
			"SPECPLAN_WORK_DIR":        t.TempDir(),
		},
		blobs:  &spyBlobs{BlobStore: memory.NewBlobStore()},
		offers: make(chan runner.Offer, 16),
		sysv:   &fakeSysV{},
		shm:    filepath.Join(dir, "shm"),
		mqueue: filepath.Join(dir, "mqueue-not-mounted"),
		marker: filepath.Join(dir, "var", "lib", "specplan", "warm-used"),
	}
	if err := os.Mkdir(p.shm, 0o700); err != nil {
		t.Fatal(err)
	}
	if mode == config.ModeWarm {
		p.env["SPECPLAN_RUNNER_MODE"] = "warm"
		p.env["SPECPLAN_RUN_CLAIM"] = "true"
	}
	return p
}

func (p *testProc) offer(o ...runner.Offer) {
	for _, x := range o {
		p.offers <- x
	}
}

func (p *testProc) process() process {
	return process{
		getenv:  func(k string) string { return p.env[k] },
		euid:    1000,
		started: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC),
		stdout:  io.Discard,
		log:     slog.New(slog.DiscardHandler),
		host: func(context.Context, config.Common) (iface.Host, error) {
			if p.hostErr != nil {
				return iface.Host{}, p.hostErr
			}
			return iface.Host{Blobs: p.blobs, Secrets: memory.NewSecretStore(nil), Identity: memory.NewRunnerIdentity()}, nil
		},
		claimMessage: func(config.Runner) claimFunc {
			return func(context.Context) (claimed, error) { return claimed{}, errNoRun }
		},
		execute: func(ctx context.Context, h iface.Host, _ runner.Settings, cfg config.Runner, workDir string, _ []string, _ *slog.Logger) (model.RunOutcome, error) {
			claim, _ := runner.ReadClaim(ctx, h.Blobs, cfg.Workspace, cfg.RunID)
			if fi, err := os.Stat(workDir); err != nil || !fi.IsDir() {
				p.t.Errorf("no working directory: %v", err)
			}
			p.mu.Lock()
			p.executed = append(p.executed, cfg.RunID)
			p.claimSeen = append(p.claimSeen, claim)
			during, err := p.duringRun, p.runErr
			p.mu.Unlock()
			if during != nil {
				during()
			}
			return model.RunOutcome{Status: model.StatusSucceeded}, err
		},
		hostname: func() (string, error) { return "host-1", nil },
		claimSleep: func(ctx context.Context, d time.Duration) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.slept += d
			return ctx.Err()
		},
		warm: warmProcess{
			sources: map[config.HostKind]warmFactory{
				config.HostMemory: func(context.Context, config.Runner) (warmSource, error) {
					p.mu.Lock()
					p.sourceN++
					p.mu.Unlock()
					return warmSource{Next: func(ctx context.Context) (runner.Offer, error) {
						select {
						case o := <-p.offers:
							return o, nil
						case <-ctx.Done():
							return runner.Offer{}, ctx.Err()
						}
					}, Instance: "warm-instance-1"}, nil
				},
			},
			fresh: freshCheck{Marker: p.marker, IPCDirs: []string{p.shm, p.mqueue}, SysV: p.sysv},
			afterFunc: func(d time.Duration, f func()) func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.watchdog, p.fire = d, f
				return func() bool {
					p.mu.Lock()
					defer p.mu.Unlock()
					p.stopped = true
					return true
				}
			},
			exit: func(code int) {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.exits = append(p.exits, code)
			},
			now: func() time.Time { return time.Now() },
			pause: func(_ context.Context, d time.Duration) {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.pauses = append(p.pauses, d)
			},
		},
	}
}

func (p *testProc) run(ctx context.Context) int { return run(ctx, p.process()) }

// runWith runs with a deadline, so a runner that keeps waiting returns.
func (p *testProc) runFor(d time.Duration) int {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return p.run(ctx)
}

func (p *testProc) claims() []string {
	puts, _ := p.blobs.calls()
	var out []string
	for _, k := range puts {
		if strings.HasSuffix(k, "/out/claim") {
			out = append(out, k)
		}
	}
	return out
}

func (p *testProc) markerExists() bool {
	_, err := os.Lstat(p.marker)
	return err == nil
}

// One run, then the process returns, though more offers wait.
func TestWarmHandlesExactlyOneRun(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	p.offer(runner.Offer{Workspace: ws, RunID: runA, Sent: time.Now()}, runner.Offer{Workspace: ws, RunID: runB, Sent: time.Now()})
	if code := p.runFor(10 * time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(p.executed) != 1 || p.executed[0] != runA {
		t.Fatalf("executed %v, want only %s", p.executed, runA)
	}
	if len(p.offers) != 1 {
		t.Errorf("%d offers left, want the second untouched", len(p.offers))
	}
	c := p.claimSeen[0]
	if c.Executor != model.ExecutorWarm || !c.Fresh || c.Workspace != ws || c.RunID != runA || c.Instance != "warm-instance-1" ||
		len(c.Nonce) != 32 || !c.StartedAt.Equal(time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("claim before the run: %+v", c)
	}
	if got := p.claims(); len(got) != 1 || got[0] != model.ClaimKey(ws, runA) {
		t.Errorf("claims %v", got)
	}
	if !p.markerExists() {
		t.Error("the reuse marker was not written")
	}
	if p.watchdog != 15*time.Minute || !p.stopped || len(p.exits) != 0 {
		t.Errorf("watchdog %s stopped %v exits %v", p.watchdog, p.stopped, p.exits)
	}

	// The same container started again: it refuses before it could claim.
	p2 := newTestProc(t, config.ModeWarm)
	p2.marker = p.marker
	p2.offer(runner.Offer{Workspace: ws, RunID: runB})
	if code := p2.runFor(time.Second); code != exitNotFresh {
		t.Fatalf("reused container: exit %d, want %d", code, exitNotFresh)
	}
	if len(p2.claims()) != 0 || len(p2.executed) != 0 || p2.sourceN != 0 {
		t.Errorf("a reused container claimed %v, executed %v, built %d sources", p2.claims(), p2.executed, p2.sourceN)
	}
}

// A lost claim keeps the instance waiting: nothing of that run is read and no
// tool starts. It runs the next run it wins.
func TestWarmLosingTheClaimKeepsWaiting(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	job := &runner.Claimer{Blobs: p.blobs.BlobStore, Workspace: ws, Executor: model.ExecutorJob, Nonce: "job-nonce"}
	if err := job.Claim(context.Background(), runA); err != nil {
		t.Fatal(err)
	}
	p.offer(runner.Offer{Workspace: ws, RunID: runA})
	go func() {
		time.Sleep(100 * time.Millisecond)
		p.offer(runner.Offer{Workspace: ws, RunID: runB})
	}()
	if code := p.runFor(10 * time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(p.executed) != 1 || p.executed[0] != runB {
		t.Fatalf("executed %v, want only %s", p.executed, runB)
	}
	if p.blobs.readRunInput(runA) {
		t.Error("the lost run's input was read")
	}
	held, _ := runner.ReadClaim(context.Background(), p.blobs, ws, runA)
	if held.Nonce != "job-nonce" {
		t.Errorf("the job's claim changed: %+v", held)
	}
	// Losing every claim: it waits until it is stopped, and exits 0.
	p2 := newTestProc(t, config.ModeWarm)
	if err := (&runner.Claimer{Blobs: p2.blobs.BlobStore, Workspace: ws, Executor: model.ExecutorJob, Nonce: "j"}).Claim(context.Background(), runA); err != nil {
		t.Fatal(err)
	}
	p2.offer(runner.Offer{Workspace: ws, RunID: runA})
	if code := p2.runFor(300 * time.Millisecond); code != 0 || len(p2.executed) != 0 || p2.watchdog != 0 {
		t.Errorf("exit %d, executed %v, watchdog %s", code, p2.executed, p2.watchdog)
	}
}

// heldOffer is an offer held on its channel, as the Azure source's are; acks
// counts its acknowledgements.
func heldOffer(id string, acks *atomic.Int32) runner.Offer {
	return runner.Offer{Workspace: ws, RunID: id, Sent: time.Now(), Ack: func(context.Context) error {
		acks.Add(1)
		return nil
	}}
}

// A held offer is acknowledged only after its run is claimed, and then run.
func TestWarmAcknowledgesAHeldOfferAfterTheClaim(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	var acks atomic.Int32
	o := heldOffer(runA, &acks)
	ack := o.Ack
	o.Ack = func(ctx context.Context) error {
		if len(p.claims()) != 1 {
			t.Error("acknowledged before the claim")
		}
		return ack(ctx)
	}
	p.offer(o)
	if code := p.runFor(10 * time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if acks.Load() != 1 || len(p.executed) != 1 {
		t.Fatalf("acks %d, executed %v", acks.Load(), p.executed)
	}
}

// A claim of a held offer that fails for a reason other than "taken" leaves
// the offer unacknowledged, to come back for the job, and the instance exits
// (after the pause of an instance that claimed nothing) rather than take the
// same offer again. Nothing of the run is read or executed.
func TestWarmLeavesAHeldOfferWhenTheClaimFails(t *testing.T) {
	cfg := config.Runner{Common: config.Common{Host: config.HostMemory}, Workspace: ws, Mode: config.ModeWarm, RunClaim: true}
	p := newTestProc(t, config.ModeWarm)
	p.blobs.putErr = errors.New("storage unavailable")
	var acks atomic.Int32
	p.offer(heldOffer(runA, &acks), heldOffer(runB, &acks))
	if code := runWarm(context.Background(), cfg, p.process()); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if acks.Load() != 0 || len(p.executed) != 0 || p.blobs.readRunInput(runA) {
		t.Fatalf("acks %d, executed %v: the offer must be left untouched", acks.Load(), p.executed)
	}
	if n := len(p.claims()); n < 2 || p.slept != runner.ClaimDeadline {
		t.Errorf("%d claim attempts over %s, want retries until %s", n, p.slept, runner.ClaimDeadline)
	}
	if len(p.offers) != 1 {
		t.Errorf("%d offers left, want 1: the instance must stop taking offers", len(p.offers))
	}
	if len(p.pauses) != 1 {
		t.Errorf("pauses %v, want the failed-start pause", p.pauses)
	}
}

// Offers for another workspace, with malformed IDs, or stale are dropped and
// never claimed.
func TestWarmDropsOffersItMustNotRun(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	p.offer(
		runner.Offer{Workspace: "network-prod", RunID: runOther},
		runner.Offer{Workspace: "Payments-Dev", RunID: runOther},
		runner.Offer{Workspace: ws, RunID: "../../network-prod/runs/" + runOther},
		runner.Offer{Workspace: ws, RunID: runOther + "/out/claim"},
		runner.Offer{Workspace: ws, RunID: runOther, Sent: time.Now().Add(-11 * time.Minute)},
	)
	if code := p.runFor(300 * time.Millisecond); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if c := p.claims(); len(c) != 0 || len(p.executed) != 0 {
		t.Fatalf("claims %v executed %v", c, p.executed)
	}
	puts, gets := p.blobs.calls()
	if len(puts) != 0 || len(gets) != 0 {
		t.Errorf("blob calls: puts %v gets %v", puts, gets)
	}
	if len(p.offers) != 0 {
		t.Errorf("%d offers not taken", len(p.offers))
	}
}

// The fresh-start check empties the IPC filesystems and System V IPC, then
// verifies them, and refuses when anything is left.
func TestWarmFreshStartCheck(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newTestProc(t, config.ModeWarm)
	for _, f := range []string{"planted", ".hidden"} {
		if err := os.WriteFile(filepath.Join(p.shm, f), []byte("left by an earlier run"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(p.shm, "sem.dir", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(p.shm, "link")); err != nil {
		t.Fatal(err)
	}
	p.sysv.objects = []string{"shm 3", "msg 7", "sem 9"}
	p.offer(runner.Offer{Workspace: ws, RunID: runA})
	if code := p.runFor(10 * time.Second); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if entries, _ := os.ReadDir(p.shm); len(entries) != 0 {
		t.Errorf("%s not emptied: %v", p.shm, entries)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "keep" { // #nosec G304 -- the test's own file
		t.Errorf("a link was followed: %q %v", data, err)
	}
	if len(p.sysv.objects) != 0 || len(p.executed) != 1 {
		t.Errorf("sysv %v executed %v", p.sysv.objects, p.executed)
	}

	for name, setup := range map[string]func(t *testing.T, p *testProc){
		"System V objects that can't be removed": func(_ *testing.T, p *testProc) {
			p.sysv.objects, p.sysv.stuck = []string{"shm 3"}, true
		},
		"System V can't be listed": func(_ *testing.T, p *testProc) { p.sysv.listErr = errors.New("no /proc/sysvipc") },
		"a file that can't be removed": func(t *testing.T, p *testProc) {
			if os.Geteuid() == 0 {
				t.Skip("root removes anything")
			}
			sub := filepath.Join(p.shm, "locked")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sub, "f"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(sub, 0o500); err != nil { // #nosec G302 -- a directory nothing can be removed from
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(sub, 0o700) }) // #nosec G302 -- a directory
		},
		"the IPC directory is unreadable": func(t *testing.T, p *testProc) {
			// The second IPC directory is a file: it can't be read as one.
			if err := os.WriteFile(p.mqueue, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProc(t, config.ModeWarm)
			setup(t, p)
			p.offer(runner.Offer{Workspace: ws, RunID: runA})
			if code := p.runFor(time.Second); code != exitNotFresh {
				t.Fatalf("exit %d, want %d", code, exitNotFresh)
			}
			if len(p.claims()) != 0 || len(p.executed) != 0 || p.sourceN != 0 || p.markerExists() {
				t.Errorf("claims %v executed %v sources %d marker %v", p.claims(), p.executed, p.sourceN, p.markerExists())
			}
		})
	}
}

// Invalid settings, a host that can't start, or a host with no offer source
// stop the instance before it waits, so it never claims.
func TestWarmInvalidSettingsExitBeforeAnyClaim(t *testing.T) {
	for name, setup := range map[string]func(p *testProc){
		"no state locations":     func(p *testProc) { delete(p.env, "SPECPLAN_STATE_LOCATIONS") },
		"bad run timeout":        func(p *testProc) { p.env["SPECPLAN_RUN_TIMEOUT"] = "soon" },
		"credential steers auth": func(p *testProc) { p.env["SPECPLAN_THIRD_PARTY_CREDENTIALS"] = `{"AWS_PROFILE":"x"}` },
		"root without tool user": nil, // set below
		"host fails":             func(p *testProc) { p.hostErr = errors.New("no identity") },
		"no source for the host": func(p *testProc) { p.env["SPECPLAN_HOST"] = "gcp" },
		"bad mode":               func(p *testProc) { p.env["SPECPLAN_RUNNER_MODE"] = "Warm" },
		"claims off":             func(p *testProc) { p.env["SPECPLAN_RUN_CLAIM"] = "false" },
		"run ID set":             func(p *testProc) { p.env["SPECPLAN_RUN_ID"] = runA },
		"local run dir":          func(p *testProc) { p.env["SPECPLAN_LOCAL_RUN_DIR"] = t.TempDir() },
		"task count":             func(p *testProc) { p.env["CLOUD_RUN_TASK_COUNT"] = "2" },
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProc(t, config.ModeWarm)
			proc := p.process()
			if setup != nil {
				setup(p)
			} else {
				proc.euid = 0
			}
			p.offer(runner.Offer{Workspace: ws, RunID: runA})
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if code := run(ctx, proc); code != 2 {
				t.Fatalf("exit %d, want 2", code)
			}
			if len(p.claims()) != 0 || len(p.executed) != 0 || p.markerExists() || len(p.offers) != 1 {
				t.Errorf("claims %v executed %v marker %v offers left %d", p.claims(), p.executed, p.markerExists(), len(p.offers))
			}
		})
	}
}

// A run ID handed to warm mode is refused even past the configuration check.
func TestWarmRefusesARunIDInItsEnvironment(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	p.offer(runner.Offer{Workspace: ws, RunID: runA})
	cfg := config.Runner{Common: config.Common{Host: config.HostMemory}, Workspace: ws, RunID: runB, Mode: config.ModeWarm, RunClaim: true}
	if code := runWarm(context.Background(), cfg, p.process()); code != 2 {
		t.Fatalf("exit %d", code)
	}
	cfg.RunID, cfg.RunClaim = "", false
	if code := runWarm(context.Background(), cfg, p.process()); code != 2 {
		t.Fatalf("claims off: exit %d", code)
	}
	if len(p.claims()) != 0 || len(p.executed) != 0 || p.markerExists() {
		t.Errorf("claims %v executed %v", p.claims(), p.executed)
	}
}

// The watchdog ends the process at the run's time limit plus five minutes.
func TestWarmWatchdogFires(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	p.env["SPECPLAN_RUN_TIMEOUT"] = "7m"
	p.duringRun = func() {
		p.mu.Lock()
		fire := p.fire
		p.mu.Unlock()
		fire() // the injected clock reaches the limit while the run is stuck
	}
	p.offer(runner.Offer{Workspace: ws, RunID: runA})
	p.runFor(10 * time.Second)
	if p.watchdog != 12*time.Minute {
		t.Errorf("watchdog armed for %s, want 12m", p.watchdog)
	}
	if len(p.exits) != 1 || p.exits[0] != exitWatchdog {
		t.Errorf("exits %v, want [%d]", p.exits, exitWatchdog)
	}
	// The real timer: armed with time.AfterFunc, it calls exit.
	got := make(chan int, 1)
	w := osWarm()
	w.exit = func(code int) { got <- code }
	stop := w.afterFunc(time.Millisecond, func() { w.exit(exitWatchdog) })
	defer stop()
	select {
	case c := <-got:
		if c != exitWatchdog {
			t.Errorf("exit %d", c)
		}
	case <-time.After(5 * time.Second):
		t.Error("the real watchdog did not fire")
	}
}

// The run's status could not be written: exit 1, as a job.
func TestWarmRunErrorExitsOne(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	p.runErr = errors.New("writing the status chunk: denied")
	p.offer(runner.Offer{Workspace: ws, RunID: runA})
	if code := p.runFor(10 * time.Second); code != 1 {
		t.Fatalf("exit %d", code)
	}
}

// A broken offer source ends the instance without a claim.
func TestWarmSourceFailure(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	proc := p.process()
	proc.warm.sources = map[config.HostKind]warmFactory{
		config.HostMemory: func(context.Context, config.Runner) (warmSource, error) {
			return warmSource{Next: func(context.Context) (runner.Offer, error) { return runner.Offer{}, errors.New("subscription gone") }}, nil
		},
	}
	if code := run(context.Background(), proc); code != 1 || len(p.claims()) != 0 {
		t.Fatalf("exit %d claims %v", code, p.claims())
	}
	proc.warm.sources[config.HostMemory] = func(context.Context, config.Runner) (warmSource, error) { return warmSource{}, nil }
	if code := run(context.Background(), newTestProcWithMarker(t, proc)); code != 2 {
		t.Fatalf("empty source: exit %d", code)
	}
}

func newTestProcWithMarker(t *testing.T, proc process) process {
	proc.warm.fresh.Marker = filepath.Join(t.TempDir(), "warm-used")
	return proc
}

// Job mode with SPECPLAN_RUN_CLAIM unset writes no claim and runs as before.
func TestJobWithoutClaimSwitchWritesNoClaim(t *testing.T) {
	p := newTestProc(t, config.ModeJob)
	p.env["SPECPLAN_RUN_ID"] = runA
	if code := p.run(context.Background()); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(p.executed) != 1 || len(p.claims()) != 0 {
		t.Errorf("executed %v claims %v", p.executed, p.claims())
	}
	if p.sourceN != 0 || p.markerExists() || p.watchdog != 0 {
		t.Error("job mode touched warm mode's parts")
	}
	// The same job with a claim already in place still runs: without the
	// switch, a claim means nothing.
	if err := (&runner.Claimer{Blobs: p.blobs, Workspace: ws, Executor: model.ExecutorWarm, Nonce: "w"}).Claim(context.Background(), runB); err != nil {
		t.Fatal(err)
	}
	p.env["SPECPLAN_RUN_ID"] = runB
	if code := p.run(context.Background()); code != 0 || len(p.executed) != 2 {
		t.Errorf("exit %d executed %v", code, p.executed)
	}
}

// With the switch on, a job claims before it reads anything; when the warm
// instance holds the claim it exits 0 without reading the request or starting
// a tool.
func TestJobClaims(t *testing.T) {
	t.Run("wins", func(t *testing.T) {
		p := newTestProc(t, config.ModeJob)
		p.env["SPECPLAN_RUN_ID"], p.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
		p.env["CONTAINER_APP_REPLICA_NAME"] = "job-replica-7"
		if code := p.run(context.Background()); code != 0 || len(p.executed) != 1 {
			t.Fatalf("exit %d executed %v", code, p.executed)
		}
		c := p.claimSeen[0]
		if c.Executor != model.ExecutorJob || c.Fresh || c.Instance != "job-replica-7" || c.RunID != runA {
			t.Errorf("claim %+v", c)
		}
	})
	t.Run("lost to the warm instance", func(t *testing.T) {
		p := newTestProc(t, config.ModeJob)
		p.env["SPECPLAN_RUN_ID"], p.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
		if err := (&runner.Claimer{Blobs: p.blobs.BlobStore, Workspace: ws, Executor: model.ExecutorWarm, Nonce: "warm"}).Claim(context.Background(), runA); err != nil {
			t.Fatal(err)
		}
		if code := p.run(context.Background()); code != 0 {
			t.Fatalf("exit %d", code)
		}
		if len(p.executed) != 0 || p.blobs.readRunInput(runA) {
			t.Errorf("executed %v; read the request: %v", p.executed, p.blobs.readRunInput(runA))
		}
		puts, _ := p.blobs.calls()
		if len(puts) != 1 {
			t.Errorf("writes %v, want only the attempted claim", puts)
		}
	})
	t.Run("own retried create", func(t *testing.T) {
		p := newTestProc(t, config.ModeJob)
		p.env["SPECPLAN_RUN_ID"], p.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
		p.blobs.retried = true
		if code := p.run(context.Background()); code != 0 || len(p.executed) != 1 {
			t.Fatalf("exit %d executed %v", code, p.executed)
		}
	})
	// The create was written although it reported an error: the claim read
	// back is this job's own, so it executes the run. No other execution
	// would (the claim keeps every other runner out).
	t.Run("store error after the claim landed", func(t *testing.T) {
		p := newTestProc(t, config.ModeJob)
		p.env["SPECPLAN_RUN_ID"], p.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
		p.blobs.putErr, p.blobs.landOn = errors.New("connection reset"), 1
		if code := p.run(context.Background()); code != 0 || len(p.executed) != 1 {
			t.Fatalf("exit %d executed %v: the job's own claim landed, so it must execute the run", code, p.executed)
		}
	})
	t.Run("store error", func(t *testing.T) {
		p := newTestProc(t, config.ModeJob)
		p.env["SPECPLAN_RUN_ID"], p.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
		p.blobs.putErr = errors.New("storage unavailable")
		if code := p.run(context.Background()); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		if len(p.executed) != 0 || p.blobs.readRunInput(runA) {
			t.Error("a run whose claim failed was executed")
		}
		if p.slept != runner.ClaimDeadline {
			t.Errorf("gave up after %s, want %s", p.slept, runner.ClaimDeadline)
		}
	})
}

// The GCP job path (a run ID from the execution, nothing held): the create
// landed but reported an error, and the claim can't be read back the first
// few times. The job retries, finds its own claim, and executes the run; a
// second execution of the same run (the warm instance, or a job started
// again) finds it taken. The run is executed exactly once.
func TestJobClaimSettledByRetriesIsExecutedOnce(t *testing.T) {
	first := newTestProc(t, config.ModeJob)
	first.env["SPECPLAN_RUN_ID"], first.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
	first.blobs.putErr, first.blobs.landOn, first.blobs.getFails = errors.New("connection reset"), 1, 3
	if code := first.run(context.Background()); code != 0 || len(first.executed) != 1 {
		t.Fatalf("exit %d executed %v: the job's own claim landed, so it must execute the run", code, first.executed)
	}
	if n := len(first.claims()); n != 4 || first.slept == 0 || first.slept >= runner.ClaimDeadline {
		t.Errorf("%d claim attempts over %s, want 4 within the deadline", n, first.slept)
	}
	second := newTestProc(t, config.ModeJob)
	second.env["SPECPLAN_RUN_ID"], second.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
	second.blobs = &spyBlobs{BlobStore: first.blobs.BlobStore}
	if code := second.run(context.Background()); code != 0 || len(second.executed) != 0 || second.blobs.readRunInput(runA) {
		t.Fatalf("second execution: exit %d executed %v", code, second.executed)
	}
	if total := len(first.executed) + len(second.executed); total != 1 {
		t.Fatalf("executed %d times, want once", total)
	}
}

// The same on the GCP job path when the claim stays unreadable past the
// deadline: the state is unknown, so the job executes nothing and exits 1.
func TestJobClaimUnreadablePastTheDeadlineIsNotExecuted(t *testing.T) {
	p := newTestProc(t, config.ModeJob)
	p.env["SPECPLAN_RUN_ID"], p.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
	p.blobs.putErr, p.blobs.landOn, p.blobs.getFails = errors.New("connection reset"), 1, 1<<20
	if code := p.run(context.Background()); code != 1 || len(p.executed) != 0 || p.blobs.readRunInput(runA) {
		t.Fatalf("exit %d executed %v: an unreadable claim is never this job's", code, p.executed)
	}
	if p.slept != runner.ClaimDeadline {
		t.Errorf("gave up after %s, want %s", p.slept, runner.ClaimDeadline)
	}
}

// The GCP warm path (an offer pulled and acknowledged, nothing held): a
// landed-but-errored create and a claim that can't be read back the first few
// times. The instance retries, finds its own claim, and executes the run; the
// job started for the same run finds it taken. Exactly once.
func TestWarmUnheldClaimSettledByRetriesIsExecutedOnce(t *testing.T) {
	warm := newTestProc(t, config.ModeWarm)
	warm.blobs.putErr, warm.blobs.landOn, warm.blobs.getFails = errors.New("connection reset"), 1, 3
	warm.offer(runner.Offer{Workspace: ws, RunID: runA, Sent: time.Now()})
	if code := warm.runFor(10 * time.Second); code != 0 || len(warm.executed) != 1 {
		t.Fatalf("exit %d executed %v: the instance's own claim landed, so it must execute the run", code, warm.executed)
	}
	if c := warm.claimSeen[0]; c.Executor != model.ExecutorWarm || !c.Fresh {
		t.Errorf("claim %+v", c)
	}
	job := newTestProc(t, config.ModeJob)
	job.env["SPECPLAN_RUN_ID"], job.env["SPECPLAN_RUN_CLAIM"] = runA, "true"
	job.blobs = &spyBlobs{BlobStore: warm.blobs.BlobStore}
	if code := job.run(context.Background()); code != 0 || len(job.executed) != 0 || job.blobs.readRunInput(runA) {
		t.Fatalf("job: exit %d executed %v", code, job.executed)
	}
	if total := len(warm.executed) + len(job.executed); total != 1 {
		t.Fatalf("executed %d times, want once", total)
	}
}

// On the GCP warm path a claim whose state stays unknown past the deadline is
// not executed, and the instance keeps waiting, still clean.
func TestWarmUnheldClaimUnknownPastTheDeadlineKeepsWaiting(t *testing.T) {
	p := newTestProc(t, config.ModeWarm)
	p.blobs.putErr, p.blobs.landOn, p.blobs.getFails = errors.New("connection reset"), 1, 1<<20
	p.offer(runner.Offer{Workspace: ws, RunID: runA, Sent: time.Now()})
	if code := p.runFor(500 * time.Millisecond); code != 0 || len(p.executed) != 0 || p.blobs.readRunInput(runA) || p.watchdog != 0 {
		t.Fatalf("exit %d executed %v watchdog %s: an unreadable claim is never the instance's", code, p.executed, p.watchdog)
	}
	if p.slept != runner.ClaimDeadline {
		t.Errorf("gave up after %s, want %s", p.slept, runner.ClaimDeadline)
	}
}

// Local mode prints the run's chunks, never its claim.
func TestPrintChunksSkipsTheClaim(t *testing.T) {
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	for _, k := range []string{model.ChunkKey(ws, runA, 0), model.ChunkKey(ws, runA, 1)} {
		if err := blobs.Put(ctx, k, strings.NewReader(`{"kind":"progress"}`), true); err != nil {
			t.Fatal(err)
		}
	}
	if err := (&runner.Claimer{Blobs: blobs, Workspace: ws, Executor: model.ExecutorJob, Nonce: "n"}).Claim(ctx, runA); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := printChunks(ctx, blobs, ws, runA, &out); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "\n"); n != 2 || strings.Contains(out.String(), "nonce") {
		t.Errorf("printed %q", out.String())
	}
}

// An instance that fails before claiming a run pauses before it exits, so a
// platform that restarts it at once does not spin; one that served a run, even
// a failed one, or was stopped while waiting, exits without the pause.
func TestWarmPausesOnlyWhenItFailedBeforeClaiming(t *testing.T) {
	cfg := config.Runner{Common: config.Common{Host: config.HostMemory}, Workspace: ws, Mode: config.ModeWarm, RunClaim: true}

	p := newTestProc(t, config.ModeWarm)
	p.hostErr = errors.New("no host")
	if code := runWarm(context.Background(), cfg, p.process()); code != 2 {
		t.Fatalf("failed start: exit %d", code)
	}
	if len(p.pauses) != 1 || p.pauses[0] != failedStartPause {
		t.Errorf("failed start: pauses %v, want one of %s", p.pauses, failedStartPause)
	}

	p = newTestProc(t, config.ModeWarm)
	p.runErr = errors.New("writing the status chunk: denied")
	p.offer(runner.Offer{Workspace: ws, RunID: runA, Sent: time.Now()})
	if code := runWarm(context.Background(), cfg, p.process()); code == 0 {
		t.Fatalf("failed run: exit 0")
	}
	if len(p.executed) != 1 || len(p.pauses) != 0 {
		t.Errorf("failed run: executed %v pauses %v, want one run and no pause", p.executed, p.pauses)
	}

	p = newTestProc(t, config.ModeWarm)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if code := runWarm(ctx, cfg, p.process()); code != 0 {
		t.Fatalf("stopped while waiting: exit %d", code)
	}
	if len(p.pauses) != 0 {
		t.Errorf("stopped while waiting: pauses %v", p.pauses)
	}
}
