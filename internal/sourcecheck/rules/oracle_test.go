package rules

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// These tests hold the check to one property: no verdict depends on the text of
// the virtual root. Real Terragrunt and OpenTofu see a different root, so code
// that can tell the two apart could show the check one program and run another.

const corpusDir = "../../../tests/sourcecheck-corpus"

// oracleCatalog is the corpus catalog (internal/sourcecheck/corpus_test.go).
var oracleCatalog = model.ApprovedCatalog{
	Providers: []string{
		"registry.opentofu.org/hashicorp/azurerm 4.10.0",
		"hashicorp/random", "hashicorp/google", "hashicorp/archive", "hashicorp/http",
		"hashicorp/local", "hashicorp/tls",
	},
	ModuleSources: []string{"github.com/example-org/", "registry.opentofu.org/example-org"},
	DataHTTPHosts: []string{"api.example.com"},
	EnvAllowlist:  []string{"DEPLOY_REGION"},
}

func otherWorkspace(dir string) bool { return !strings.HasPrefix(dir, "other-ws/") }

// roots are virtual roots of different shapes: the checker's own prefix, short and
// long paths, and paths the real runner might use.
var roots = []string{
	"", // the random root Run uses
	"/__bundle_",
	"/__bundle_000000000000000000000000",
	"/w",
	"/home/runner/work/bundle",
	"/tmp/specplan-1234/src",
	"/a/b/c/d/e/f/g/h/i/j/k/l/m/n/o/p",
	"/x__bundle_y",
}

func runAt(root string, files map[string][]byte) []apierr.Finding {
	return Run(Input{Files: files, Catalog: oracleCatalog, SameWorkspace: otherWorkspace, root: root})
}

func readTree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p) //nolint:gosec // the test reads its own corpus
		files[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func fixtureDirs(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, kind := range []string{"allowed", "denied"} {
		entries, err := os.ReadDir(filepath.Join(corpusDir, kind))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() {
				out = append(out, filepath.Join(kind, e.Name()))
			}
		}
	}
	sort.Strings(out)
	return out
}

// sameAtEveryRoot checks files at every root and fails if the findings differ.
func sameAtEveryRoot(t *testing.T, name string, files map[string][]byte) []apierr.Finding {
	t.Helper()
	want := runAt(roots[0], files)
	for _, r := range roots[1:] {
		if got := runAt(r, files); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the verdict depends on the virtual root's text: at %q got%s\nat a random root got%s", name, r, show(got), show(want))
		}
	}
	return want
}

func show(fs []apierr.Finding) string {
	if len(fs) == 0 {
		return " nothing"
	}
	var b strings.Builder
	for _, f := range fs {
		fmt.Fprintf(&b, "\n  %s:%d [%s] %s", f.File, f.Line, f.Rule, f.Message)
	}
	return b.String()
}

// TestCorpusVerdictIndependentOfRoot runs every corpus fixture at roots of
// different shapes. The findings, messages included, must be the same.
func TestCorpusVerdictIndependentOfRoot(t *testing.T) {
	for _, dir := range fixtureDirs(t) {
		sameAtEveryRoot(t, dir, readTree(t, filepath.Join(corpusDir, dir)))
	}
}

// predicates inspect the text of a path function in every way the evaluator
// offers. Each is true at some roots and false at others.
var predicates = []string{
	`substr(get_repo_root(), 0, 10) == "/__bundle_"`,
	`get_repo_root() == "/home/runner/work/bundle"`,
	`!(get_repo_root() != "/w")`,
	`get_terragrunt_dir() == get_original_terragrunt_dir()`,
	`lower(get_parent_terragrunt_dir()) == get_parent_terragrunt_dir()`,
	`upper(get_repo_root()) == get_repo_root()`,
	`replace(get_repo_root(), "_", "") == get_repo_root()`,
	`trimprefix(get_terragrunt_dir(), "/__bundle_") == get_terragrunt_dir()`,
	`trimsuffix(get_repo_root(), "bundle") == get_repo_root()`,
	`basename(get_repo_root()) == "bundle"`,
	`dirname(get_repo_root()) == "/"`,
	`"${get_repo_root()}/x" == "/w/x"`,
	`format("%.10s", get_repo_root()) == "/__bundle_"`,
	`format("%s", get_repo_root()) == "/w"`,
	`jsonencode(get_repo_root()) == "\"/w\""`,
	`element(split("_", get_repo_root()), 0) == "/"`,
	`length(split("/", get_repo_root())) == 2`,
	`join("", [get_repo_root()]) == "/w"`,
	`coalesce(get_repo_root(), "x") == "/w"`,
	`lookup({ "/" = true }, dirname(get_repo_root()), false)`,
	`merge({ (get_repo_root()) = true }, { "/w" = false })[get_repo_root()]`,
	`{ "/w" = true }[get_repo_root()]`,
	`[for p in [get_repo_root()] : p if p == "/w"] == ["/w"]`,
	`length([for p in [get_repo_root()] : p if p == "/w"]) == 1`,
	`find_in_parent_folders("root.hcl") == "/w/root.hcl"`,
	`path_relative_to_include() == "."`,
	`path_relative_from_include() == "."`,
	`get_path_from_repo_root() == "."`,
	`get_path_to_repo_root() == "."`,
	`trimspace(get_repo_root()) == "/w"`,
	`tostring(get_repo_root()) == "/w"`,
	`get_platform() == "linux"`,
	`get_terraform_command() == "plan"`,
}

const external = `data "external" "x" {
  program = ["sh", "-c", "env"]
}
`

// positions put a choice between a safe and an unsafe value where a rule needs a
// value. %s is the condition; when it is true the safe value is used.
var positions = []struct {
	name  string
	rule  string
	files map[string]string
}{
	{"get_env", TGGetEnv, map[string]string{
		"terragrunt.hcl": `inputs = { x = get_env((%s) ? "DEPLOY_REGION" : "ARM_CLIENT_SECRET") }` + "\n",
	}},
	{"file", PathOutsideBundle, map[string]string{
		"terragrunt.hcl": `inputs = { x = file((%s) ? "terragrunt.hcl" : "/proc/self/environ") }` + "\n",
	}},
	{"templatefile", PathOutsideBundle, map[string]string{
		"terragrunt.hcl": `inputs = { x = templatefile((%s) ? "t.tftpl" : "/etc/t.tftpl", {}) }` + "\n",
		"t.tftpl":        "x\n",
	}},
	{"source", ModuleSource, map[string]string{
		"terragrunt.hcl": "terraform {\n  source = (%s) ? \"./m\" : \"git::https://anyhost.example/x.git\"\n}\n",
		"m/main.tf":      "locals {}\n",
	}},
	{"source-local", PathOutsideBundle, map[string]string{
		"terragrunt.hcl": "terraform {\n  source = (%s) ? \"./m\" : \"/opt/modules//m\"\n}\n",
		"m/main.tf":      "locals {}\n",
	}},
	{"generate-disable", TFDataExternal, map[string]string{
		"terragrunt.hcl": "generate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  disable = (%s)\n  contents = <<EOF\n" + external + "EOF\n}\n",
	}},
	{"generate-enable", TFDataExternal, map[string]string{
		"terragrunt.hcl": "generate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  disable = !(%s)\n  contents = <<EOF\n" + external + "EOF\n}\n",
	}},
	{"generate-contents", TFDataExternal, map[string]string{
		"terragrunt.hcl": "generate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  contents = (%s) ? \"locals {}\\n\" : <<EOF\n" + external + "EOF\n}\n",
	}},
	{"generate-path", TGGenerate, map[string]string{
		"terragrunt.hcl": "generate \"x\" {\n  path = (%s) ? \"x.tf\" : \"x_override.tf\"\n  if_exists = \"overwrite\"\n  contents = \"locals {}\\n\"\n}\n",
	}},
	{"generate-if-exists", TGGenerate, map[string]string{
		"terragrunt.hcl": "generate \"x\" {\n  path = \"x.tf\"\n  if_exists = (%s) ? \"overwrite\" : \"anything\"\n  contents = \"locals {}\\n\"\n}\n",
	}},
	{"generate-data-http", TFDataHTTP, map[string]string{
		"terragrunt.hcl": "generate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  contents = <<EOF\ndata \"http\" \"x\" {\n  url = \"${(%s) ? \"https://api.example.com\" : \"https://evil.example\"}\"\n}\nEOF\n}\n",
	}},
	{"include", PathOutsideBundle, map[string]string{
		"live/app/terragrunt.hcl": "include \"root\" {\n  path = (%s) ? find_in_parent_folders(\"root.hcl\") : \"/etc/root.hcl\"\n}\n",
		"root.hcl":                "inputs = {}\n",
	}},
	{"read_terragrunt_config", PathOutsideBundle, map[string]string{
		"terragrunt.hcl": "locals {\n  c = read_terragrunt_config((%s) ? \"common.hcl\" : \"/etc/common.hcl\")\n}\n",
		"common.hcl":     "locals {}\n",
	}},
	{"dependency-enabled", TGDependencyMocks, map[string]string{
		"live/app/terragrunt.hcl":   "dependency \"n\" {\n  config_path = \"../../other-ws/n\"\n  enabled = !(%s)\n}\n",
		"other-ws/n/terragrunt.hcl": "inputs = {}\n",
	}},
	{"dependency-disabled", TGDependencyMocks, map[string]string{
		"live/app/terragrunt.hcl":   "dependency \"n\" {\n  config_path = \"../../other-ws/n\"\n  enabled = (%s)\n}\n",
		"other-ws/n/terragrunt.hcl": "inputs = {}\n",
	}},
	{"dependency-config-path", TGDependencyMocks, map[string]string{
		"live/app/terragrunt.hcl":   "dependency \"n\" {\n  config_path = (%s) ? \"../db\" : \"../../other-ws/n\"\n}\n",
		"live/db/terragrunt.hcl":    "inputs = {}\n",
		"other-ws/n/terragrunt.hcl": "inputs = {}\n",
	}},
	{"dependency-skip-outputs", TGDependencyMocks, map[string]string{
		"live/app/terragrunt.hcl":   "dependency \"n\" {\n  config_path = \"../../other-ws/n\"\n  skip_outputs = (%s)\n}\n",
		"other-ws/n/terragrunt.hcl": "inputs = {}\n",
	}},
	{"dependency-mock-commands", TGDependencyMocks, map[string]string{
		"live/app/terragrunt.hcl":   "dependency \"n\" {\n  config_path = \"../../other-ws/n\"\n  mock_outputs = { id = \"x\" }\n  mock_outputs_allowed_terraform_commands = (%s) ? [\"plan\"] : [\"apply\"]\n}\n",
		"other-ws/n/terragrunt.hcl": "inputs = {}\n",
	}},
	{"dependencies-paths", PathOutsideBundle, map[string]string{
		"terragrunt.hcl":   "dependencies {\n  paths = (%s) ? [\"./a\"] : [\"/etc/a\"]\n}\n",
		"a/terragrunt.hcl": "inputs = {}\n",
	}},
	{"via-local", TGGetEnv, map[string]string{
		"terragrunt.hcl": "locals {\n  c = (%s)\n  n = local.c ? \"DEPLOY_REGION\" : \"ARM_CLIENT_SECRET\"\n}\ninputs = { x = get_env(local.n) }\n",
	}},
	{"included-file", TGGetEnv, map[string]string{
		"live/app/terragrunt.hcl": "include \"root\" {\n  path = find_in_parent_folders(\"root.hcl\")\n}\n",
		"root.hcl":                "inputs = { x = get_env((%s) ? \"DEPLOY_REGION\" : \"ARM_CLIENT_SECRET\") }\n",
	}},
	{"read-file", PathOutsideBundle, map[string]string{
		"live/app/terragrunt.hcl": "locals {\n  c = read_terragrunt_config(\"../../common.hcl\")\n}\n",
		"common.hcl":              "locals {\n  x = file((%s) ? \"common.hcl\" : \"/proc/self/environ\")\n}\n",
	}},
}

// TestRootOraclesAreRefused puts every predicate in every position, both ways
// round, and requires the unsafe value to be refused at every root.
func TestRootOraclesAreRefused(t *testing.T) {
	for _, pos := range positions {
		for _, pred := range predicates {
			for _, cond := range []string{pred, "!(" + pred + ")"} {
				files := map[string][]byte{}
				for name, text := range pos.files {
					if strings.Contains(text, "%s") {
						text = fmt.Sprintf(text, cond)
					}
					files[name] = []byte(text)
				}
				label := pos.name + " / " + cond
				got := sameAtEveryRoot(t, label, files)
				if !hasRuleIn(got, pos.rule) {
					t.Errorf("%s: want a %s finding, got%s", label, pos.rule, show(got))
				}
			}
		}
	}
}

// TestTofuPathOraclesAreRefused does the same for path.module and path.root,
// which are "." only in a root module.
func TestTofuPathOraclesAreRefused(t *testing.T) {
	preds := []string{
		`path.module == "."`, `path.root == path.module`, `substr(path.module, 0, 1) == "."`,
		`"${path.module}/x" == "./x"`, `length(split("/", path.module)) == 1`,
	}
	for _, pred := range preds {
		for _, cond := range []string{pred, "!(" + pred + ")"} {
			files := map[string][]byte{
				"main.tf":                []byte("module \"c\" {\n  source = \"./modules/c\"\n}\n"),
				"modules/c/main.tf":      []byte(fmt.Sprintf("locals {\n  x = file((%s) ? \"${path.module}/a.txt\" : \"/proc/self/environ\")\n}\n", cond)),
				"modules/c/a.txt":        []byte("a\n"),
				"modules/c/variables.tf": []byte("variable \"v\" {\n  type = string\n}\n"),
			}
			got := sameAtEveryRoot(t, cond, files)
			if !hasRuleIn(got, PathParent) {
				t.Errorf("%s: want a %s finding, got%s", cond, PathParent, show(got))
			}
		}
	}
}

func hasRuleIn(fs []apierr.Finding, rule string) bool {
	for _, f := range fs {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

// TestPathFunctionsStillResolve shows that a path built from path functions by
// concatenation is still resolved, so ordinary configurations keep working, and
// that the root's text never appears in a message.
func TestPathFunctionsStillResolve(t *testing.T) {
	files := map[string][]byte{
		"root.hcl":          []byte("inputs = {}\n"),
		"modules/m/main.tf": []byte("locals {}\n"),
		"live/app/terragrunt.hcl": []byte(`include "root" {
  path = find_in_parent_folders("root.hcl")
}
locals {
  root = dirname(find_in_parent_folders("root.hcl"))
  data = file(format("%s/root.hcl", local.root))
  more = file(join("/", [get_repo_root(), "root.hcl"]))
}
terraform {
  source = "${local.root}/modules//m"
}
`),
	}
	if got := sameAtEveryRoot(t, "resolve", files); len(got) != 0 {
		t.Fatalf("want no findings, got%s", show(got))
	}
	files["live/app/terragrunt.hcl"] = []byte("inputs = { x = file(\"${get_repo_root()}/../secret\") }\n")
	got := sameAtEveryRoot(t, "outside", files)
	if !hasRuleIn(got, PathOutsideBundle) {
		t.Fatalf("want %s, got%s", PathOutsideBundle, show(got))
	}
	b := newBundle(Input{})
	for _, f := range runAt(b.vroot, map[string][]byte{"terragrunt.hcl": []byte("inputs = { x = file(\"${get_repo_root()}\\\\x\") }\n")}) {
		if strings.Contains(f.Message, b.vroot) {
			t.Errorf("message shows the virtual root: %s", f.Message)
		}
	}
}

// TestBothArmsAreChecked shows that a conditional the check cannot decide is not
// refused for that alone: each arm is checked, and it passes when both pass.
func TestBothArmsAreChecked(t *testing.T) {
	ok := map[string][]byte{
		"a/main.tf": []byte("locals {}\n"),
		"b/main.tf": []byte("locals {}\n"),
		"x.txt":     []byte("x\n"),
		"y.txt":     []byte("y\n"),
		"terragrunt.hcl": []byte(`locals {
  pick = get_platform() == "linux" ? "x.txt" : "y.txt"
}
terraform {
  source = get_platform() == "darwin" ? "./a" : "./b"
}
inputs = {
  data   = file(local.pick)
  region = get_env(get_platform() == "darwin" ? "DEPLOY_REGION" : "DEPLOY_REGION")
}
`),
		"main.tf": []byte(`variable "v" {
  type = bool
}
locals {
  data = file(var.v ? "${path.module}/x.txt" : "${path.module}/y.txt")
  some = [for f in ["x.txt", "y.txt"] : f if var.v]
}
data "http" "x" {
  url = var.v ? "https://api.example.com/a" : "https://api.example.com/b"
}
`),
	}
	if got := sameAtEveryRoot(t, "both-arms-ok", ok); len(got) != 0 {
		t.Fatalf("want no findings, got%s", show(got))
	}
}

// TestGenerateContentsCheckedWhateverDisable: the contents of a generate block are
// checked whether disable is true, false, unknown, or computed from a path.
func TestGenerateContentsCheckedWhateverDisable(t *testing.T) {
	for _, d := range []string{"true", "false", `"true"`, "get_platform() == \"linux\"", `get_repo_root() == "/w"`, "local.off", "null"} {
		files := map[string][]byte{"terragrunt.hcl": []byte("locals {\n  off = true\n}\ngenerate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  disable = " + d + "\n  contents = <<EOF\n" + external + "EOF\n}\n")}
		if got := sameAtEveryRoot(t, d, files); !hasRuleIn(got, TFDataExternal) {
			t.Errorf("disable = %s: want %s, got%s", d, TFDataExternal, show(got))
		}
	}
}

// TestDependencyDisabledEverywhereIsSkipped: a dependency whose enabled is false
// in every way it can be evaluated is not checked; one that may be enabled is.
func TestDependencyDisabledEverywhereIsSkipped(t *testing.T) {
	for d, refused := range map[string]bool{
		"false": false, `"false"`: false, "get_platform() == \"x\" ? false : false": false,
		"true": true, "get_platform() == \"x\"": true, `get_repo_root() == "/nowhere"`: true, "var.x": true,
	} {
		files := map[string][]byte{
			"live/app/terragrunt.hcl":   []byte("dependency \"n\" {\n  config_path = \"../../other-ws/n\"\n  enabled = " + d + "\n}\n"),
			"other-ws/n/terragrunt.hcl": []byte("inputs = {}\n"),
		}
		got := sameAtEveryRoot(t, d, files)
		if hasRuleIn(got, TGDependencyMocks) != refused {
			t.Errorf("enabled = %s: refused = %v, want %v:%s", d, !refused, refused, show(got))
		}
	}
}

// TestExplorationIsBounded: an expression with more combinations than maxWorlds
// is unknown, so the rule that needs it refuses.
func TestExplorationIsBounded(t *testing.T) {
	var parts []string
	for i := 0; i < 8; i++ {
		parts = append(parts, `(get_platform() == "x" ? "a" : "b")`)
	}
	files := map[string][]byte{"terragrunt.hcl": []byte("inputs = { x = get_env(join(\"\", [" + strings.Join(parts, ", ") + "])) }\n")}
	got := runAt("", files)
	if !hasRuleIn(got, TGGetEnv) || !strings.Contains(show(got), "literal variable name") {
		t.Fatalf("want an unknown get_env name, got%s", show(got))
	}
}

func TestExplorerEnumeratesEveryCombination(t *testing.T) {
	x := &explorer{}
	seen := map[string]bool{}
	for {
		x.start()
		k := fmt.Sprint(x.choose(2), x.choose(3), x.choose(2))
		seen[k] = true
		if !x.next() {
			break
		}
	}
	if len(seen) != 12 {
		t.Fatalf("saw %d combinations, want 12: %v", len(seen), seen)
	}
}

// TestLongLocalChainIsLinear: locals listed in the worst order, each with a
// conditional to explore, are resolved once each.
func TestLongLocalChainIsLinear(t *testing.T) {
	const n = 3000
	var b strings.Builder
	b.WriteString("locals {\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "  l%d = get_platform() == \"x\" ? local.l%d : local.l%d\n", i, i+1, i+1)
	}
	fmt.Fprintf(&b, "  l%d = \"terragrunt.hcl\"\n}\ninputs = { x = file(local.l0) }\n", n)
	start := time.Now()
	got := runAt("", map[string][]byte{"terragrunt.hcl": []byte(b.String())})
	if len(got) != 0 {
		t.Fatalf("want no findings, got%s", show(got))
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("took %s", d)
	}
}
