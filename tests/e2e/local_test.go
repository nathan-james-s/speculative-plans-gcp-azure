// Package e2e holds the end-to-end suites. local_test.go runs user story 2
// (scenarios 1-7) and the dependency rules of user story 5 (scenario 6, FR-043)
// against the dev harness, with no cloud: the real Plan API on the memory host,
// the real `iac` CLI code path, and the real runner pipeline running the real
// OpenTofu, Terragrunt, conftest, and gitleaks on this machine. The sample is
// examples/sample-estate/local.
//
// The tests skip when a tool is missing, unless SPECPLAN_REQUIRE_TOOLS=1.
package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	stdlog "log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

const (
	sampleDir = "../../examples/sample-estate/local"
	// planted is the secret in the sample's state and credential store.
	planted = "Sampl3-Planted-Secret-7Qx9" // #nosec G101 -- a fake secret planted on purpose
	// realSubnet is live/network's output, recorded only in its state.
	realSubnet = "subnet-from-state-5e1a7c"
	// otherOutput is in network-prod's state, which payments-dev must never read.
	otherOutput = "vpc-of-network-prod-91d3"

	alice   = "entra:dev-alice" // payments-dev
	bob     = "entra:dev-bob"   // network-prod only
	mallory = "entra:dev-mallory"
)

// plantedForms are the planted secret in every form that must never leave the
// runner.
func plantedForms() []string {
	b := []byte(planted)
	return []string{
		planted,
		base64.StdEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b),
		hex.EncodeToString(b),
		url.QueryEscape(planted),
	}
}

// timedBlobs records when each blob was written.
type timedBlobs struct {
	iface.BlobStore
	mu      sync.Mutex
	written map[string]time.Time
}

func (b *timedBlobs) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	err := b.BlobStore.Put(ctx, key, r, ifAbsent)
	if err == nil {
		b.mu.Lock()
		b.written[key] = time.Now()
		b.mu.Unlock()
	}
	return err
}

func (b *timedBlobs) at(key string) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.written[key]
}

// recordingStates is the dev harness's state directory, recording every state
// the runner asks about and every state it reads.
type recordingStates struct {
	runner.DevStates
	mu    sync.Mutex
	asked []model.StateRef
	read  []model.StateRef
	given [][]byte
}

func (r *recordingStates) StateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	r.mu.Lock()
	r.asked = append(r.asked, ref)
	r.mu.Unlock()
	return r.DevStates.StateExists(ctx, ref)
}

func (r *recordingStates) Read(ctx context.Context, ref model.StateRef) ([]byte, error) {
	data, err := r.DevStates.Read(ctx, ref)
	r.mu.Lock()
	r.read = append(r.read, ref)
	if err == nil {
		r.given = append(r.given, slices.Clone(data))
	}
	r.mu.Unlock()
	return data, err
}

// givenStates are the state bytes the runner was given, which its state
// copies must still hold after OpenTofu ran (stateCopyFindings).
func (r *recordingStates) givenStates() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.given)
}

func (r *recordingStates) touched() []model.StateRef {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append(append([]model.StateRef(nil), r.asked...), r.read...)
}

func (r *recordingStates) reads() []model.StateRef {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]model.StateRef(nil), r.read...)
}

// devHarness is the Plan API on the memory host with the dev harness running its
// dispatches, and a git repository holding a copy of the sample estate.
type devHarness struct {
	t          *testing.T
	url        string // the API, or the proxy in front of it
	host       iface.Host
	blobs      *timedBlobs
	dispatcher *memory.Dispatcher
	states     *recordingStates
	stateBase  string // snapshot of the state directory before any run
	// stateLog is where the state-copy watcher in front of OpenTofu records
	// what it sees (statecopy_test.go); empty when there is none.
	stateLog string
	workRoot string
	repo     string
	apiLog   *bytes.Buffer
	logMu    *sync.Mutex

	mu         sync.Mutex
	dispatched map[string]time.Time // run ID -> when the runner started

	// cutStreams is how many event streams the proxy still cuts short.
	cutStreams    atomic.Int32
	eventRequests atomic.Int32

	// skew is added to the API's clock (nanoseconds), so a test can let the
	// API's registry cache expire without waiting.
	skew atomic.Int64
	// statePrefixes are the state keys this test's runs may touch: those of the
	// workspaces it plans in. checkInvariants fails on any other.
	statePrefixes []string
	// gate, when set (under mu), runs before each dispatched run starts.
	gate func(workspace, runID string)

	// What the harness's BeforeRemove saw of each run's directory at the end
	// of the run, just before it was removed (inspectRunDir).
	runDirMu       sync.Mutex
	runDirs        int      // run directories seen
	runDirCopies   int      // state copies in them
	runDirProblems []string // a state copy changed, or a file beside them
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// newDevHarness starts the harness. Each option may adjust the runner's dev
// harness (its settings or catalog) before any run starts.
func newDevHarness(t *testing.T, opts ...func(*runner.DevHarness)) *devHarness {
	t.Helper()
	return newDevHarnessWith(t, nil, opts...)
}

// newDevHarnessWith is newDevHarness with apiOpt, when not nil, adjusting the
// Plan API's configuration and options (trusted issuers, limits) before it
// starts.
func newDevHarnessWith(t *testing.T, apiOpt func(*config.API, *api.Options), opts ...func(*runner.DevHarness)) *devHarness {
	t.Helper()
	for _, tool := range []string{"tofu", "terragrunt", "gitleaks", "conftest", "git"} {
		testtools.Require(t, tool)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	h := &devHarness{t: t, apiLog: &bytes.Buffer{}, logMu: &sync.Mutex{}, dispatched: map[string]time.Time{},
		statePrefixes: []string{"payments-dev/"}}
	log := slog.New(slog.NewJSONHandler(lockedWriter{mu: h.logMu, w: h.apiLog}, nil))

	// The state directory is a copy, so a write to it would show, and the
	// sample in the repository can't be harmed.
	stateDir := t.TempDir()
	copyTree(t, filepath.Join(sampleDir, "state"), stateDir)
	h.states = &recordingStates{DevStates: runner.DevStates{Dir: stateDir}}
	h.stateBase = snapshot(t, stateDir)
	h.workRoot = t.TempDir()

	settings, err := runner.DevSettings(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	policy, err := filepath.Abs("../../policies/plan")
	if err != nil {
		t.Fatal(err)
	}
	settings.PolicyDir = policy
	settings.Timeout = 3 * time.Minute

	var secrets map[string]string
	readJSON(t, filepath.Join(sampleDir, "secrets.json"), &secrets)
	secretBytes := map[string][]byte{}
	for k, v := range secrets {
		secretBytes[k] = []byte(v)
	}

	var harness *runner.DevHarness
	ready := make(chan struct{})
	host, dispatcher := memory.NewHost(func(ctx context.Context, workspace, runID string) {
		<-ready
		h.mu.Lock()
		h.dispatched[runID] = time.Now()
		gate := h.gate
		h.mu.Unlock()
		if gate != nil {
			gate(workspace, runID)
		}
		harness.Run(ctx, workspace, runID)
	})
	h.blobs = &timedBlobs{BlobStore: host.Blobs, written: map[string]time.Time{}}
	host.Blobs = h.blobs
	h.host, h.dispatcher = host, dispatcher
	harness = &runner.DevHarness{
		Blobs:   host.Blobs,
		Secrets: memory.NewSecretStore(secretBytes),
		States:  h.states,
		Workspace: func(ctx context.Context, name string) (model.Workspace, error) {
			var w model.Workspace
			_, err := iface.GetJSON(ctx, host.Records, iface.KindWorkspace, name, &w)
			return w, err
		},
		Settings:     settings,
		WorkRoot:     h.workRoot,
		BeforeRemove: h.inspectRunDir,
		Log:          log,
	}
	for _, o := range opts {
		o(harness)
	}
	// OpenTofu runs through the state-copy watcher: the runner plans on a copy
	// of the state in the run's directory, which is gone when the run ends.
	if harness.WorkRoot != "" {
		h.stateLog = filepath.Join(t.TempDir(), "state-copies")
		harness.Settings.Tools.Tofu = watchStateCopies(t, harness.Settings.Tools.Tofu, harness.WorkRoot, h.stateLog, t.TempDir())
	}
	close(ready)
	// Every runner execution ends before the test's directories go.
	t.Cleanup(dispatcher.Wait)

	h.seed()
	cfg := config.API{
		Common: config.Common{Host: config.HostMemory, Profile: "minimal"},
		Limits: config.Limits{RequestsPerMinute: 10000, MaxConcurrentRuns: 50},
	}
	apiOpts := api.Options{PollInterval: 20 * time.Millisecond, MaxStream: time.Minute,
		Now: func() time.Time { return time.Now().Add(time.Duration(h.skew.Load())) }}
	if apiOpt != nil {
		apiOpt(&cfg, &apiOpts)
	}
	server, err := api.NewServer(cfg, host, log, apiOpts)
	if err != nil {
		t.Fatal(err)
	}
	apiSrv := httptest.NewServer(server.Handler())
	t.Cleanup(apiSrv.Close)

	// A proxy in front of the API that can drop event streams mid-run, the way a
	// flaky network does.
	target, _ := url.Parse(apiSrv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	proxy.ErrorLog = stdlog.New(io.Discard, "", 0) // the cuts are deliberate
	proxy.ModifyResponse = func(resp *http.Response) error {
		if strings.HasSuffix(resp.Request.URL.Path, "/events") {
			h.eventRequests.Add(1)
			if h.cutStreams.Add(-1) >= 0 {
				resp.Body = &cutAfterEvents{rc: resp.Body, left: 2}
			}
		}
		return nil
	}
	proxySrv := httptest.NewServer(proxy)
	t.Cleanup(proxySrv.Close)
	h.url = proxySrv.URL

	h.repo = h.newRepo()
	return h
}

// seed loads the sample's workspaces and assignments as cmd/planapi does.
func (h *devHarness) seed() {
	t := h.t
	var s struct {
		Workspaces  []model.Workspace  `json:"workspaces"`
		Assignments []model.Assignment `json:"assignments"`
	}
	readJSON(t, filepath.Join(sampleDir, "seed.json"), &s)
	if err := model.ValidateWorkspaces(s.Workspaces); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, w := range s.Workspaces {
		if _, err := iface.PutJSON(ctx, h.host.Records, iface.KindWorkspace, w.Name, w, iface.Precondition{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range s.Assignments {
		if err := a.Validate(); err != nil {
			t.Fatal(err)
		}
		if _, err := iface.PutJSON(ctx, h.host.Records, iface.KindAssignment, authz.AssignmentKey(a.Principal, a.Workspace), a, iface.Precondition{}); err != nil {
			t.Fatal(err)
		}
	}
}

// newRepo commits the sample's units to a new git repository.
func (h *devHarness) newRepo() string {
	t := h.t
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	for _, d := range []string{"live", "network-prod"} {
		copyTree(t, filepath.Join(sampleDir, d), filepath.Join(root, d))
	}
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "commit", "-q", "-m", "sample")
	return root
}

// edit changes a file in the repository without committing it.
func (h *devHarness) edit(rel, old, new string) {
	h.t.Helper()
	p := filepath.Join(h.repo, filepath.FromSlash(rel))
	data, err := os.ReadFile(p) // #nosec G304 -- the test's own repository
	if err != nil {
		h.t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		h.t.Fatalf("%s does not contain %q", rel, old)
	}
	h.write(rel, strings.Replace(string(data), old, new, 1))
}

func (h *devHarness) write(rel, content string) {
	h.t.Helper()
	p := filepath.Join(h.repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil { // #nosec G703 -- the test's own repository
		h.t.Fatal(err)
	}
}

// syncBuffer is safe to write from the CLI while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// cliResult is one `iac` invocation.
type cliResult struct {
	code           int
	stdout, stderr string
	both           string // stdout and stderr interleaved as written
}

func (h *devHarness) app(token string) *cli.App {
	env := map[string]string{
		"IAC_API_URL": h.url,
		"IAC_TOKEN":   token,
		"IAC_CONFIG":  filepath.Join(h.t.TempDir(), "absent.toml"),
	}
	return &cli.App{
		Getenv:     func(k string) string { return env[k] },
		RetryDelay: 50 * time.Millisecond,
	}
}

// iac runs the CLI the way `iac ARGS...` would, from the repository root.
func (h *devHarness) iac(token string, args ...string) cliResult {
	return h.iacWith(h.app(token), args...)
}

func (h *devHarness) iacWith(a *cli.App, args ...string) cliResult {
	h.t.Helper()
	var out, errOut, both syncBuffer
	a.Stdout = io.MultiWriter(&out, &both)
	a.Stderr = io.MultiWriter(&errOut, &both)
	for i, arg := range args {
		if strings.HasPrefix(arg, "live") || strings.HasPrefix(arg, "network-prod") {
			args[i] = filepath.Join(h.repo, filepath.FromSlash(arg))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	code := a.Run(ctx, args)
	r := cliResult{code: code, stdout: out.String(), stderr: errOut.String(), both: both.String()}
	if h.t.Failed() || testing.Verbose() {
		h.t.Logf("iac %s -> %d\n%s", strings.Join(args, " "), code, r.both)
	}
	return r
}

func (h *devHarness) runs() []model.Run {
	h.t.Helper()
	recs, err := h.host.Records.Query(context.Background(), iface.KindRun, "")
	if err != nil {
		h.t.Fatal(err)
	}
	var out []model.Run
	for _, rec := range recs {
		var r model.Run
		if json.Unmarshal(rec.Data, &r) == nil && r.ID != "" && r.Workspace != "" {
			out = append(out, r)
		}
	}
	return out
}

func (h *devHarness) onlyRun() model.Run {
	h.t.Helper()
	runs := h.runs()
	if len(runs) != 1 {
		h.t.Fatalf("%d runs, want 1: %+v", len(runs), runs)
	}
	return runs[0]
}

type storedChunk struct {
	model.OutputChunk
	written time.Time
}

func (h *devHarness) chunks(run model.Run) []storedChunk {
	h.t.Helper()
	ctx := context.Background()
	keys, err := h.blobs.List(ctx, model.ChunkPrefix(run.Workspace, run.ID), "")
	if err != nil {
		h.t.Fatal(err)
	}
	var out []storedChunk
	for _, k := range keys {
		if k == model.ClaimKey(run.Workspace, run.ID) {
			continue // the warm runner's claim (warm_test.go) is not output
		}
		rc, err := h.blobs.Get(ctx, k)
		if err != nil {
			h.t.Fatal(err)
		}
		var c model.OutputChunk
		err = json.NewDecoder(rc).Decode(&c)
		_ = rc.Close()
		if err != nil {
			h.t.Fatal(err)
		}
		out = append(out, storedChunk{OutputChunk: c, written: h.blobs.at(k)})
	}
	return out
}

func planText(cs []storedChunk, unit string) string {
	var b strings.Builder
	for _, c := range cs {
		if c.Kind == model.ChunkPlanText && c.Unit == unit {
			b.WriteString(c.Body)
		}
	}
	return b.String()
}

func outcomeOf(t *testing.T, cs []storedChunk) model.RunOutcome {
	t.Helper()
	if len(cs) == 0 || cs[len(cs)-1].Kind != model.ChunkStatus {
		t.Fatalf("the last chunk is not the status: %+v", cs)
	}
	var o model.RunOutcome
	if err := json.Unmarshal([]byte(cs[len(cs)-1].Body), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

// checkInvariants runs after every test: the planted secret is in no output
// chunk of any run, in no CLI output, and in no log line; no state was written;
// no state outside the test's workspaces (statePrefixes: payments-dev unless the
// test says otherwise) was touched; every run's directory is gone.
func (h *devHarness) checkInvariants(outputs ...cliResult) {
	t := h.t
	t.Helper()
	h.dispatcher.Wait()
	ctx := context.Background()
	keys, err := h.blobs.List(ctx, "ws/", "")
	if err != nil {
		t.Fatal(err)
	}
	nChunks := 0
	for _, k := range keys {
		if !strings.Contains(k, "/out/") {
			continue
		}
		nChunks++
		rc, err := h.blobs.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		_ = rc.Close()
		for _, form := range plantedForms() {
			if bytes.Contains(data, []byte(form)) {
				t.Errorf("chunk %s contains the planted secret (%s): %s", k, form, data)
			}
		}
		if bytes.Contains(data, []byte(otherOutput)) {
			t.Errorf("chunk %s contains another workspace's state: %s", k, data)
		}
	}
	if nChunks == 0 && len(h.dispatcher.Seen()) > 0 {
		t.Error("no output chunks were checked")
	}
	h.logMu.Lock()
	logText := h.apiLog.String()
	h.logMu.Unlock()
	for _, o := range outputs {
		for _, form := range plantedForms() {
			if strings.Contains(o.both, form) {
				t.Errorf("CLI output contains the planted secret (%s):\n%s", form, o.both)
			}
		}
	}
	for _, form := range plantedForms() {
		if strings.Contains(logText, form) {
			t.Errorf("the API and runner log contains the planted secret (%s)", form)
		}
	}
	if snapshot(t, h.states.Dir) != h.stateBase {
		t.Error("a run wrote to state")
	}
	// The copies OpenTofu actually planned on: unchanged, and never locked.
	if h.stateLog != "" {
		observed, problems := stateCopyFindings(h.stateLog, h.states.givenStates())
		for _, p := range problems {
			t.Errorf("a run wrote to or locked its state: %s", p)
		}
		if len(h.states.givenStates()) > 0 && observed == 0 {
			t.Error("the runner was given state, but no state copy was seen after OpenTofu ran, so a write to it could not be detected")
		}
	}
	for _, ref := range h.states.touched() {
		if !slices.ContainsFunc(h.statePrefixes, func(p string) bool { return strings.HasPrefix(ref.Key, p) }) {
			t.Errorf("a run touched state outside the workspaces it ran in (%v): %+v", h.statePrefixes, ref)
		}
	}
	// The same, read from each run's own directory as the run ended, just
	// before it was removed: the copies hold what the runner was given, with
	// nothing beside them, after every tool of the run has finished.
	dirs, copies, problems := h.runDirFindings()
	for _, p := range problems {
		t.Errorf("at the end of a run, its directory showed a write to state: %s", p)
	}
	if len(h.states.givenStates()) > 0 && copies == 0 {
		t.Errorf("the runner was given state, but none of the %d run directories held a state copy at the end of its run", dirs)
	}
	entries, err := os.ReadDir(h.workRoot)
	if err != nil || len(entries) != 0 {
		t.Errorf("run directories left behind: %v %v", entries, err)
	}
}

// inspectRunDir is the dev harness's BeforeRemove: it reads the state copies
// in a run's directory (<run directory>/state/unit-NNNN.tfstate) once the run
// is over and before the directory is removed. Each must be byte for byte a
// state the runner was given, and nothing else may be beside them: a backup,
// a lock file, or any other file is a write.
func (h *devHarness) inspectRunDir(runID, dir string) {
	given := h.states.givenStates()
	var problems []string
	copies := 0
	entries, err := os.ReadDir(filepath.Join(dir, "state"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		problems = append(problems, fmt.Sprintf("run %s: reading its state copies: %v", runID, err))
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "unit-") || !strings.HasSuffix(name, ".tfstate") {
			problems = append(problems, fmt.Sprintf("run %s: %s is beside the state copies", runID, name))
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "state", name)) // #nosec G304 -- the run's own directory
		if err != nil {
			problems = append(problems, fmt.Sprintf("run %s: %v", runID, err))
			continue
		}
		copies++
		if !slices.ContainsFunc(given, func(g []byte) bool { return bytes.Equal(g, data) }) {
			problems = append(problems, fmt.Sprintf("run %s: state copy %s is not a state the runner was given (%d bytes)", runID, name, len(data)))
		}
	}
	h.runDirMu.Lock()
	defer h.runDirMu.Unlock()
	h.runDirs++
	h.runDirCopies += copies
	h.runDirProblems = append(h.runDirProblems, problems...)
}

func (h *devHarness) runDirFindings() (dirs, copies int, problems []string) {
	h.runDirMu.Lock()
	defer h.runDirMu.Unlock()
	return h.runDirs, h.runDirCopies, slices.Clone(h.runDirProblems)
}

// Scenario 1: progress streams while the run is in progress, the redacted plan
// follows, and the exit status tells "no changes", "changes", and "error"
// apart. Scenario 2: the plan touches the resource whose state holds the
// planted secret, and the secret appears nowhere.
func TestLocalPlanStreamsProgressAndRedactedResult(t *testing.T) {
	h := newDevHarness(t)
	h.edit("live/app/main.tf", `default = "orders"`, `default = "orders-v2"`)

	changes := h.iac(alice, "plan", "live/app")
	if changes.code != cli.ExitChanges {
		t.Fatalf("exit %d, want %d (changes)", changes.code, cli.ExitChanges)
	}
	run := h.onlyRun()
	if run.Status != model.StatusSucceeded || run.Workspace != "payments-dev" {
		t.Fatalf("run %+v", run)
	}
	cs := h.chunks(run)

	// The plan: the in-place update of the resource holding the secret, with the
	// secret masked, and the destroy of the resource holding its base64 copy.
	text := planText(cs, "live/app")
	for _, want := range []string{"terraform_data.db will be updated in-place", `name = "orders-v2"`,
		"terraform_data.legacy will be destroyed", "(sensitive value)"} {
		if !strings.Contains(text, want) {
			t.Errorf("plan text lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(changes.stdout, "=== plan: live/app ===") || !strings.Contains(changes.stdout, "terraform_data.db will be updated in-place") {
		t.Errorf("the CLI did not print the plan:\n%s", changes.stdout)
	}

	// Progress: phase and addresses only, starting within seconds of the run
	// and before the plan text, ending with the unit's exit code.
	dispatched := h.dispatched[run.ID]
	var firstProgress, firstText, status time.Time
	var last runner.Progress
	for _, c := range cs {
		switch c.Kind {
		case model.ChunkProgress:
			if firstProgress.IsZero() {
				firstProgress = c.written
			}
			var raw map[string]any
			if err := json.Unmarshal([]byte(c.Body), &raw); err != nil {
				t.Fatal(err)
			}
			for k := range raw {
				if !slices.Contains([]string{"phase", "address", "action", "count", "counts", "exit_code"}, k) {
					t.Errorf("progress carries %q: %s", k, c.Body)
				}
			}
			if strings.Contains(c.Body, "orders") {
				t.Errorf("progress carries a value: %s", c.Body)
			}
			if err := json.Unmarshal([]byte(c.Body), &last); err != nil {
				t.Fatal(err)
			}
		case model.ChunkPlanText:
			if firstText.IsZero() {
				firstText = c.written
			}
		case model.ChunkStatus:
			status = c.written
		}
	}
	if firstProgress.IsZero() || dispatched.IsZero() || firstText.IsZero() {
		t.Fatalf("missing progress or plan text: %+v", cs)
	}
	if d := firstProgress.Sub(dispatched); d > 30*time.Second {
		t.Errorf("first progress %s after the run started", d)
	}
	if !firstProgress.Before(firstText) || !firstText.Before(status) || status.Sub(firstProgress) <= 0 {
		t.Errorf("progress did not stream before the result: progress %v, text %v, status %v", firstProgress, firstText, status)
	}
	if last.Phase != runner.PhaseDone || last.ExitCode == nil || *last.ExitCode != model.ExitChanges {
		t.Errorf("last progress %+v", last)
	}
	if i, j := strings.Index(changes.both, "[live/app] starting"), strings.Index(changes.both, "=== plan: live/app ==="); i < 0 || j < 0 || i > j {
		t.Errorf("the CLI did not show progress before the plan:\n%s", changes.both)
	}

	// No changes: live/network matches its state.
	none := h.iac(alice, "plan", "live/network")
	if none.code != cli.ExitNoChanges {
		t.Errorf("unchanged unit: exit %d, want %d", none.code, cli.ExitNoChanges)
	}

	// Error: a unit whose plan fails.
	h.write("live/broken/main.tf", `terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/broken"
  }
}
variable "needed" { type = string }
resource "terraform_data" "x" { input = var.needed }
`)
	broken := h.iac(alice, "plan", "live/broken")
	if broken.code != cli.ExitError {
		t.Errorf("failing unit: exit %d, want %d", broken.code, cli.ExitError)
	}
	if !strings.Contains(broken.both, "needed") {
		t.Errorf("the error does not reach the caller:\n%s", broken.both)
	}
	h.checkInvariants(changes, none, broken)
}

// Scenario 3: the event stream drops twice while the plan runs; the CLI
// reattaches, and its output has nothing missing or repeated. A later `iac
// attach` replays exactly the same output.
func TestLocalReattachAfterDroppedStream(t *testing.T) {
	h := newDevHarness(t)
	h.edit("live/app/main.tf", `default = "orders"`, `default = "orders-v2"`)
	h.cutStreams.Store(2)

	cut := h.iac(alice, "plan", "live/app")
	if cut.code != cli.ExitChanges {
		t.Fatalf("exit %d", cut.code)
	}
	if n := h.eventRequests.Load(); n < 3 {
		t.Fatalf("the stream was opened %d times; the cuts did not happen", n)
	}
	run := h.onlyRun()
	h.cutStreams.Store(0)
	again := h.iac(alice, "attach", run.ID)
	if again.code != cli.ExitChanges {
		t.Fatalf("attach: exit %d", again.code)
	}
	if cut.stdout != again.stdout {
		t.Errorf("output after reconnecting differs from a full replay:\n--- reconnected\n%s\n--- replay\n%s", cut.stdout, again.stdout)
	}
	if got, want := progressLines(cut.stderr), progressLines(again.stderr); !slices.Equal(got, want) {
		t.Errorf("progress after reconnecting differs from a full replay:\n%v\n%v", got, want)
	}
	if n := strings.Count(cut.stdout, "terraform_data.db will be updated in-place"); n != 1 {
		t.Errorf("the change is shown %d times", n)
	}
	var want []string
	for _, c := range h.chunks(run) {
		if c.Kind == model.ChunkProgress {
			want = append(want, c.Body)
		}
	}
	if got := progressLines(cut.stderr); len(got) != len(want) {
		t.Errorf("%d progress lines shown, %d written:\n%v", len(got), len(want), got)
	}
	h.checkInvariants(cut, again)
}

func progressLines(stderr string) []string {
	var out []string
	for _, l := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(l, "[") {
			out = append(out, l)
		}
	}
	return out
}

// cutAfterEvents ends a response body with an error after a number of complete
// events, as a dropped connection does.
type cutAfterEvents struct {
	rc   io.ReadCloser
	left int
	done bool
}

func (c *cutAfterEvents) Read(p []byte) (int, error) {
	if c.done {
		return 0, io.ErrUnexpectedEOF
	}
	n, err := c.rc.Read(p)
	data := p[:n]
	for i := 0; i+1 < len(data); i++ {
		if data[i] == '\n' && data[i+1] == '\n' {
			c.left--
			if c.left == 0 {
				c.done = true
				return i + 2, nil
			}
		}
	}
	return n, err
}

func (c *cutAfterEvents) Close() error { return c.rc.Close() }

// Scenario 4: planning every unit under a directory gives one result, and the
// same-workspace dependency of live/api resolves from live/network's real state
// (FR-043). Terragrunt units and the plain root live/new are planned in one
// run.
func TestLocalPlanAllUnits(t *testing.T) {
	h := newDevHarness(t)
	all := h.iac(alice, "plan", "--all", "live")
	if all.code != cli.ExitChanges {
		t.Fatalf("exit %d", all.code)
	}
	run := h.onlyRun()
	wantUnits := []string{"live/api", "live/app", "live/network", "live/new"}
	if units := slices.Sorted(slices.Values(run.Units)); !slices.Equal(units, wantUnits) {
		t.Errorf("run units %v, want %v", run.Units, wantUnits)
	}
	cs := h.chunks(run)
	done := map[string]int{}
	for _, c := range cs {
		var p runner.Progress
		if c.Kind == model.ChunkProgress && json.Unmarshal([]byte(c.Body), &p) == nil && p.Phase == runner.PhaseDone && p.ExitCode != nil {
			done[c.Unit] = *p.ExitCode
		}
	}
	want := map[string]int{"live/api": 2, "live/app": 2, "live/network": 0, "live/new": 2}
	for u, code := range want {
		if got, ok := done[u]; !ok || got != code {
			t.Errorf("unit %s: exit %d (reported %v), want %d", u, got, ok, code)
		}
		if !strings.Contains(all.stdout, "=== plan: "+u+" ===") {
			t.Errorf("the result lacks unit %s", u)
		}
	}
	if o := outcomeOf(t, cs); o.ExitCode == nil || *o.ExitCode != model.ExitChanges {
		t.Errorf("combined outcome %+v", o)
	}
	api := planText(cs, "live/api")
	if !strings.Contains(api, realSubnet) || strings.Contains(api, "mock-subnet") {
		t.Errorf("live/api did not use live/network's real output:\n%s", api)
	}
	h.checkInvariants(all)
}

// Scenario 5: a developer with no assignment to the workspace is refused, and
// nothing runs.
func TestLocalUnassignedDeveloperIsRefused(t *testing.T) {
	h := newDevHarness(t)
	var outs []cliResult
	for _, tc := range []struct {
		token string
		args  []string
		want  int
		// uploads: the CLI announces and uploads the bundle before the API
		// refuses the run (bob, assigned elsewhere, naming the workspace).
		uploads bool
	}{
		// With no workspace named, the CLI finds the caller holds no workspace
		// and stops before sending anything: an authorization failure (4), as
		// with --workspace.
		{mallory, []string{"plan", "live/app"}, cli.ExitAuth, false},
		{mallory, []string{"plan", "--workspace", "payments-dev", "live/app"}, cli.ExitAuth, false},
		// Assigned to another workspace only.
		{bob, []string{"plan", "--workspace", "payments-dev", "live/app"}, cli.ExitAuth, true},
		// The same with no workspace named: the unit's state belongs to a
		// workspace bob is not assigned to, so the CLI must not fall back to
		// his only workspace and start a run there for the runner to deny.
		// Nothing is uploaded.
		{bob, []string{"plan", "live/app"}, cli.ExitAuth, false},
	} {
		bundles, blobs, runs := h.recordCount(iface.KindBundle), h.blobCount(""), len(h.runs())
		r := h.iac(tc.token, tc.args...)
		outs = append(outs, r)
		if r.code != tc.want {
			t.Errorf("%s %v: exit %d, want %d", tc.token, tc.args, r.code, tc.want)
		}
		if !strings.Contains(r.stderr, "not assigned") && !strings.Contains(r.stderr, "no assignment") {
			t.Errorf("the refusal does not say why:\n%s", r.stderr)
		}
		if tc.uploads {
			continue
		}
		if n := h.recordCount(iface.KindBundle); n != bundles {
			t.Errorf("%s %v: bundle records grew from %d to %d", tc.token, tc.args, bundles, n)
		}
		if n := h.blobCount(""); n != blobs {
			t.Errorf("%s %v: blobs grew from %d to %d", tc.token, tc.args, blobs, n)
		}
		if n := len(h.runs()); n != runs {
			t.Errorf("%s %v: %d run records created", tc.token, tc.args, n-runs)
		}
	}
	if n := len(h.dispatcher.Seen()); n != 0 {
		t.Errorf("%d runs dispatched for callers with no assignment", n)
	}
	// The API may record the refused request; it never starts.
	for _, run := range h.runs() {
		if run.Status != model.StatusRejected {
			t.Errorf("run %+v", run)
		}
	}
	if n := len(h.states.touched()); n != 0 {
		t.Errorf("state was checked %d times", n)
	}
	h.checkInvariants(outs...)
}

// Scenario 6: a unit with no state plans as all-new, and no state is created.
func TestLocalUnitWithoutStatePlansAllNew(t *testing.T) {
	h := newDevHarness(t)
	r := h.iac(alice, "plan", "live/new")
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d", r.code)
	}
	run := h.onlyRun()
	cs := h.chunks(run)
	text := planText(cs, "live/new")
	if !strings.Contains(text, "terraform_data.queue will be created") ||
		strings.Contains(text, "destroyed") || strings.Contains(text, "updated") {
		t.Errorf("not an all-new plan:\n%s", text)
	}
	for _, c := range cs {
		if c.Kind == model.ChunkSummary {
			var s model.StructuredSummary
			if err := json.Unmarshal([]byte(c.Body), &s); err != nil {
				t.Fatal(err)
			}
			if s.Counts.Add != 1 || s.Counts.Change != 0 || s.Counts.Destroy != 0 {
				t.Errorf("summary counts %+v", s.Counts)
			}
		}
	}
	// It was asked whether state exists, never read, and nothing was created:
	// checkInvariants compares the whole state directory and requires the run's
	// directory, with its in-run state, to be gone.
	for _, ref := range h.states.reads() {
		if ref.Key == "payments-dev/new" {
			t.Error("the runner read state for a unit with none")
		}
	}
	if _, err := os.Stat(filepath.Join(h.states.Dir, "gcs", "specplan-sample-state", "payments-dev", "new")); err == nil {
		t.Error("state was created for the unit")
	}
	h.checkInvariants(r)
}

// Scenario 7: a fast plan skips live refresh and says so.
func TestLocalFastPlanSkipsRefresh(t *testing.T) {
	h := newDevHarness(t)
	full := h.iac(alice, "plan", "live/app")
	fast := h.iac(alice, "plan", "--fast", "live/app")
	if full.code != cli.ExitChanges || fast.code != cli.ExitChanges {
		t.Fatalf("exit %d and %d", full.code, fast.code)
	}
	runs := h.runs()
	if len(runs) != 2 {
		t.Fatalf("%d runs", len(runs))
	}
	refreshed := map[bool]bool{}
	for _, run := range runs {
		cs := h.chunks(run)
		hasNote := strings.Contains(planText(cs, "live/app"), runner.FastPlanNote)
		if hasNote != run.Fast {
			t.Errorf("run fast=%v: note present %v", run.Fast, hasNote)
		}
		for _, c := range cs {
			var p runner.Progress
			if c.Kind == model.ChunkProgress && json.Unmarshal([]byte(c.Body), &p) == nil && p.Phase == runner.PhaseRefresh {
				refreshed[run.Fast] = true
			}
		}
	}
	if !refreshed[false] || refreshed[true] {
		t.Errorf("refresh progress: full plan %v, fast plan %v", refreshed[false], refreshed[true])
	}
	if !strings.Contains(fast.stdout, "live refresh was skipped") || strings.Contains(full.stdout, "live refresh was skipped") {
		t.Errorf("only the fast plan must say refresh was skipped:\n%s", fast.stdout)
	}
	h.checkInvariants(full, fast)
}

// allowAll is a caller that skips the CLI's local source check, as one calling
// the API directly would.
type allowAll struct{}

func (allowAll) Check(string, model.ApprovedCatalog, sourcecheck.Options) (sourcecheck.Result, error) {
	return sourcecheck.Result{}, nil
}

// User story 5, scenario 6: a dependency on another workspace's unit without
// stand-in outputs is rejected with a message saying how to add them, by the
// CLI and, for a caller that skips the CLI, by the runner, before anything reads
// the other workspace's state. With stand-in outputs it plans on them.
func TestLocalCrossWorkspaceDependency(t *testing.T) {
	h := newDevHarness(t)
	h.edit("live/api/terragrunt.hcl", "remote_state {", `dependency "core" {
  config_path = "../../network-prod/core"
}

remote_state {`)
	h.edit("live/api/terragrunt.hcl", "subnet_id = dependency.network.outputs.subnet_id",
		"subnet_id = \"${dependency.network.outputs.subnet_id}/${dependency.core.outputs.vpc_id}\"")

	local := h.iac(alice, "plan", "live/api")
	if local.code != cli.ExitDenied || !strings.Contains(local.stderr, "add mock outputs") {
		t.Errorf("the CLI's check: exit %d\n%s", local.code, local.both)
	}
	if n := len(h.dispatcher.Seen()); n != 0 {
		t.Fatalf("%d runs dispatched after the local check failed", n)
	}

	bypass := h.app(alice)
	bypass.Checker = allowAll{}
	remote := h.iacWith(bypass, "plan", "--workspace", "payments-dev", "live/api")
	if remote.code != cli.ExitDenied {
		t.Errorf("runner: exit %d, want %d", remote.code, cli.ExitDenied)
	}
	run := h.onlyRun()
	o := outcomeOf(t, h.chunks(run))
	if o.Status != model.StatusDenied || o.Denial == nil || o.Denial.Check != "location_rule" ||
		!strings.Contains(o.Denial.Message, "add mock outputs") || !strings.Contains(o.Denial.Message, "network-prod/core") {
		t.Errorf("runner outcome %+v", o)
	}
	if !strings.Contains(remote.both, "add mock outputs") {
		t.Errorf("the denial does not reach the caller:\n%s", remote.both)
	}

	// With mock outputs for the other workspace's unit only, the CLI can't
	// object (live/network is in the workspace), but the runner refuses: no
	// dependency outputs are read when one target is outside the workspace,
	// since Terragrunt can't read one dependency and not another, so the
	// same-workspace dependency needs stand-ins too.
	h.edit("live/api/terragrunt.hcl", `config_path = "../../network-prod/core"`, `config_path = "../../network-prod/core"
  mock_outputs = { vpc_id = "mock-vpc" }
  mock_outputs_allowed_terraform_commands = ["plan"]`)
	coreOnly := h.iac(alice, "plan", "live/api")
	if coreOnly.code != cli.ExitDenied || !strings.Contains(coreOnly.both, "add mock outputs") || !strings.Contains(coreOnly.both, "live/network") {
		t.Errorf("one dependency mocked: exit %d\n%s", coreOnly.code, coreOnly.both)
	}

	// With mock outputs on both, the plan runs on them.
	h.edit("live/api/terragrunt.hcl", `config_path = "../network"`, `config_path = "../network"
  mock_outputs = { subnet_id = "mock-subnet" }
  mock_outputs_allowed_terraform_commands = ["plan"]`)
	mocked := h.iac(alice, "plan", "live/api")
	if mocked.code != cli.ExitChanges {
		t.Fatalf("with mocks: exit %d", mocked.code)
	}
	if !strings.Contains(mocked.stdout, "mock-subnet/mock-vpc") || strings.Contains(mocked.stdout, realSubnet) {
		t.Errorf("want both mocks:\n%s", mocked.stdout)
	}
	h.checkInvariants(local, remote, coreOnly, mocked)
}

func readJSON(t *testing.T, path string, out any) {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- a fixture in the repository
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o750)
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- a fixture in the repository
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600) // #nosec G703 -- the test's temp dir
	})
	if err != nil {
		t.Fatal(err)
	}
}

func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			fmt.Fprintf(&b, "dir %s\n", p)
			return nil
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- the test's temp dir
		fmt.Fprintf(&b, "file %s\n%s\n", p, data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed arguments
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
