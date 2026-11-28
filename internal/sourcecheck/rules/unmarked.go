package rules

import (
	"fmt"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Values a provider copies from a sensitive argument are not sensitive
// (constitution Principle II).
//
// OpenTofu marks a value sensitive where the provider's schema says so, where
// an argument's expression is sensitive, wherever the language computes a value
// from a marked one, and, for values read from state, at the paths the state
// recorded as sensitive when it was written. A value a provider computes is not
// marked, whatever the provider computed it from: the mark does not cross the
// provider. So a provider that copies an argument into another attribute, or
// computes one from it, hands the code an unmarked copy of a secret, and from
// there any function (upper, substr, split, base64encode) shows it in plan
// output, where neither the structural layer nor exact-value scrubbing can
// recognise it. That is what nonsensitive() does, which is refused.
//
// The platform cannot tell from plan data which unmarked values a provider
// derived from a sensitive argument. Three cases in the default catalog are
// refused here, by what they are:
//
//   - a read of a terraform_data's output (or of the whole resource, which
//     holds it): output is a copy of input, stored in state unmarked by every
//     apply, whatever input was. A read of input, the same value with its
//     sensitivity, is allowed, as are id and triggers_replace;
//   - data "null_data_source", which copies its inputs to its outputs during
//     the plan (it is deprecated; locals do the same);
//   - a time_static whose rfc3339 may carry a secret: the provider computes id,
//     unix, year, and the rest from it during the plan.
//
// References that only name a resource (depends_on, replace_triggered_by, and
// the addresses of moved, removed, and import blocks) read no value and are
// not refused. What is left (other providers' computed attributes, values in
// state that random_shuffle, random_id, random_pet, time_offset, or
// time_rotating computed from a sensitive argument) is a residual risk
// recorded in docs/security-model.md.

// terraformDataReadable are the attributes of terraform_data code may read.
var terraformDataReadable = setOf("id", "input", "triggers_replace")

// unmarkedReads refuses every read of a terraform_data's output in a file.
func (t *tofuCheck) unmarkedReads(f *File) {
	var root hclsyntax.Node
	var skip []hcl.Range
	if f.Body.native != nil {
		root = f.Body.native
		addressOnly(f.Body.native, "", &skip)
	} else {
		e, err := jsonExpr(f.Path, f.Body.json)
		if err != nil {
			return // reported by the function check, which parses the same text
		}
		root = e
	}
	ok := map[hcl.Range]bool{}
	_ = hclsyntax.VisitAll(root, func(n hclsyntax.Node) hcl.Diagnostics {
		switch x := n.(type) {
		case *hclsyntax.SplatExpr:
			// terraform_data.x[*].input reads input of every instance.
			if src, isTr := x.Source.(*hclsyntax.ScopeTraversalExpr); isTr && terraformDataRoot(src.Traversal) {
				if each, isRel := x.Each.(*hclsyntax.RelativeTraversalExpr); isRel && len(each.Traversal) > 0 {
					if _, anon := each.Source.(*hclsyntax.AnonSymbolExpr); anon {
						if a, isAttr := each.Traversal[0].(hcl.TraverseAttr); isAttr && terraformDataReadable[a.Name] && onlyIndexes(src.Traversal[2:]) {
							ok[src.SrcRange] = true
						}
					}
				}
			}
		case *hclsyntax.ScopeTraversalExpr:
			if ok[x.SrcRange] || within(x.SrcRange, skip) || !terraformDataRoot(x.Traversal) || !readsOutput(x.Traversal) {
				return nil
			}
			name := "terraform_data." + x.Traversal[1].(hcl.TraverseAttr).Name
			t.add(x.SrcRange.Start.Line, TFUnmarkedCopy, fmt.Sprintf(
				"this reads the output of %s, a copy of its input that OpenTofu does not mark sensitive even when the input is, so code could show a secret through it; read %s.input instead (the same value, with its sensitivity), or its id",
				name, name))
		}
		return nil
	})
}

// terraformDataRoot reports whether tr starts with terraform_data.<name>.
func terraformDataRoot(tr hcl.Traversal) bool {
	if tr.RootName() != "terraform_data" || len(tr) < 2 {
		return false
	}
	_, ok := tr[1].(hcl.TraverseAttr)
	return ok
}

// readsOutput reports whether a traversal from terraform_data.<name> can reach
// its output: it does unless, after any index, it names an attribute code may
// read.
func readsOutput(tr hcl.Traversal) bool {
	for _, step := range tr[2:] {
		if a, ok := step.(hcl.TraverseAttr); ok {
			return !terraformDataReadable[a.Name]
		}
	}
	return true
}

// onlyIndexes reports whether steps holds no attribute step.
func onlyIndexes(steps hcl.Traversal) bool {
	for _, step := range steps {
		if _, ok := step.(hcl.TraverseAttr); ok {
			return false
		}
	}
	return true
}

// addressOnly collects the ranges of arguments whose references only name
// what they refer to.
func addressOnly(body *hclsyntax.Body, blockType string, out *[]hcl.Range) {
	for name, a := range body.Attributes {
		switch {
		case name == "depends_on",
			blockType == "lifecycle" && name == "replace_triggered_by",
			(blockType == "moved" || blockType == "removed" || blockType == "import") && (name == "from" || name == "to"):
			*out = append(*out, a.Expr.Range())
		}
	}
	for _, b := range body.Blocks {
		addressOnly(b.Body, b.Type, out)
	}
}
