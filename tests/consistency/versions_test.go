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

		// Dockerfile: a download, a go install, an ENV, a package pin, each
		// also on a continued line; and what reads build arguments instead.
		{"dockerfile", "images/x/Dockerfile", "RUN curl -fsSLO https://github.com/o/r/releases/download/v1.2.2/tool_linux_amd64\n", 1},
		{"dockerfile", "images/x/Dockerfile", "RUN set -eu; \\\n    curl -fsSLO https://github.com/o/r/releases/download/v1.2.2/tool \\\n    && true\n", 1},
		{"dockerfile", "images/x/Dockerfile", "RUN curl -fsSLO https://github.com/o/r/releases/download/v${TOOL_VERSION}/tool\n", 0},
		{"dockerfile", "images/x/Dockerfile", "RUN go install example.com/tool/cmd/tool@v1.2.3\n", 1},
		{"dockerfile", "images/x/Dockerfile", "RUN go install example.com/tool/cmd/tool@${TOOL_VERSION}\n", 0},
		{"dockerfile", "images/x/Dockerfile", "ENV TOFU_VERSION=1.13.9\n", 1},
		{"dockerfile", "images/x/Dockerfile", "ENV SPECPLAN_TOOL_UID=10001 \\\n    TOFU_VERSION=1.13.9\n", 1},
		{"dockerfile", "images/x/Dockerfile", "ENV CGO_ENABLED=0 GOOS=linux GOFLAGS=-mod=readonly\n", 0},
		{"dockerfile", "images/x/Dockerfile", "RUN : \"${OPENTOFU_VERSION:?build argument not set}\"\n", 0},
		{"dockerfile", "images/x/Dockerfile", "RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git=1:2.39.5-0+deb12u1\n", 1},
		{"dockerfile", "images/x/Dockerfile", "RUN apt-get update \\\n && apt-get install -y --no-install-recommends \\\n    ca-certificates \\\n    git=2.39.5 \\\n && rm -rf /var/lib/apt/lists/*\n", 1},
		{"dockerfile", "images/x/Dockerfile", "RUN apt-get update \\\n && apt-get install -y --no-install-recommends ca-certificates git \\\n && rm -rf /var/lib/apt/lists/*\n", 0},
		{"dockerfile", "images/x/Dockerfile", "RUN DEBIAN_FRONTEND=noninteractive apt-get install -y -o Dpkg::Options::=--force-confold git\n", 0},
		{"dockerfile", "images/x/Dockerfile", "RUN apk add --no-cache git=2.45.2-r0\n", 1},
		{"dockerfile", "images/x/Dockerfile", "RUN pip install --no-cache-dir checkov==3.2.1\n", 1},

		// Workflows: an env: version, a job container or service image by
		// tag, an action at a tag; and their pinned forms.
		{"workflow", ".github/workflows/ci.yml", "env:\n  TOFU_VERSION: 1.13.9\n", 1},
		{"workflow", ".github/workflows/ci.yml", "env:\n  TOFU_VERSION: \"1.13.9\"\n", 1},
		{"workflow", ".github/workflows/ci.yml", "env:\n  SPECPLAN_VERSION: ${{ vars.SPECPLAN_VERSION }}\n", 0},
		{"workflow", ".github/workflows/ci.yml", "jobs:\n  test:\n    container: golang:1.27\n", 1},
		{"workflow", ".github/workflows/ci.yml", "jobs:\n  test:\n    container:\n      image: golang:1.27-trixie\n", 1},
		{"workflow", ".github/workflows/ci.yml", "    services:\n      db:\n        image: postgres:16\n", 1},
		{"workflow", ".github/workflows/ci.yml", "    container: golang:1.27-trixie@sha256:f18c3d73a184fb0582828510722e723b63a93f7188d11dd223d9be6f6880e65d\n", 0},
		{"workflow", ".github/workflows/ci.yml", "    container: ${{ env.RUNNER_GO_IMAGE }}\n", 0},
		{"workflow", ".github/workflows/release.yml", "      matrix:\n        image: [planapi, runner]\n", 0},
		{"workflow", ".github/workflows/ci.yml", "      - uses: actions/checkout@v4\n", 1},
		{"workflow", ".github/workflows/ci.yml", "      - uses: actions/checkout@main\n", 1},
		{"workflow", ".github/workflows/ci.yml", "      - uses: actions/checkout\n", 1},
		{"workflow", ".github/workflows/ci.yml", "      - uses: \"actions/checkout@v4.2.2\"\n", 2},
		{"workflow", ".github/workflows/ci.yml", "    uses: o/r/.github/workflows/w.yml@v1\n", 1},
		{"workflow", ".github/workflows/ci.yml", "      - uses: docker://alpine:3.20\n", 1},
		{"workflow", ".github/workflows/ci.yml", "      - uses: docker://alpine@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n", 0},
		{"workflow", ".github/workflows/ci.yml", "      - uses: ./.github/actions/setup\n", 0},
		{"workflow", ".github/workflows/ci.yml", "        run: TOFU_VERSION=1.13.9 make test\n", 1},
		{"workflow", ".github/workflows/ci.yml", "        run: pip install yamllint==1.35.1\n", 1},

		// Shell: a version variable and a pip pin; and reading them.
		{"shell", "x.sh", "TOFU_VERSION=1.13.9\n", 1},
		{"shell", "x.sh", "export TOFU_VERSION=\"1.13.9\"\n", 1},
		{"shell", "x.sh", "TOFU_VERSION=1.13.9 tofu version\n", 1},
		{"shell", "x.sh", ". ./versions.env\nTOFU_VERSION=\"${OPENTOFU_VERSION}\"\n", 0},
		{"shell", "x.sh", "  --build-arg OPENTOFU_VERSION=\"$OPENTOFU_VERSION\" \\\n  .\n", 0},
		{"shell", "x.sh", "pip install foo==1.2.3\n", 1},
		{"shell", "x.sh", "pip3 install --user foo~=1.2\n", 1},
		{"shell", "x.sh", "pip install -r requirements.txt\n", 0},

		// Go source.
		{"go", "internal/x/x.go", "//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.2 -config c.yaml\n", 1},
		{"go", "internal/x/x.go", "//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen -config c.yaml\n", 0},
		{"go", "internal/x/x.go", "\tcmd := exec.Command(\"sh\", \"-c\", \"go install golang.org/x/vuln/cmd/govulncheck@v1.10.0\")\n", 1},
		{"go", "internal/x/x.go", "const tofuVersion = \"1.13.9\"\n", 1},
		{"go", "internal/x/x.go", "\tTerragruntVersion: \"1.2.2\",\n", 1},
		{"go", "internal/x/x.go", "\tv := getenvOr(\"OPENTOFU_VERSION\", \"1.13.9\")\n", 1},
		{"go", "internal/x/x.go", "\turl := \"https://github.com/o/r/releases/download/v1.2.2/tool\"\n", 1},
		// What a Go file holds that is not a pin: data a tool wrote, a
		// provider address, a comment, an API version, a provider version in
		// HCL text.
		{"go", "internal/x/x_test.go", "\treturn `{\"version\":4,\"terraform_version\":\"1.13.9\",\"serial\":1}`\n", 0},
		{"go", "internal/x/x_test.go", "\t\"hashicorp/x@1.2.3\": \"registry.opentofu.org/hashicorp/x\",\n", 0},
		{"go", "internal/x/x.go", "// Code generated by github.com/oapi-codegen/oapi-codegen/v2 version v2.8.2 DO NOT EDIT.\n", 0},
		{"go", "internal/x/x.go", "\tv := \"?api-version=2023-05-01\" // listKeys\n", 0},
		{"go", "internal/x/x_test.go", "\t\tversion = \"3.9.1\"\n", 0},
		{"go", "internal/x/x.go", "\tif v := os.Getenv(\"OPENTOFU_VERSION\"); v != \"\" {\n", 0},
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
	case strings.HasSuffix(base, ".go") && !strings.HasPrefix(rel, "tests/consistency/"):
		// This package's own self-tests hold pins on purpose.
		return "go"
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
	// A variable named like a version given a literal value, in a shell
	// command or a Dockerfile (RUN, ENV): TOFU_VERSION=1.13.9.
	shellVersionVar = regexp.MustCompile(`(?:^|[\s;&|(])(?:export\s+)?([A-Z0-9_]*VERSION)=["']?v?\d`)
	// The same in a workflow's env: map: TOFU_VERSION: 1.13.9.
	yamlVersionVar = regexp.MustCompile(`^\s*([A-Z0-9_]*VERSION)\s*:\s*["']?v?\d`)
	// A workflow's job container or service image with a literal reference.
	yamlImage = regexp.MustCompile(`^\s*(?:-\s*)?(container|image)\s*:\s*["']?([a-z0-9][^\s"'#]*)`)
	// A package manager pinning a package version: apt-get install git=1:2.39,
	// apk add git=2.45, pip install foo==1.2.3.
	installCommand = regexp.MustCompile(`\b(?:apt-get|apt|apk|yum|dnf)\s+(?:[^&;|]*\s)?(?:install|add)\s([^&;|]*)`)
	pinnedPackage  = regexp.MustCompile(`(?:^|\s)[a-z0-9][a-z0-9.+_-]*=v?\d`)
	pipPin         = regexp.MustCompile(`\bpip3?\s+install\b[^&;|]*(?:==|~=|===)\s*v?\d`)
	// Go: a tool fetched at a literal version by a command in a string or a
	// go:generate directive, a tool-version identifier given a literal, and an
	// environment lookup of a version with a literal default.
	goCommandAt   = regexp.MustCompile(`\b(?:go\s+(?:run|install|get)|npx|pipx\s+run)\s[^"` + "`" + `]*@v?\d+\.\d+`)
	goToolVersion = regexp.MustCompile(`(?i)\b(?:open)?(?:tofu|terragrunt|terraform|conftest|gitleaks|golangci\w*|trivy|actionlint|govulncheck|oapi\w*|mcp\w*inspector|go)_?version\s*(?::=|=|:)\s*"v?\d`)
	goEnvDefault  = regexp.MustCompile(`"[A-Z0-9_]*VERSION"\s*,\s*"v?\d`)
)

// logicalLines joins lines ending in a backslash (a Dockerfile instruction or
// a shell command continued on the next line) and returns each logical line
// with the number of its first physical line.
func logicalLines(text string) (lines []string, numbers []int) {
	var cur strings.Builder
	start := 0
	for i, l := range strings.Split(text, "\n") {
		if cur.Len() == 0 {
			start = i + 1
		}
		if strings.HasSuffix(strings.TrimRight(l, " \t"), "\\") {
			cur.WriteString(strings.TrimSuffix(strings.TrimRight(l, " \t"), "\\"))
			cur.WriteString(" ")
			continue
		}
		cur.WriteString(l)
		lines, numbers = append(lines, cur.String()), append(numbers, start)
		cur.Reset()
	}
	if cur.Len() > 0 {
		lines, numbers = append(lines, cur.String()), append(numbers, start)
	}
	return lines, numbers
}

// packagePins lists the package-manager pins in one command line.
func packagePins(code string) []string {
	var out []string
	for _, m := range installCommand.FindAllStringSubmatch(code, -1) {
		for _, p := range pinnedPackage.FindAllString(m[1], -1) {
			out = append(out, strings.TrimSpace(p))
		}
	}
	if pipPin.MatchString(code) {
		out = append(out, pipPin.FindString(code))
	}
	return out
}

// unpinnedUses returns the reference of a workflow step's or job's `uses:` on
// this line when it is not pinned to a full commit: an action or reusable
// workflow at a tag or branch, or a docker:// image without a digest. A local
// action (./...) has no version.
func unpinnedUses(line string) (string, bool) {
	m := usesLine.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	ref := m[1]
	switch {
	case strings.HasPrefix(ref, "./"):
		return "", false
	case strings.HasPrefix(ref, "docker://"):
		return ref, !strings.Contains(ref, "@sha256:")
	}
	_, at, ok := strings.Cut(ref, "@")
	return ref, !ok || !commitSHA.MatchString(at)
}

var (
	usesLine  = regexp.MustCompile(`^\s*(?:-\s*)?uses\s*:\s*["']?([^\s"'#]+)`)
	commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// pinFindings lists the tool versions a file pins outside versions.env.
func pinFindings(kind, _, text string) []string {
	var out []string
	stages := map[string]bool{}
	lines := strings.Split(text, "\n")
	numbers := make([]int, len(lines))
	for i := range lines {
		numbers[i] = i + 1
	}
	if kind == "dockerfile" || kind == "shell" {
		lines, numbers = logicalLines(text)
	}
	for i, line := range lines {
		n := numbers[i]
		code := line
		if kind == "go" {
			trimmed := strings.TrimSpace(code)
			switch {
			case strings.HasPrefix(trimmed, "//go:generate"):
				if atVersion.MatchString(trimmed) {
					out = append(out, fmt.Sprintf("line %d: go:generate runs a tool at a literal version: %s", n, trimmed))
				}
				continue
			case strings.HasPrefix(trimmed, "//"):
				continue
			}
			if j := strings.Index(code, " // "); j >= 0 {
				code = code[:j]
			}
			for _, rule := range []struct {
				re   *regexp.Regexp
				what string
			}{
				{goCommandAt, "a tool fetched at a literal version"},
				{downloadVersion, "a literal version in a download URL"},
				{goToolVersion, "a tool version given a literal value"},
				{goEnvDefault, "a version variable with a literal default"},
			} {
				if rule.re.MatchString(code) {
					out = append(out, fmt.Sprintf("line %d: %s: %s", n, rule.what, strings.TrimSpace(code)))
				}
			}
			continue
		}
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
			if kind != "make" {
				if m := shellVersionVar.FindStringSubmatch(code); m != nil {
					out = append(out, fmt.Sprintf("line %d: %s set to a literal version: %s", n, m[1], strings.TrimSpace(code)))
				}
			}
			for _, p := range packagePins(code) {
				out = append(out, fmt.Sprintf("line %d: a package pinned at a literal version (%s): %s", n, p, strings.TrimSpace(code)))
			}
			if kind == "workflow" {
				if m := yamlVersionVar.FindStringSubmatch(code); m != nil {
					out = append(out, fmt.Sprintf("line %d: %s set to a literal version: %s", n, m[1], strings.TrimSpace(code)))
				}
				if m := yamlImage.FindStringSubmatch(code); m != nil && strings.ContainsAny(m[2], ":@") && !strings.Contains(m[2], "@sha256:") {
					out = append(out, fmt.Sprintf("line %d: %s %s names an image by tag; pin it by digest from versions.env: %s", n, m[1], m[2], strings.TrimSpace(code)))
				}
				if ref, bad := unpinnedUses(code); bad {
					out = append(out, fmt.Sprintf("line %d: uses %s is not pinned to a full commit SHA", n, ref))
				}
			}
		case "dockerfile":
			if strings.HasPrefix(strings.TrimSpace(code), "#") {
				continue
			}
			if atVersion.MatchString(code) {
				out = append(out, fmt.Sprintf("line %d: a literal version after @: %s", n, strings.TrimSpace(code)))
			}
			if downloadVersion.MatchString(code) {
				out = append(out, fmt.Sprintf("line %d: a literal version in a download URL: %s", n, strings.TrimSpace(code)))
			}
			if m := shellVersionVar.FindStringSubmatch(code); m != nil && !dockerArgDefault.MatchString(code) {
				out = append(out, fmt.Sprintf("line %d: %s set to a literal version: %s", n, m[1], strings.TrimSpace(code)))
			}
			for _, p := range packagePins(code) {
				out = append(out, fmt.Sprintf("line %d: a package pinned at a literal version (%s): %s", n, p, strings.TrimSpace(code)))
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
