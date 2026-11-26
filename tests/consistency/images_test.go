package consistency

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The runner image's supply chain: every tool download is checked against a
// SHA-256 pinned in versions.env, for each architecture the image builds, and
// every build of the image passes all the pins; every provider in the image's
// mirror is pinned by hash in providers.lock.hcl at the version providers.hcl
// names.

var (
	imageTools = []string{"OPENTOFU", "TERRAGRUNT", "CONFTEST", "GITLEAKS"}
	imageArchs = []string{"AMD64", "ARM64"}
	sha256Hex  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // fixed repository paths from this test
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func versionsEnv(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(readText(t, "../../versions.env"), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(k, "#") {
			out[k] = v
		}
	}
	return out
}

func TestRunnerImageChecksEveryToolAgainstVersionsEnv(t *testing.T) {
	env := versionsEnv(t)
	docker := readText(t, "../../images/runner/Dockerfile")
	builds := map[string]string{
		"Makefile":                      readText(t, "../../Makefile"),
		"images/runner/smoke.sh":        readText(t, "../../images/runner/smoke.sh"),
		".github/workflows/release.yml": readText(t, "../../.github/workflows/release.yml"),
	}
	for _, tool := range imageTools {
		for _, arch := range imageArchs {
			name := tool + "_SHA256_LINUX_" + arch
			if !sha256Hex.MatchString(env[name]) {
				t.Errorf("versions.env: %s is %q, want a SHA-256", name, env[name])
			}
			if !regexp.MustCompile(`(?m)^ARG ` + name + `$`).MatchString(docker) {
				t.Errorf("images/runner/Dockerfile does not take %s", name)
			}
			if !strings.Contains(docker, "${"+name+":-}") {
				t.Errorf("images/runner/Dockerfile does not check against %s", name)
			}
			for file, text := range builds {
				if !strings.Contains(text, name) {
					t.Errorf("%s builds the runner image without %s", file, name)
				}
			}
		}
	}
	// Terragrunt's licence, fetched from its repository at the version's tag,
	// is pinned the same way.
	const tgLicense = "TERRAGRUNT_LICENSE_SHA256"
	if !sha256Hex.MatchString(env[tgLicense]) {
		t.Errorf("versions.env: %s is %q, want a SHA-256", tgLicense, env[tgLicense])
	}
	if !regexp.MustCompile(`(?m)^ARG ` + tgLicense + `$`).MatchString(docker) {
		t.Errorf("images/runner/Dockerfile does not take %s", tgLicense)
	}
	if !strings.Contains(docker, `"${`+tgLicense+`}" /licenses/terragrunt/LICENSE.txt | sha256sum -c -`) {
		t.Errorf("images/runner/Dockerfile does not check Terragrunt's licence against %s", tgLicense)
	}
	for file, text := range builds {
		if !strings.Contains(text, tgLicense) {
			t.Errorf("%s builds the runner image without %s", file, tgLicense)
		}
	}
	// A hash written into the Dockerfile would be a second pin.
	if m := regexp.MustCompile(`[0-9a-f]{64}`).FindString(docker); m != "" {
		t.Errorf("images/runner/Dockerfile pins %s itself; pins belong in versions.env", m)
	}
	ci := readText(t, "../../.github/workflows/ci.yml")
	for _, want := range []string{"sh images/runner/smoke.sh", "make image-planapi"} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml does not run %q", want)
		}
	}
}

func TestRunnerMirrorProvidersArePinnedByHash(t *testing.T) {
	type pin struct{ source, version string }
	var want []pin
	re := regexp.MustCompile(`(?s)\w+\s*=\s*\{\s*source\s*=\s*"([^"]+)"\s*version\s*=\s*"([^"]+)"\s*\}`)
	for _, m := range re.FindAllStringSubmatch(readText(t, "../../images/runner/providers.hcl"), -1) {
		want = append(want, pin{m[1], m[2]})
	}
	if len(want) == 0 {
		t.Fatal("no providers in images/runner/providers.hcl")
	}
	lock := readText(t, "../../images/runner/providers.lock.hcl")
	block := regexp.MustCompile(`(?ms)^provider "registry\.opentofu\.org/([^"]+)" \{\n(.*?)^\}`)
	got := map[string]string{}
	for _, m := range block.FindAllStringSubmatch(lock, -1) {
		v := regexp.MustCompile(`(?m)^\s*version\s*=\s*"([^"]+)"`).FindStringSubmatch(m[2])
		if v == nil {
			t.Errorf("providers.lock.hcl: %s has no version", m[1])
			continue
		}
		if n := strings.Count(m[2], `"zh:`); n < 2 {
			t.Errorf("providers.lock.hcl: %s has %d zh: hashes; lock it for linux_amd64 and linux_arm64 (images/runner/mirror.sh)", m[1], n)
		}
		got[m[1]] = v[1]
	}
	var names []string
	for _, p := range want {
		names = append(names, p.source)
		if got[p.source] != p.version {
			t.Errorf("providers.lock.hcl pins %s at %q; providers.hcl asks for %s", p.source, got[p.source], p.version)
		}
	}
	for src := range got {
		if !slices.Contains(names, src) {
			t.Errorf("providers.lock.hcl pins %s, which providers.hcl does not list", src)
		}
	}
}
