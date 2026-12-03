package rules

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
)

// The shape of a plan may not depend on a secret (constitution Principle II).
//
// Redaction hides values. It cannot hide how many things a plan holds: the
// instance addresses of a resource (`x[0]` to `x[6]`), the change counts, and
// the number of nested blocks a dynamic block makes are all visible in plan
// output and in the progress a run streams while it plans. OpenTofu refuses a
// sensitive value in a resource's or module's for_each, in lifecycle `enabled`,
// and as an import ID, but it accepts one in `count`, and in a dynamic block's
// for_each, where each generated block is masked but their number is not. So
//
//	count = index(local.alphabet, substr(random_password.db.result, 0, 1))
//
// shows the first character of a password as a number of instances, and one
// plan with such a count per character shows all of it.
//
// Progress chunks carry those addresses as the plan runs, before any check of
// the finished plan could hold them back, so the guarantee is made before
// anything runs: here. The rule protects three positions:
//
//   - `count` of a resource or data source (in check blocks too), whose value
//     must not depend on a secret;
//   - `count` of a module call, the same;
//   - `for_each` of a dynamic block, at any depth, whose number of elements
//     must not depend on a secret (the values may: each block is masked).
//
// A value is "tainted" (may carry a secret) when it depends on a resource, a
// data source, a module output, `self`, an ephemeral resource, or a tainted
// variable or local. A variable is tainted when it is declared sensitive or
// ephemeral, when this module does not declare it where the check can see it,
// when a module call in view sets it from a tainted expression, or, for a
// Terragrunt unit's root module, when an `inputs` entry sets it from a value
// the check cannot compute from the bundle (a dependency's outputs, get_env,
// an included or read configuration, a feature flag). Literals, path and
// terraform values, and count.index are clean.
//
// Beside a value's taint the analysis tracks the taint of its size (the
// number of elements, or the set of keys): a tuple `[a, b]` has two elements
// whatever a and b are, and `{ A = aws_x.y.id }` has one key. So `length()` of
// such a value, and a dynamic block over it, are clean, while a `for`
// expression over a resource's attribute, a conditional on one, or a function
// that drops or merges elements by value (toset, distinct, compact, flatten,
// try, ...) is tainted. Taint flows through locals (and into the parts of an
// object or tuple a reference picks), conditionals, `for` expressions, splats,
// function calls, templates and heredocs, in native and JSON syntax, in
// generated files, through each.key, each.value and dynamic iterators, and into
// local modules through their arguments. What the analysis cannot follow (an
// undeclared variable or local, a cycle, an expression it does not know) is
// tainted, so the check refuses it.
//
// Modules that `init` downloads are checked the same way after init, with the
// whole module tree in view (Shapes, called by sourcecheck.CheckDownloaded), so
// a remote module's count is judged by what its caller passes.

// shapeFile is one OpenTofu file in a module view. add reports a finding at a
// line of the file; generated files report at their generate block.
type shapeFile struct {
	f   *File
	add func(line int, rule, msg string)
}

// shapeVar is a variable declaration.
type shapeVar struct {
	declared  bool
	sensitive string // why it is secret-carrying by declaration, or ""
}

// shapeCall is one module call.
type shapeCall struct {
	name    string
	sources []string // literal sources; "" for one that is not a literal
	args    []*Attr
	forEach hclsyntax.Expression
	file    *shapeFile
}

// tctx is what is in scope where an expression is evaluated: the enclosing
// for_each (for each.*), the iterators of enclosing dynamic blocks, and the
// symbols of enclosing `for` expressions.
type tctx struct {
	each    hclsyntax.Expression
	eachCtx *tctx
	iters   map[string]*iterInfo
	syms    map[string]symTaint
}

// iterInfo is a dynamic block's iterator: its for_each and where that is
// evaluated.
type iterInfo struct {
	forEach hclsyntax.Expression
	ctx     *tctx
}

// symTaint is a `for` expression symbol's taint: its value, and its size.
type symTaint struct{ val, size string }

func (c *tctx) with(syms map[string]symTaint) *tctx {
	n := &tctx{}
	if c != nil {
		*n = *c
	}
	all := map[string]symTaint{}
	if c != nil {
		for k, v := range c.syms {
			all[k] = v
		}
	}
	for k, v := range syms {
		all[k] = v
	}
	n.syms = all
	return n
}

// shapePos is one protected position.
type shapePos struct {
	what string
	expr hclsyntax.Expression
	line int
	file *shapeFile
	ctx  *tctx
	size bool // only the number of elements matters (dynamic for_each)
	// copy marks a time_static's rfc3339, from which the provider computes
	// unmarked attributes during the plan (unmarked.go); the finding is
	// tf.unmarked_copy.
	copy bool
}

// shapeMod is one module directory's view.
type shapeMod struct {
	dir    string
	vars   map[string]*shapeVar
	locals map[string][]hclsyntax.Expression
	calls  []*shapeCall
	pos    []*shapePos
}

// shapes is the state of the analysis.
type shapes struct {
	b    *bundle
	mods map[string]*shapeMod
	// varVal and varSize hold, by module directory and variable name, why a
	// variable's value or size is tainted by what sets it. allTaint taints
	// every variable of a module.
	varVal, varSize map[string]map[string]string
	allTaint        map[string]string
	// memo caches local taints for one round; busy finds cycles.
	memo map[string]string
	busy map[string]bool
	// calls resolves a module call to child directories; nil resolves local
	// sources by path.
	calls func(dir, name string) []string
}

// shapeGenerated records a file a generate block writes, for the shape rule.
type shapeGenerated struct {
	dir string
	f   *File
	add func(line int, rule, msg string)
}

// tgInputs records a Terragrunt configuration's inputs for the shape rule: the
// unit it is evaluated for, and its `inputs` arguments evaluated in that
// context.
type tgInputs struct {
	unit   string
	inputs []*Attr
	file   string
	s      *scope
	info   *tgInfo
}

func (b *bundle) newShapes() *shapes {
	return &shapes{
		b: b, mods: map[string]*shapeMod{},
		varVal: map[string]map[string]string{}, varSize: map[string]map[string]string{},
		allTaint: map[string]string{},
		calls:    b.in.ModuleDirs,
	}
}

func (a *shapes) mod(dir string) *shapeMod {
	m, ok := a.mods[dir]
	if !ok {
		m = &shapeMod{dir: dir, vars: map[string]*shapeVar{}, locals: map[string][]hclsyntax.Expression{}}
		a.mods[dir] = m
	}
	return m
}

// addParsed adds every parsed OpenTofu file to its module's view.
func (a *shapes) addParsed() {
	b := a.b
	for _, rel := range b.sortedParsed() {
		f := b.parsed[rel]
		if !f.Kind.IsTofu() {
			continue
		}
		file := f.Path
		a.addFile(path.Dir(rel), &shapeFile{f: f, add: func(line int, rule, msg string) { b.report.add(file, line, rule, msg) }})
	}
}

// checkShapes runs the rule over the bundle: every OpenTofu file, and every
// file a generate block writes, in the directory it is written to.
func (b *bundle) checkShapes() {
	a := b.newShapes()
	a.addParsed()
	for _, g := range b.generated {
		a.addFile(g.dir, &shapeFile{f: g.f, add: g.add})
	}
	a.seedInputs(b.unitInputs, b.unitRoots)
	a.run()
}

// Shapes applies only the shape rule to a module tree: the files of a root
// module and of every module it calls, keyed by path relative to one
// directory, with ModuleDirs saying which directories each module call
// resolves to. The runner uses it after init, when downloaded modules are in
// place (sourcecheck.CheckDownloaded). Parse errors are left to the other
// checks, which see the same files.
func Shapes(in Input) []apierr.Finding {
	b := newBundle(in)
	b.parseAll()
	b.report = report{vroot: b.vroot}
	a := b.newShapes()
	a.addParsed()
	a.run()
	return b.report.sorted()
}

// addFile collects a file's declarations, locals, module calls, and protected
// positions into its module's view.
func (a *shapes) addFile(dir string, sf *shapeFile) {
	m := a.mod(dir)
	_, blocks, _ := sf.f.Body.Split(tofuTopLabels)
	for _, blk := range blocks {
		switch blk.Type {
		case "variable":
			if len(blk.Labels) != 1 {
				continue
			}
			v := m.vars[blk.Labels[0]]
			if v == nil {
				v = &shapeVar{}
				m.vars[blk.Labels[0]] = v
			}
			v.declared = true
			attrs, _, _ := blk.Body.Split(map[string]int{"validation": 0})
			for _, at := range attrs {
				if (at.Name == "sensitive" || at.Name == "ephemeral") && !literalFalse(at.Expr) && v.sensitive == "" {
					v.sensitive = "which is declared " + at.Name
				}
			}
		case "locals":
			attrs, _, _ := blk.Body.Split(nil)
			for _, at := range attrs {
				m.locals[at.Name] = append(m.locals[at.Name], at.Expr)
			}
		case "module":
			if len(blk.Labels) != 1 {
				continue
			}
			c := &shapeCall{name: blk.Labels[0], file: sf}
			attrs, _, _ := blk.Body.Split(nil)
			for _, at := range attrs {
				switch at.Name {
				case "source":
					s, _ := literalString(at.Expr)
					c.sources = append(c.sources, s)
				case "count":
					m.pos = append(m.pos, &shapePos{what: fmt.Sprintf("The count of module %q", c.name), expr: at.Expr, line: at.Range.Start.Line, file: sf})
				case "for_each":
					c.forEach = at.Expr
				case "version", "providers", "depends_on":
				default:
					c.args = append(c.args, at)
				}
			}
			m.calls = append(m.calls, c)
		case "resource", "data":
			a.resourcePositions(m, sf, blk, blk.Type)
		case "check":
			_, nested, _ := blk.Body.Split(map[string]int{"data": 2, "assert": 0})
			for _, n := range nested {
				if n.Type == "data" {
					a.resourcePositions(m, sf, n, "data")
				}
			}
		}
	}
}

// literalFalse reports whether e is the constant false.
func literalFalse(e hclsyntax.Expression) bool {
	if !isLiteral(e) {
		return false
	}
	v, diags := e.Value(nil)
	return !diags.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.Bool && v.False()
}

func (a *shapes) resourcePositions(m *shapeMod, sf *shapeFile, blk *Block, kind string) {
	name := kind
	if len(blk.Labels) == 2 {
		name = blk.Labels[0] + "." + blk.Labels[1]
		if kind == "data" {
			name = "data." + name
		}
	}
	attrs, blocks, _ := blk.Body.Split(resourceLabels)
	ctx := &tctx{}
	for _, at := range attrs {
		if at.Name == "for_each" {
			ctx = &tctx{each: at.Expr, eachCtx: &tctx{}}
		}
	}
	for _, at := range attrs {
		if at.Name == "count" {
			m.pos = append(m.pos, &shapePos{what: "The count of " + name, expr: at.Expr, line: at.Range.Start.Line, file: sf, ctx: &tctx{}})
		}
		if at.Name == "rfc3339" && kind == "resource" && len(blk.Labels) == 2 && blk.Labels[0] == "time_static" {
			m.pos = append(m.pos, &shapePos{what: "The rfc3339 of " + name, expr: at.Expr, line: at.Range.Start.Line, file: sf, ctx: ctx, copy: true})
		}
	}
	a.dynamics(m, sf, name, attrs, blocks, ctx)
}

// dynamics finds every dynamic block in a resource body, at any depth, and
// protects its for_each.
func (a *shapes) dynamics(m *shapeMod, sf *shapeFile, owner string, attrs []*Attr, blocks []*Block, ctx *tctx) {
	for _, n := range blocks {
		switch n.Type {
		case "dynamic":
			label := ""
			if len(n.Labels) == 1 {
				label = n.Labels[0]
			}
			da, db, _ := n.Body.Split(map[string]int{"content": 0})
			iter := label
			var forEach *Attr
			for _, at := range da {
				switch at.Name {
				case "iterator":
					if kw := hcl.ExprAsKeyword(at.Expr); kw != "" {
						iter = kw
					} else if s, ok := literalString(at.Expr); ok {
						iter = s
					}
				case "for_each":
					forEach = at
				}
			}
			if forEach != nil {
				m.pos = append(m.pos, &shapePos{
					what: fmt.Sprintf("The for_each of dynamic block %q in %s", label, owner),
					expr: forEach.Expr, line: forEach.Range.Start.Line, file: sf, ctx: ctx, size: true,
				})
			}
			inner := ctx.withIter(iter, forEach)
			for _, c := range db {
				if c.Type == "content" {
					ca, cb, _ := c.Body.Split(resourceLabels)
					a.dynamics(m, sf, owner, ca, cb, inner)
				}
			}
		case "provisioner", "connection":
		default:
			na, nb, _ := n.Body.Split(resourceLabels)
			a.dynamics(m, sf, owner, na, nb, ctx)
		}
	}
	// In JSON, a nested block is an argument whose value is an object or a
	// list of objects, so a dynamic block may sit anywhere inside one.
	for _, at := range attrs {
		a.jsonDynamics(m, sf, owner, at.Expr, ctx)
	}
}

// withIter adds a dynamic block's iterator to the scope.
func (c *tctx) withIter(name string, forEach *Attr) *tctx {
	n := *c
	n.iters = map[string]*iterInfo{}
	for k, v := range c.iters {
		n.iters[k] = v
	}
	if name != "" {
		info := &iterInfo{ctx: c}
		if forEach != nil {
			info.forEach = forEach.Expr
		}
		n.iters[name] = info
	}
	return &n
}

// jsonDynamics finds "dynamic" keys inside a JSON argument value.
func (a *shapes) jsonDynamics(m *shapeMod, sf *shapeFile, owner string, e hclsyntax.Expression, ctx *tctx) {
	switch x := e.(type) {
	case *hclsyntax.TupleConsExpr:
		for _, it := range x.Exprs {
			a.jsonDynamics(m, sf, owner, it, ctx)
		}
	case *hclsyntax.ObjectConsExpr:
		for _, it := range x.Items {
			if k, ok := objectKey(it); ok && k == "dynamic" {
				a.jsonDynamicBlocks(m, sf, owner, it.ValueExpr, ctx)
				continue
			}
			a.jsonDynamics(m, sf, owner, it.ValueExpr, ctx)
		}
	}
}

// jsonDynamicBlocks handles the value of a JSON "dynamic" key: an object of
// labels (or a list of such objects), each an object with for_each, iterator,
// and content. A shape the check cannot read is protected whole.
func (a *shapes) jsonDynamicBlocks(m *shapeMod, sf *shapeFile, owner string, e hclsyntax.Expression, ctx *tctx) {
	whole := func(what string, x hclsyntax.Expression) {
		m.pos = append(m.pos, &shapePos{what: what, expr: x, line: x.Range().Start.Line, file: sf, ctx: ctx})
	}
	switch x := e.(type) {
	case *hclsyntax.TupleConsExpr:
		for _, it := range x.Exprs {
			a.jsonDynamicBlocks(m, sf, owner, it, ctx)
		}
	case *hclsyntax.ObjectConsExpr:
		for _, it := range x.Items {
			label, _ := objectKey(it)
			bodies := []hclsyntax.Expression{it.ValueExpr}
			if t, ok := it.ValueExpr.(*hclsyntax.TupleConsExpr); ok {
				bodies = t.Exprs
			}
			for _, body := range bodies {
				obj, ok := body.(*hclsyntax.ObjectConsExpr)
				if !ok {
					whole(fmt.Sprintf("The dynamic block %q in %s", label, owner), body)
					continue
				}
				iter := label
				var forEach *Attr
				for _, f := range obj.Items {
					switch k, _ := objectKey(f); k {
					case "iterator":
						if s, ok := literalString(f.ValueExpr); ok {
							iter = s
						}
					case "for_each":
						forEach = &Attr{Name: k, Expr: f.ValueExpr, Range: f.ValueExpr.Range()}
						m.pos = append(m.pos, &shapePos{
							what: fmt.Sprintf("The for_each of dynamic block %q in %s", label, owner),
							expr: f.ValueExpr, line: f.ValueExpr.Range().Start.Line, file: sf, ctx: ctx, size: true,
						})
					}
				}
				inner := ctx.withIter(iter, forEach)
				for _, f := range obj.Items {
					if k, _ := objectKey(f); k == "content" {
						a.jsonDynamics(m, sf, owner, f.ValueExpr, inner)
					}
				}
			}
		}
	default:
		whole(fmt.Sprintf("A dynamic block in %s", owner), e)
	}
}

// seedInputs taints the variables of each Terragrunt unit's root modules that
// an `inputs` entry sets from a value the check cannot compute.
func (a *shapes) seedInputs(units []tgInputs, roots map[string]map[string]bool) {
	for _, u := range units {
		dirs := []string{u.unit}
		for r := range roots[u.unit] {
			if r != u.unit {
				dirs = append(dirs, r)
			}
		}
		sort.Strings(dirs)
		for _, in := range u.inputs {
			all := func(why string) {
				for _, r := range dirs {
					if a.allTaint[r] == "" {
						a.allTaint[r] = why
					}
				}
			}
			obj, ok := in.Expr.(*hclsyntax.ObjectConsExpr)
			if !ok {
				if _, ok := u.s.values(in.Expr); !ok {
					all(fmt.Sprintf("which the Terragrunt inputs at %s:%d may set from a value the check cannot compute from the bundle, such as a dependency's outputs", u.file, in.Range.Start.Line))
				}
				continue
			}
			for _, it := range obj.Items {
				line := it.KeyExpr.Range().Start.Line
				k, ok := objectKey(it)
				if !ok {
					all(fmt.Sprintf("which the Terragrunt inputs at %s:%d may set under a computed name", u.file, line))
					continue
				}
				if _, ok := u.s.values(it.ValueExpr); ok {
					continue
				}
				why := fmt.Sprintf("which the Terragrunt input %s (%s:%d) sets from a value the check cannot compute from the bundle, such as a dependency's outputs", k, u.file, line)
				for _, r := range dirs {
					a.taintVar(a.varVal, r, k, why)
					a.taintVar(a.varSize, r, k, why)
				}
			}
		}
	}
}

func (a *shapes) taintVar(m map[string]map[string]string, dir, name, why string) bool {
	vt := m[dir]
	if vt == nil {
		vt = map[string]string{}
		m[dir] = vt
	}
	if vt[name] != "" {
		return false
	}
	vt[name] = why
	return true
}

// childDirs resolves a module call to the directories of the modules it calls.
func (a *shapes) childDirs(m *shapeMod, c *shapeCall) []string {
	if a.calls != nil {
		return a.calls(m.dir, c.name)
	}
	var out []string
	for _, src := range c.sources {
		if src == "" || classifyTofuSource(src) != sourceLocal {
			continue // a remote module is checked after init, with its caller in view
		}
		base, sub := splitSubdir(src)
		if rel, ok := a.b.rel(path.Join(a.b.virt(m.dir), base, sub)); ok {
			out = append(out, rel)
		}
	}
	return out
}

// run propagates taint through module calls until nothing changes, then
// reports every protected position that depends on a tainted value.
func (a *shapes) run() {
	dirs := make([]string, 0, len(a.mods))
	for d := range a.mods {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for {
		changed := false
		a.memo, a.busy = map[string]string{}, map[string]bool{}
		for _, d := range dirs {
			m := a.mods[d]
			for _, c := range m.calls {
				children := a.childDirs(m, c)
				if len(children) == 0 {
					continue
				}
				ctx := &tctx{}
				if c.forEach != nil {
					ctx = &tctx{each: c.forEach, eachCtx: &tctx{}}
				}
				for _, arg := range c.args {
					val, size := a.val(m, arg.Expr, ctx), a.size(m, arg.Expr, ctx)
					for _, child := range children {
						at := fmt.Sprintf("which module %q (%s:%d) sets from ", c.name, c.file.f.Path, arg.Range.Start.Line)
						if val != "" && a.taintVar(a.varVal, child, arg.Name, at+val) {
							changed = true
						}
						if size != "" && a.taintVar(a.varSize, child, arg.Name, at+size) {
							changed = true
						}
					}
				}
			}
		}
		// Each round taints at least one more variable, and there are
		// finitely many, so this ends.
		if !changed {
			break
		}
	}
	a.memo, a.busy = map[string]string{}, map[string]bool{}
	for _, d := range dirs {
		for _, p := range a.mods[d].pos {
			ctx := p.ctx
			if ctx == nil {
				ctx = &tctx{}
			}
			if p.size {
				if why := a.size(a.mods[d], p.expr, ctx); why != "" {
					p.file.add(p.line, TFSensitiveShape, shapeMessage(p.what+" has a number of elements that depends on "+why, "blocks"))
				}
				continue
			}
			if why := a.val(a.mods[d], p.expr, ctx); why != "" {
				if p.copy {
					p.file.add(p.line, TFUnmarkedCopy, p.what+" depends on "+why+". time_static computes its other attributes (id, unix, year, and the rest) from rfc3339 during the plan, "+
						"and OpenTofu does not mark them sensitive when rfc3339 is, so code could show a secret through them. "+
						"Set rfc3339 only from literals, locals, and variables that are not sensitive and are not set from such values, or leave it unset")
					continue
				}
				p.file.add(p.line, TFSensitiveShape, shapeMessage(p.what+" depends on "+why, "instances"))
			}
		}
	}
}

// shapeMessage is the finding a developer sees.
func shapeMessage(what, things string) string {
	msg := what + ". A value from state, a data source, a module output, a sensitive variable, or a dependency's outputs may be a secret, " +
		"and the number of " + things + " is shown in the plan, where redaction cannot hide it. " +
		"Compute it only from literals, locals, and variables that are not sensitive and are not set from such values (a list, a map with literal keys, or a flag)"
	if things == "instances" {
		msg += "; for one instance per element of such data, use for_each instead of count, where OpenTofu itself refuses a secret"
	}
	return msg
}

// val returns why e's value may carry a secret, or "" when it cannot.
func (a *shapes) val(m *shapeMod, e hclsyntax.Expression, c *tctx) string {
	switch x := e.(type) {
	case nil:
		return ""
	case *hclsyntax.LiteralValueExpr:
		return ""
	case *hclsyntax.TemplateExpr:
		return a.vals(m, c, x.Parts...)
	case *hclsyntax.TemplateWrapExpr:
		return a.val(m, x.Wrapped, c)
	case *hclsyntax.TemplateJoinExpr:
		return a.val(m, x.Tuple, c)
	case *hclsyntax.ScopeTraversalExpr:
		return a.ref(m, x.Traversal, c, false)
	case *hclsyntax.RelativeTraversalExpr:
		return a.val(m, x.Source, c)
	case *hclsyntax.IndexExpr:
		return a.vals(m, c, x.Collection, x.Key)
	case *hclsyntax.SplatExpr:
		return a.vals(m, c, x.Source, x.Each)
	case *hclsyntax.AnonSymbolExpr:
		return "" // its splat's source is counted
	case *hclsyntax.FunctionCallExpr:
		if strings.TrimPrefix(x.Name, "core::") == "length" && len(x.Args) == 1 && !x.ExpandFinal {
			return a.size(m, x.Args[0], c)
		}
		return a.vals(m, c, x.Args...)
	case *hclsyntax.ConditionalExpr:
		return a.vals(m, c, x.Condition, x.TrueResult, x.FalseResult)
	case *hclsyntax.BinaryOpExpr:
		return a.vals(m, c, x.LHS, x.RHS)
	case *hclsyntax.UnaryOpExpr:
		return a.val(m, x.Val, c)
	case *hclsyntax.ParenthesesExpr:
		return a.val(m, x.Expression, c)
	case *hclsyntax.TupleConsExpr:
		return a.vals(m, c, x.Exprs...)
	case *hclsyntax.ObjectConsExpr:
		for _, it := range x.Items {
			if why := a.vals(m, c, it.KeyExpr, it.ValueExpr); why != "" {
				return why
			}
		}
		return ""
	case *hclsyntax.ObjectConsKeyExpr:
		if !x.ForceNonLiteral && hcl.ExprAsKeyword(x.Wrapped) != "" {
			return "" // a bare name is a literal key
		}
		return a.val(m, x.Wrapped, c)
	case *hclsyntax.ForExpr:
		inner := a.forScope(m, x, c)
		return a.vals(m, inner, x.CollExpr, x.KeyExpr, x.ValExpr, x.CondExpr)
	}
	return "an expression the check cannot follow"
}

func (a *shapes) vals(m *shapeMod, c *tctx, es ...hclsyntax.Expression) string {
	for _, e := range es {
		if e == nil {
			continue
		}
		if why := a.val(m, e, c); why != "" {
			return why
		}
	}
	return ""
}

// forScope is the scope inside a `for` expression: its symbols carry the
// collection's taint.
func (a *shapes) forScope(m *shapeMod, x *hclsyntax.ForExpr, c *tctx) *tctx {
	coll := a.val(m, x.CollExpr, c)
	keys := a.size(m, x.CollExpr, c)
	syms := map[string]symTaint{}
	if x.KeyVar != "" {
		syms[x.KeyVar] = symTaint{val: keys, size: keys}
	}
	syms[x.ValVar] = symTaint{val: coll, size: coll}
	return c.with(syms)
}

// size returns why the number of elements (or the keys) of e may carry a
// secret, or "" when it cannot.
func (a *shapes) size(m *shapeMod, e hclsyntax.Expression, c *tctx) string {
	switch x := e.(type) {
	case nil:
		return ""
	case *hclsyntax.TupleConsExpr:
		return "" // as many elements as written
	case *hclsyntax.ObjectConsExpr:
		for _, it := range x.Items {
			if why := a.val(m, it.KeyExpr, c); why != "" {
				return why
			}
		}
		return ""
	case *hclsyntax.ParenthesesExpr:
		return a.size(m, x.Expression, c)
	case *hclsyntax.ConditionalExpr:
		if why := a.val(m, x.Condition, c); why != "" {
			return why
		}
		if why := a.size(m, x.TrueResult, c); why != "" {
			return why
		}
		return a.size(m, x.FalseResult, c)
	case *hclsyntax.ForExpr:
		if why := a.size(m, x.CollExpr, c); why != "" {
			return why
		}
		inner := a.forScope(m, x, c)
		if x.CondExpr != nil {
			if why := a.val(m, x.CondExpr, inner); why != "" {
				return why
			}
		}
		if x.KeyExpr != nil {
			// An object `for`: equal keys collide or group.
			return a.val(m, x.KeyExpr, inner)
		}
		return ""
	case *hclsyntax.ScopeTraversalExpr:
		return a.ref(m, x.Traversal, c, true)
	case *hclsyntax.FunctionCallExpr:
		switch strings.TrimPrefix(x.Name, "core::") {
		case "concat", "merge":
			if x.ExpandFinal {
				break
			}
			for _, arg := range x.Args {
				if why := a.size(m, arg, c); why != "" {
					return why
				}
			}
			return ""
		case "tolist", "tomap", "keys", "values", "reverse", "sort":
			if len(x.Args) == 1 && !x.ExpandFinal {
				return a.size(m, x.Args[0], c)
			}
		case "range":
			return a.vals(m, c, x.Args...)
		}
	}
	return a.val(m, e, c)
}

func attrStep(tr hcl.Traversal, i int) string {
	if len(tr) <= i {
		return ""
	}
	switch s := tr[i].(type) {
	case hcl.TraverseAttr:
		return s.Name
	case hcl.TraverseIndex:
		if s.Key.Type() == cty.String {
			return s.Key.AsString()
		}
	}
	return ""
}

// ref returns why a reference's value (or, with size, its size) may carry a
// secret.
func (a *shapes) ref(m *shapeMod, tr hcl.Traversal, c *tctx, size bool) string {
	root := tr.RootName()
	if s, ok := c.syms[root]; ok {
		if size && len(tr) == 1 {
			return s.size
		}
		return s.val
	}
	if it, ok := c.iters[root]; ok {
		if attrStep(tr, 1) == "key" {
			return "" // the keys of a checked for_each
		}
		if it.forEach == nil {
			return "a dynamic block's iterator without a for_each"
		}
		if why := a.val(m, it.forEach, it.ctx); why != "" {
			return root + ".value, whose for_each depends on " + why
		}
		return ""
	}
	shown := root
	if n := attrStep(tr, 1); n != "" {
		shown += "." + n
	}
	switch root {
	case "path", "terraform", "count":
		return ""
	case "var":
		return a.varReason(m, attrStep(tr, 1), size && len(tr) == 2)
	case "local":
		return a.localReason(m, tr, size)
	case "each":
		if c.each == nil {
			return "each, outside any for_each"
		}
		var why string
		if attrStep(tr, 1) == "key" {
			why = a.size(m, c.each, c.eachCtx)
		} else {
			why = a.val(m, c.each, c.eachCtx)
		}
		if why != "" {
			return shown + ", whose for_each depends on " + why
		}
		return ""
	case "self":
		return "self, the resource's own attributes"
	case "module":
		return shown + ", a module's outputs"
	case "data":
		if n := attrStep(tr, 2); n != "" {
			shown += "." + n
		}
		return shown + ", a data source's result"
	case "ephemeral":
		return shown + ", an ephemeral resource"
	}
	return shown + ", a resource's attributes"
}

func (a *shapes) varReason(m *shapeMod, name string, size bool) string {
	if name == "" {
		return "var, a reference the check cannot follow"
	}
	v := m.vars[name]
	if v == nil || !v.declared {
		return fmt.Sprintf("var.%s, which this module does not declare where the check can see it", name)
	}
	if v.sensitive != "" {
		return fmt.Sprintf("var.%s, %s", name, v.sensitive)
	}
	if why := a.allTaint[m.dir]; why != "" {
		return fmt.Sprintf("var.%s, %s", name, why)
	}
	set := a.varVal
	if size {
		set = a.varSize
	}
	if why := set[m.dir][name]; why != "" {
		return fmt.Sprintf("var.%s, %s", name, why)
	}
	return ""
}

// localReason returns why a reference to a local may carry a secret. A
// reference that picks a part of a local written as an object or tuple
// (local.x.name, local.x[0]) follows that part only.
func (a *shapes) localReason(m *shapeMod, tr hcl.Traversal, size bool) string {
	name := attrStep(tr, 1)
	if name == "" {
		return "local, a reference the check cannot follow"
	}
	exprs := m.locals[name]
	if len(exprs) == 0 {
		return fmt.Sprintf("local.%s, which this module does not define where the check can see it", name)
	}
	steps := tr[2:]
	key := fmt.Sprintf("%s\x00%s\x00%v\x00%s", m.dir, name, size, stepsKey(steps))
	if why, ok := a.memo[key]; ok {
		return why
	}
	if a.busy[key] {
		return fmt.Sprintf("local.%s, which refers to itself", name)
	}
	a.busy[key] = true
	why := ""
	for _, e := range exprs {
		part, rest := pick(e, steps)
		var w string
		if size && len(rest) == 0 {
			w = a.size(m, part, &tctx{})
		} else {
			w = a.val(m, part, &tctx{})
		}
		if w != "" {
			why = fmt.Sprintf("local.%s, which depends on %s", name, w)
			break
		}
	}
	delete(a.busy, key)
	a.memo[key] = why
	return why
}

func stepsKey(steps hcl.Traversal) string {
	var b strings.Builder
	for _, s := range steps {
		switch x := s.(type) {
		case hcl.TraverseAttr:
			b.WriteString("." + x.Name)
		case hcl.TraverseIndex:
			fmt.Fprintf(&b, "[%#v]", x.Key)
		default:
			b.WriteString("?")
		}
	}
	return b.String()
}

// pick follows attribute and index steps into an object or tuple written in
// place, as far as it can. It returns the part reached and the steps left.
func pick(e hclsyntax.Expression, steps hcl.Traversal) (hclsyntax.Expression, hcl.Traversal) {
	for len(steps) > 0 {
		for {
			p, ok := e.(*hclsyntax.ParenthesesExpr)
			if !ok {
				break
			}
			e = p.Expression
		}
		var next hclsyntax.Expression
		switch x := e.(type) {
		case *hclsyntax.ObjectConsExpr:
			want := ""
			switch s := steps[0].(type) {
			case hcl.TraverseAttr:
				want = s.Name
			case hcl.TraverseIndex:
				if s.Key.Type() == cty.String {
					want = s.Key.AsString()
				}
			}
			if want == "" {
				return e, steps
			}
			for _, it := range x.Items {
				// The last item with the key wins, as in OpenTofu.
				if k, ok := objectKey(it); ok && k == want {
					next = it.ValueExpr
				} else if !ok {
					return e, steps // a computed key could be the one
				}
			}
		case *hclsyntax.TupleConsExpr:
			s, ok := steps[0].(hcl.TraverseIndex)
			if !ok || s.Key.Type() != cty.Number {
				return e, steps
			}
			bf := s.Key.AsBigFloat()
			i, acc := bf.Int64()
			if acc != 0 || i < 0 || int(i) >= len(x.Exprs) {
				return e, steps
			}
			next = x.Exprs[i]
		}
		if next == nil {
			return e, steps
		}
		e, steps = next, steps[1:]
	}
	return e, steps
}

// unitInputsFor records, for the shape rule, a Terragrunt file's inputs
// evaluated in the context of the unit s is for, and the unit's root module
// directories: its own directory and that of a local terraform.source, which
// may be set in an included file.
func (b *bundle) unitInputsFor(info *tgInfo, s *scope) {
	unit, ok := b.rel(s.tgDir)
	if !ok {
		return
	}
	if b.unitRoots[unit] == nil {
		b.unitRoots[unit] = map[string]bool{unit: true}
	}
	for _, src := range info.sources {
		srcs, ok := s.pathStrings(src.Expr)
		if !ok {
			continue
		}
		for _, v := range srcs {
			if classifyTGSource(v) != sourceLocal {
				continue
			}
			base, sub := splitSubdir(v)
			for _, dir := range []string{s.tgDir, s.file} {
				p := base
				if !path.IsAbs(p) {
					p = path.Join(dir, p)
				}
				if r, ok := b.rel(path.Join(p, sub)); ok {
					b.unitRoots[unit][r] = true
				}
			}
		}
	}
	if len(info.inputs) > 0 {
		b.unitInputs = append(b.unitInputs, tgInputs{unit: unit, inputs: info.inputs, file: info.f.Path, s: s, info: info})
	}
}
