package rules

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// The check's model of Terragrunt's directory functions, compared with what
// `terragrunt render` reports for the same bundle. Rules resolve paths with these
// values, so where the model is wrong a path can look inside the bundle to the
// check and be outside it for Terragrunt.

// dirFuncs are the functions compared, by input name suffix.
var dirFuncs = map[string]string{
	"orig":     "get_original_terragrunt_dir()",
	"tg":       "get_terragrunt_dir()",
	"parent":   "get_parent_terragrunt_dir()",
	"fipf":     `find_in_parent_folders("marker.hcl")`,
	"relto":    "path_relative_to_include()",
	"relfrom":  "path_relative_from_include()",
	"repo":     "get_repo_root()",
	"fromrepo": "get_path_from_repo_root()",
	"torepo":   "get_path_to_repo_root()",
}

// prefixes maps each input prefix to the file it is computed in.
var prefixes = map[string]string{
	"unit":     "live/app/terragrunt.hcl",
	"inc":      "root.hcl",
	"read":     "shared/x/common.hcl",
	"other":    "other/y/terragrunt.hcl",
	"otherinc": "other/other.hcl",
}

// renderBundle has a unit that includes a file, reads a shared file, and reads
// another unit's configuration that itself includes a file. Every file reports
// what each directory function returns where it is evaluated. marker.hcl is in
// several directories, so find_in_parent_folders shows where its search starts.
func renderBundle() map[string]string {
	assign := func(prefix, indent string) string {
		var b strings.Builder
		for _, suffix := range sortedKeys(setOf(keysOf(dirFuncs)...)) {
			name := suffix
			if prefix != "" {
				name = prefix + "_" + suffix
			}
			b.WriteString(indent + name + " = " + dirFuncs[suffix] + "\n")
		}
		return b.String()
	}
	var unit strings.Builder
	unit.WriteString("include \"root\" {\n  path = find_in_parent_folders(\"root.hcl\")\n}\n")
	unit.WriteString("locals {\n  shared = read_terragrunt_config(\"../../shared/x/common.hcl\")\n  other  = read_terragrunt_config(\"../../other/y/terragrunt.hcl\")\n}\n")
	unit.WriteString("inputs = {\n" + assign("unit", "  "))
	for _, suffix := range keysOf(dirFuncs) {
		unit.WriteString("  read_" + suffix + " = local.shared.locals." + suffix + "\n")
		unit.WriteString("  other_" + suffix + " = local.other.locals." + suffix + "\n")
		unit.WriteString("  otherinc_" + suffix + " = local.other.inputs.otherinc_" + suffix + "\n")
	}
	unit.WriteString("}\n")
	return map[string]string{
		"live/app/terragrunt.hcl": unit.String(),
		"root.hcl":                "inputs = {\n" + assign("inc", "  ") + "}\n",
		"shared/x/common.hcl":     "locals {\n" + assign("", "  ") + "}\n",
		"other/y/terragrunt.hcl": "include \"root\" {\n  path = find_in_parent_folders(\"other.hcl\")\n}\n" +
			"locals {\n" + assign("", "  ") + "}\n",
		"other/other.hcl":   "inputs = {\n" + assign("otherinc", "  ") + "}\n",
		"marker.hcl":        "locals {}\n",
		"live/marker.hcl":   "locals {}\n",
		"shared/marker.hcl": "locals {}\n",
		"other/marker.hcl":  "locals {}\n",
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestDirectoryFunctionsMatchRender(t *testing.T) {
	if testing.Short() && !testtools.Required() {
		t.Skip("runs terragrunt")
	}
	bin := testtools.Require(t, "terragrunt")
	git := testtools.Require(t, "git")
	root := t.TempDir()
	files := map[string][]byte{}
	for rel, text := range renderBundle() {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		files[rel] = []byte(text)
	}
	if got := Run(Input{Files: files}); len(got) != 0 {
		t.Fatalf("the bundle must pass the check:%s", show(got))
	}
	// The runner gives the bundle git metadata after the check, so that
	// get_repo_root works; do the same.
	cmd := exec.Command(git, "init", "-q", root) //nolint:gosec // git from PATH in a test
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}

	real := renderInputs(t, bin, root, "live/app")
	model := modelValues(t, files, "live/app")
	for prefix, file := range prefixes {
		for suffix := range dirFuncs {
			key := prefix + "_" + suffix
			want, ok := real[key]
			if !ok {
				t.Fatalf("render did not report %s", key)
			}
			got := model[file][suffix]
			if !reflect.DeepEqual(got, []string{want}) {
				t.Errorf("%s in %s: the check uses %v, terragrunt render reports %q", dirFuncs[suffix], file, got, want)
			}
		}
	}
}

// renderJSON runs terragrunt render in a unit and returns its JSON output.
func renderJSON(t *testing.T, bin, root, unit string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	home := t.TempDir()
	cmd := exec.CommandContext(ctx, bin, "render", "--format", "json", "--no-dependency-outputs", //nolint:gosec // terragrunt from PATH in a test
		"--non-interactive", "--no-color", "--no-hooks", "--no-auto-init")
	cmd.Dir = filepath.Join(root, filepath.FromSlash(unit))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, "cache")}
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("terragrunt render: %v\n%s", err, stderr)
	}
	return out
}

// renderInputs runs terragrunt render in a unit and returns its inputs, with
// absolute paths made relative to the bundle root.
func renderInputs(t *testing.T, bin, root, unit string) map[string]string {
	t.Helper()
	out := renderJSON(t, bin, root, unit)
	var cfg struct {
		Inputs map[string]string `json:"inputs"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("render output: %v\n%s", err, out)
	}
	var bases []string
	for _, r := range []string{root} {
		bases = append(bases, r)
		if e, err := filepath.EvalSymlinks(r); err == nil {
			bases = append(bases, e)
		}
	}
	rel := map[string]string{}
	for k, v := range cfg.Inputs {
		if !filepath.IsAbs(v) {
			rel[k] = v
			continue
		}
		for _, b := range bases {
			if r, err := filepath.Rel(b, v); err == nil && !strings.HasPrefix(r, "..") {
				rel[k] = filepath.ToSlash(r)
				break
			}
		}
		if _, ok := rel[k]; !ok {
			t.Fatalf("%s = %q is not under the bundle root %s", k, v, root)
		}
	}
	return rel
}

// modelValues returns, for each Terragrunt file, the bundle-relative values the
// check gives each directory function in the contexts reached from unit.
func modelValues(t *testing.T, files map[string][]byte, unit string) map[string]map[string][]string {
	t.Helper()
	b := newBundle(Input{Files: files})
	b.parseAll()
	b.collectModules()
	out := map[string]map[string][]string{}
	for _, c := range b.terragruntContexts() {
		if o, _ := b.rel(c.s.orig); o != unit {
			continue
		}
		if out[c.file] == nil {
			out[c.file] = map[string][]string{}
		}
		for suffix, call := range dirFuncs {
			e, diags := hclsyntax.ParseExpression([]byte(call), "x.hcl", hcl.Pos{Line: 1, Column: 1})
			if diags.HasErrors() {
				t.Fatal(diags)
			}
			ps, ok := c.s.pathStrings(e)
			if !ok || len(ps) != 1 {
				t.Fatalf("%s in %s is not known", call, c.file)
			}
			r := ps[0]
			if strings.HasPrefix(r, "/") {
				if r, ok = b.rel(ps[0]); !ok {
					t.Fatalf("%s in %s is outside the bundle: %s", call, c.file, ps[0])
				}
			}
			out[c.file][suffix] = appendSorted(out[c.file][suffix], r)
		}
	}
	return out
}

func appendSorted(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	list = append(list, s)
	sort.Strings(list)
	return list
}
