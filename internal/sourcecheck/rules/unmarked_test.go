package rules

import (
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

var unmarkedCatalog = model.ApprovedCatalog{Providers: []string{"hashicorp/null", "hashicorp/time", "hashicorp/random"}}

func unmarkedFindings(fs []apierr.Finding) []apierr.Finding {
	var out []apierr.Finding
	for _, f := range fs {
		if f.Rule == TFUnmarkedCopy {
			out = append(out, f)
		}
	}
	return out
}

const vault = "resource \"terraform_data\" \"vault\" {\n  input = { password = \"placeholder\" }\n  lifecycle {\n    ignore_changes = [input]\n  }\n}\n\n"

// TestUnmarkedCopyRefused: every way to read a terraform_data's output, data
// "null_data_source", and a time_static computed from a possible secret are
// refused with tf.unmarked_copy, in native and JSON syntax, in check blocks,
// in local modules, and in generated files. Each of these, with the real
// OpenTofu, shows a sensitive value unmarked (tests/e2e/unmarked_test.go).
func TestUnmarkedCopyRefused(t *testing.T) {
	cases := map[string]map[string][]byte{
		"output attribute":                      one(vault + "output \"x\" {\n  value = upper(terraform_data.vault.output.password)\n}\n"),
		"output in a local":                     one(vault + "locals {\n  s = terraform_data.vault.output.password\n}\n"),
		"output of an instance":                 one("resource \"terraform_data\" \"v\" {\n  count = 2\n}\noutput \"x\" {\n  value = terraform_data.v[0].output\n}\n"),
		"output by key":                         one("resource \"terraform_data\" \"v\" {\n  for_each = toset([\"a\"])\n}\noutput \"x\" {\n  value = terraform_data.v[\"a\"].output\n}\n"),
		"splat of output":                       one("resource \"terraform_data\" \"v\" {\n  count = 2\n}\noutput \"x\" {\n  value = terraform_data.v[*].output\n}\n"),
		"whole object":                          one(vault + "output \"x\" {\n  value     = terraform_data.vault\n  sensitive = true\n}\n"),
		"whole object in jsonencode":            one(vault + "output \"x\" {\n  value = jsonencode(terraform_data.vault)\n}\n"),
		"for over instances":                    one("resource \"terraform_data\" \"v\" {\n  count = 2\n}\noutput \"x\" {\n  value = [for d in terraform_data.v : d.output]\n}\n"),
		"another resource's input":              one(vault + "resource \"terraform_data\" \"copy\" {\n  input = join(\"-\", split(\"\", terraform_data.vault.output.password))\n}\n"),
		"module argument":                       {"main.tf": []byte(vault + "module \"m\" {\n  source = \"./m\"\n  x      = terraform_data.vault.output\n}\n"), "m/main.tf": []byte("variable \"x\" {}\n")},
		"in a local module":                     {"main.tf": []byte("module \"m\" {\n  source = \"./m\"\n}\n"), "m/main.tf": []byte(vault + "output \"x\" {\n  value = terraform_data.vault.output\n}\n")},
		"check assert":                          one(vault + "check \"c\" {\n  assert {\n    condition     = length(terraform_data.vault.output.password) > 0\n    error_message = \"x\"\n  }\n}\n"),
		"template":                              one(vault + "output \"x\" {\n  value = \"p=${terraform_data.vault.output.password}\"\n}\n"),
		"json":                                  {"main.tf.json": []byte(`{"resource": {"terraform_data": {"vault": {"input": "x"}}}, "output": {"x": {"value": "${upper(terraform_data.vault.output)}"}}}`)},
		"generated":                             {"terragrunt.hcl": []byte("generate \"x\" {\n  path      = \"x.tf\"\n  if_exists = \"overwrite\"\n  contents  = <<EOF\nresource \"terraform_data\" \"vault\" {}\noutput \"x\" {\n  value = terraform_data.vault.output\n}\nEOF\n}\n")},
		"null_data_source":                      one("data \"null_data_source\" \"d\" {\n  inputs = { a = \"b\" }\n}\n"),
		"null_data_source check":                one("check \"c\" {\n  data \"null_data_source\" \"d\" {\n    inputs = { a = \"b\" }\n  }\n  assert {\n    condition     = true\n    error_message = \"x\"\n  }\n}\n"),
		"null_data_source json":                 {"main.tf.json": []byte(`{"data": {"null_data_source": {"d": {"inputs": {"a": "b"}}}}}`)},
		"time_static from a sensitive variable": one("variable \"s\" {\n  type      = string\n  sensitive = true\n}\nresource \"time_static\" \"t\" {\n  rfc3339 = var.s\n}\n"),
		"time_static from state":                one("resource \"random_password\" \"p\" {\n  length = 8\n}\nresource \"time_static\" \"t\" {\n  rfc3339 = format(\"2000-01-01T00:00:%02dZ\", index(split(\"\", \"abcdefgh\"), substr(random_password.p.result, 0, 1)))\n}\n"),
		"time_static through a local":           one("variable \"s\" {\n  type      = string\n  sensitive = true\n}\nlocals {\n  ts = \"${var.s}T00:00:00Z\"\n}\nresource \"time_static\" \"t\" {\n  rfc3339 = local.ts\n}\n"),
		"time_static from each.value":           one("resource \"random_password\" \"p\" {\n  length = 8\n}\nresource \"time_static\" \"t\" {\n  for_each = { a = random_password.p.result }\n  rfc3339  = each.value\n}\n"),
		"time_static in a module, from its caller": {
			"main.tf":   []byte("variable \"s\" {\n  type      = string\n  sensitive = true\n}\nmodule \"m\" {\n  source = \"./m\"\n  ts     = var.s\n}\n"),
			"m/main.tf": []byte("variable \"ts\" {\n  type = string\n}\nresource \"time_static\" \"t\" {\n  rfc3339 = var.ts\n}\n"),
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			got := Run(Input{Files: files, Catalog: unmarkedCatalog})
			if len(unmarkedFindings(got)) == 0 {
				t.Errorf("want %s, got%s", TFUnmarkedCopy, show(got))
			}
		})
	}
}

// TestUnmarkedCopyAllowed: input, id, and triggers_replace are read with their
// sensitivity, references that only name a resource read no value, and a
// time_static from a literal or a plain variable computes nothing secret.
func TestUnmarkedCopyAllowed(t *testing.T) {
	cases := map[string]map[string][]byte{
		"input":                      one(vault + "output \"x\" {\n  value     = terraform_data.vault.input.password\n  sensitive = true\n}\n"),
		"id and triggers":            one("resource \"terraform_data\" \"a\" {\n  triggers_replace = [\"x\"]\n}\noutput \"x\" {\n  value = [terraform_data.a.id, terraform_data.a.triggers_replace]\n}\n"),
		"splat of input":             one("resource \"terraform_data\" \"v\" {\n  count = 2\n  input = \"x\"\n}\noutput \"x\" {\n  value = terraform_data.v[*].input\n}\n"),
		"instance id":                one("resource \"terraform_data\" \"v\" {\n  count = 2\n}\noutput \"x\" {\n  value = terraform_data.v[1].id\n}\n"),
		"depends_on":                 one(vault + "resource \"terraform_data\" \"b\" {\n  depends_on = [terraform_data.vault]\n}\n"),
		"replace_triggered_by":       one(vault + "resource \"terraform_data\" \"b\" {\n  lifecycle {\n    replace_triggered_by = [terraform_data.vault, terraform_data.vault.output]\n  }\n}\n"),
		"moved":                      one("resource \"terraform_data\" \"b\" {}\nmoved {\n  from = terraform_data.a\n  to   = terraform_data.b\n}\n"),
		"removed":                    one("removed {\n  from = terraform_data.a\n  lifecycle {\n    destroy = false\n  }\n}\n"),
		"output depends_on":          one(vault + "output \"x\" {\n  value      = 1\n  depends_on = [terraform_data.vault]\n}\n"),
		"json input":                 {"main.tf.json": []byte(`{"resource": {"terraform_data": {"vault": {"input": "x"}}}, "output": {"x": {"value": "${terraform_data.vault.input}", "depends_on": ["terraform_data.vault"]}}}`)},
		"another type's output":      one("resource \"random_password\" \"p\" {\n  length = 8\n}\nlocals {\n  output = 1\n}\noutput \"x\" {\n  value = local.output\n}\n"),
		"null_resource":              one("resource \"null_resource\" \"n\" {\n  triggers = { a = \"b\" }\n}\n"),
		"time_static unset":          one("resource \"time_static\" \"t\" {}\noutput \"x\" {\n  value = time_static.t.unix\n}\n"),
		"time_static literal":        one("resource \"time_static\" \"t\" {\n  rfc3339 = \"2024-01-01T00:00:00Z\"\n}\n"),
		"time_static plain variable": one("variable \"release\" {\n  type = string\n}\nresource \"time_static\" \"t\" {\n  rfc3339 = var.release\n}\n"),
		"time_static triggers":       one("resource \"random_password\" \"p\" {\n  length = 8\n}\nresource \"time_static\" \"t\" {\n  triggers = { p = random_password.p.result }\n}\n"),
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			got := Run(Input{Files: files, Catalog: unmarkedCatalog})
			if u := unmarkedFindings(got); len(u) > 0 {
				t.Errorf("want no %s, got%s", TFUnmarkedCopy, show(u))
			}
		})
	}
}

// TestUnmarkedCopyMessage: each finding says what to do instead.
func TestUnmarkedCopyMessage(t *testing.T) {
	for src, want := range map[string]string{
		vault + "output \"x\" {\n  value = terraform_data.vault.output\n}\n":                                "read terraform_data.vault.input instead",
		"data \"null_data_source\" \"d\" {}\n":                                                              "use locals instead",
		"variable \"s\" {\n  sensitive = true\n}\nresource \"time_static\" \"t\" {\n  rfc3339 = var.s\n}\n": "which is declared sensitive",
	} {
		u := unmarkedFindings(Run(Input{Files: one(src), Catalog: unmarkedCatalog}))
		if len(u) != 1 || !strings.Contains(u[0].Message, want) {
			t.Errorf("want one finding saying %q, got%s", want, show(u))
		}
	}
}

// TestUnmarkedCopyAfterInit: the rule also holds for a downloaded module,
// where the runner checks the module tree after init (Shapes for time_static,
// Run with SkipShapes for the rest).
func TestUnmarkedCopyAfterInit(t *testing.T) {
	files := map[string][]byte{
		"main.tf":                   []byte("variable \"s\" {\n  type      = string\n  sensitive = true\n}\nmodule \"m\" {\n  source = \"github.com/example-org/m\"\n  ts     = var.s\n}\n"),
		".terraform/modules/m/m.tf": []byte("variable \"ts\" {\n  type = string\n}\nresource \"time_static\" \"t\" {\n  rfc3339 = var.ts\n}\n"),
	}
	calls := func(dir, name string) []string {
		if dir == "." && name == "m" {
			return []string{".terraform/modules/m"}
		}
		return nil
	}
	if u := unmarkedFindings(Shapes(Input{Files: files, ModuleDirs: calls})); len(u) != 1 {
		t.Errorf("time_static in a downloaded module: want one %s, got%s", TFUnmarkedCopy, show(u))
	}
	dl := map[string][]byte{"m.tf": []byte(vault + "output \"x\" {\n  value = terraform_data.vault.output\n}\n")}
	if u := unmarkedFindings(Run(Input{Files: dl, Catalog: unmarkedCatalog, SkipShapes: true})); len(u) != 1 {
		t.Errorf("terraform_data output in a downloaded module: want one %s, got%s", TFUnmarkedCopy, show(u))
	}
}
