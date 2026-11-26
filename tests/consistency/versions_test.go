package consistency

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// versions.env is the only place a tool version is pinned (FR-009, constitution
// Principle VIII). The tests below read the repository's build, CI, image, and
// infrastructure files and fail on a tool version written anywhere else. Provider
// versions are not tool versions: the runner image's mirror
// (images/runner/providers.hcl) pins them, and the units that name an exact
// provider version must name the mirror's.

const repoRoot = "../.."

// readVersionsEnv returns the KEY=value lines of versions.env.
func readVersionsEnv(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open(filepath.Join(repoRoot, "versions.env"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("versions.env: not KEY=value: %q", line)
		}
		env[k] = v
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return env
}

// go.mod's go line (and toolchain line, if any) must be the Go version
// versions.env pins, so CI, the images, and a local build agree.
func TestGoModMatchesVersionsEnv(t *testing.T) {
	want := readVersionsEnv(t)["GO_VERSION"]
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(want) {
		t.Fatalf("versions.env: GO_VERSION %q is not a full version (major.minor.patch)", want)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	goLine := regexp.MustCompile(`(?m)^go\s+(\S+)\s*$`).FindStringSubmatch(string(data))
	if goLine == nil || goLine[1] != want {
		t.Errorf("go.mod: go line %v, versions.env GO_VERSION %s", goLine, want)
	}
	if tc := regexp.MustCompile(`(?m)^toolchain\s+(\S+)\s*$`).FindStringSubmatch(string(data)); tc != nil && tc[1] != "go"+want {
		t.Errorf("go.mod: toolchain %s, versions.env GO_VERSION %s", tc[1], want)
	}
}

// Every tool version in the build, CI, and image files comes from versions.env.
func TestNoToolVersionIsPinnedOutsideVersionsEnv(t *testing.T) {
	findings, files := 0, 0
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(repoRoot, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		kind := fileKind(rel)
		if kind == "" {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // files of this repository, found by the walk
		if err != nil {
			return err
		}
		files++
		for _, f := range pinFindings(kind, rel, string(data)) {
			findings++
			t.Errorf("%s: %s (set it in versions.env and read it from there)", rel, f)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 10 {
		t.Fatalf("checked only %d files; is the repository root %s?", files, repoRoot)
	}
	t.Logf("checked %d files, %d finding(s)", files, findings)
}

// Every module and root that declares a provider with a version range declares
// the same range, so the roots and their modules resolve to one range and a
// floor raised in one module is raised everywhere. Units that pin an exact
// provider version (the sample estates) must pin the runner mirror's version.
func TestProviderConstraintsAgree(t *testing.T) {
	mirror := providerVersions(t, filepath.Join(repoRoot, "images/runner/providers.hcl"))
	if len(mirror) == 0 {
		t.Fatal("no provider versions found in the runner mirror file")
	}
	ranges := map[string]map[string][]string{} // source -> constraint -> files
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
			if !strings.HasSuffix(path, ".tf") && !strings.HasSuffix(path, ".hcl") {
				return nil
			}
			rel, _ := filepath.Rel(repoRoot, path)
			for src, c := range providerConstraints(t, path) {
				for _, v := range c {
					if exactVersion.MatchString(v) {
						if mirror[src] != v {
							t.Errorf("%s: %s pinned at %s; the runner mirror has %q", rel, src, v, mirror[src])
						}
						continue
					}
					if ranges[src] == nil {
						ranges[src] = map[string][]string{}
					}
					ranges[src][v] = append(ranges[src][v], filepath.ToSlash(rel))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(ranges) == 0 {
		t.Fatal("no provider version ranges found")
	}
	for src, byConstraint := range ranges {
		if len(byConstraint) > 1 {
			var lines []string
			for c, files := range byConstraint {
				lines = append(lines, fmt.Sprintf("  %s in %s", c, strings.Join(files, ", ")))
			}
			slices.Sort(lines)
			t.Errorf("%s has %d different version ranges; use the highest floor everywhere:\n%s", src, len(byConstraint), strings.Join(lines, "\n"))
		}
	}
}

// The checker itself: each kind of pin it must catch, and what it must let
// through. Without this, a checker that found nothing would pass.
func TestPinFindingsCatchPins(t *testing.T) {
	cases := []struct {
		kind, name, text string
		want             int
	}{
		{"make", "Makefile", "lint:\n\tgo run example.com/lint/cmd/lint@v2.15.0 run\n", 1},
		{"make", "Makefile", "lint:\n\tgo run example.com/lint/cmd/lint@$(LINT_VERSION) run\n", 0},
		{"make", "Makefile", "GOLANGCI_LINT_VERSION ?= v2.15.0\n", 1},
		{"make", "Makefile", "TAG ?= dev\n", 0},
		{"shell", "x.sh", "npx -y @modelcontextprotocol/inspector@2.16.0 --cli\n", 1},
		{"shell", "x.sh", "npx -y \"@modelcontextprotocol/inspector@$MCP_INSPECTOR_VERSION\" --cli\n", 0},
		{"shell", "x.sh", "curl -fsSLO https://github.com/o/r/releases/download/v1.2.2/tool_linux_amd64\n", 1},
		{"shell", "x.sh", "curl -fsSLO \"https://github.com/o/r/releases/download/v${TOOL_VERSION}/tool\"\n", 0},
		{"workflow", ".github/workflows/ci.yml", "      - uses: actions/setup-go@0123456789abcdef0123456789abcdef01234567 # v5\n        with:\n          go-version: 1.27\n", 1},
		{"workflow", ".github/workflows/ci.yml", "        with:\n          go-version: ${{ env.GO_VERSION }}\n", 0},
		{"workflow", ".github/workflows/ci.yml", "        with:\n          tofu_version: \"1.13.9\"\n", 1},
		{"workflow", ".github/workflows/ci.yml", "        with:\n          version: v0.76.1\n", 1},
		{"workflow", ".github/workflows/ci.yml", "        run: go run \"github.com/rhysd/actionlint/cmd/actionlint@v1.7.12\"\n", 1},
		{"workflow", ".github/workflows/ci.yml", "      - uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4\n", 0},
		{"dockerfile", "images/x/Dockerfile", "ARG OPENTOFU_VERSION=1.13.9\n", 1},
		{"dockerfile", "images/x/Dockerfile", "ARG GO_IMAGE=golang:1.27\nFROM ${GO_IMAGE} AS build\n", 1},
		{"dockerfile", "images/x/Dockerfile", "FROM golang:1.27 AS build\n", 1},
		{"dockerfile", "images/x/Dockerfile", "ARG GO_IMAGE\nFROM ${GO_IMAGE} AS build\nFROM build AS out\n", 0},
		{"terraform", "modules/x/versions.tf", "terraform {\n  required_version = \"1.9.0\"\n}\n", 1},
		{"terraform", "modules/x/versions.tf", "terraform {\n  required_version = \">= 1.9\"\n}\n", 0},
	}
	for _, c := range cases {
		got := pinFindings(c.kind, c.name, c.text)
		if len(got) != c.want {
			t.Errorf("%s %q: %d finding(s) %v, want %d", c.kind, c.text, len(got), got, c.want)
		}
	}
}

// skipDir leaves out what is not build, CI, image, or infrastructure code: test
// fixtures, documentation (which quotes versions on purpose), tool caches, and
// build output.
func skipDir(rel, name string) bool {
	switch name {
	case ".git", "node_modules", ".terraform", ".terragrunt-cache", "testdata", "bin":
		return true
	}
	switch rel {
	case "docs", "specs", "tests/sourcecheck-corpus", "examples/sample-estate/local/state":
		return true
	}
	return false
}

// fileKind says which rules apply to a file, or "" for none.
func fileKind(rel string) string {
	base := filepath.Base(rel)
	switch {
	case base == "Makefile" || strings.HasSuffix(base, ".mk"):
		return "make"
	case strings.HasPrefix(base, "Dockerfile") && !strings.HasSuffix(base, ".dockerignore"):
		return "dockerfile"
	case strings.HasSuffix(base, ".sh"):
		return "shell"
	case (strings.HasPrefix(rel, ".github/workflows/") || strings.HasPrefix(rel, "examples/")) &&
		(strings.HasSuffix(base, ".yml") || strings.HasSuffix(base, ".yaml")):
		return "workflow"
	case strings.HasSuffix(base, ".tf"):
		return "terraform"
	}
	return ""
}

var (
	// A literal version after @ (go run, go install, npx): "@v2.15.0", "@1.2.3".
	atVersion = regexp.MustCompile(`@v?\d+\.\d+`)
	// A literal version in a release download URL.
	downloadVersion = regexp.MustCompile(`/download/v?\d+\.\d+`)
	// A Makefile variable named like a version and given a literal value.
	makeVersionVar = regexp.MustCompile(`(?m)^\s*[A-Z0-9_]*VERSION\s*[:?+]?=\s*\S`)
	// A setup action's version input with a literal value.
	workflowVersionKey = regexp.MustCompile(`^\s*(go-version|tofu_version|terraform_version|terragrunt_version|node-version|python-version|version)\s*:\s*["']?v?\d`)
	// A Dockerfile ARG for a version or an image with a default value.
	dockerArgDefault = regexp.MustCompile(`^\s*ARG\s+([A-Z0-9_]*(?:VERSION|IMAGE))\s*=`)
	dockerFrom       = regexp.MustCompile(`^\s*FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?`)
	// A required_version that is not a floor.
	requiredVersion = regexp.MustCompile(`^\s*required_version\s*=\s*"([^"]*)"`)
	exactVersion    = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
)

// pinFindings lists the tool versions a file pins outside versions.env.
func pinFindings(kind, _, text string) []string {
	var out []string
	stages := map[string]bool{}
	for i, line := range strings.Split(text, "\n") {
		n := i + 1
		code := line
		if kind != "dockerfile" {
			// Comments may name versions (for example "# v4" after a pinned action).
			if j := strings.Index(code, " #"); j >= 0 {
				code = code[:j]
			}
			if strings.HasPrefix(strings.TrimSpace(code), "#") {
				continue
			}
		}
		switch kind {
		case "make", "shell", "workflow":
			if atVersion.MatchString(code) {
				out = append(out, fmt.Sprintf("line %d: a literal version after @: %s", n, strings.TrimSpace(code)))
			}
			if downloadVersion.MatchString(code) {
				out = append(out, fmt.Sprintf("line %d: a literal version in a download URL: %s", n, strings.TrimSpace(code)))
			}
			if kind == "make" && makeVersionVar.MatchString(code) {
				out = append(out, fmt.Sprintf("line %d: a version variable set in the Makefile: %s", n, strings.TrimSpace(code)))
			}
			if kind == "workflow" && workflowVersionKey.MatchString(code) {
				out = append(out, fmt.Sprintf("line %d: a literal tool version: %s", n, strings.TrimSpace(code)))
			}
		case "dockerfile":
			if strings.HasPrefix(strings.TrimSpace(code), "#") {
				continue
			}
			if m := dockerArgDefault.FindStringSubmatch(code); m != nil {
				out = append(out, fmt.Sprintf("line %d: ARG %s has a default; pass it from versions.env", n, m[1]))
			}
			if m := dockerFrom.FindStringSubmatch(code); m != nil {
				from := m[1]
				if !strings.HasPrefix(from, "$") && !stages[strings.ToLower(from)] && from != "scratch" {
					out = append(out, fmt.Sprintf("line %d: FROM %s names an image; pass it as a build argument from versions.env", n, from))
				}
				if m[2] != "" {
					stages[strings.ToLower(m[2])] = true
				}
			}
		case "terraform":
			if m := requiredVersion.FindStringSubmatch(code); m != nil && !strings.HasPrefix(strings.TrimSpace(m[1]), ">=") {
				out = append(out, fmt.Sprintf("line %d: required_version %q pins a tool version; declare a floor (\">= ...\")", n, m[1]))
			}
		}
	}
	return out
}

// providerConstraints returns the version constraints a Terraform or HCL file
// declares per provider source, in required_providers blocks (also inside a
// generate block's heredoc).
func providerConstraints(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // files of this repository, found by the walk
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`source\s*=\s*"([a-z0-9-]+/[a-z0-9-]+)"\s*\n(?:\s*#[^\n]*\n)*\s*version\s*=\s*"([^"]+)"`)
	out := map[string][]string{}
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		out[m[1]] = append(out[m[1]], m[2])
	}
	return out
}

func providerVersions(t *testing.T, path string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for src, vs := range providerConstraints(t, path) {
		out[src] = vs[0]
	}
	return out
}
