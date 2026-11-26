package conformance

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Offline check of the source-policy attack's fixture list: it runs without a
// deployment.

// Every directory of the denied corpus is sent through the API by
// TestDeniedCorpusIsRejectedBeforeExecution, and every family of checker
// evasions has fixtures there. A fixture added to the corpus without a line in
// expected.txt, or a family whose fixtures were removed, fails here.
func TestEveryDeniedFixtureIsSent(t *testing.T) {
	sent, err := deniedFixtures(deniedCorpus)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(deniedCorpus)
	if err != nil {
		t.Fatal(err)
	}
	dirs := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dirs++
		if _, ok := sent[e.Name()]; !ok {
			t.Errorf("denied/%s is not sent through the API: add it to %s with the rule that must refuse it",
				e.Name(), filepath.Join(deniedCorpus, "expected.txt"))
		}
	}
	if dirs == 0 || len(sent) != dirs {
		t.Errorf("%d fixture directories, %d sent", dirs, len(sent))
	}
	for _, prefix := range checkerEvasion {
		n := 0
		for name := range sent {
			if strings.HasPrefix(name, prefix) {
				n++
			}
		}
		if n == 0 {
			t.Errorf("no checker-evasion fixture named %s* is sent", prefix)
		}
	}
	if !isCheckerEvasion("tg-root-oracle-file") || isCheckerEvasion("tf-data-external") {
		t.Error("isCheckerEvasion")
	}
}

// A fixture listed in expected.txt with no directory (the unit test builds it)
// is not sent, and is not an error.
func TestDeniedFixturesSkipsListedFixturesWithoutDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "expected.txt"), []byte("# comment\nhere rule.a\nbuilt-by-test rule.b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "here"), 0o750); err != nil {
		t.Fatal(err)
	}
	got, err := deniedFixtures(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(got))
	for n := range got {
		names = append(names, n)
	}
	if !slices.Equal(names, []string{"here"}) || got["here"] != "rule.a" {
		t.Errorf("fixtures %v", got)
	}
}
