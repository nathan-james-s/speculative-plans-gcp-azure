package rules

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// Exploring every arm.
//
// HCL gives up on a conditional whose condition is unknown: its value is
// unknown. The check instead evaluates each arm in turn, so that a rule sees every
// value the expression can produce and checks them all. An expression is
// evaluated once per combination of choices (a "world"); the explorer replays the
// choices made so far and records new ones, depth first, until every combination
// has been seen. Choices are numbered in the order they are met in one evaluation,
// so a conditional inside a for expression gets an independent choice for each
// element.
//
// The rewrite also makes every operator, index key, object key, and for-key that
// would inspect a value computed from a path function see an unknown instead (see
// scope), so neither a condition nor any other inspection can read the virtual
// root's text.

// explorer enumerates the combinations of choices, depth first.
type explorer struct {
	taken []choice
	pos   int
}

type choice struct{ picked, of int }

// start begins one evaluation, replaying the recorded choices.
func (x *explorer) start() { x.pos = 0 }

// choose returns which of n options this evaluation takes at its next choice.
func (x *explorer) choose(n int) int {
	if x.pos < len(x.taken) {
		c := x.taken[x.pos]
		x.pos++
		if c.of == n {
			return c.picked
		}
		// Evaluation is deterministic, so the same choice point has the same
		// number of options; if it does not, restart this branch at option 0.
		x.taken = x.taken[:x.pos-1]
		x.pos--
	}
	x.taken = append(x.taken, choice{0, n})
	x.pos++
	return 0
}

// next moves to the next combination. It reports false when all have been seen.
func (x *explorer) next() bool {
	x.taken = x.taken[:x.pos]
	for i := len(x.taken) - 1; i >= 0; i-- {
		if x.taken[i].picked+1 < x.taken[i].of {
			x.taken[i].picked++
			x.taken = x.taken[:i+1]
			return true
		}
	}
	return false
}

// rewrite returns a copy of e whose evaluation explores unknown conditions and
// hides path-derived values from every inspection. Leaves are shared; nodes that
// contain other expressions are copied.
func (s *scope) rewrite(e hclsyntax.Expression, x *explorer) hclsyntax.Expression {
	if e == nil {
		return nil
	}
	rw := func(c hclsyntax.Expression) hclsyntax.Expression { return s.rewrite(c, x) }
	op := func(c hclsyntax.Expression) hclsyntax.Expression { return &opaqueNode{Expression: c, inner: rw(c)} }
	switch n := e.(type) {
	case *hclsyntax.LiteralValueExpr:
		if s.rootText && n.Val.Type() == cty.String && n.Val.IsKnown() && !n.Val.IsNull() &&
			strings.Contains(n.Val.AsString(), s.b.vroot) {
			return &hclsyntax.LiteralValueExpr{Val: n.Val.Mark(pathMark), SrcRange: n.SrcRange}
		}
		return n
	case *hclsyntax.AnonSymbolExpr, *hclsyntax.ExprSyntaxError:
		return n
	case *hclsyntax.ScopeTraversalExpr:
		if len(n.Traversal) >= 2 && n.Traversal.RootName() == "local" {
			if a, ok := n.Traversal[1].(hcl.TraverseAttr); ok {
				if vs, ok := s.multi[a.Name]; ok {
					return &localChoiceNode{Expression: n, x: x, vals: vs, rest: n.Traversal[2:]}
				}
			}
		}
		return n
	case *hclsyntax.RelativeTraversalExpr:
		c := *n
		c.Source = rw(n.Source)
		return &c
	case *hclsyntax.FunctionCallExpr:
		c := *n
		c.Args = make([]hclsyntax.Expression, len(n.Args))
		for i, a := range n.Args {
			c.Args[i] = rw(a)
		}
		return &c
	case *hclsyntax.ConditionalExpr:
		return &condNode{Expression: n, x: x, cond: rw(n.Condition), t: rw(n.TrueResult), f: rw(n.FalseResult)}
	case *hclsyntax.BinaryOpExpr:
		c := *n
		c.LHS = op(n.LHS)
		c.RHS = op(n.RHS)
		return &c
	case *hclsyntax.UnaryOpExpr:
		c := *n
		c.Val = op(n.Val)
		return &c
	case *hclsyntax.TemplateExpr:
		c := *n
		c.Parts = make([]hclsyntax.Expression, len(n.Parts))
		for i, p := range n.Parts {
			c.Parts[i] = rw(p)
		}
		return &c
	case *hclsyntax.TemplateWrapExpr:
		c := *n
		c.Wrapped = rw(n.Wrapped)
		return &c
	case *hclsyntax.TemplateJoinExpr:
		c := *n
		c.Tuple = rw(n.Tuple)
		return &c
	case *hclsyntax.ParenthesesExpr:
		c := *n
		c.Expression = rw(n.Expression)
		return &c
	case *hclsyntax.IndexExpr:
		c := *n
		c.Collection = rw(n.Collection)
		c.Key = op(n.Key)
		return &c
	case *hclsyntax.TupleConsExpr:
		c := *n
		c.Exprs = make([]hclsyntax.Expression, len(n.Exprs))
		for i, it := range n.Exprs {
			c.Exprs[i] = rw(it)
		}
		return &c
	case *hclsyntax.ObjectConsExpr:
		c := *n
		c.Items = make([]hclsyntax.ObjectConsItem, len(n.Items))
		for i, it := range n.Items {
			c.Items[i] = hclsyntax.ObjectConsItem{KeyExpr: s.rewriteKey(it.KeyExpr, x), ValueExpr: rw(it.ValueExpr)}
		}
		return &c
	case *hclsyntax.ObjectConsKeyExpr:
		return s.rewriteKey(n, x)
	case *hclsyntax.ForExpr:
		c := *n
		c.CollExpr = rw(n.CollExpr)
		if n.KeyExpr != nil {
			c.KeyExpr = op(n.KeyExpr)
		}
		c.ValExpr = rw(n.ValExpr)
		if n.CondExpr != nil {
			c.CondExpr = &choiceBoolNode{Expression: n.CondExpr, x: x, inner: rw(n.CondExpr)}
		}
		return &c
	case *hclsyntax.SplatExpr:
		c := *n
		c.Source = rw(n.Source)
		c.Each = rw(n.Each)
		return &c
	default:
		// A node this rewrite does not know could hide a condition; its value is
		// unknown, so every rule that needs it denies.
		return &unknownNode{Expression: e}
	}
}

// rewriteKey rewrites an object key. A bare name is a literal key and is kept as
// written; any other key is opaque to path-derived values.
func (s *scope) rewriteKey(k hclsyntax.Expression, x *explorer) hclsyntax.Expression {
	ok, isKey := k.(*hclsyntax.ObjectConsKeyExpr)
	if !isKey {
		return &opaqueNode{Expression: k, inner: s.rewrite(k, x)}
	}
	if !ok.ForceNonLiteral && hcl.ExprAsKeyword(ok.Wrapped) != "" {
		return ok
	}
	return &hclsyntax.ObjectConsKeyExpr{
		Wrapped:         &opaqueNode{Expression: ok.Wrapped, inner: s.rewrite(ok.Wrapped, x)},
		ForceNonLiteral: true,
	}
}

// opaqueNode hides a path-derived value from the operator, index, or key that
// inspects it: the inspection sees an unknown value of the same type.
type opaqueNode struct {
	hclsyntax.Expression // the original, for ranges and walking
	inner                hclsyntax.Expression
}

func (n *opaqueNode) Value(ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	v, diags := n.inner.Value(ctx)
	if diags.HasErrors() {
		return v, diags
	}
	if hasPathMark(v) {
		u, _ := v.UnmarkDeep()
		return cty.UnknownVal(u.Type()), diags
	}
	return v, diags
}

// unknownNode is an expression the check does not evaluate.
type unknownNode struct {
	hclsyntax.Expression
}

func (n *unknownNode) Value(*hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	return cty.DynamicVal, nil
}

// condNode is a conditional that explores both arms when its condition is
// unknown, fails to evaluate, or was computed from a path function. Otherwise it
// is HCL's conditional: both arms are evaluated, the result is converted to the
// type both arms unify to, and only the selected arm's diagnostics count. The
// result keeps the selected arm's marks only: the selection itself does not
// depend on a path.
type condNode struct {
	hclsyntax.Expression
	x    *explorer
	cond hclsyntax.Expression
	t, f hclsyntax.Expression
}

func (n *condNode) Value(ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	tv, tdiags := n.t.Value(ctx)
	fv, fdiags := n.f.Value(ctx)
	tu, _ := tv.UnmarkDeep()
	fu, _ := fv.UnmarkDeep()
	resultType := cty.DynamicPseudoType
	convs := make([]convert.Conversion, 2)
	switch {
	case tu.RawEquals(cty.NullVal(cty.DynamicPseudoType)):
		resultType = fu.Type()
		convs[0] = convert.GetConversionUnsafe(cty.DynamicPseudoType, resultType)
	case fu.RawEquals(cty.NullVal(cty.DynamicPseudoType)):
		resultType = tu.Type()
		convs[1] = convert.GetConversionUnsafe(cty.DynamicPseudoType, resultType)
	case tu.Type() == cty.DynamicPseudoType, fu.Type() == cty.DynamicPseudoType:
	default:
		resultType, convs = convert.UnifyUnsafe([]cty.Type{tu.Type(), fu.Type()})
	}
	if resultType == cty.NilType {
		return cty.DynamicVal, hcl.Diagnostics{{Severity: hcl.DiagError, Summary: "Inconsistent conditional result types", Subject: n.Range().Ptr()}}
	}
	v, diags, conv := fv, fdiags, convs[1]
	if takeTrue(ctx, n.cond, n.x) {
		v, diags, conv = tv, tdiags, convs[0]
	}
	if diags.HasErrors() || conv == nil {
		return v, diags
	}
	u, pvm := v.UnmarkDeepWithPaths()
	c, err := conv(u)
	if err != nil {
		return cty.UnknownVal(resultType), append(diags, &hcl.Diagnostic{Severity: hcl.DiagError, Summary: "Inconsistent conditional result types", Subject: n.Range().Ptr()})
	}
	for _, p := range pvm {
		c = c.WithMarks(p.Marks)
	}
	return c, diags
}

// choiceBoolNode is a for-expression filter that explores both outcomes when it
// is unknown, as condNode does.
type choiceBoolNode struct {
	hclsyntax.Expression
	x     *explorer
	inner hclsyntax.Expression
}

func (n *choiceBoolNode) Value(ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	return cty.BoolVal(takeTrue(ctx, n.inner, n.x)), nil
}

// takeTrue evaluates a condition. A known bool that does not depend on a path
// function decides; anything else is a choice between both outcomes.
func takeTrue(ctx *hcl.EvalContext, cond hclsyntax.Expression, x *explorer) bool {
	v, diags := cond.Value(ctx)
	if !diags.HasErrors() && v.IsWhollyKnown() && !hasPathMark(v) {
		u, _ := v.UnmarkDeep()
		if !u.IsNull() {
			if b, err := convertBool(u); err == nil {
				return b
			}
		}
	}
	return x.choose(2) == 0
}

func convertBool(v cty.Value) (bool, error) {
	switch {
	case v.Type() == cty.Bool:
		return v.True(), nil
	case v.Type() == cty.String && v.AsString() == "true":
		return true, nil
	case v.Type() == cty.String && v.AsString() == "false":
		return false, nil
	}
	return false, errUnknown
}

// localChoiceNode is a reference to a local that can take more than one value;
// each evaluation takes one of them.
type localChoiceNode struct {
	hclsyntax.Expression
	x    *explorer
	vals []cty.Value
	rest hcl.Traversal
}

func (n *localChoiceNode) Value(*hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	v := n.vals[n.x.choose(len(n.vals))]
	var diags hcl.Diagnostics
	for _, step := range n.rest {
		var d hcl.Diagnostics
		v, d = step.TraversalStep(v)
		diags = append(diags, d...)
		if d.HasErrors() {
			return cty.DynamicVal, diags
		}
	}
	return v, diags
}
