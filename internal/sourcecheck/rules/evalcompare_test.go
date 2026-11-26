package rules

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	ctyjson "github.com/zclconf/go-cty/cty/json"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// evalCases are expressions over every function the check evaluates, with the
// edge cases where a library function could differ from the one Terragrunt
// (OpenTofu's) uses. Where the check computes a value, it must be the value
// Terragrunt computes: a known value that differs would let code show the check
// one arm and run the other. The check may instead leave a value unknown.
var evalCases = []string{
	`format("%s-%d", "a", 1)`, `format("%.2f", 3.14159)`, `format("%5s|%-5s|", "a", "b")`,
	`format("%q", "a\"b")`, `format("%t", true)`, `format("%v", "x")`, `format("%%")`,
	`format("%#v", {a = 1})`, `format("%x", 255)`, `format("%e", 1.5)`,
	`join(",", ["a", "b"])`, `join("", [])`, `split(",", "a,,b")`, `split(",", "")`,
	`replace("abc", "b", "X")`, `replace("abc", "/b/", "X")`, `replace("a/b/", "/b/", "X")`,
	`replace("a.b", ".", "X")`, `replace("abc", "/", "X")`, `replace("aaa", "a", "")`,
	`lower("ÀB")`, `upper("àb")`, `lower("İ")`, `upper("ß")`,
	`trimprefix("aab", "a")`, `trimsuffix("abb", "b")`, `trimspace("  a \n")`, `trimspace(" a ")`,
	`trim("xxaxx", "x")`, `trim("abcba", "ab")`,
	`concat(["a"], ["b"])`, `merge({ a = 1 }, { b = 2 })`, `merge({ a = 1 }, { a = "x" })`,
	`lookup({ a = "x" }, "b", "d")`, `lookup({ a = "x" }, "a", "d")`,
	`element(["a", "b"], 3)`, `element(["a", "b"], -1)`, `length(["a"])`, `length({ a = 1 })`,
	`length("abc")`, `coalesce("", "b")`, `coalesce(null, "b")`, `coalesce("a", "b")`,
	`substr("hello", 1, 3)`, `substr("hello", -3, -1)`, `substr("héllo", 0, 2)`, `substr("hello", 4, 10)`,
	`substr("👍🏽x", 0, 1)`, `substr("éx", 0, 1)`,
	`jsonencode({ a = "<b>&" })`, `jsonencode(1.5)`, `jsonencode(100000000000000000000)`,
	`jsonencode([true, null])`, `jsonencode(" ")`,
	`tostring("a")`, `tostring(1)`, `tostring(true)`,
	`dirname("a/b")`, `dirname("a")`, `dirname("/")`, `dirname("")`, `dirname("a/b/")`, `dirname("./a")`,
	`dirname("a//b")`, `dirname("a/../b")`,
	`basename("a/b")`, `basename("a/b/")`, `basename("")`, `basename("/")`, `basename("a/..")`,
	`"${"a"}${1}${true}"`, `1 == 1.0`, `"1" == 1`, `true ? 1 : "a"`, `false ? "a" : 1`,
	`[for x in ["b", "a"] : x]`, `{ for k, v in { b = 1, a = 2 } : k => v }`, `["a", "b"][1]`,
	`{ a = 1 }["a"]`, `!true`, `-1 + 2`, `5 % 3`, `5 / 2`, `"a" != "b"`,
}

func TestEvaluatorMatchesTerragrunt(t *testing.T) {
	if testing.Short() && !testtools.Required() {
		t.Skip("runs terragrunt")
	}
	bin := testtools.Require(t, "terragrunt")
	var b strings.Builder
	b.WriteString("inputs = {\n")
	for i, c := range evalCases {
		fmt.Fprintf(&b, "  e%d = try(%s, \"<error>\")\n", i, c)
	}
	b.WriteString("}\n")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "terragrunt.hcl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Inputs map[string]json.RawMessage `json:"inputs"`
	}
	if err := json.Unmarshal(renderJSON(t, bin, root, "."), &cfg); err != nil {
		t.Fatal(err)
	}

	bd := newBundle(Input{})
	s := &scope{b: bd, tgDir: bd.vroot, parent: bd.vroot, orig: bd.vroot, file: bd.vroot}
	compared := 0
	for i, c := range evalCases {
		want, ok := cfg.Inputs[fmt.Sprintf("e%d", i)]
		if !ok {
			t.Fatalf("render did not report %s", c)
		}
		e, diags := hclsyntax.ParseExpression([]byte(c), "x.hcl", hcl.Pos{Line: 1, Column: 1})
		if diags.HasErrors() {
			t.Fatalf("%s: %s", c, diags.Error())
		}
		vs, ok := s.values(e)
		if !ok {
			continue // unknown to the check: refused wherever a rule needs it
		}
		if len(vs) != 1 {
			t.Errorf("%s: the check gives %d values", c, len(vs))
			continue
		}
		got, err := ctyjson.Marshal(vs[0], vs[0].Type())
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		var g, w any
		_ = json.Unmarshal(got, &g)
		_ = json.Unmarshal(want, &w)
		if w == "<error>" {
			// Terragrunt fails where the check computes a value. A failure stops
			// the run, so the check seeing more than Terragrunt cannot hide code.
			continue
		}
		compared++
		if !reflect.DeepEqual(g, w) {
			t.Errorf("%s: the check computes %s, Terragrunt computes %s", c, got, want)
		}
	}
	if compared < len(evalCases)/2 {
		t.Errorf("only %d of %d cases were compared", compared, len(evalCases))
	}
}
