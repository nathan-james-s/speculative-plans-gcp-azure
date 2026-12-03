package e2e

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The runner never plans on the state the harness holds: it writes a copy of
// each unit's state to <run directory>/state/unit-NNNN.tfstate, points the
// unit at it with a local backend, and removes the run directory when the run
// ends. A write to state, or a lock, would land on that copy, gone before any
// check after the run could see it.
//
// So the dev harness runs OpenTofu through a watcher (watchStateCopies): a
// script in front of the real binary that, while OpenTofu runs, records any
// lock file beside a state copy, and once it exits copies every state copy as
// OpenTofu left it. checkInvariants then requires that every state copy is
// byte for byte a state the runner was given, that nothing else was written
// beside them, that no lock file appeared, and, when any state was given, that
// the watcher saw it (stateCopyFindings).
//
// The harness also reads each run's copies once the run is over, just before
// its directory is removed (runner.DevHarness.BeforeRemove, inspectRunDir in
// local_test.go), after every tool of the run has finished. The watcher is
// still needed for a lock, which is held only while OpenTofu runs.

// watchStateCopies writes the watcher for realTofu into dir and returns its
// path. workRoot is where the runs' directories are made; what the watcher
// sees goes to logDir.
func watchStateCopies(t *testing.T, realTofu, workRoot, logDir, dir string) string {
	t.Helper()
	for _, p := range []string{realTofu, workRoot, logDir} {
		if strings.ContainsAny(p, "'\n") {
			t.Fatalf("path %q can't be quoted for the state-copy watcher", p)
		}
	}
	if err := os.MkdirAll(logDir, 0o750); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { return "'" + s + "'" }
	script := `#!/bin/sh
# Written by tests/e2e (statecopy_test.go): runs OpenTofu, watches the runs'
# state copies for a lock file while it runs, and keeps a copy of each as
# OpenTofu left it.
` + q(realTofu) + ` "$@" &
pid=$!
PATH=/usr/bin:/bin:$PATH
states=` + q(workRoot) + `
log=` + q(logDir) + `
while kill -0 "$pid" 2>/dev/null; do
  for f in "$states"/run-*/state/.[!.]* "$states"/run-*/state/*; do
    case "$f" in
      *lock*) [ -e "$f" ] && printf '%s\n' "$f" >> "$log/locks" ;;
    esac
  done
  sleep 0.05
done
wait "$pid"
code=$?
seen=$(mktemp -d "$log/seen.XXXXXX") || exit "$code"
n=0
for f in "$states"/run-*/state/.[!.]* "$states"/run-*/state/*; do
  [ -f "$f" ] || continue
  n=$((n + 1))
  cp "$f" "$seen/$n.$(basename "$f")"
done
exit "$code"
`
	p := filepath.Join(dir, "tofu-watch-state")
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil { // #nosec G306 -- the test's own script
		t.Fatal(err)
	}
	return p
}

// stateCopyFindings checks what the watcher saw in logDir against the states
// the runner was given. observed is how many state copies it saw; problems are
// any lock file, any state copy whose bytes are not a state the runner was
// given, and any other file beside the copies.
//
// Runs go on at once in one work root, and the watcher of one run's OpenTofu
// copies every run's state directory: it can catch another run's copy while
// the runner is still writing it. A copy that is a strict beginning of a state
// the runner was given (empty, or cut short) is that, not a write.
func stateCopyFindings(logDir string, given [][]byte) (observed int, problems []string) {
	if data, err := os.ReadFile(filepath.Join(logDir, "locks")); err == nil && len(strings.TrimSpace(string(data))) > 0 { // #nosec G304 -- the test's own log
		locks := slices.Compact(strings.Fields(string(data)))
		problems = append(problems, fmt.Sprintf("a lock file appeared beside a state copy while OpenTofu ran: %v", locks))
	}
	dirs, _ := filepath.Glob(filepath.Join(logDir, "seen.*"))
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for _, e := range entries {
			name := e.Name()[strings.Index(e.Name(), ".")+1:]
			if !strings.HasPrefix(name, "unit-") || !strings.HasSuffix(name, ".tfstate") {
				problems = append(problems, fmt.Sprintf("OpenTofu left %s beside the state copies", name))
				continue
			}
			data, err := os.ReadFile(filepath.Join(d, e.Name())) // #nosec G304 -- the test's own log
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			switch {
			case slices.ContainsFunc(given, func(g []byte) bool { return bytes.Equal(g, data) }):
				observed++
			case slices.ContainsFunc(given, func(g []byte) bool { return len(data) < len(g) && bytes.HasPrefix(g, data) }):
				// Caught while the runner wrote it.
			default:
				observed++
				problems = append(problems, fmt.Sprintf("state copy %s is not a state the runner was given: it was written (%d bytes)", name, len(data)))
			}
		}
	}
	slices.Sort(problems)
	return observed, slices.Compact(problems)
}

// The watcher reports a state copy OpenTofu changed, a file it wrote beside
// one, and a lock it held while running; a run that only read its copy has
// none of those. The "OpenTofu" here is a script that does each in turn.
func TestStateCopyWatcher(t *testing.T) {
	testShell(t)
	original := []byte(`{"version":4,"serial":1}`)
	given := [][]byte{original}
	for _, tc := range []struct {
		name, fake string
		want       []string // fragments of the problems, in order; none for a clean run
	}{
		{"a read-only run", `cat "$STATE" > /dev/null`, nil},
		{"a state write", `printf '{"version":4,"serial":2}' > "$STATE"`, []string{"is not a state the runner was given"}},
		{"a backup beside it", `cp "$STATE" "$STATE.backup"`, []string{"beside the state copies"}},
		{"a lock while running", `d=$(dirname "$STATE"); touch "$d/.unit-0000.tfstate.lock.info"; sleep 0.5; rm "$d/.unit-0000.tfstate.lock.info"`,
			[]string{"a lock file appeared"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, "work", "run-1", "state", "unit-0000.tfstate")
			writeFile(t, state, string(original))
			fake := filepath.Join(root, "tofu")
			if err := os.WriteFile(fake, []byte("#!/bin/sh\nSTATE='"+state+"'\n"+tc.fake+"\nexit 3\n"), 0o700); err != nil { // #nosec G306 -- the test's own script
				t.Fatal(err)
			}
			logDir := filepath.Join(root, "log")
			w := watchStateCopies(t, fake, filepath.Join(root, "work"), logDir, root)
			out, err := run(root, nil, w, "plan", "-lock=false")
			if exitCode(err) != 3 {
				t.Fatalf("the watcher did not pass on OpenTofu's exit code: %v\n%s", err, out)
			}
			observed, problems := stateCopyFindings(logDir, given)
			if observed == 0 {
				t.Errorf("no state copy observed")
			}
			if len(problems) != len(tc.want) {
				t.Fatalf("problems %q, want %d matching %q", problems, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(problems[i], w) {
					t.Errorf("problem %q, want %q", problems[i], w)
				}
			}
		})
	}
}

// testShell skips a test that runs a shell script where there is no /bin/sh.
func testShell(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
}

// A copy caught while the runner was writing it is not a write; a copy of the
// same length with other bytes is.
func TestStateCopyFindingsToleratesACopyInProgress(t *testing.T) {
	given := [][]byte{[]byte(`{"version":4,"serial":1}`)}
	for _, tc := range []struct {
		name, data string
		observed   int
		problem    bool
	}{
		{"the state", `{"version":4,"serial":1}`, 1, false},
		{"empty, just created", ``, 0, false},
		{"half written", `{"version":4,`, 0, false},
		{"changed", `{"version":4,"serial":2}`, 1, true},
		{"longer", `{"version":4,"serial":1}` + "\n", 1, true},
	} {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "seen.x", "1.unit-0000.tfstate"), tc.data)
		observed, problems := stateCopyFindings(dir, given)
		if observed != tc.observed || (len(problems) > 0) != tc.problem {
			t.Errorf("%s: observed %d, problems %q", tc.name, observed, problems)
		}
	}
}
