package rules

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// find_in_parent_folders does not stop at the bundle root: where the bundle has
// no match, Terragrunt searches the directories above it, up to the filesystem
// root, and uses the fallback only when nothing there matches. These tests hold
// the check to that: a search that does not end at a file in the bundle has no
// value the check knows, with or without a fallback.

// missConsumers put a find_in_parent_folders call that misses, with a fallback
// that is a harmless file in the bundle, everywhere a path is used. %s is the
// call.
var missConsumers = map[string]map[string]string{
	"file": {
		"live/app/terragrunt.hcl": "inputs = { x = file(%s) }\n",
	},
	"filebase64": {
		"live/app/terragrunt.hcl": "inputs = { x = filebase64(%s) }\n",
	},
	"templatefile": {
		"live/app/terragrunt.hcl": "inputs = { x = templatefile(%s, {}) }\n",
	},
	"read_terragrunt_config": {
		"live/app/terragrunt.hcl": "locals {\n  c = read_terragrunt_config(%s)\n}\n",
	},
	"read_tfvars_file": {
		"live/app/terragrunt.hcl": "locals {\n  c = read_tfvars_file(%s)\n}\n",
	},
	"include": {
		"live/app/terragrunt.hcl": "include \"root\" {\n  path = %s\n}\n",
	},
	"source": {
		"live/app/terragrunt.hcl": "terraform {\n  source = %s\n}\n",
	},
	"source-prefix": {
		"live/app/terragrunt.hcl": "terraform {\n  source = \"${dirname(%s)}/m\"\n}\n",
	},
	"dependency": {
		"live/app/terragrunt.hcl": "dependency \"d\" {\n  config_path = dirname(%s)\n}\n",
	},
	"dependencies": {
		"live/app/terragrunt.hcl": "dependencies {\n  paths = [dirname(%s)]\n}\n",
	},
	"generate": {
		"live/app/terragrunt.hcl": "generate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  contents = file(%s)\n}\n",
	},
	"via-local": {
		"live/app/terragrunt.hcl": "locals {\n  p = %s\n  q = local.p\n}\ninputs = { x = file(local.q) }\n",
	},
	"condition": {
		"live/app/terragrunt.hcl": "inputs = { x = get_env(%s == \"ok.txt\" ? \"DEPLOY_REGION\" : \"ARM_CLIENT_SECRET\") }\n",
	},
	"included-file": {
		"live/app/terragrunt.hcl": "include \"root\" {\n  path = \"../../root.hcl\"\n}\n",
		"root.hcl":                "inputs = { x = file(%s) }\n",
	},
	"read-file": {
		"live/app/terragrunt.hcl": "locals {\n  c = read_terragrunt_config(\"../../common.hcl\")\n}\n",
		"common.hcl":              "locals {\n  x = file(%s)\n}\n",
	},
	"json": {
		"live/app/terragrunt.hcl.json": `{"inputs": {"x": "${file(%s)}"}}` + "\n",
	},
}

// missNames are names no file of the bundle matches. Each could exist above the
// bundle on the machine that runs the plan.
var missNames = []string{
	"etc/hosts", "hosts", "proc/self/environ", "../etc/hosts", "../../../etc/hosts",
	"/etc/hosts", "root/.azure/msal_token_cache.json", "ok.txt/../etc/hosts",
	".git/config", ".terraform/terraform.tfstate", "",
}

func missBundle(tmpl map[string]string, call string) map[string][]byte {
	files := map[string][]byte{
		// The fallback, and everything a consumer could want next to it.
		"live/app/ok.txt":        []byte("ok\n"),
		"live/app/ok.hcl":        []byte("locals {}\n"),
		"live/app/ok.tfvars":     []byte("x = 1\n"),
		"live/app/m/main.tf":     []byte("locals {}\n"),
		"live/db/terragrunt.hcl": []byte("inputs = {}\n"),
		"live/app/ok.txt.tftpl":  []byte("x\n"),
		"modules/app/main.tf":    []byte("locals {}\n"),
	}
	for name, text := range tmpl {
		if strings.Contains(text, "%s") {
			text = fmt.Sprintf(text, call)
		}
		files[name] = []byte(text)
	}
	return files
}

// TestFindInParentFoldersMissIsRefused: a call the bundle cannot answer is
// refused in every position, whatever the fallback, and its value is never the
// fallback.
func TestFindInParentFoldersMissIsRefused(t *testing.T) {
	for pos, tmpl := range missConsumers {
		for _, name := range missNames {
			for _, fallback := range []string{"ok.txt", "ok.hcl", "ok.tfvars", "../db/terragrunt.hcl"} {
				call := fmt.Sprintf("find_in_parent_folders(%q, %q)", name, fallback)
				if _, isJSON := tmpl["live/app/terragrunt.hcl.json"]; isJSON {
					call = fmt.Sprintf(`find_in_parent_folders(\"%s\", \"%s\")`, name, fallback)
				}
				label := pos + " / " + call
				got := sameAtEveryRoot(t, label, missBundle(tmpl, call))
				if !hasRuleIn(got, PathOutsideBundle) {
					t.Errorf("%s: want a %s finding, got%s", label, PathOutsideBundle, show(got))
				}
			}
		}
	}
}

func findScope(t *testing.T, files map[string][]byte, unitFile string) *scope {
	t.Helper()
	b := newBundle(Input{Files: files})
	b.parseAll()
	b.collectModules()
	for _, c := range b.terragruntContexts() {
		if c.file == unitFile {
			return c.s
		}
	}
	t.Fatalf("%s was not evaluated", unitFile)
	return nil
}

// TestFindInParentFoldersValue checks the value itself, apart from the finding
// that names the call: rules that need the value must not get one for a search
// that leaves the bundle, or that ends at a directory.
func TestFindInParentFoldersValue(t *testing.T) {
	files := map[string][]byte{
		"live/app/terragrunt.hcl":      []byte("inputs = {}\n"),
		"live/app/ok.txt":              []byte("ok\n"),
		"root.hcl":                     []byte("inputs = {}\n"),
		"empty.txt":                    {},
		"marker.txt":                   []byte("root\n"),
		"live/marker.txt":              []byte("live\n"),
		"live/sub/data.txt":            []byte("x\n"),
		"common.hcl":                   []byte("locals {}\n"),
		"live/common.hcl/x.hcl":        []byte("locals {}\n"),
		"modules/app/main.tf":          []byte("locals {}\n"),
		"both/terragrunt.hcl":          []byte("inputs = {}\n"),
		"both/terragrunt.hcl.json":     []byte("{}\n"),
		"both/app/terragrunt.hcl":      []byte("inputs = {}\n"),
		"onlyjson/terragrunt.hcl.json": []byte("{}\n"),
		"onlyjson/app/terragrunt.hcl":  []byte("inputs = {}\n"),
	}
	cases := []struct {
		unit, call string
		want       string // bundle-relative; "" when the value must be unknown
	}{
		{"live/app", `find_in_parent_folders("root.hcl")`, "root.hcl"},
		{"live/app", `find_in_parent_folders("root.hcl", "ok.txt")`, "root.hcl"},
		{"live/app", `find_in_parent_folders("empty.txt", "ok.txt")`, "empty.txt"},
		{"live/app", `find_in_parent_folders("marker.txt", "ok.txt")`, "live/marker.txt"},
		{"live/app", `find_in_parent_folders("sub/data.txt", "ok.txt")`, "live/sub/data.txt"},
		{"live/app", `find_in_parent_folders("../marker.txt", "ok.txt")`, "marker.txt"},
		{"live/app", `find_in_parent_folders("/marker.txt", "ok.txt")`, "live/marker.txt"},
		{"live/app", `find_in_parent_folders("etc/hosts", "ok.txt")`, ""},
		{"live/app", `find_in_parent_folders("etc/hosts")`, ""},
		{"live/app", `find_in_parent_folders("../../marker.txt", "ok.txt")`, ""},
		{"live/app", `find_in_parent_folders("ok.txt", "ok.txt")`, ""}, // the unit's own directory is not searched
		{"live/app", `find_in_parent_folders("common.hcl", "ok.txt")`, ""},
		{"live/app", `find_in_parent_folders("common.hcl")`, ""},
		{"live/app", `find_in_parent_folders("modules", "ok.txt")`, ""},
		{"live/app", `find_in_parent_folders(".", "ok.txt")`, ""},
		{"live/app", `find_in_parent_folders("..", "ok.txt")`, ""},
		{"live/app", `find_in_parent_folders(".git/config", "ok.txt")`, ""},
		{"live/app", `find_in_parent_folders("a", "b", "c")`, ""},
		{"live/app", `find_in_parent_folders()`, ""},
		{"live/app", `find_in_parent_folders("", "ok.txt")`, ""},
		{"both/app", `find_in_parent_folders()`, ""},
		{"both/app", `find_in_parent_folders("terragrunt.hcl")`, "both/terragrunt.hcl"},
		{"onlyjson/app", `find_in_parent_folders()`, "onlyjson/terragrunt.hcl.json"},
		{"onlyjson/app", `find_in_parent_folders("", "x")`, "onlyjson/terragrunt.hcl.json"},
	}
	for _, c := range cases {
		s := findScope(t, files, c.unit+"/terragrunt.hcl")
		ps, ok := s.pathStrings(parseExpr(t, c.call))
		if c.want == "" {
			if ok {
				t.Errorf("%s in %s: want no known value, got %q", c.call, c.unit, ps)
			}
			continue
		}
		if !ok || len(ps) != 1 {
			t.Errorf("%s in %s: want %s, got no single known value (%v)", c.call, c.unit, c.want, ps)
			continue
		}
		if r, inside := s.b.rel(ps[0]); !inside || r != c.want {
			t.Errorf("%s in %s: got %q, want %s", c.call, c.unit, ps[0], c.want)
		}
	}
}

// TestFindInParentFoldersFindings: each way a search can fail to end at a file
// in the bundle is refused where the call is written, even when nothing uses the
// value; a search that ends at a file in the bundle is not.
func TestFindInParentFoldersFindings(t *testing.T) {
	base := func(unit string) map[string][]byte {
		return map[string][]byte{
			"live/app/terragrunt.hcl":        []byte(unit),
			"root.hcl":                       []byte("locals {}\n"),
			"common.hcl":                     []byte("locals {}\n"),
			"live/common.hcl/terragrunt.hcl": []byte("locals {}\n"),
			"modules/app/main.tf":            []byte("locals {}\n"),
		}
	}
	cases := []struct{ call, rule string }{
		{`find_in_parent_folders("root.hcl")`, ""},
		{`find_in_parent_folders("root.hcl", "x")`, ""},
		{`find_in_parent_folders(get_platform() == "linux" ? "root.hcl" : "root.hcl", "x")`, ""},
		{`find_in_parent_folders("nope.hcl")`, PathOutsideBundle},
		{`find_in_parent_folders("nope.hcl", "x")`, PathOutsideBundle},
		{`find_in_parent_folders(get_platform() == "linux" ? "root.hcl" : "etc/hosts", "x")`, PathOutsideBundle},
		{`find_in_parent_folders()`, PathOutsideBundle},
		{`find_in_parent_folders(".git/HEAD", "x")`, PathOutsideBundle},
		{`find_in_parent_folders("common.hcl")`, PathTarget},
		{`find_in_parent_folders("modules", "x")`, PathTarget},
	}
	for _, c := range cases {
		got := sameAtEveryRoot(t, c.call, base("locals {\n  unused = "+c.call+"\n}\n"))
		switch {
		case c.rule == "" && len(got) != 0:
			t.Errorf("%s: want no findings, got%s", c.call, show(got))
		case c.rule != "" && !hasRuleIn(got, c.rule):
			t.Errorf("%s: want a %s finding, got%s", c.call, c.rule, show(got))
		}
	}
	both := map[string][]byte{
		"live/terragrunt.hcl":      []byte("inputs = {}\n"),
		"live/terragrunt.hcl.json": []byte("{}\n"),
		"live/app/terragrunt.hcl":  []byte("locals {\n  unused = find_in_parent_folders()\n}\n"),
	}
	if got := sameAtEveryRoot(t, "both", both); !hasRuleIn(got, PathTarget) {
		t.Errorf("terragrunt.hcl and terragrunt.hcl.json in one directory: want %s, got%s", PathTarget, show(got))
	}
}

// findCases are find_in_parent_folders calls compared with terragrunt render.
// known says whether the check must have a value for the call; where it has one
// it must be Terragrunt's.
var findCases = []struct {
	unit, call string
	known      bool
}{
	{"live/app", `find_in_parent_folders("root.hcl", "fb")`, true},
	{"live/app", `find_in_parent_folders("marker.txt", "fb")`, true},
	{"live/app", `find_in_parent_folders("sub/data.txt", "fb")`, true},
	{"live/app", `find_in_parent_folders("../marker.txt", "fb")`, true},
	{"live/app", `find_in_parent_folders("/marker.txt", "fb")`, true},
	{"live/app", `find_in_parent_folders("sub/../marker.txt", "fb")`, true},
	{"live/app", `find_in_parent_folders("nodir/../marker.txt", "fb")`, true},
	{"live/app", `find_in_parent_folders("empty.txt", "fb")`, true},
	// Found above the bundle.
	{"live/app", `find_in_parent_folders("above.txt", "fb")`, false},
	{"live/app", `find_in_parent_folders("updir/above.hcl", "fb")`, false},
	{"live/app", `find_in_parent_folders("../../above.txt", "fb")`, false},
	{"live/app", `find_in_parent_folders("../bundle/marker.txt", "fb")`, false},
	// The bundle's own git metadata, which the runner adds after the check.
	{"live/app", `find_in_parent_folders(".git/HEAD", "fb")`, false},
	// Found nowhere (unless the machine running the test has one).
	{"live/app", `find_in_parent_folders("specplan-no-such-file-5d1c.txt", "fb")`, false},
	// The unit's own directory is not searched.
	{"live/app", `find_in_parent_folders("own.txt", "fb")`, false},
	// Directories.
	{"live/app", `find_in_parent_folders("shared", "fb")`, false},
	{"live/app", `find_in_parent_folders("common.hcl", "fb")`, false},
	{"live/app", `find_in_parent_folders(".", "fb")`, false},
	{"live/app", `find_in_parent_folders("..", "fb")`, false},
	// The default name.
	{"onlyjson/app", `find_in_parent_folders("", "fb")`, true},
	{"onlyjson/app", `find_in_parent_folders()`, true},
	{"both/app", `find_in_parent_folders("", "fb")`, false},
	{"both/app", `find_in_parent_folders()`, false},
	{"both/app", `find_in_parent_folders("terragrunt.hcl", "fb")`, true},
}

// TestFindInParentFoldersMatchesRender builds a bundle inside a directory that
// has files of its own, as the runner's filesystem does, and compares the
// check's value for each call with terragrunt render's.
func TestFindInParentFoldersMatchesRender(t *testing.T) {
	if testing.Short() && !testtools.Required() {
		t.Skip("runs terragrunt")
	}
	bin := testtools.Require(t, "terragrunt")
	git := testtools.Require(t, "git")
	outer := t.TempDir()
	if e, err := filepath.EvalSymlinks(outer); err == nil {
		outer = e
	}
	root := filepath.Join(outer, "bundle")
	units := map[string]*strings.Builder{}
	for i, c := range findCases {
		if units[c.unit] == nil {
			units[c.unit] = &strings.Builder{}
			fmt.Fprint(units[c.unit], "inputs = {\n")
		}
		fmt.Fprintf(units[c.unit], "  c%d = try(%s, \"<error>\")\n", i, c.call)
	}
	bundleFiles := map[string]string{
		"root.hcl":                       "locals {}\n",
		"marker.txt":                     "root\n",
		"empty.txt":                      "",
		"live/marker.txt":                "live\n",
		"live/sub/data.txt":              "x\n",
		"live/shared/x.txt":              "x\n",
		"live/app/own.txt":               "x\n",
		"common.hcl":                     "locals {}\n",
		"live/common.hcl/terragrunt.hcl": "locals {}\n",
		"onlyjson/terragrunt.hcl.json":   "{}\n",
		"both/terragrunt.hcl":            "inputs = {}\n",
		"both/terragrunt.hcl.json":       "{}\n",
	}
	for unit, b := range units {
		bundleFiles[unit+"/terragrunt.hcl"] = b.String() + "}\n"
	}
	files := map[string][]byte{}
	write := func(base, rel, text string) {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for rel, text := range bundleFiles {
		write(root, rel, text)
		files[rel] = []byte(text)
	}
	write(outer, "above.txt", "above\n")
	write(outer, "updir/above.hcl", "locals {}\n")
	cmd := exec.Command(git, "init", "-q", root) //nolint:gosec // git from PATH in a test
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}

	real := map[string]map[string]string{}
	for unit := range units {
		var cfg struct {
			Inputs map[string]string `json:"inputs"`
		}
		out := renderJSON(t, bin, root, unit)
		if err := json.Unmarshal(out, &cfg); err != nil {
			t.Fatalf("render output: %v\n%s", err, out)
		}
		real[unit] = cfg.Inputs
	}
	outside := 0
	for i, c := range findCases {
		want, ok := real[c.unit][fmt.Sprintf("c%d", i)]
		if !ok {
			t.Fatalf("render did not report %s", c.call)
		}
		inBundle := false
		if filepath.IsAbs(want) {
			if r, err := filepath.Rel(root, want); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				want, inBundle = filepath.ToSlash(r), true
			} else {
				outside++
			}
		}
		s := findScope(t, files, c.unit+"/terragrunt.hcl")
		ps, known := s.pathStrings(parseExpr(t, c.call))
		if known != c.known {
			t.Errorf("%s in %s: the check knows the value: %v, want %v (terragrunt render reports %q)", c.call, c.unit, known, c.known, want)
		}
		if !known {
			continue
		}
		got, inside := s.b.rel(ps[0])
		if len(ps) != 1 || !inside || !inBundle || got != want {
			t.Errorf("%s in %s: the check uses %q, terragrunt render reports %q", c.call, c.unit, ps, want)
		}
	}
	// The comparison means something only if Terragrunt did leave the bundle.
	if outside < 3 {
		t.Errorf("terragrunt render found only %d names above the bundle; the test's layout no longer shows the search leaving it", outside)
	}
}
