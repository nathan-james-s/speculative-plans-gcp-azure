package runner

import (
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// randomGenerated is what OpenTofu 1.13.9 wrote for `import { to =
// random_password.db, id = "<password>" }` (docs/spikes/generate-config.md): the
// import ID, here the password itself, is in a comment, and the sensitive
// computed result is left out.
const randomGenerated = `# __generated__ by OpenTofu
# Please review these resources and move them into your main configuration files.

# __generated__ by OpenTofu from "Sp1ke-Pa55word-Value-Zz9"
resource "random_password" "db" {
  keepers          = null
  length           = 24
  lower            = true
  min_lower        = 0
  min_numeric      = 0
  min_special      = 0
  min_upper        = 0
  numeric          = true
  override_special = null
  special          = true
  upper            = true
}
`

const randomSchema = `{"format_version":"1.0","provider_schemas":{"registry.opentofu.org/hashicorp/random":{"resource_schemas":{
"random_password":{"block":{"attributes":{
  "result":{"type":"string","computed":true,"sensitive":true},
  "bcrypt_hash":{"type":"string","computed":true,"sensitive":true},
  "length":{"type":"number","required":true},
  "keepers":{"type":["map","string"],"optional":true},
  "override_special":{"type":"string","optional":true}}}}}}}}`

// cloudGenerated imitates OpenTofu's output for resources with sensitive and
// write-only attributes, plus values a careless generator might have written
// in clear: admin_password and os_disk.disk_secret are sensitive in the schema
// but written as values, and nested.pw is sensitive in a nested type but
// unmarked.
const cloudGenerated = `# __generated__ by OpenTofu
# Please review these resources and move them into your main configuration files.

# __generated__ by OpenTofu from "/subscriptions/0000/vaults/kv/secrets/a"
resource "example_secret" "a" {
  key_vault_id     = "/subscriptions/0000/vaults/kv"
  name             = "a" // a C++ style comment
  value            = null # sensitive
  value_wo         = null # write-only
  value_wo_version = null
}

/* a block comment */
# __generated__ by OpenTofu from "vm-1"
resource "example_vm" "vm" {
  admin_password = "LEAK-admin-password"
  name           = "vm-1"
  settings = {
    region = "westeurope"
    token  = null # sensitive
  }
  nested = {
    ok = "fine"
    pw = "LEAK-unmarked-inner"
  }
  list_attr = [
    {}, # sensitive
  ]
  whole = {} # sensitive
  tags = {
    "# not a comment" = "value # kept"
  }
  os_disk {
    caching     = "ReadWrite"
    disk_secret = "LEAK-nested-block"
  }
}
`

const cloudSchema = `{"format_version":"1.0","provider_schemas":{"registry.opentofu.org/example/example":{"resource_schemas":{
"example_secret":{"block":{"attributes":{
  "key_vault_id":{"type":"string","required":true},
  "name":{"type":"string","required":true},
  "value":{"type":"string","optional":true,"sensitive":true},
  "value_wo":{"type":"string","optional":true,"write_only":true},
  "value_wo_version":{"type":"number","optional":true}}}},
"example_vm":{"block":{"attributes":{
  "admin_password":{"type":"string","optional":true,"sensitive":true},
  "name":{"type":"string","required":true},
  "tags":{"type":["map","string"],"optional":true},
  "settings":{"nested_type":{"nesting_mode":"single","attributes":{"region":{"type":"string","optional":true},"token":{"type":"string","optional":true,"sensitive":true}}},"optional":true},
  "nested":{"nested_type":{"nesting_mode":"single","attributes":{"ok":{"type":"string","optional":true},"pw":{"type":"string","optional":true,"sensitive":true}}},"optional":true},
  "list_attr":{"type":["list",["object",{"a":"string"}]],"optional":true},
  "whole":{"type":["object",{"a":"string"}],"optional":true}},
 "block_types":{"os_disk":{"nesting_mode":"list","block":{"attributes":{
  "caching":{"type":"string","required":true},
  "disk_secret":{"type":"string","optional":true,"sensitive":true}}}}}}}}}}}`

func mustSchemas(t *testing.T, s string) *genSchemas {
	t.Helper()
	g, err := parseGenSchemas([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func assertParses(t *testing.T, src string) {
	t.Helper()
	if _, diags := hclsyntax.ParseConfig([]byte(src), "out.tf", hcl.InitialPos); diags.HasErrors() {
		t.Fatalf("output does not parse: %s\n%s", diags.Error(), src)
	}
}

// assertNoComments lexes the output and fails on any comment token.
func assertNoComments(t *testing.T, src string) {
	t.Helper()
	toks, _ := hclsyntax.LexConfig([]byte(src), "out.tf", hcl.InitialPos)
	for _, tok := range toks {
		if tok.Type == hclsyntax.TokenComment {
			t.Errorf("comment left in output: %q\n%s", tok.Bytes, src)
		}
	}
}

func TestProcessGeneratedStripsImportIDComment(t *testing.T) {
	res, err := processGenerated([]byte(randomGenerated), mustSchemas(t, randomSchema))
	if err != nil {
		t.Fatal(err)
	}
	assertParses(t, res.config)
	assertNoComments(t, res.config)
	if strings.Contains(res.config, "Sp1ke-Pa55word") || strings.Contains(res.config, "__generated__") {
		t.Errorf("the import ID comment survived:\n%s", res.config)
	}
	if !strings.HasPrefix(res.config, `resource "random_password" "db" {`) || !strings.Contains(res.config, "length           = 24") {
		t.Errorf("the configuration itself was changed:\n%s", res.config)
	}
	if len(res.variables) != 0 || res.resources != 1 {
		t.Errorf("variables %+v, resources %d", res.variables, res.resources)
	}
}

func TestProcessGeneratedReplacesSensitiveAndWriteOnly(t *testing.T) {
	res, err := processGenerated([]byte(cloudGenerated), mustSchemas(t, cloudSchema))
	if err != nil {
		t.Fatal(err)
	}
	out := res.config
	assertParses(t, out)
	assertNoComments(t, out)
	for _, leak := range []string{"LEAK-", "/subscriptions/0000/vaults/kv/secrets/a", "vm-1\"\n}", "C++ style", "block comment"} {
		if strings.Contains(out, leak) {
			t.Errorf("output contains %q:\n%s", leak, out)
		}
	}
	for _, want := range []string{
		"value            = var.example_secret_a_value\n",
		"value_wo         = var.example_secret_a_value_wo\n",
		"value_wo_version = null\n",
		"admin_password = var.example_vm_vm_admin_password\n",
		"region = \"westeurope\"",
		"token  = var.example_vm_vm_settings_token",
		"nested = var.example_vm_vm_nested\n",
		"whole = var.example_vm_vm_whole\n",
		"disk_secret = var.example_vm_vm_os_disk_disk_secret\n",
		`"# not a comment" = "value # kept"`,
		`variable "example_secret_a_value_wo" {`,
		"ephemeral   = true",
		"type        = string",
		"sensitive   = true",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	got := map[string]bool{}
	for _, v := range res.variables {
		got[v.name] = v.writeOnly
	}
	want := map[string]bool{
		"example_secret_a_value": false, "example_secret_a_value_wo": true,
		"example_vm_vm_admin_password": false, "example_vm_vm_settings_token": false,
		"example_vm_vm_nested": false, "example_vm_vm_whole": false, "example_vm_vm_os_disk_disk_secret": false,
	}
	if len(got) != len(want) {
		t.Errorf("variables %v, want %v", got, want)
	}
	for k, wo := range want {
		if g, ok := got[k]; !ok || g != wo {
			t.Errorf("variable %s: present %v write-only %v", k, ok, g)
		}
	}
	if len(res.withheld) != 1 || res.withheld[0] != "example_vm.vm.list_attr" {
		t.Errorf("withheld %v", res.withheld)
	}
	if strings.Count(out, `variable "`) != len(want) {
		t.Errorf("variable declarations:\n%s", out)
	}
}

// Without schemas (they could not be read), OpenTofu's own markers still turn
// into variables, and comments still go.
func TestProcessGeneratedWithoutSchemas(t *testing.T) {
	res, err := processGenerated([]byte(cloudGenerated), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertParses(t, res.config)
	assertNoComments(t, res.config)
	for _, want := range []string{"var.example_secret_a_value\n", "var.example_secret_a_value_wo\n", "var.example_vm_vm_settings_token", "var.example_vm_vm_whole"} {
		if !strings.Contains(res.config, want) {
			t.Errorf("output lacks %q:\n%s", want, res.config)
		}
	}
}

func TestProcessGeneratedNameCollisions(t *testing.T) {
	src := `resource "x_y" "a" {
  b = {
    c = null # sensitive
  }
  b_c = null # sensitive
  blk {
    c = null # sensitive
  }
  blk {
    c = null # sensitive
  }
}
`
	res, err := processGenerated([]byte(src), nil)
	if err != nil {
		t.Fatal(err)
	}
	assertParses(t, res.config)
	seen := map[string]bool{}
	for _, v := range res.variables {
		if seen[v.name] {
			t.Errorf("duplicate variable %s", v.name)
		}
		seen[v.name] = true
	}
	if len(res.variables) != 4 {
		t.Errorf("variables %+v\n%s", res.variables, res.config)
	}
}

func TestProcessGeneratedRejectsInvalidHCL(t *testing.T) {
	for _, src := range []string{"resource \"a\" \"b\" {\n", "resource \"a\" \"b\" { x = \n}\n"} {
		if _, err := processGenerated([]byte(src), nil); err == nil {
			t.Errorf("accepted %q", src)
		}
	}
}

func TestHCLType(t *testing.T) {
	for raw, want := range map[string]string{
		`"string"`:                           "string",
		`["list","string"]`:                  "list(string)",
		`["map","number"]`:                   "map(number)",
		`["object",{"a":"string"}]`:          "object({a=string})",
		`"dynamic"`:                          "",
		`not json`:                           "",
		``:                                   "",
		`["set",["list","bool"]]`:            "set(list(bool))",
		`["tuple",["string","number"]]`:      "tuple([string,number])",
		`["object",{"a":["list","number"]}]`: "object({a=list(number)})",
	} {
		if got := hclType([]byte(raw)); got != want {
			t.Errorf("hclType(%s) = %q, want %q", raw, got, want)
		}
	}
}
