package rules

import (
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func parseExpr(t *testing.T, src string) hclsyntax.Expression {
	t.Helper()
	e, diags := hclsyntax.ParseExpression([]byte(src), "x.hcl", hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		t.Fatalf("%s: %s", src, diags.Error())
	}
	return e
}

func TestVolatile(t *testing.T) {
	locals := []*Attr{}
	for name, src := range map[string]string{
		"cmd":    "get_terraform_command()",
		"pick":   `local.cmd == "plan" ? "a" : "b"`,
		"loop_a": "local.loop_b",
		"loop_b": "local.loop_a",
		"path":   `"${path_relative_to_include()}/x"`,
		"env":    `get_env("DEPLOY_REGION", "x")`,
	} {
		locals = append(locals, &Attr{Name: name, Expr: parseExpr(t, src)})
	}
	for src, want := range map[string]string{
		`"payments-dev/app"`: "",
		`"${path_relative_to_include()}/terraform.tfstate"`: "",
		`get_platform() == "linux" ? "a" : "b"`:             "",
		`local.path`:                                        "",
		`local.loop_a`:                                      "",
		`local.missing`:                                     "",
		`get_terraform_command() == "init" ? "a" : "b"`:     "the command being run",
		`length(get_terraform_cli_args()) > 2 ? "a" : "b"`:  "the command being run",
		`"p-${timestamp()}"`:                                "the time",
		`plantimestamp()`:                                   "the time",
		`uuid()`:                                            "a random value",
		`bcrypt("x")`:                                       "a random value",
		`local.env`:                                         "the environment",
		`local.pick`:                                        "the command being run",
		`dependency.d.outputs.prefix`:                       "a dependency's outputs",
		`try(dependency.d.outputs.prefix, "x")`:             "a dependency's outputs",
		`[for k in ["a"] : k if get_terraform_command() == "x"]`: "the command being run",
	} {
		got := volatile(parseExpr(t, src), locals)
		if want == "" && got != "" || want != "" && !strings.HasPrefix(got, want) {
			t.Errorf("volatile(%s) = %q, want %q", src, got, want)
		}
	}
}

func TestWritesBackend(t *testing.T) {
	for src, want := range map[string]bool{
		"terraform {\n  backend \"gcs\" {}\n}\n":                    true,
		"terraform {\n  cloud {}\n}\n":                              true,
		"terraform {\n  required_version = \">= 1.6\"\n}\n":         false,
		"locals {\n  backend = 1\n}\n":                              false,
		"provider \"google\" {}\n":                                  false,
		"terraform {\n  backend \"gcs\" {\n":                        true, // does not parse; names one
		"resource \"terraform_data\" \"a\" {\n  input = \"x\"\n}\n": false,
	} {
		if got := writesBackend(src); got != want {
			t.Errorf("writesBackend(%q) = %v, want %v", src, got, want)
		}
	}
}
