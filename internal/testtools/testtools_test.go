package testtools

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// recorder stands in for a test, recording a failure or a skip instead of
// stopping.
type recorder struct {
	testing.TB
	failed, skipped bool
}

func (r *recorder) Helper()               {}
func (r *recorder) Fatalf(string, ...any) { r.failed = true }
func (r *recorder) Skipf(string, ...any)  { r.skipped = true }

func TestMissingToolFailsWhenRequired(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv(RequireEnv, "1")
	r := &recorder{TB: t}
	if p := Require(r, "specplan-no-such-tool"); p != "" || !r.failed || r.skipped {
		t.Errorf("Require = %q, failed %v, skipped %v; want a failure", p, r.failed, r.skipped)
	}
}

func TestMissingToolSkipsOtherwise(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, v := range []string{"", "0", "true"} {
		t.Setenv(RequireEnv, v)
		r := &recorder{TB: t}
		if p := Require(r, "specplan-no-such-tool"); p != "" || r.failed || !r.skipped {
			t.Errorf("%s=%q: Require = %q, failed %v, skipped %v; want a skip", RequireEnv, v, p, r.failed, r.skipped)
		}
	}
}

func TestPresentToolIsReturned(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable bits")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "specplan-fake-tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755); err != nil { // #nosec G306 -- the test's own executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv(RequireEnv, "1")
	r := &recorder{TB: t}
	if p := Require(r, "specplan-fake-tool"); p != tool || r.failed || r.skipped {
		t.Errorf("Require = %q, failed %v, skipped %v; want %q", p, r.failed, r.skipped, tool)
	}
}
