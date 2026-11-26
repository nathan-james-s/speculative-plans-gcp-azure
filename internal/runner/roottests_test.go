package runner

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// rootOnlyTest matches a test that starts by skipping unless it runs as root.
var rootOnlyTest = regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\) \{\n\tif os\.Geteuid\(\) != 0 \{\n\t\tt\.Skip\(`)

// A test that needs root is skipped by `go test` everywhere but in the root
// container `make test-root` starts (the CI job "root"), and that target runs,
// and requires a pass from, exactly the tests it lists in ROOT_TESTS. So every
// root-only test of this package must be listed there, or nothing runs it.
func TestMakeTestRootRunsEveryRootOnlyTest(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var rootOnly []string
	for _, f := range files {
		src, err := os.ReadFile(f) // #nosec G304 -- this package's own test files
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rootOnlyTest.FindAllSubmatch(src, -1) {
			rootOnly = append(rootOnly, string(m[1]))
		}
	}
	slices.Sort(rootOnly)
	// The tests this check was written for: if the pattern stops matching how
	// they skip, the check must not pass empty-handed.
	for _, want := range []string{"TestPolicyRunsAsToolUserAsRoot", "TestScannerRunsAsToolUserAsRoot", "TestUntrustedToolsNeverRunAsRoot"} {
		if !slices.Contains(rootOnly, want) {
			t.Fatalf("%s was not recognised as a root-only test (found %v)", want, rootOnly)
		}
	}
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^ROOT_TESTS := (.*)$`).FindSubmatch(makefile)
	if m == nil {
		t.Fatal("the Makefile has no ROOT_TESTS list, so `make test-root` does not run the root-only tests")
	}
	listed := strings.Fields(string(m[1]))
	slices.Sort(listed)
	if !slices.Equal(listed, rootOnly) {
		t.Errorf("make test-root runs %v, but the root-only tests of this package are %v", listed, rootOnly)
	}
	// The target runs that list and requires a pass from each test in it.
	for _, want := range []string{`echo $(ROOT_TESTS) | tr ' ' '|'`, `for t in $(ROOT_TESTS); do`, `grep -q -- "^--- PASS: $$t "`} {
		if !strings.Contains(string(makefile), want) {
			t.Errorf("the Makefile's test-root target no longer contains %q", want)
		}
	}
}
