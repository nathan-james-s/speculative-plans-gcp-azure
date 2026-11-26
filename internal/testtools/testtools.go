// Package testtools finds the external tools some tests run (OpenTofu,
// Terragrunt, conftest, gitleaks). It is imported by tests only.
//
// A test that needs a tool calls Require. When the tool is missing from PATH
// the test is skipped, unless SPECPLAN_REQUIRE_TOOLS=1, where it fails: CI and
// the image builds set that, so a test of a guarantee can never pass by being
// skipped.
package testtools

import (
	"os"
	"os/exec"
	"testing"
)

// RequireEnv names the variable that turns a missing tool into a failure.
const RequireEnv = "SPECPLAN_REQUIRE_TOOLS"

// Required reports whether a missing tool fails the test rather than skipping it.
func Required() bool { return os.Getenv(RequireEnv) == "1" }

// Require returns the path of name on PATH. When it is missing it fails the
// test if Required, and skips it otherwise.
func Require(t testing.TB, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		if Required() {
			t.Fatalf("%s is required (%s=1): %v", name, RequireEnv, err)
		} else {
			t.Skipf("%s not on PATH (set %s=1 to make this a failure)", name, RequireEnv)
		}
		return ""
	}
	return p
}
