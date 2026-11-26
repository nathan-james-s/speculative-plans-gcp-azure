package consistency

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The Terraform and OpenTofu floor (constitution Principle VI) is one version,
// stated the same way everywhere: every root's and module's required_version,
// the comments that name the tools' floors, and the deployment guides. The
// versions CI and the runner image use (versions.env) must meet it.
// docs/decisions.md ("One Terraform and OpenTofu floor") records which
// features set it and how it was tested.

var (
	floorRequired = regexp.MustCompile(`(?m)^\s*required_version\s*=\s*">=\s*(\d+\.\d+)"`)
	// "Terraform >= 1.13", "OpenTofu >= 1.13", "Terraform 1.13 or later".
	floorStated = regexp.MustCompile(`(Terraform|OpenTofu)\s*(?:>=\s*(\d+\.\d+)|(\d+\.\d+) or later)`)
)

func TestOneToolFloorEverywhere(t *testing.T) {
	floors := map[string][]string{} // floor -> files
	var tfFiles []string
	for _, dir := range []string{"deploy", "modules", "examples"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".terraform" || d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".tf") {
				return nil
			}
			rel, _ := filepath.Rel(repoRoot, path)
			tfFiles = append(tfFiles, rel)
			for _, m := range floorRequired.FindAllStringSubmatch(readText(t, path), -1) {
				floors[m[1]] = append(floors[m[1]], filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(floors) != 1 {
		t.Fatalf("required_version states %d different floors; use one everywhere: %v", len(floors), floors)
	}
	var floor string
	for f, files := range floors {
		floor = f
		if len(files) < 15 {
			t.Errorf("only %d files declare required_version >= %s; is the walk right? %v", len(files), f, files)
		}
	}

	// Every statement of a tool's floor, in the Terraform files and the guides,
	// names the same version. (docs/decisions.md names older versions on
	// purpose, to say why they are not enough.)
	statedIn := append([]string{"README.md", "docs/deploy-azure.md", "docs/deploy-gcp.md"}, tfFiles...)
	guides := 0
	for _, rel := range statedIn {
		text := readText(t, filepath.Join(repoRoot, rel))
		for _, m := range floorStated.FindAllStringSubmatch(text, -1) {
			v := m[2] + m[3]
			if v != floor {
				t.Errorf("%s says %q; the floor every required_version states is %s", rel, m[0], floor)
			}
			if strings.HasPrefix(rel, "docs/deploy-") {
				guides++
			}
		}
	}
	if guides < 4 {
		t.Errorf("the deployment guides state the floor of each tool %d times, want both tools in both guides", guides)
	}

	// What CI and the runner image run meets the floor.
	env := readVersionsEnv(t)
	for _, name := range []string{"OPENTOFU_VERSION", "TERRAFORM_VERSION"} {
		if !atLeast(env[name], floor) {
			t.Errorf("versions.env: %s=%s is below the floor %s", name, env[name], floor)
		}
	}
}

// atLeast reports whether version (major.minor[.patch]) is at least floor
// (major.minor).
func atLeast(version, floor string) bool {
	parse := func(s string) (int, int, bool) {
		parts := strings.Split(s, ".")
		if len(parts) < 2 {
			return 0, 0, false
		}
		a, err1 := strconv.Atoi(parts[0])
		b, err2 := strconv.Atoi(parts[1])
		return a, b, err1 == nil && err2 == nil
	}
	va, vb, ok1 := parse(version)
	fa, fb, ok2 := parse(floor)
	return ok1 && ok2 && (va > fa || (va == fa && vb >= fb))
}

func TestAtLeast(t *testing.T) {
	for _, c := range []struct {
		v, f string
		want bool
	}{
		{"1.13.9", "1.13", true}, {"1.13.0", "1.13", true}, {"1.17.2", "1.13", true}, {"2.0.0", "1.13", true},
		{"1.12.12", "1.13", false}, {"1.9.8", "1.13", false}, {"", "1.13", false}, {"x.y", "1.13", false},
	} {
		if got := atLeast(c.v, c.f); got != c.want {
			t.Errorf("atLeast(%q, %q) = %v, want %v", c.v, c.f, got, c.want)
		}
	}
}
