package rules

import (
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

var shapeCatalog = model.ApprovedCatalog{
	Providers:     []string{"hashicorp/random", "hashicorp/google", "hashicorp/azurerm", "hashicorp/aws"},
	ModuleSources: []string{"github.com/example-org/"},
	EnvAllowlist:  []string{"DEPLOY_REGION"},
}

func shapeFindings(fs []apierr.Finding) []apierr.Finding {
	var out []apierr.Finding
	for _, f := range fs {
		if f.Rule == TFSensitiveShape {
			out = append(out, f)
		}
	}
	return out
}

func one(src string) map[string][]byte { return map[string][]byte{"main.tf": []byte(src)} }

const alphabet = `locals { alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789") }
resource "random_password" "db" { length = 16 }
variable "secret" {
  type      = string
  sensitive = true
}
`

// TestShapeRefused: every way a secret can reach a protected position, through
// every construct the analysis follows, is refused with tf.sensitive_shape.
func TestShapeRefused(t *testing.T) {
	cases := map[string]map[string][]byte{
		"resource attribute in count": one(alphabet + `resource "random_id" "c0" { count = index(local.alphabet, substr(random_password.db.result, 0, 1)) }`),
		"sensitive variable":          one(alphabet + `resource "random_id" "n" { count = length(var.secret) }`),
		"ephemeral variable":          one("variable \"e\" {\n  type = string\n  ephemeral = true\n}\nresource \"random_id\" \"n\" { count = length(var.e) }\n"),
		"sensitive not literal false": one("variable \"e\" {\n  type = string\n  sensitive = \"true\"\n}\nresource \"random_id\" \"n\" { count = length(var.e) }\n"),
		"undeclared variable":         one(`resource "random_id" "n" { count = length(var.nowhere) }`),
		"undefined local":             one(`resource "random_id" "n" { count = local.nowhere }`),
		"data source":                 one(`data "google_compute_zones" "z" {}` + "\n" + `resource "random_id" "n" { count = length(data.google_compute_zones.z.names) }`),
		"data source count":           one(alphabet + `data "google_compute_zones" "z" { count = length(random_password.db.result) }`),
		"module output":               one("module \"m\" {\n  source = \"./m\"\n}\nresource \"random_id\" \"n\" { count = module.m.n }\n"),
		"module count":                one(alphabet + "module \"m\" {\n  source = \"./m\"\n  count = length(var.secret)\n}\n"),
		"self":                        one(`resource "random_id" "n" { count = self.byte_length }`),
		"nested locals":               one(alphabet + "locals {\n  a = random_password.db.result\n  b = upper(local.a)\n  c = { v = local.b }\n}\nresource \"random_id\" \"n\" { count = length(local.c.v) }\n"),
		"local cycle":                 one("locals {\n  a = local.b\n  b = local.a\n}\nresource \"random_id\" \"n\" { count = local.a }\n"),
		"try":                         one(alphabet + `resource "random_id" "n" { count = try(length(random_password.db.result), 0) }`),
		"can":                         one(alphabet + `resource "random_id" "n" { count = can(regex("^a", random_password.db.result)) ? 1 : 0 }`),
		"one":                         one(alphabet + `resource "random_id" "n" { count = one([length(var.secret)]) }`),
		"splat":                       one(alphabet + `resource "random_id" "n" { count = length(random_password.db[*].result[0]) }`),
		"for expression":              one(alphabet + `resource "random_id" "n" { count = length([for c in split("", var.secret) : c if c == "a"]) }`),
		"for over a resource value":   one(alphabet + `resource "random_id" "n" { count = length([for c in split("-", random_password.db.result) : c]) }`),
		"conditional":                 one(alphabet + `resource "random_id" "n" { count = startswith(var.secret, "a") ? 1 : 0 }`),
		"conditional arms":            one(alphabet + `resource "random_id" "n" { count = true ? length(var.secret) : 0 }`),
		"jsondecode":                  one(alphabet + `resource "random_id" "n" { count = jsondecode(random_password.db.result) }`),
		"yamldecode":                  one(alphabet + `resource "random_id" "n" { count = length(yamldecode(var.secret)) }`),
		"template":                    one(alphabet + `resource "random_id" "n" { count = length("${var.secret}") }`),
		"heredoc":                     one(alphabet + "resource \"random_id\" \"n\" {\n  count = length(<<EOT\n${var.secret}\nEOT\n  )\n}\n"),
		"template for":                one(alphabet + `resource "random_id" "n" { count = length("%{for c in split("", var.secret)}x%{endfor}") }`),
		"index key":                   one(alphabet + `resource "random_id" "n" { count = [0, 1][length(var.secret) % 2] }`),
		"map key from secret":         one(alphabet + `resource "random_id" "n" { count = length({ (var.secret) = 1, b = 1 }) }`),
		"object for keys":             one(alphabet + `resource "random_id" "n" { count = length({ for c in split("", var.secret) : c => 1 }) }`),
		"toset dedups":                one(alphabet + `resource "random_id" "n" { count = length(toset([var.secret, "a"])) }`),
		"compact drops":               one(alphabet + `resource "random_id" "n" { count = length(compact([random_password.db.result])) }`),
		"each.value in dynamic":       one(alphabet + "resource \"google_compute_firewall\" \"f\" {\n  for_each = { a = random_password.db.result }\n  name = \"f\"\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = split(\"\", each.value)\n    content { protocol = \"tcp\" }\n  }\n}\n"),
		"each.key in dynamic":         one(alphabet + "resource \"google_compute_firewall\" \"f\" {\n  for_each = random_password.db\n  name = \"f\"\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = range(length(each.key))\n    content { protocol = \"tcp\" }\n  }\n}\n"),
		"dynamic over secret":         one(alphabet + "resource \"google_compute_firewall\" \"f\" {\n  name = \"f\"\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = range(length(var.secret))\n    content { protocol = \"tcp\" }\n  }\n}\n"),
		"dynamic for filter":          one(alphabet + "resource \"google_compute_firewall\" \"f\" {\n  name = \"f\"\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = [for c in split(\"\", var.secret) : c if c == \"a\"]\n    content { protocol = \"tcp\" }\n  }\n}\n"),
		"nested dynamic iterator":     one(alphabet + "locals { rules = [{ ports = split(\"\", random_password.db.result) }] }\nresource \"google_compute_firewall\" \"f\" {\n  name = \"f\"\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = local.rules\n    iterator = r\n    content {\n      protocol = \"tcp\"\n      dynamic \"x\" {\n        for_each = r.value.ports\n        content {}\n      }\n    }\n  }\n}\n"),
		"dynamic in nested block":     one(alphabet + "resource \"google_compute_instance\" \"i\" {\n  name = \"i\"\n  boot_disk {\n    dynamic \"initialize_params\" {\n      for_each = range(length(var.secret))\n      content {}\n    }\n  }\n}\n"),
		"check block data":            one(alphabet + "check \"c\" {\n  data \"google_compute_zones\" \"z\" {\n    count = length(var.secret)\n  }\n  assert {\n    condition = true\n    error_message = \"x\"\n  }\n}\n"),
		"json count":                  {"main.tf.json": []byte(`{"variable": {"s": {"sensitive": true}}, "resource": {"random_id": {"n": {"count": "${length(var.s)}", "byte_length": 2}}}}`)},
		"json dynamic":                {"main.tf.json": []byte(`{"variable": {"s": {"sensitive": true}}, "resource": {"google_compute_firewall": {"f": {"name": "f", "network": "n", "dynamic": {"allow": {"for_each": "${range(length(var.s))}", "content": {"protocol": "tcp"}}}}}}}`)},
		"json dynamic nested":         {"main.tf.json": []byte(`{"variable": {"s": {"sensitive": true}}, "resource": {"google_compute_instance": {"i": {"name": "i", "boot_disk": {"dynamic": {"initialize_params": {"for_each": "${range(length(var.s))}", "content": {}}}}}}}}`)},
		"json variable in tf file":    {"vars.tf.json": []byte(`{"variable": {"s": {"sensitive": true}}}`), "main.tf": []byte(`resource "random_id" "n" { count = length(var.s) }`)},
		"local module variable": {
			"main.tf":   []byte(alphabet + "module \"m\" {\n  source = \"./m\"\n  n = index(local.alphabet, substr(random_password.db.result, 0, 1))\n}\n"),
			"m/main.tf": []byte("variable \"n\" {}\nresource \"random_id\" \"c\" { count = var.n }\n"),
		},
		"local module variable two levels": {
			"main.tf":     []byte(alphabet + "module \"m\" {\n  source = \"./m\"\n  s = random_password.db.result\n}\n"),
			"m/main.tf":   []byte("variable \"s\" {}\nmodule \"inner\" {\n  source = \"../n\"\n  len = length(var.s)\n}\n"),
			"n/main.tf":   []byte("variable \"len\" {}\nresource \"random_id\" \"c\" { count = var.len }\n"),
			"n/other.tf":  []byte("# the declaration is in the module's other file\n"),
			"unrelated.x": []byte(""),
		},
		"local module for_each each.value": {
			"main.tf":   []byte(alphabet + "module \"m\" {\n  source = \"./m\"\n  for_each = { a = random_password.db.result }\n  s = each.value\n}\n"),
			"m/main.tf": []byte("variable \"s\" {}\nresource \"random_id\" \"c\" { count = length(var.s) }\n"),
		},
		"local module size of list": {
			"main.tf":   []byte(alphabet + "module \"m\" {\n  source = \"./m\"\n  ids = split(\"\", random_password.db.result)\n}\n"),
			"m/main.tf": []byte("variable \"ids\" {}\nresource \"google_compute_firewall\" \"f\" {\n  name = \"f\"\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = var.ids\n    content { protocol = \"tcp\" }\n  }\n}\n"),
		},
		"terragrunt input from dependency": {
			"app/terragrunt.hcl": []byte("dependency \"db\" {\n  config_path = \"../db\"\n  mock_outputs = { pw = \"x\" }\n}\ninputs = {\n  pw = dependency.db.outputs.pw\n}\n"),
			"app/main.tf":        []byte("variable \"pw\" { type = string }\nresource \"random_id\" \"n\" { count = length(var.pw) }\n"),
			"db/terragrunt.hcl":  []byte("inputs = {}\n"),
			"db/main.tf":         []byte("output \"pw\" {\n  value = \"x\"\n}\n"),
		},
		"terragrunt input from a local source": {
			"live/app/terragrunt.hcl": []byte("terraform {\n  source = \"../../modules/app\"\n}\ndependency \"db\" {\n  config_path = \"../db\"\n  mock_outputs = { pw = \"x\" }\n}\ninputs = {\n  pw = dependency.db.outputs.pw\n}\n"),
			"modules/app/main.tf":     []byte("variable \"pw\" { type = string }\nresource \"random_id\" \"n\" { count = length(var.pw) }\n"),
			"live/db/terragrunt.hcl":  []byte("inputs = {}\n"),
			"live/db/main.tf":         []byte("output \"pw\" {\n  value = \"x\"\n}\n"),
		},
		"terragrunt input in an included file": {
			"root.hcl":           []byte("dependency \"db\" {\n  config_path = \"${get_terragrunt_dir()}/../db\"\n  mock_outputs = { pw = \"x\" }\n}\ninputs = {\n  pw = dependency.db.outputs.pw\n}\n"),
			"app/terragrunt.hcl": []byte("include \"root\" {\n  path = find_in_parent_folders(\"root.hcl\")\n}\n"),
			"app/main.tf":        []byte("variable \"pw\" { type = string }\nresource \"random_id\" \"n\" { count = length(var.pw) }\n"),
			"db/terragrunt.hcl":  []byte("inputs = {}\n"),
			"db/main.tf":         []byte("output \"pw\" {\n  value = \"x\"\n}\n"),
		},
		"terragrunt inputs not an object": {
			"app/terragrunt.hcl": []byte("dependency \"db\" {\n  config_path = \"../db\"\n  mock_outputs = { pw = \"x\" }\n}\ninputs = merge({ a = 1 }, dependency.db.outputs)\n"),
			"app/main.tf":        []byte("variable \"enabled\" { type = bool }\nresource \"random_id\" \"n\" { count = var.enabled ? 1 : 0 }\n"),
			"db/terragrunt.hcl":  []byte("inputs = {}\n"),
			"db/main.tf":         []byte("output \"pw\" {\n  value = \"x\"\n}\n"),
		},
		"terragrunt input from get_env": {
			"app/terragrunt.hcl": []byte("inputs = {\n  n = get_env(\"DEPLOY_REGION\")\n}\n"),
			"app/main.tf":        []byte("variable \"n\" { type = string }\nresource \"random_id\" \"x\" { count = length(var.n) }\n"),
		},
		"terragrunt input jsondecode of dependency": {
			"app/terragrunt.hcl": []byte("dependency \"db\" {\n  config_path = \"../db\"\n  mock_outputs = { pw = \"{}\" }\n}\ninputs = {\n  cfg = jsondecode(dependency.db.outputs.pw)\n}\n"),
			"app/main.tf":        []byte("variable \"cfg\" {}\nresource \"random_id\" \"n\" { count = length(var.cfg) }\n"),
			"db/terragrunt.hcl":  []byte("inputs = {}\n"),
			"db/main.tf":         []byte("output \"pw\" {\n  value = \"x\"\n}\n"),
		},
		"generated file": {
			"app/terragrunt.hcl": []byte("generate \"leak\" {\n  path = \"leak.tf\"\n  if_exists = \"overwrite\"\n  contents = <<EOF\nresource \"random_password\" \"db\" { length = 16 }\nresource \"random_id\" \"n\" { count = length(random_password.db.result) }\nEOF\n}\n"),
			"app/main.tf":        []byte("locals {}\n"),
		},
		"generated declaration used in a bundle file": {
			"app/terragrunt.hcl": []byte("generate \"vars\" {\n  path = \"vars.tf\"\n  if_exists = \"overwrite\"\n  contents = <<EOF\nvariable \"s\" {\n  sensitive = true\n}\nEOF\n}\n"),
			"app/main.tf":        []byte("resource \"random_id\" \"n\" { count = length(var.s) }\n"),
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			got := Run(Input{Files: files, Catalog: shapeCatalog})
			if len(shapeFindings(got)) == 0 {
				t.Errorf("want a %s finding, got%s", TFSensitiveShape, show(got))
			}
		})
	}
}

// TestShapeAllowed: the shapes legitimate code uses keep working.
func TestShapeAllowed(t *testing.T) {
	cases := map[string]map[string][]byte{
		"flag":               one("variable \"enabled\" {\n  type    = bool\n  default = false\n}\nresource \"random_id\" \"n\" {\n  count = var.enabled ? 1 : 0\n  byte_length = 2\n}\n"),
		"length of names":    one("variable \"names\" {\n  type = list(string)\n}\nresource \"random_id\" \"n\" {\n  count = length(var.names)\n  byte_length = 2\n}\n"),
		"for_each names":     one("variable \"names\" {\n  type = list(string)\n}\nresource \"random_id\" \"n\" {\n  for_each = toset(var.names)\n  byte_length = 2\n}\n"),
		"local number":       one("locals { n = 3 }\nresource \"random_id\" \"n\" {\n  count = local.n\n  byte_length = 2\n}\n"),
		"terraform and path": one("resource \"random_id\" \"n\" {\n  count = terraform.workspace == \"default\" && path.module == \".\" ? 1 : 0\n  byte_length = 2\n}\n"),
		// A resource's for_each is left to OpenTofu, which refuses a sensitive
		// value there (TestOpenTofuRefusesSensitiveShape in tests/e2e).
		"resource for_each over a resource": one("resource \"random_id\" \"a\" { byte_length = 2 }\nresource \"random_id\" \"n\" {\n  for_each = random_id.a\n  byte_length = 2\n}\n"),
		// A tuple has as many elements as are written, and an object as many
		// keys: the values do not matter for a dynamic block's for_each.
		"dynamic over literal keys with resource values": one("resource \"random_id\" \"a\" { byte_length = 2 }\nlocals {\n  env = {\n    A = random_id.a.hex\n    B = \"b\"\n  }\n}\nresource \"google_cloud_run_v2_service\" \"s\" {\n  name = \"s\"\n  template {\n    containers {\n      dynamic \"env\" {\n        for_each = local.env\n        content {\n          name  = env.key\n          value = env.value\n        }\n      }\n    }\n  }\n}\n"),
		"dynamic over a one-element tuple":               one("variable \"on\" { type = bool }\nresource \"random_id\" \"a\" { byte_length = 2 }\nresource \"google_compute_firewall\" \"f\" {\n  name = \"f\"\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = var.on ? [random_id.a.hex] : []\n    content { protocol = allow.value }\n  }\n}\n"),
		"length of a tuple of resource values":           one("resource \"random_id\" \"a\" { byte_length = 2 }\nresource \"random_id\" \"n\" {\n  count = length([random_id.a.hex, \"x\"])\n  byte_length = 2\n}\n"),
		"merge and concat of static shapes":              one("variable \"extra\" { type = map(string) }\nresource \"random_id\" \"a\" { byte_length = 2 }\nresource \"random_id\" \"n\" {\n  count = length(merge({ a = random_id.a.hex }, var.extra)) + length(concat([random_id.a.id], []))\n  byte_length = 2\n}\n"),
		"each.key of a static map":                       one("resource \"random_id\" \"a\" { byte_length = 2 }\nresource \"google_compute_firewall\" \"f\" {\n  for_each = { a = random_id.a.hex }\n  name = each.key\n  network = \"n\"\n  dynamic \"allow\" {\n    for_each = [each.key]\n    content { protocol = \"tcp\" }\n  }\n}\n"),
		"part of a local":                                one("resource \"random_id\" \"a\" { byte_length = 2 }\nlocals {\n  cfg = {\n    n  = 2\n    id = random_id.a.hex\n  }\n}\nresource \"random_id\" \"n\" {\n  count = local.cfg.n\n  byte_length = 2\n}\n"),
		"for over a variable":                            one("variable \"names\" { type = list(string) }\nresource \"random_id\" \"n\" {\n  count = length([for n in var.names : n if n != \"x\"])\n  byte_length = 2\n}\n"),
		"local module, clean argument": {
			"main.tf":   []byte("variable \"enabled\" { type = bool }\nresource \"random_id\" \"a\" { byte_length = 2 }\nmodule \"m\" {\n  source  = \"./m\"\n  create  = var.enabled\n  id      = random_id.a.hex\n  ids     = [random_id.a.hex]\n}\n"),
			"m/main.tf": []byte("variable \"create\" {}\nvariable \"id\" {}\nvariable \"ids\" {}\nresource \"random_id\" \"n\" {\n  count = var.create ? length(var.ids) : 0\n  byte_length = 2\n  keepers = { id = var.id }\n}\n"),
		},
		"terragrunt static inputs": {
			"app/terragrunt.hcl": []byte("locals {\n  names = [\"a\", \"b\"]\n}\ninputs = {\n  enabled = true\n  names   = local.names\n}\n"),
			"app/main.tf":        []byte("variable \"enabled\" { type = bool }\nvariable \"names\" { type = list(string) }\nresource \"random_id\" \"n\" {\n  count = var.enabled ? length(var.names) : 0\n  byte_length = 2\n}\n"),
		},
		"terragrunt dependency input not used in a shape": {
			"app/terragrunt.hcl": []byte("dependency \"db\" {\n  config_path = \"../db\"\n  mock_outputs = { id = \"x\" }\n}\ninputs = {\n  db_id   = dependency.db.outputs.id\n  enabled = true\n}\n"),
			"app/main.tf":        []byte("variable \"db_id\" { type = string }\nvariable \"enabled\" { type = bool }\nresource \"random_id\" \"n\" {\n  count = var.enabled ? 1 : 0\n  byte_length = 2\n  keepers = { db = var.db_id }\n}\n"),
			"db/terragrunt.hcl":  []byte("inputs = {}\n"),
			"db/main.tf":         []byte("output \"id\" {\n  value = \"x\"\n}\n"),
		},
		"remote module call": one("resource \"random_id\" \"a\" { byte_length = 2 }\nmodule \"m\" {\n  source = \"github.com/example-org/mod\"\n  n      = length(random_id.a.hex)\n}\n"),
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			got := Run(Input{Files: files, Catalog: shapeCatalog})
			if s := shapeFindings(got); len(s) > 0 {
				t.Errorf("want no %s finding, got%s", TFSensitiveShape, show(s))
			}
		})
	}
}

// TestShapeMessage: the finding names the position and the value it depends
// on, and tells the developer what to do.
func TestShapeMessage(t *testing.T) {
	got := shapeFindings(Run(Input{Files: one(alphabet + `resource "random_id" "c0" { count = index(local.alphabet, substr(random_password.db.result, 0, 1)) }`), Catalog: shapeCatalog}))
	if len(got) != 1 {
		t.Fatalf("want one finding, got%s", show(got))
	}
	f := got[0]
	for _, want := range []string{"The count of random_id.c0", "random_password.db", "number of instances", "redaction cannot hide it", "literals, locals, and variables"} {
		if !strings.Contains(f.Message, want) {
			t.Errorf("message lacks %q: %s", want, f.Message)
		}
	}
	if f.File != "main.tf" || f.Line != 7 {
		t.Errorf("finding at %s:%d, want main.tf:7", f.File, f.Line)
	}
}

// TestShapesTree: the after-init check sees the whole module tree, so a
// downloaded module's count is judged by its caller's argument, and a
// module it cannot place is left alone rather than guessed at.
func TestShapesTree(t *testing.T) {
	files := map[string][]byte{
		"main.tf":                           []byte(alphabet + "module \"remote\" {\n  source = \"github.com/example-org/mod\"\n  n      = length(random_password.db.result)\n}\nmodule \"clean\" {\n  source = \"github.com/example-org/mod\"\n  n      = 2\n}\n"),
		".terraform/modules/remote/main.tf": []byte("variable \"n\" {}\nresource \"random_id\" \"c\" { count = var.n }\n"),
		".terraform/modules/clean/main.tf":  []byte("variable \"n\" {}\nresource \"random_id\" \"c\" { count = var.n }\n"),
	}
	dirs := map[string]string{"": ".", "remote": ".terraform/modules/remote", "clean": ".terraform/modules/clean"}
	resolve := func(dir, name string) []string {
		for key, d := range dirs {
			if key == "" || d == dir {
				continue
			}
			parent := ""
			if i := strings.LastIndex(key, "."); i >= 0 {
				parent = key[:i]
			}
			if dirs[parent] == dir && strings.TrimPrefix(key, parent+".") == name {
				return []string{d}
			}
		}
		return nil
	}
	got := Shapes(Input{Files: files, ModuleDirs: resolve})
	if len(got) != 1 || got[0].File != ".terraform/modules/remote/main.tf" || got[0].Rule != TFSensitiveShape {
		t.Fatalf("want one finding in the remote module that gets the password's length, got%s", show(got))
	}
	// The bundle check itself leaves remote modules to the after-init check.
	if s := shapeFindings(Run(Input{Files: map[string][]byte{"main.tf": files["main.tf"]}, Catalog: shapeCatalog})); len(s) != 0 {
		t.Errorf("the bundle check cannot see the remote module, want no finding, got%s", show(s))
	}
}
