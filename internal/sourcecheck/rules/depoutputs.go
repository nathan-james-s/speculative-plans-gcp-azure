package rules

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// A dependency's outputs (constitution Principle II).
//
// Terragrunt reads a dependency's outputs from its state and hands them to
// the unit as plain input variables: a value the dependency's state marks
// sensitive arrives as an ordinary string, and only the receiving variable's
// declaration decides whether OpenTofu masks it. The guarantee is therefore
// carried by OpenTofu: a variable that receives a sensitive output must be
// declared `sensitive = true`, and OpenTofu then masks it, and everything
// computed from it, in plan data, refuses it in an output not declared
// sensitive, and hides it from its own error messages. Which outputs are
// sensitive is known only from the dependency's state, so the runner applies
// that rule (TGSensitiveInput) once Terragrunt has read them. This file gives
// the runner what it needs from the code: for each unit, which variables each
// `inputs` entry may set from which dependency outputs (DependencyInputs).
//
// That only works where the value reaches OpenTofu as an input. Terragrunt
// itself uses a value elsewhere (whether a generate block writes its file, an
// input's name, a remote_state argument) where nothing masks it, so a value
// that may carry a dependency's outputs is refused anywhere in a Terragrunt
// configuration but in an `inputs` value (TGDependencyOutputs). A value
// carries dependency outputs when the check cannot compute it from the bundle
// and it refers to `dependency`, to a local that does, to an exposed include
// whose file has (or includes or reads one that has) dependency blocks, or to
// read_terragrunt_config of such a file. Terragrunt refuses `dependency` in
// locals, so locals carry outputs only through read_terragrunt_config.
//
// So that the runner can tell which variable receives which output, an
// `inputs` that sets dependency outputs must be written so the check can see
// it: an object with literal names, `dependency.<name>.outputs` itself (each
// output under its own name), or merge() of those.

// DependencyRef is one dependency output an input may carry.
type DependencyRef struct {
	// Dependency is the dependency block's name.
	Dependency string
	// Output is the output's name; "" means any output of Dependency.
	Output string
}

// DependencyInput is one way an `inputs` entry of a Terragrunt unit may set a
// variable of the unit's root module from dependency outputs.
type DependencyInput struct {
	// File and Line are where the entry is written.
	File string
	Line int
	// Variable is the variable the entry sets. It is "" for an entry that
	// passes every output of the dependency All under its own name.
	Variable string
	All      string
	// Refs are the outputs the value may carry, and AnyDependency means it
	// may carry any output of any dependency the unit reads.
	Refs          []DependencyRef
	AnyDependency bool
}

// DependencyInputs returns, for each Terragrunt unit of the bundle (by its
// directory), the inputs that may set its variables from dependency outputs,
// including inputs of the files it includes. Files the check would refuse may
// be left out; the runner only asks about a bundle that passed.
func DependencyInputs(in Input) map[string][]DependencyInput {
	b := newBundle(in)
	b.parseAll()
	b.report = report{vroot: b.vroot}
	b.checkTerragrunt()
	out := map[string][]DependencyInput{}
	for _, u := range b.unitInputs {
		c := b.carrier(u.info, u.s)
		for _, in := range u.inputs {
			entries, _ := c.inputs(in)
			out[u.unit] = append(out[u.unit], entries...)
		}
	}
	for k, v := range out {
		sort.SliceStable(v, func(i, j int) bool {
			if v[i].File != v[j].File {
				return v[i].File < v[j].File
			}
			return v[i].Line < v[j].Line
		})
		out[k] = v
	}
	return out
}

// depRefs is what a value may carry.
type depRefs struct {
	pairs map[DependencyRef]bool
	any   bool
	why   string // the first reason, for messages
}

func (r *depRefs) add(ref DependencyRef, why string) {
	if r.pairs == nil {
		r.pairs = map[DependencyRef]bool{}
	}
	r.pairs[ref] = true
	if r.why == "" {
		r.why = why
	}
}

func (r *depRefs) anyDep(why string) {
	r.any = true
	if r.why == "" {
		r.why = why
	}
}

func (r *depRefs) merge(o depRefs) {
	for p := range o.pairs {
		r.add(p, o.why)
	}
	if o.any {
		r.anyDep(o.why)
	}
}

func (r depRefs) empty() bool { return !r.any && len(r.pairs) == 0 }

func (r depRefs) sorted() []DependencyRef {
	out := make([]DependencyRef, 0, len(r.pairs))
	for p := range r.pairs {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dependency != out[j].Dependency {
			return out[i].Dependency < out[j].Dependency
		}
		return out[i].Output < out[j].Output
	})
	return out
}

// depCarrier finds the dependency outputs a value of one Terragrunt file, in
// one evaluation context, may carry.
type depCarrier struct {
	b    *bundle
	info *tgInfo
	s    *scope
	busy map[string]bool
}

func (b *bundle) carrier(info *tgInfo, s *scope) *depCarrier {
	return &depCarrier{b: b, info: info, s: s, busy: map[string]bool{}}
}

// refs returns what e may carry. A value the check can compute from the bundle
// as one value carries nothing: no dependency output is known to it. One it
// computes as several values (one per arm of a condition it cannot decide) may
// still say which arm a dependency output chose, so it is followed like any
// other.
func (c *depCarrier) refs(e hclsyntax.Expression) depRefs {
	var r depRefs
	if e == nil {
		return r
	}
	if vs, ok := c.s.evalAll(e); ok && len(vs) == 1 {
		return r
	}
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		call, ok := n.(*hclsyntax.FunctionCallExpr)
		if !ok || call.Name != "read_terragrunt_config" {
			return nil
		}
		if len(call.Args) == 0 {
			return nil
		}
		quiet := func(int, string, string) {}
		targets := c.b.tgPath(call.Args[0], c.s, c.s.file, "path given to read_terragrunt_config()", call.NameRange.Start.Line, quiet)
		if len(targets) == 0 {
			r.anyDep("a configuration read with read_terragrunt_config(), which the check cannot locate")
		}
		for _, t := range targets {
			if c.b.hasDependencies(t) {
				r.anyDep(fmt.Sprintf("a configuration read with read_terragrunt_config() (%s), which reads dependency outputs", t))
			}
		}
		return nil
	})
	for _, tr := range hclsyntax.Variables(e) {
		switch tr.RootName() {
		case "dependency":
			c.dependencyRef(tr, &r)
		case "local":
			name := attrStep(tr, 1)
			if name == "" {
				r.anyDep("local, a reference the check cannot follow")
				continue
			}
			key := c.info.f.Path + "\x00" + name
			if c.busy[key] {
				continue
			}
			c.busy[key] = true
			for _, a := range c.info.locals {
				if a.Name == name {
					r.merge(c.refs(a.Expr))
				}
			}
			delete(c.busy, key)
		case "include":
			c.includeRef(tr, &r)
		}
	}
	return r
}

// dependencyRef adds a reference to dependency outputs.
func (c *depCarrier) dependencyRef(tr hcl.Traversal, r *depRefs) {
	name := attrStep(tr, 1)
	if name == "" {
		r.anyDep("dependency, which can be any dependency's outputs")
		return
	}
	why := "dependency." + name
	if attrStep(tr, 2) != "outputs" {
		r.add(DependencyRef{Dependency: name}, why)
		return
	}
	out := attrStep(tr, 3)
	if out != "" {
		why += ".outputs." + out
	} else {
		why += ".outputs"
	}
	r.add(DependencyRef{Dependency: name, Output: out}, why)
}

// includeRef adds what a reference to an exposed include may carry: a local
// of the included file carries what that local carries; anything else of it
// (its dependency outputs, its inputs, the whole include) carries outputs if
// the included file reads any.
func (c *depCarrier) includeRef(tr hcl.Traversal, r *depRefs) {
	name := attrStep(tr, 1)
	quiet := func(int, string, string) {}
	var targets []string
	found := false
	for i, label := range c.info.includeNames {
		if label != name || i >= len(c.info.includes) {
			continue
		}
		found = true
		inc := c.info.includes[i]
		targets = append(targets, c.b.tgPath(inc.Expr, c.s, c.s.file, "include path", inc.Range.Start.Line, quiet)...)
	}
	if name == "" || !found || len(targets) == 0 {
		r.anyDep("an include the check cannot locate")
		return
	}
	for _, t := range targets {
		info := c.b.tgInfo[t]
		if info == nil {
			r.anyDep("an include the check cannot locate")
			continue
		}
		if attrStep(tr, 2) == "locals" && attrStep(tr, 3) != "" {
			d := c.b.virt(path.Dir(t))
			s := (&scope{b: c.b, tgDir: c.s.tgDir, orig: c.s.orig, parent: d, file: d}).withLocals(info.locals)
			inner := &depCarrier{b: c.b, info: info, s: s, busy: c.busy}
			key := t + "\x00" + attrStep(tr, 3)
			if c.busy[key] {
				continue
			}
			c.busy[key] = true
			for _, a := range info.locals {
				if a.Name == attrStep(tr, 3) {
					sub := inner.refs(a.Expr)
					if !sub.empty() {
						r.anyDep(fmt.Sprintf("include.%s.locals.%s, which carries %s", name, attrStep(tr, 3), sub.why))
					}
				}
			}
			delete(c.busy, key)
			continue
		}
		if c.b.hasDependencies(t) {
			r.anyDep(fmt.Sprintf("include.%s, whose file (%s) reads dependency outputs", name, t))
		}
	}
}

// hasDependencies reports whether the Terragrunt file rel has a dependency
// block, or includes or reads (read_terragrunt_config) a file that has. A file
// it cannot follow counts as having one.
func (b *bundle) hasDependencies(rel string) bool {
	if v, ok := b.hasDeps[rel]; ok {
		return v
	}
	if b.hasDeps == nil {
		b.hasDeps = map[string]bool{}
	}
	b.hasDeps[rel] = false // in progress: a cycle adds nothing
	v := b.findDependencies(rel)
	b.hasDeps[rel] = v
	return v
}

func (b *bundle) findDependencies(rel string) bool {
	info := b.tgInfo[rel]
	if info == nil {
		return true
	}
	if len(info.dependencies) > 0 {
		return true
	}
	s := b.ownScope(info, b.virt(path.Dir(rel)))
	quiet := func(int, string, string) {}
	for _, inc := range info.includes {
		targets := b.tgPath(inc.Expr, s, s.file, "include path", inc.Range.Start.Line, quiet)
		if len(targets) == 0 {
			return true
		}
		for _, t := range targets {
			if b.hasDependencies(t) {
				return true
			}
		}
	}
	for _, call := range fileCalls(b, info.f) {
		if call.Name != "read_terragrunt_config" {
			continue
		}
		if len(call.Args) == 0 {
			return true
		}
		targets := b.tgPath(call.Args[0], s, s.file, "path given to read_terragrunt_config()", call.NameRange.Start.Line, quiet)
		if len(targets) == 0 {
			return true
		}
		for _, t := range targets {
			if b.hasDependencies(t) {
				return true
			}
		}
	}
	return false
}

// depOutputsMessage is the finding for a value that may carry dependency
// outputs where Terragrunt uses it itself.
func depOutputsMessage(what, why string) string {
	return fmt.Sprintf("%s may carry a dependency's outputs (%s). Terragrunt uses this value itself, where OpenTofu cannot mask a sensitive one, "+
		"so its result can show the value; use dependency outputs only as values in inputs, and declare each variable that receives a sensitive output with sensitive = true", what, why)
}

// tgDependencyOutputs applies TGDependencyOutputs to one Terragrunt file in
// one context: every argument outside inputs and locals, and inputs' names.
func (b *bundle) tgDependencyOutputs(info *tgInfo, s *scope) {
	f := info.f
	add := b.adder(f.Path)
	c := b.carrier(info, s)
	attrs, blocks, _ := f.Body.Split(tgTopLabels)
	for _, a := range attrs {
		switch a.Name {
		case "inputs":
			_, problems := c.inputs(a)
			for _, p := range problems {
				add(p.line, TGDependencyOutputs, p.msg)
			}
			continue
		}
		if r := c.refs(a.Expr); !r.empty() {
			add(a.Range.Start.Line, TGDependencyOutputs, depOutputsMessage(a.Name, r.why))
		}
	}
	for _, blk := range blocks {
		if blk.Type == "locals" {
			continue
		}
		what := blk.Type
		if len(blk.Labels) > 0 {
			what = fmt.Sprintf("%s %q", blk.Type, blk.Labels[0])
		}
		b.depOutputsInBlock(c, blk.Body, what, add)
	}
}

func (b *bundle) depOutputsInBlock(c *depCarrier, body *Body, what string, add func(int, string, string)) {
	attrs, blocks, _ := body.Split(nil)
	for _, a := range attrs {
		if r := c.refs(a.Expr); !r.empty() {
			add(a.Range.Start.Line, TGDependencyOutputs, depOutputsMessage(fmt.Sprintf("The %s of %s", a.Name, what), r.why))
		}
	}
	for _, n := range blocks {
		b.depOutputsInBlock(c, n.Body, fmt.Sprintf("%s in %s", n.Type, what), add)
	}
}

type inputProblem struct {
	line int
	msg  string
}

// inputsForm is the instruction for an inputs the check cannot map.
const inputsForm = "write inputs as an object with literal names, as dependency.<name>.outputs, or as merge() of those, so the platform can see which variable receives which dependency output"

// inputs maps one `inputs` argument to the variables it may set from
// dependency outputs, and returns what the check must refuse in it.
func (c *depCarrier) inputs(a *Attr) ([]DependencyInput, []inputProblem) {
	var entries []DependencyInput
	var problems []inputProblem
	var walk func(e hclsyntax.Expression, top bool)
	walk = func(e hclsyntax.Expression, top bool) {
		line := e.Range().Start.Line
		if p, ok := e.(*hclsyntax.ParenthesesExpr); ok {
			walk(p.Expression, top)
			return
		}
		if dep, ok := wholeOutputs(e); ok {
			entries = append(entries, DependencyInput{File: c.info.f.Path, Line: line, All: dep,
				Refs: []DependencyRef{{Dependency: dep}}})
			return
		}
		switch x := e.(type) {
		case *hclsyntax.ObjectConsExpr:
			for _, it := range x.Items {
				l := it.KeyExpr.Range().Start.Line
				val := c.refs(it.ValueExpr)
				name, literal := objectKey(it)
				if !literal {
					if kr := c.refs(it.KeyExpr); !kr.empty() {
						problems = append(problems, inputProblem{l, depOutputsMessage("The name of an input", kr.why)})
						continue
					}
					if !val.empty() {
						names, ok := c.s.strings(keyExpr(it.KeyExpr))
						if !ok || len(names) != 1 {
							problems = append(problems, inputProblem{l, fmt.Sprintf("An input whose name the check cannot compute sets a dependency's outputs (%s); give it a literal name, so the platform can see which variable receives it", val.why)})
							continue
						}
						name = names[0]
					}
				}
				if val.empty() {
					continue
				}
				entries = append(entries, DependencyInput{File: c.info.f.Path, Line: l, Variable: name,
					Refs: val.sorted(), AnyDependency: val.any})
			}
			return
		case *hclsyntax.FunctionCallExpr:
			if top && strings.TrimPrefix(x.Name, "core::") == "merge" && !x.ExpandFinal {
				for _, arg := range x.Args {
					walk(arg, false)
				}
				return
			}
		}
		if r := c.refs(e); !r.empty() {
			problems = append(problems, inputProblem{line, fmt.Sprintf("These inputs set dependency outputs (%s) in a way the check cannot map to variables; %s", r.why, inputsForm)})
		}
	}
	walk(a.Expr, true)
	return entries, problems
}

// keyExpr unwraps an object key.
func keyExpr(e hclsyntax.Expression) hclsyntax.Expression {
	if k, ok := e.(*hclsyntax.ObjectConsKeyExpr); ok {
		return k.Wrapped
	}
	return e
}

// wholeOutputs reports whether e is dependency.<name>.outputs itself.
func wholeOutputs(e hclsyntax.Expression) (string, bool) {
	st, ok := e.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(st.Traversal) != 3 || st.Traversal.RootName() != "dependency" {
		return "", false
	}
	name := attrStep(st.Traversal, 1)
	if name == "" || attrStep(st.Traversal, 2) != "outputs" {
		return "", false
	}
	return name, true
}

// DeclaredVariables returns the variables declared in the OpenTofu files of
// one module directory (file name to contents) and whether each is declared
// sensitive, as OpenTofu reads them: a .tofu file hides the .tf file of the
// same name, and override files apply last. A variable whose `sensitive` is
// anything but the literal true counts as not sensitive. Files that do not
// parse are left out (the source check refuses them).
func DeclaredVariables(files map[string][]byte) map[string]bool {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	hidden := map[string]bool{}
	for _, n := range names {
		if stem, tofu := tofuStem(path.Base(n)); tofu && KindOf(n).IsTofu() {
			ext := strings.TrimPrefix(path.Base(n), stem)
			hidden[path.Join(path.Dir(n), stem+strings.Replace(ext, ".tofu", ".tf", 1))] = true
		}
	}
	out := map[string]bool{}
	var overrides []string
	apply := func(n string, override bool) {
		f, err := ParseFile(n, KindOf(n), files[n])
		if err != nil {
			return
		}
		_, blocks, err := f.Body.Split(tofuTopLabels)
		if err != nil {
			return
		}
		for _, blk := range blocks {
			if blk.Type != "variable" || len(blk.Labels) != 1 {
				continue
			}
			name := blk.Labels[0]
			attrs, _, _ := blk.Body.Split(map[string]int{"validation": 0})
			sensitive, set := false, false
			for _, at := range attrs {
				if at.Name == "sensitive" {
					set = true
					sensitive = literalTrue(at.Expr)
				}
			}
			if override {
				if _, declared := out[name]; declared && set {
					out[name] = sensitive
				}
				continue
			}
			out[name] = sensitive
		}
	}
	for _, n := range names {
		if !KindOf(n).IsTofu() || hidden[n] {
			continue
		}
		if stem, _ := tofuStem(path.Base(n)); stem == "override" || strings.HasSuffix(stem, "_override") {
			overrides = append(overrides, n)
			continue
		}
		apply(n, false)
	}
	for _, n := range overrides {
		apply(n, true)
	}
	return out
}

// literalTrue reports whether e is the constant true.
func literalTrue(e hclsyntax.Expression) bool {
	if !isLiteral(e) {
		return false
	}
	v, diags := e.Value(nil)
	return !diags.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.Bool && v.True()
}
