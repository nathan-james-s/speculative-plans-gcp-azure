package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// assertScannerCmd checks one scanner process: it runs as the tool user
// (Untrusted), in its own scratch directory, with only PATH and a HOME inside
// that directory, and nothing of the runner's own environment.
func assertScannerCmd(t *testing.T, c Cmd) {
	t.Helper()
	if !c.Untrusted {
		t.Errorf("the scanner does not run as the tool user: %+v", c)
	}
	if len(c.Env) != 2 || c.Env[0] != "PATH=/usr/bin:/bin" || c.Env[1] != "HOME="+filepath.Join(c.Dir, "home") {
		t.Errorf("scanner environment %v, want only PATH and its own HOME", c.Env)
	}
	if !strings.Contains(filepath.Base(c.Dir), "gitleaks-") {
		t.Errorf("scanner working directory %q is not its scratch directory", c.Dir)
	}
}

// A run stopped before the source check (here, by a missing bundle) still
// has its denial message scanned, and the scanner is the only process that
// starts: through the runner's tool process runner, as the tool user, in a
// scratch directory handed to that user first. No source check runs and no
// tool that evaluates code starts.
func TestOnlyTheScannerRunsBeforeTheSourceCheck(t *testing.T) {
	f := newFixture(t)
	f.noBundle = true
	f.chown = func(dir string) error {
		f.tr.add("chown:" + dir)
		return nil
	}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Denial == nil || got.Denial.Check != "bundle_validation" {
		t.Fatalf("outcome %+v", got)
	}
	events := f.tr.all()
	if slices.Contains(events, "sourcecheck") {
		t.Fatal("the source check ran for a run without a bundle")
	}
	if n := f.proc.count(); n != 0 {
		t.Fatalf("%d tool processes ran: %v", n, events)
	}
	scans := f.proc.scans()
	if len(scans) == 0 {
		t.Fatalf("the denial message was not scanned through the tool runner: %v", events)
	}
	for _, c := range scans {
		assertScannerCmd(t, c)
		handed := slices.Index(events, "chown:"+c.Dir)
		if handed < 0 || handed > slices.Index(events, "proc:gitleaks:dir") {
			t.Errorf("the scratch directory %s was not handed to the tool user before the scan: %v", c.Dir, events)
		}
	}
}

// In a full run every scan (output and messages) goes through the tool
// runner the same way.
func TestEveryScanRunsAsTheToolUser(t *testing.T) {
	f := newFixture(t)
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	scans := f.proc.scans()
	if len(scans) == 0 {
		t.Fatal("the output was not scanned through the tool runner")
	}
	for _, c := range scans {
		assertScannerCmd(t, c)
	}
}

// recordingProc records each process the runner starts, with its result.
type recordingProc struct {
	inner ProcRunner
	mu    sync.Mutex
	cmds  []Cmd
	outs  []ProcResult
}

func (r *recordingProc) Run(ctx context.Context, c Cmd) (ProcResult, error) {
	res, err := r.inner.Run(ctx, c)
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	r.outs = append(r.outs, res)
	r.mu.Unlock()
	return res, err
}

// fakeGitleaks writes a stand-in scanner that reports its user and
// environment on stdout and an empty report where it is told to.
func fakeGitleaks(t *testing.T, dir string) string {
	t.Helper()
	testtools.Require(t, "sh")
	path := filepath.Join(dir, "gitleaks")
	script := `#!/bin/sh
report=
while [ $# -gt 0 ]; do
  if [ "$1" = "--report-path" ]; then report=$2; fi
  shift
done
echo "uid=$(id -u)"
env
printf '[]' > "$report"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil { // #nosec G306 -- a test executable
		t.Fatal(err)
	}
	return path
}

// scanWithProduction runs a run that stops at a missing bundle with the
// production wiring (Production), so its denial message is scanned by a real
// process started the way production starts it, and returns what that
// process reported.
func scanWithProduction(t *testing.T, base string, user *ToolUser) (uid string, env map[string]string) {
	t.Helper()
	work := filepath.Join(base, "work")
	must(t, os.Mkdir(work, 0o755)) // #nosec G301 -- the tool user must enter it
	bin := filepath.Join(base, "bin")
	must(t, os.Mkdir(bin, 0o755)) // #nosec G301 -- as above
	gl := fakeGitleaks(t, bin)
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: model.RunPlan, Scope: "app",
		HasBundle: true, CallerType: model.CallerDeveloper})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	s := Settings{Locations: testLocations, Timeout: time.Minute, ToolUser: user, Tools: Tools{Tofu: "/nonexistent/tofu",
		Terragrunt: "/nonexistent/terragrunt", Conftest: "/nonexistent/conftest", Gitleaks: gl}}
	cfg, deps := Production(iface.Host{Blobs: blobs, Identity: memory.NewRunnerIdentity(testRef)}, s, model.ApprovedCatalog{},
		testWS, testRunID, work, []string{"SECRET_OF_RUNNER=x", "HTTPS_PROXY=http://proxy:3128"}, nil)
	rec := &recordingProc{inner: deps.Proc}
	deps.Proc = rec
	got, err := Run(ctx, cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Denial == nil || got.Denial.Message == withheldText {
		t.Fatalf("outcome %+v: the scan did not complete", got)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.cmds) == 0 {
		t.Fatal("the scanner did not run through the tool runner")
	}
	env = map[string]string{}
	for i, c := range rec.cmds {
		if c.Path != gl {
			t.Fatalf("process %d is not the scanner: %s", i, c.Path)
		}
		for _, line := range strings.Split(string(rec.outs[i].Stdout), "\n") {
			if v, ok := strings.CutPrefix(line, "uid="); ok {
				uid = v
			} else if k, v, ok := strings.Cut(line, "="); ok {
				env[k] = v
			}
		}
	}
	return uid, env
}

// assertScannerEnv checks the environment the real scanner process saw: PATH,
// its own HOME, and what the shell adds itself; nothing of the runner's.
func assertScannerEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for k, v := range env {
		switch k {
		case "PATH":
			if v != "/usr/bin:/bin" {
				t.Errorf("PATH=%s", v)
			}
		case "HOME":
			if !strings.Contains(v, "gitleaks-") {
				t.Errorf("HOME=%s is not the scan's own", v)
			}
		case "PWD", "OLDPWD", "SHLVL", "_":
			// Set by the shell itself.
		default:
			t.Errorf("the scanner saw %s=%s", k, v)
		}
	}
	if env["HOME"] == "" {
		t.Error("the scanner had no HOME")
	}
}

// With the production wiring and a real process, the scanner sees only its
// own environment. Without a tool user (a runner that is not root) it runs
// as the runner's own user.
func TestScannerRealProcessEnvironment(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("covered as root by TestScannerRunsAsToolUserAsRoot")
	}
	uid, env := scanWithProduction(t, t.TempDir(), nil)
	if uid != strconv.Itoa(os.Getuid()) {
		t.Errorf("uid %s, want the runner's own %d", uid, os.Getuid())
	}
	assertScannerEnv(t, env)
}

// As root, as the runner image runs, the scanner runs as the tool user, never
// as root. It needs root, so it is skipped elsewhere; `make test-root`, which
// CI calls, runs it in a root container with the other root-only tests
// (TestMakeTestRootRunsEveryRootOnlyTest keeps that target's list complete).
func TestScannerRunsAsToolUserAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the runner image runs the runner as root and the tools as the tool user")
	}
	base, err := os.MkdirTemp("", "specplan-root-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	must(t, os.Chmod(base, 0o755)) // #nosec G302 -- test directory the tool user must enter
	const toolUID = 65534
	uid, env := scanWithProduction(t, base, &ToolUser{UID: toolUID, GID: toolUID})
	if uid != strconv.Itoa(toolUID) {
		t.Fatalf("the scanner ran as uid %s, want the tool user %d", uid, toolUID)
	}
	assertScannerEnv(t, env)
}
