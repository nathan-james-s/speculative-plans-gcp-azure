package consistency

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// `make images` tags the images with REGISTRY. Its default must name no one's
// registry (an adopter who leaves it unset must not build images tagged for
// this project's, or anyone's, registry and push them there), and every
// command the adopter docs give sets it.
func TestMakeImagesRegistryDefaultNamesNoRegistry(t *testing.T) {
	m := regexp.MustCompile(`(?m)^REGISTRY\s*\?=\s*(\S*)\s*$`).FindAllStringSubmatch(readText(t, filepath.Join(repoRoot, "Makefile")), -1)
	if len(m) != 1 {
		t.Fatalf("Makefile: want one `REGISTRY ?=` line, found %d", len(m))
	}
	def := m[0][1]
	// A reference's first component is its registry when it is localhost or
	// holds a dot or a colon; localhost is this machine's.
	if host, _, _ := strings.Cut(def, "/"); host != "localhost" {
		t.Errorf("Makefile: REGISTRY defaults to %q, which names a registry; the default must start with localhost/", def)
	}
}

func TestDocsSetRegistryForMakeImages(t *testing.T) {
	cmd := regexp.MustCompile(`(?m)^\s*make images\b.*$`)
	var files []string
	for _, root := range []string{"docs", "deploy", "modules", "examples"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, root), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "spikes" || d.Name() == ".terraform") {
				return filepath.SkipDir
			}
			// The validation records say what was run, not what to run.
			if !d.IsDir() && strings.HasSuffix(path, ".md") && !strings.HasPrefix(d.Name(), "validation") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	files = append(files, filepath.Join(repoRoot, "README.md"))
	found := 0
	for _, f := range files {
		for _, line := range cmd.FindAllString(readText(t, f), -1) {
			found++
			if !strings.Contains(line, "REGISTRY=") {
				rel, _ := filepath.Rel(repoRoot, f)
				t.Errorf("%s: %q builds the images without REGISTRY", rel, strings.TrimSpace(line))
			}
		}
	}
	if found == 0 {
		t.Error("no `make images` command found in the docs; the test looks in the wrong place")
	}
}
