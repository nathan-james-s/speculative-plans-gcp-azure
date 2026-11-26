package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// policyDirStates builds each directory state the policy step must handle and
// returns its path. Unreadable is a link loop, which no user, root included,
// can read; the permission case is covered separately where it can be.
func policyDirStates(t *testing.T) map[string]string {
	t.Helper()
	base := t.TempDir()
	empty := filepath.Join(base, "empty")
	must(t, os.Mkdir(empty, 0o750))
	testsOnly := filepath.Join(base, "tests-only")
	must(t, os.Mkdir(testsOnly, 0o750))
	must(t, os.WriteFile(filepath.Join(testsOnly, "plan_test.rego"), []byte("package main\n"), 0o600))
	loop := filepath.Join(base, "loop")
	must(t, os.Symlink(loop, loop))
	return map[string]string{
		"missing":          filepath.Join(base, "no-such-dir"),
		"unreadable":       loop,
		"empty":            empty,
		"only test policy": testsOnly,
	}
}

func TestPolicyDirProblem(t *testing.T) {
	for name, dir := range policyDirStates(t) {
		if err := policyDirProblem(dir); err == nil {
			t.Errorf("%s: no problem reported", name)
		}
	}
	ok := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(ok, "nested"), 0o750))
	must(t, os.WriteFile(filepath.Join(ok, "nested", "plan.rego"), []byte("package main\n"), 0o600))
	if err := policyDirProblem(ok); err != nil {
		t.Errorf("usable directory: %v", err)
	}
}

// With blocking on, a policy directory that is missing, unreadable, or empty
// fails the run before any tool runs. With blocking off the run goes on: a
// log line says the policy was skipped, and so does each unit's policy chunk.
func TestPolicyDirectoryStates(t *testing.T) {
	for name, dir := range policyDirStates(t) {
		t.Run(name+"/blocking", func(t *testing.T) {
			f := newFixture(t)
			f.cfg.PolicyDir, f.cfg.PolicyBlocking = dir, true
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusFailed || got.ExitCode == nil || *got.ExitCode != model.ExitError {
				t.Fatalf("outcome %+v, want failed", got)
			}
			f.assertStatusLast(got)
			if f.proc.count() != 0 {
				t.Fatalf("a tool ran: %v", f.tr.all())
			}
			notes := f.chunksOf(model.ChunkPlanText)
			if len(notes) != 1 || !strings.Contains(notes[0].Body, "configured to block") {
				t.Fatalf("note %+v", notes)
			}
		})
		t.Run(name+"/advisory", func(t *testing.T) {
			f := newFixture(t)
			var logs bytes.Buffer
			f.log = slog.New(slog.NewJSONHandler(&logs, nil))
			f.cfg.PolicyDir, f.cfg.PolicyBlocking = dir, false
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusSucceeded || got.PolicyResult != PolicyWarn {
				t.Fatalf("outcome %+v, want succeeded with policy warn", got)
			}
			f.assertStatusLast(got)
			ps := f.chunksOf(model.ChunkPolicy)
			if len(ps) != 1 {
				t.Fatalf("policy chunks %d, want 1", len(ps))
			}
			var rep PolicyReport
			must(t, json.Unmarshal([]byte(ps[0].Body), &rep))
			if rep.Result != PolicyWarn || len(rep.Messages) != 1 || !strings.HasPrefix(rep.Messages[0], "skipped:") {
				t.Fatalf("policy chunk %+v", rep)
			}
			if !strings.Contains(logs.String(), "plan policy skipped") {
				t.Fatalf("no log line says the policy was skipped:\n%s", logs.String())
			}
			for _, c := range f.proc.commands() {
				if strings.Contains(c.Path, "conftest") {
					t.Fatal("conftest ran on an unusable policy directory")
				}
			}
		})
	}
}

// A directory the runner may not read, where the test can make one: a
// non-root user can't list a directory with no permissions.
func TestPolicyDirectoryWithoutPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any directory; the link-loop case covers an unreadable directory")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	must(t, os.Mkdir(dir, 0o750))
	must(t, os.WriteFile(filepath.Join(dir, "plan.rego"), []byte("package main\n"), 0o600))
	must(t, os.Chmod(dir, 0))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o750) }) // #nosec G302 -- test directory
	if err := policyDirProblem(dir); !errors.Is(err, errPolicyUnreadable) {
		t.Fatalf("err = %v, want unreadable", err)
	}
	f := newFixture(t)
	f.cfg.PolicyDir, f.cfg.PolicyBlocking = dir, true
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusFailed {
		t.Fatalf("outcome %+v", got)
	}
}

// Blocking with no policy directory set at all fails too; without blocking,
// no directory means no policy, and no policy chunk.
func TestPolicyNotConfigured(t *testing.T) {
	f := newFixture(t)
	f.cfg.PolicyDir, f.cfg.PolicyBlocking = "", true
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusFailed {
		t.Fatalf("blocking without a directory: %+v", got)
	}
	f = newFixture(t)
	got, err = f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded || got.PolicyResult != "" || len(f.chunksOf(model.ChunkPolicy)) != 0 {
		t.Fatalf("no policy configured: %+v", got)
	}
}

// fakeConftest writes a stand-in for conftest that reads the plan data from
// stdin and reports, as policy warnings: its user, the names of its
// environment variables, its HOME and working directory, whether it could
// read the policy's files, and whether it could create a file in the policy
// directory, in its working directory, and in its HOME.
func fakeConftest(t *testing.T, dir string) string {
	t.Helper()
	testtools.Require(t, "sh")
	path := filepath.Join(dir, "conftest")
	script := `#!/bin/sh
policy=
while [ $# -gt 0 ]; do
  if [ "$1" = "--policy" ]; then policy=$2; fi
  shift
done
cat > /dev/null
can_write() { if ( : > "$1/planted.rego" ) 2>/dev/null; then echo yes; else echo no; fi; }
readable=no
if [ -n "$(find "$policy" -name '*.rego' -type f 2>/dev/null)" ] &&
   find "$policy" -name '*.rego' -type f -exec cat {} + >/dev/null 2>&1; then readable=yes; fi
names=$(env | cut -d= -f1 | sort | tr '\n' ' ')
printf '[{"filename":"-","namespace":"main","warnings":['
printf '{"msg":"uid=%s"},' "$(id -u)"
printf '{"msg":"env=%s"},' "$names"
printf '{"msg":"home=%s"},' "$HOME"
printf '{"msg":"cwd=%s"},' "$(pwd -P)"
printf '{"msg":"policy_readable=%s"},' "$readable"
printf '{"msg":"policy_writable=%s"},' "$(can_write "$policy")"
printf '{"msg":"cwd_writable=%s"},' "$(can_write .)"
printf '{"msg":"home_writable=%s"}' "$(can_write "$HOME")"
printf ']}]'
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil { // #nosec G306 -- a test executable
		t.Fatal(err)
	}
	return path
}

// policyWithProduction evaluates a plan policy with the production wiring
// (Production) and a real process in place of conftest, started the way
// production starts it, and returns what that process reported. The policy is
// the image's kind of directory (the runner's own files) or, with archive, a
// policy archive the runner fetches and unpacks itself.
func policyWithProduction(t *testing.T, base string, user *ToolUser, archive bool) map[string]string {
	t.Helper()
	work := filepath.Join(base, "work")
	must(t, os.Mkdir(work, 0o755)) // #nosec G301 -- the tool user must enter it
	bin := filepath.Join(base, "bin")
	must(t, os.Mkdir(bin, 0o755)) // #nosec G301 -- as above
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	s := Settings{Locations: testLocations, Timeout: time.Minute, ToolUser: user, Tools: Tools{Tofu: "/nonexistent/tofu",
		Terragrunt: "/nonexistent/terragrunt", Conftest: fakeConftest(t, bin), Gitleaks: "/nonexistent/gitleaks"}}
	if archive {
		data := goodArchive(t)
		must(t, blobs.Put(ctx, testArchiveKey, bytes.NewReader(data), true))
		s.PolicyArchive = &PolicyArchive{Key: testArchiveKey, SHA256: digest(data)}
	} else {
		// As the image holds it: the runner's own directory, readable by all.
		s.PolicyDir = filepath.Join(base, "policy")
		must(t, os.Mkdir(s.PolicyDir, 0o755))                                                           // #nosec G301 -- as above
		must(t, os.WriteFile(filepath.Join(s.PolicyDir, "plan.rego"), []byte("package main\n"), 0o644)) // #nosec G306 -- as above
	}
	cfg, deps := Production(iface.Host{Blobs: blobs, Identity: memory.NewRunnerIdentity(testRef)}, s, model.ApprovedCatalog{},
		testWS, testRunID, work, []string{"SECRET_OF_RUNNER=x", "HTTPS_PROXY=http://proxy:3128"}, nil)
	p := &pipeline{cfg: cfg, deps: deps, log: slog.New(slog.DiscardHandler), proc: deps.Proc}
	if st := p.prepare(); st != nil {
		t.Fatalf("prepare: %+v", st)
	}
	if st := p.checkPolicy(ctx); st != nil || !p.policy.on {
		t.Fatalf("the policy is not evaluated: %+v, %+v", st, p.policy)
	}
	rep, err := p.evaluatePolicy(ctx, []byte(`{"resource_changes":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{"scratch": p.scratch}
	for _, m := range rep.Messages {
		k, v, _ := strings.Cut(strings.TrimPrefix(m, "warn: "), "=")
		got[k] = v
	}
	return got
}

// assertPolicyProcess checks what every conftest process must see, whoever it
// runs as: only PATH and HOME (and what the shell sets itself), its HOME and
// working directory the runner's scratch directory, and a policy it can read.
func assertPolicyProcess(t *testing.T, got map[string]string) {
	t.Helper()
	for _, name := range strings.Fields(got["env"]) {
		switch name {
		case "PATH", "HOME", "PWD", "OLDPWD", "SHLVL", "_":
		default:
			t.Errorf("conftest saw the variable %s", name)
		}
	}
	scratch, err := filepath.EvalSymlinks(got["scratch"])
	must(t, err)
	if got["home"] != got["scratch"] || got["cwd"] != scratch {
		t.Errorf("conftest ran in %q with HOME %q, want the scratch directory %q for both", got["cwd"], got["home"], scratch)
	}
	if got["policy_readable"] != "yes" {
		t.Errorf("conftest could not read the policy: %v", got)
	}
}

// With the production wiring and a real process, conftest sees only its own
// environment and can read the policy, from a directory or an archive.
// Without a tool user (a runner that is not root) it runs as the runner's own
// user.
func TestPolicyRealProcessEnvironment(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("covered as root by TestPolicyRunsAsToolUserAsRoot")
	}
	for name, archive := range map[string]bool{"directory": false, "archive": true} {
		t.Run(name, func(t *testing.T) {
			got := policyWithProduction(t, t.TempDir(), nil, archive)
			if got["uid"] != strconv.Itoa(os.Getuid()) {
				t.Errorf("uid %s, want the runner's own %d", got["uid"], os.Getuid())
			}
			assertPolicyProcess(t, got)
		})
	}
}

// As root, as the runner image runs, conftest runs as the tool user, never as
// root: it reads plan data derived from submitted code. The tool user can
// read the policy (the image's directory, or an archive the runner unpacked)
// but can't change it, and can't write the directory it runs in or its HOME,
// so nothing there can change what the policy decides. It needs root, so it
// is skipped elsewhere; `make test-root` runs it in a root container.
func TestPolicyRunsAsToolUserAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the runner image runs the runner as root and the tools as the tool user")
	}
	for name, archive := range map[string]bool{"directory": false, "archive": true} {
		t.Run(name, func(t *testing.T) {
			base, err := os.MkdirTemp("", "specplan-root-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(base) })
			must(t, os.Chmod(base, 0o755)) // #nosec G302 -- test directory the tool user must enter
			const toolUID = 65534
			got := policyWithProduction(t, base, &ToolUser{UID: toolUID, GID: toolUID}, archive)
			if got["uid"] != strconv.Itoa(toolUID) {
				t.Fatalf("conftest ran as uid %s, want the tool user %d", got["uid"], toolUID)
			}
			assertPolicyProcess(t, got)
			for _, k := range []string{"policy_writable", "cwd_writable", "home_writable"} {
				if got[k] != "no" {
					t.Errorf("%s=%s: the tool user must not be able to write there", k, got[k])
				}
			}
		})
	}
}
