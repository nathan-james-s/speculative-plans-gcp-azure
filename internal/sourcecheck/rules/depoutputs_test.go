package rules

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
)

const depBlock = "dependency \"db\" {\n  config_path = \"../db\"\n}\n\n"

// depBundle is a unit live/app with the given terragrunt.hcl, beside a
// dependency live/db and any extra files.
func depBundle(unit string, extra map[string]string) map[string][]byte {
	files := map[string][]byte{
		"live/app/terragrunt.hcl": []byte(unit),
		"live/app/main.tf":        []byte("variable \"pw\" {\n  type = string\n}\n"),
		"live/db/terragrunt.hcl":  []byte("inputs = {}\n"),
		"live/db/main.tf":         []byte("output \"pw\" {\n  value     = \"x\"\n  sensitive = true\n}\n"),
	}
	for k, v := range extra {
		files[k] = []byte(v)
	}
	return files
}

func ruleFindings(fs []apierr.Finding, rule string) []apierr.Finding {
	var out []apierr.Finding
	for _, f := range fs {
		if f.Rule == rule {
			out = append(out, f)
		}
	}
	return out
}

func describeFindings(fs []apierr.Finding) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString("\n  " + f.File + ":" + itoaRules(f.Line) + " [" + f.Rule + "] " + f.Message)
	}
	return b.String()
}

func itoaRules(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

// commonWithDep is a configuration that reads dependency outputs, for
// read_terragrunt_config and include.
const commonWithDep = "dependency \"db\" {\n  config_path = \"../db\"\n}\n\ninputs = {\n  pw = dependency.db.outputs.pw\n}\n"

// TestDependencyOutputsRefused: a value that may carry a dependency's outputs
// is refused in every Terragrunt setting but an inputs value, however it gets
// there.
func TestDependencyOutputsRefused(t *testing.T) {
	cases := map[string]map[string][]byte{
		"generate disable": depBundle(depBlock+"generate \"g\" {\n  path      = \"g.tf\"\n  if_exists = \"overwrite\"\n  disable   = dependency.db.outputs.pw == \"x\"\n  contents  = \"\"\n}\n", nil),
		"generate disable through a conditional the check explores": depBundle(depBlock+"generate \"g\" {\n  path      = \"g.tf\"\n  if_exists = \"overwrite\"\n  disable   = startswith(dependency.db.outputs.pw, \"a\") ? true : false\n  contents  = \"\"\n}\n", nil),
		"generate hcl_fmt":                depBundle(depBlock+"generate \"g\" {\n  path      = \"g.tf\"\n  if_exists = \"overwrite\"\n  hcl_fmt   = length(dependency.db.outputs.pw) > 3\n  contents  = \"\"\n}\n", nil),
		"remote_state disable_init":       depBundle(depBlock+"remote_state {\n  backend      = \"gcs\"\n  disable_init = dependency.db.outputs.pw == \"x\"\n  config       = { bucket = \"b\", prefix = \"p\" }\n}\n", nil),
		"an input's name":                 depBundle(depBlock+"inputs = {\n  (dependency.db.outputs.pw) = \"x\"\n}\n", nil),
		"an input's name, explored":       depBundle(depBlock+"inputs = {\n  (startswith(dependency.db.outputs.pw, \"a\") ? \"pw\" : \"other\") = \"x\"\n}\n", nil),
		"an input's name from a template": depBundle(depBlock+"inputs = {\n  \"${substr(dependency.db.outputs.pw, 0, 1)}\" = \"x\"\n}\n", nil),
		"inputs as a for expression":      depBundle(depBlock+"inputs = { for k, v in dependency.db.outputs : \"${k}_${substr(v, 0, 1)}\" => v }\n", nil),
		"inputs as a conditional":         depBundle(depBlock+"inputs = dependency.db.outputs.pw == \"x\" ? { pw = \"a\" } : { pw = \"b\" }\n", nil),
		"inputs through a local of a read configuration": depBundle("locals {\n  c = read_terragrunt_config(\"common.hcl\")\n}\n\ninputs = local.c.inputs\n",
			map[string]string{"live/app/common.hcl": commonWithDep}),
		"a name the check cannot compute with a dependency's value": depBundle(depBlock+"inputs = {\n  (get_env(\"DEPLOY_REGION\")) = dependency.db.outputs.pw\n}\n", nil),
		"merge with a for expression":                               depBundle(depBlock+"inputs = merge({ a = 1 }, { for k, v in dependency.db.outputs : upper(k) => v })\n", nil),
		"mock outputs from a read configuration": depBundle("locals {\n  c = read_terragrunt_config(\"common.hcl\")\n}\n\ndependency \"x\" {\n  config_path  = \"../db\"\n  mock_outputs = { pw = local.c.inputs.pw }\n}\n\ninputs = {}\n",
			map[string]string{"live/app/common.hcl": commonWithDep}),
		"generate disable from a read configuration's dependency": depBundle("locals {\n  c = read_terragrunt_config(\"common.hcl\")\n}\n\ngenerate \"g\" {\n  path      = \"g.tf\"\n  if_exists = \"overwrite\"\n  disable   = local.c.dependency.db.outputs.pw == \"x\"\n  contents  = \"\"\n}\n\ninputs = {}\n",
			map[string]string{"live/app/common.hcl": commonWithDep}),
		"prevent_destroy through an exposed include": depBundle("include \"root\" {\n  path   = \"../root.hcl\"\n  expose = true\n}\n\nprevent_destroy = include.root.inputs.pw == \"x\"\n",
			map[string]string{"live/root.hcl": commonWithDep}),
		"an include's local that reads a configuration with dependencies": depBundle("include \"root\" {\n  path   = \"../root.hcl\"\n  expose = true\n}\n\nterraform_version_constraint = include.root.locals.c.inputs.pw\n",
			map[string]string{"live/root.hcl": "locals {\n  c = read_terragrunt_config(\"app/common.hcl\")\n}\n", "live/app/common.hcl": commonWithDep}),
		"a configuration read through an include of a file with dependencies": depBundle("locals {\n  c = read_terragrunt_config(\"wrap.hcl\")\n}\n\nexclude {\n  if      = local.c.inputs.pw == \"x\"\n  actions = [\"plan\"]\n}\n\ninputs = {}\n",
			map[string]string{"live/app/wrap.hcl": "include \"x\" {\n  path = \"common.hcl\"\n}\n", "live/app/common.hcl": commonWithDep}),
		"a read path the check cannot locate": depBundle("locals {\n  c = read_terragrunt_config(get_env(\"DEPLOY_REGION\"))\n}\n\nprevent_destroy = local.c.inputs.pw\n", nil),
		"JSON syntax": {
			"live/app/terragrunt.hcl.json": []byte(`{"dependency": {"db": {"config_path": "../db"}}, "generate": {"g": {"path": "g.tf", "if_exists": "overwrite", "disable": "${dependency.db.outputs.pw == \"x\"}", "contents": ""}}, "inputs": {}}`),
			"live/db/terragrunt.hcl":       []byte("inputs = {}\n"),
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			fs := Run(Input{Files: files, Catalog: shapeCatalog, SameWorkspace: func(string) bool { return true }})
			if got := ruleFindings(fs, TGDependencyOutputs); len(got) == 0 {
				t.Errorf("not refused by %s:%s", TGDependencyOutputs, describeFindings(fs))
			}
		})
	}
}

// TestDependencyOutputsAllowed: dependency outputs as inputs values, and
// values from files that read none, are not refused by the rule.
func TestDependencyOutputsAllowed(t *testing.T) {
	cases := map[string]map[string][]byte{
		"inputs values": depBundle(depBlock+"inputs = {\n  pw   = dependency.db.outputs.pw\n  up   = upper(dependency.db.outputs.pw)\n  both = \"${dependency.db.outputs.pw}/x\"\n  pick = startswith(dependency.db.outputs.pw, \"a\") ? \"a\" : \"b\"\n}\n", nil),
		"every output":  depBundle(depBlock+"inputs = dependency.db.outputs\n", nil),
		"merged":        depBundle(depBlock+"inputs = merge(dependency.db.outputs, { extra = \"x\" }, { pw = dependency.db.outputs.pw })\n", nil),
		"a computed name without dependency outputs": depBundle(depBlock+"locals {\n  n = \"pw\"\n}\n\ninputs = {\n  (local.n)        = dependency.db.outputs.pw\n  (upper(local.n)) = dependency.db.outputs.pw\n}\n", nil),
		"a conditional name on a literal local":      depBundle("locals {\n  on = true\n}\n\ninputs = {\n  (local.on ? \"pw\" : \"x\") = \"v\"\n}\n", nil),
		"an include's local in remote_state": depBundle("include \"root\" {\n  path   = \"../root.hcl\"\n  expose = true\n}\n\ninputs = {}\n",
			map[string]string{"live/root.hcl": "locals {\n  bucket = \"b\"\n}\n\nremote_state {\n  backend = \"gcs\"\n  config  = { bucket = local.bucket, prefix = \"p\" }\n}\n"}),
		"an included file without dependencies": depBundle("include \"root\" {\n  path   = \"../root.hcl\"\n  expose = true\n}\n\nprevent_destroy = include.root.inputs.flag\n",
			map[string]string{"live/root.hcl": "inputs = {\n  flag = false\n}\n"}),
		"a read configuration without dependencies": depBundle("locals {\n  env = read_terragrunt_config(\"env.hcl\")\n}\n\nprevent_destroy = local.env.locals.keep\n\ninputs = {\n  pw = local.env.locals.region\n}\n",
			map[string]string{"live/app/env.hcl": "locals {\n  region = \"eu\"\n  keep   = true\n}\n"}),
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			fs := Run(Input{Files: files, Catalog: shapeCatalog, SameWorkspace: func(string) bool { return true }})
			if got := ruleFindings(fs, TGDependencyOutputs); len(got) != 0 {
				t.Errorf("refused:%s", describeFindings(got))
			}
		})
	}
}

// TestDependencyInputs: the map the runner checks against what Terragrunt
// read: which variable each input sets from which outputs.
func TestDependencyInputs(t *testing.T) {
	files := depBundle("include \"root\" {\n  path = \"../root.hcl\"\n}\n\n"+depBlock+
		"dependency \"net\" {\n  config_path = \"../db\"\n}\n\nlocals {\n  c = read_terragrunt_config(\"common.hcl\")\n}\n\n"+
		"inputs = merge(dependency.net.outputs, {\n  pw      = upper(dependency.db.outputs.pw)\n  whole   = dependency.db.outputs\n  idx     = dependency.db.outputs[local.c.inputs.pw]\n  from_c  = local.c.inputs.pw\n  literal = \"x\"\n  pick    = dependency.db.outputs.pw == \"a\" ? \"y\" : \"n\"\n})\n",
		map[string]string{
			"live/app/common.hcl": commonWithDep,
			"live/root.hcl":       "inputs = {\n  shared = dependency.db.outputs.id\n}\n",
		})
	got := DependencyInputs(Input{Files: files})["live/app"]
	type entry struct {
		Variable, All string
		Refs          []DependencyRef
		Any           bool
	}
	var have []entry
	for _, e := range got {
		have = append(have, entry{e.Variable, e.All, e.Refs, e.AnyDependency})
	}
	want := []entry{
		{"shared", "", []DependencyRef{{"db", "id"}}, false},
		{"", "net", []DependencyRef{{"net", ""}}, false},
		{"pw", "", []DependencyRef{{"db", "pw"}}, false},
		{"whole", "", []DependencyRef{{"db", ""}}, false},
		{"idx", "", []DependencyRef{{"db", ""}}, true},
		{"from_c", "", nil, true},
		{"pick", "", []DependencyRef{{"db", "pw"}}, false},
	}
	byVar := func(es []entry) map[string]entry {
		m := map[string]entry{}
		for _, e := range es {
			if len(e.Refs) == 0 {
				e.Refs = nil
			}
			m[e.Variable+"/"+e.All] = e
		}
		return m
	}
	if !reflect.DeepEqual(byVar(have), byVar(want)) {
		t.Errorf("DependencyInputs:\n got %+v\nwant %+v", have, want)
	}
	for _, e := range got {
		if e.Variable == "literal" {
			t.Errorf("an input with no dependency output is listed: %+v", e)
		}
		if e.File == "" || e.Line == 0 {
			t.Errorf("an entry without its place: %+v", e)
		}
	}
}

// TestDeclaredVariables: declarations as OpenTofu reads them.
func TestDeclaredVariables(t *testing.T) {
	got := DeclaredVariables(map[string][]byte{
		"a.tf":            []byte("variable \"plain\" {\n  type = string\n}\n\nvariable \"secret\" {\n  sensitive = true\n}\n\nvariable \"quoted\" {\n  sensitive = \"true\"\n}\n\nvariable \"flipped\" {\n  sensitive = true\n}\n"),
		"b.tf.json":       []byte(`{"variable": {"json_secret": {"sensitive": true}, "json_plain": {}}}`),
		"c.tf":            []byte("variable \"hidden\" {\n  sensitive = true\n}\n"),
		"c.tofu":          []byte("variable \"shown\" {\n  sensitive = false\n}\n"),
		"x_override.tf":   []byte("variable \"flipped\" {\n  sensitive = false\n}\n\nvariable \"nowhere\" {\n  sensitive = false\n}\n"),
		"broken.tf":       []byte("variable \"broken\" {\n"),
		"terragrunt.hcl":  []byte("inputs = {}\n"),
		"notes.txt":       []byte("variable \"text\" {}\n"),
		"d.tofu.json":     []byte(`{"variable": {"tofu_json": {"sensitive": true}}}`),
		"override.tf":     []byte("variable \"plain\" {\n  type = string\n}\n"),
		"e.tf":            []byte("variable \"computed\" {\n  sensitive = 1 == 1\n}\n"),
		"nested/inner.tf": []byte("variable \"inner\" {\n  sensitive = true\n}\n"),
	})
	want := map[string]bool{
		"plain": false, "secret": true, "quoted": false, "flipped": false, "json_secret": true, "json_plain": false,
		"shown": false, "tofu_json": true, "computed": false, "inner": true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DeclaredVariables:\n got %v\nwant %v", got, want)
	}
}
