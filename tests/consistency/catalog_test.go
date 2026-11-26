// Package consistency holds checks that keep separately maintained files in step.
package consistency

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// A default deployment approves exactly the providers baked into the runner
// image's mirror. If the two drift apart, either every plan that uses a new
// provider is denied, or the catalog approves a provider the runner can't install.
func TestDefaultCatalogMatchesRunnerMirror(t *testing.T) {
	mirror := matches(t, "../../images/runner/providers.hcl", `(?m)^\s*source\s*=\s*"([^"]+)"`)
	if len(mirror) == 0 {
		t.Fatal("no providers found in the runner mirror file")
	}
	for _, root := range []string{"../../deploy/azure/variables.tf", "../../deploy/gcp/variables.tf"} {
		line := matches(t, root, `(?m)^\s*providers\s*=\s*optional\(list\(string\),\s*\[([^\]]*)\]\)`)
		if len(line) != 1 {
			t.Fatalf("%s: want one catalog.providers default, found %d", root, len(line))
		}
		var got []string
		for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(line[0], -1) {
			got = append(got, m[1])
		}
		want := slices.Clone(mirror)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: catalog.providers default is %v, the runner mirror has %v", root, got, want)
		}
	}
}

func matches(t *testing.T, path, pattern string) []string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // fixed repository paths from this test
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(data), -1) {
		out = append(out, m[1])
	}
	return out
}
