package consistency

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The GCP root must never wait for the whole platform module with depends_on.
// The workspace modules wait for the root's secrets, the sample estate, and the
// warm region check, and each workspace has a create-before-destroy grant;
// OpenTofu and Terraform force create-before-destroy on everything a
// create-before-destroy resource depends on, so a module-wide depends_on
// reaches every resource in modules/gcp-platform. The plan policy archive is
// one object under a fixed name (policy/plan-policy.tar.gz): replaced
// create-before-destroy, its new content is written and then the old
// instance's delete removes that name, and every run fails (blocking) or skips
// the policy until the next apply. This was seen on a real deployment. Wait
// for module.platform.project_ready instead.
var wholePlatformDependency = regexp.MustCompile(`depends_on\s*=\s*\[[^\]]*\bmodule\.platform\b\s*[,\]]`)

func TestGCPRootNeverDependsOnTheWholePlatformModule(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot, "deploy", "gcp", "*.tf"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no deploy/gcp/*.tf: %v", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f) // #nosec G304 -- the repository's own files
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range wholePlatformDependency.FindAllIndex(data, -1) {
			if !commentedOut(data, m[0]) {
				t.Errorf("%s: depends_on names the whole module.platform; reference module.platform.project_ready instead", filepath.Base(f))
			}
		}
	}
}

// The pattern itself: it finds a module-wide dependency in any position of the
// list, and not a dependency on one of the module's outputs or another module.
func TestWholePlatformDependencyPattern(t *testing.T) {
	for _, s := range []string{
		"depends_on = [module.platform]",
		"depends_on = [google_x.y, module.platform]",
		"depends_on = [\n    module.platform,\n    module.other,\n  ]",
	} {
		if !wholePlatformDependency.MatchString(s) {
			t.Errorf("not found in %q", s)
		}
	}
	for _, s := range []string{
		"depends_on = [module.platform_x]",
		"project = module.platform.project_ready",
		"depends_on = [module.preflight]",
	} {
		if wholePlatformDependency.MatchString(s) {
			t.Errorf("found in %q", s)
		}
	}
}

// commentedOut reports whether the line holding offset i starts with a comment.
func commentedOut(data []byte, i int) bool {
	start := i
	for start > 0 && data[start-1] != '\n' {
		start--
	}
	for j := start; j < i; j++ {
		switch data[j] {
		case ' ', '\t':
			continue
		case '#':
			return true
		case '/':
			return j+1 < len(data) && data[j+1] == '/'
		default:
			return false
		}
	}
	return false
}
