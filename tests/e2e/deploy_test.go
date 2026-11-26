package e2e

// The end-to-end deploy test (T056, spec user story 1, scenarios 2 to 4) is one
// test per host, because each host's cycle has nothing in common with the
// other's beyond the shape: apply the sample estate and the host's root with
// each infrastructure tool, run a smoke plan through the real `iac` CLI,
// destroy, and check that nothing the deploy created is left and that nothing
// was created above the host's scope.
//
//   - deploy_azure_test.go: TestAzureDeployApplySmokeDestroy (SPECPLAN_E2E_AZURE=1).
//   - deploy_gcp_test.go: TestDeployGCP (SPECPLAN_E2E_GCP=1), whose leftover
//     check enumerates every resource type of the GCP modules
//     (TestGCPLeftoverChecksCoverEveryResourceType keeps the two in step) and
//     reports each documented survivor of a first destroy as a named exception.
//
// Both skip unless their switch is set, so `go test ./...` stays offline. This
// file holds what they, and the other live tests of this package, share: running
// commands and handling their output and work directories.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// run runs a command with the test's environment plus extra, and returns its
// combined output.
func run(dir string, extra []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed tools and arguments chosen by the test
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extra...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}

func mustRun(t *testing.T, dir string, extra []string, name string, args ...string) string {
	t.Helper()
	out, err := run(dir, extra, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, tail(out))
	}
	return out
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func mustJSON(t *testing.T, s string, v any) {
	t.Helper()
	// gcloud and the tools may print warnings first; JSON starts at the first
	// line that opens an object or array.
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "{") || strings.HasPrefix(l, "[") {
			s = strings.Join(lines[i:], "\n")
			break
		}
	}
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("parsing JSON: %v\n%s", err, tail(s))
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil { // #nosec G703 -- the test's own directories
		t.Fatal(err)
	}
}

// copyClean copies a directory without tool caches, lock files, or state.
func copyClean(t *testing.T, src, dst string) {
	t.Helper()
	skip := []string{".terraform", ".terragrunt-cache", ".terraform.lock.hcl"}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if slices.Contains(skip, d.Name()) || strings.HasSuffix(d.Name(), ".tfstate") || strings.Contains(d.Name(), ".tfstate.") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		b, err := os.ReadFile(p) // #nosec G304 G122 -- repository files
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600) // #nosec G703 -- the test's work directory
	})
	if err != nil {
		t.Fatal(err)
	}
}

func tail(s string) string {
	const max = 4000
	if len(s) > max {
		return "..." + s[len(s)-max:]
	}
	return s
}
