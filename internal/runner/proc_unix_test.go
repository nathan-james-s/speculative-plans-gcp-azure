//go:build unix

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// The run's time limit kills a tool and everything it started: a hung plan (as
// with state locking on the gcs backend) can't outlive the run. The tool here is
// a shell that starts a background child and waits, as Terragrunt does with
// OpenTofu and OpenTofu with its providers.
func TestTimeoutKillsToolAndItsChildren(t *testing.T) {
	sh := testtools.Require(t, "sh")
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := OSProc{}.Run(ctx, Cmd{
		Path: sh,
		Args: []string{"-c", `sleep 300 & echo $! > "$PIDFILE"; wait`},
		Env:  []string{"PATH=/usr/bin:/bin", "PIDFILE=" + pidFile},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the tool was not killed at the deadline: returned after %s", d)
	}
	data, err := os.ReadFile(pidFile) // #nosec G304 -- test temp dir
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	// The child is reparented when the shell dies, so wait for it to disappear.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the tool's child process %d survived the time limit (kill -0: %v)", pid, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Untrusted tools run as the tool user, not as the root runner: `id -u` reports
// the tool user, and a root-only file can't be read. Without a tool user, an
// untrusted process is refused outright when the runner is root. It needs root,
// as the runner image has, so it is skipped elsewhere.
func TestUntrustedToolsNeverRunAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the runner image runs the runner as root and the tools as the tool user")
	}
	sh := testtools.Require(t, "sh")
	dir, err := os.MkdirTemp("", "specplan-root-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// The directory is open to everyone, so only the file's own mode protects it.
	if err := os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- test directory
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "root-only")
	if err := os.WriteFile(secret, []byte("root-only-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	const uid = 65534
	run := func(p OSProc, script string) (ProcResult, error) {
		return p.Run(context.Background(), Cmd{
			Path: sh, Args: []string{"-c", script}, Dir: dir,
			Env: []string{"PATH=/usr/bin:/bin"}, Untrusted: true,
		})
	}
	res, err := run(OSProc{ToolUser: &ToolUser{UID: uid, GID: uid}}, "id -u")
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("id -u: %v exit %d: %s", err, res.ExitCode, res.Stderr)
	}
	if got := strings.TrimSpace(string(res.Stdout)); got != strconv.Itoa(uid) {
		t.Fatalf("the untrusted tool ran as uid %s, want %d", got, uid)
	}
	res, err = run(OSProc{ToolUser: &ToolUser{UID: uid, GID: uid}}, `cat "`+secret+`"`)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode == 0 || strings.Contains(string(res.Stdout), "root-only-content") {
		t.Fatalf("the tool user read a root-only file: exit %d, %q", res.ExitCode, res.Stdout)
	}
	if _, err := run(OSProc{}, "id -u"); err == nil {
		t.Fatal("an untrusted process ran as root with no tool user configured")
	}
}
