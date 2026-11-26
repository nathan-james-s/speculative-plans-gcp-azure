package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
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
