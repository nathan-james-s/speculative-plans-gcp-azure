package rules

import (
	"path"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

// scope evaluates expressions statically: only literals, locals that are
// themselves static, a few pure string functions, and path functions answered from
// the bundle's layout. Anything else makes the value unknown, and every rule that
// needs a value treats unknown as denied.
//
// Paths are absolute under a virtual root that submitted code cannot guess, so a
// literal absolute path can never look like it is inside the bundle.
//
// The virtual root's text must never decide a verdict: real Terragrunt and
// OpenTofu see a different root, so code that inspects it could show the check
// one program and run another. So every value computed from a path function (or
// path.module and path.root) carries pathMark. A marked value may flow into a path
// (concatenated, wrapped in a template, passed through dirname, join, or a plain
// format), where the check resolves it against the virtual root and compares only
// the bundle-relative remainder. Anything that inspects it (a comparison, an
// operator, a function such as substr or startswith, a map key or index) yields an
// unknown value instead. A conditional or for-filter whose condition is unknown is
// not given up on: the evaluator explores every arm and the rule checks each value
// it can produce (see explore.go). A value a rule needs that is not a path may not
// carry the mark at all.
type scope struct {
	b      *bundle
	tofu   bool   // OpenTofu semantics: path.module and path.root are "."
	tgDir  string // virtual: the unit's directory (get_terragrunt_dir)
	parent string // virtual: the included file's directory (get_parent_terragrunt_dir)
	orig   string // virtual: the directory of the unit Terragrunt was run in (get_original_terragrunt_dir)
	file   string // virtual: the directory of the file being evaluated
	locals map[string]cty.Value
	// multi holds locals that can take more than one value, one per arm of a
	// conditional on an unknown; each reference explores all of them.
	multi map[string][]cty.Value
	// rootText marks string literals that contain the virtual root: generated code
	// whose text was built from path functions.
	rootText bool
}

// pathMark marks a value computed from a path function.
type pathMarkType struct{}

var pathMark = pathMarkType{}

func (pathMarkType) GoString() string { return "rules.pathMark" }

// hasPathMark reports whether v, or anything inside it, carries pathMark.
func hasPathMark(v cty.Value) bool {
	if v.HasMark(pathMark) {
		return true
	}
	if !v.ContainsMarked() {
		return false
	}
	_, pvm := v.UnmarkDeepWithPaths()
	for _, p := range pvm {
		if _, ok := p.Marks[pathMark]; ok {
			return true
		}
	}
	return false
}

// virt returns the virtual absolute path of a bundle-relative directory.
func (b *bundle) virt(rel string) string {
	if rel == "" || rel == "." {
		return b.vroot
	}
	return b.vroot + "/" + rel
}

// rel turns a virtual absolute path back into a bundle-relative one. It reports
// false when p is outside the bundle.
func (b *bundle) rel(p string) (string, bool) {
	p = path.Clean(p)
	if p == b.vroot {
		return ".", true
	}
	if strings.HasPrefix(p, b.vroot+"/") {
		return strings.TrimPrefix(p, b.vroot+"/"), true
	}
	return "", false
}

// transparentFuncs pass a path through without inspecting the root's text, so
// their result keeps the mark instead of becoming unknown. dirname only removes
// the last element: at the root it yields a directory outside the bundle in both
// the check and the real tool.
var transparentFuncs = setOf("tostring", "dirname", "join", "concat")

func (s *scope) ctx() *hcl.EvalContext {
	locals := map[string]cty.Value{}
	for k, v := range s.locals {
		locals[k] = v
	}
	vars := map[string]cty.Value{
		"local": cty.ObjectVal(locals),
	}
	if len(locals) == 0 {
		vars["local"] = cty.EmptyObjectVal
	}
	if s.tofu {
		vars["path"] = cty.ObjectVal(map[string]cty.Value{
			"module": cty.StringVal(".").Mark(pathMark),
			"root":   cty.StringVal(".").Mark(pathMark),
		})
	}
	plain := map[string]function.Function{
		"join":       stdlib.JoinFunc,
		"split":      stdlib.SplitFunc,
		"replace":    replaceFunc,
		"lower":      stdlib.LowerFunc,
		"upper":      stdlib.UpperFunc,
		"trimprefix": stdlib.TrimPrefixFunc,
		"trimsuffix": stdlib.TrimSuffixFunc,
		"trimspace":  stdlib.TrimSpaceFunc,
		"trim":       stdlib.TrimFunc,
		"concat":     stdlib.ConcatFunc,
		"merge":      stdlib.MergeFunc,
		"lookup":     stdlib.LookupFunc,
		"element":    stdlib.ElementFunc,
		"length":     stdlib.LengthFunc,
		"coalesce":   coalesceFunc,
		"substr":     stdlib.SubstrFunc,
		"jsonencode": stdlib.JSONEncodeFunc,
		"tostring":   stringFunc(func(s string) string { return s }),
		"dirname":    stringFunc(path.Dir),
		"basename":   stringFunc(path.Base),
	}
	funcs := make(map[string]function.Function, len(plain)+16)
	for name, f := range plain {
		funcs[name] = markAware(f, transparentFuncs[name])
	}
	funcs["format"] = formatFunc()
	if !s.tofu {
		dirFunc := func(dir string) function.Function {
			return function.New(&function.Spec{
				Type: function.StaticReturnType(cty.String),
				Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
					return cty.StringVal(dir).Mark(pathMark), nil
				},
			})
		}
		relPath := func(from, to string) string {
			fr, _ := s.b.rel(from)
			tr, _ := s.b.rel(to)
			return relativePath(fr, tr)
		}
		funcs["get_terragrunt_dir"] = dirFunc(s.tgDir)
		funcs["get_original_terragrunt_dir"] = dirFunc(s.orig)
		funcs["get_parent_terragrunt_dir"] = dirFunc(s.parent)
		funcs["get_repo_root"] = dirFunc(s.b.vroot)
		funcs["path_relative_to_include"] = dirFunc(relPath(s.parent, s.tgDir))
		funcs["path_relative_from_include"] = dirFunc(relPath(s.tgDir, s.parent))
		funcs["get_path_from_repo_root"] = dirFunc(relPath(s.b.vroot, s.tgDir))
		funcs["get_path_to_repo_root"] = dirFunc(relPath(s.tgDir, s.b.vroot))
		funcs["find_in_parent_folders"] = s.findInParentFolders()
		funcs["file"] = s.fileFunc()
	}
	return &hcl.EvalContext{Variables: vars, Functions: funcs}
}

func stringFunc(f func(string) string) function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{{Name: "s", Type: cty.String}},
		Type:   function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			return cty.StringVal(f(args[0].AsString())), nil
		},
	})
}

// replaceFunc is replace() for a plain substring. OpenTofu and Terragrunt treat a
// substring written as /pattern/ as a regular expression, which the library
// function does not; the check leaves that form unknown rather than give a value
// the real tools would not.
var replaceFunc = function.New(&function.Spec{
	Params: stdlib.ReplaceFunc.Params(),
	Type:   function.StaticReturnType(cty.String),
	Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
		if sub := args[1].AsString(); len(sub) > 1 && sub[0] == '/' && sub[len(sub)-1] == '/' {
			return cty.UnknownVal(cty.String), nil
		}
		return stdlib.ReplaceFunc.Call(args)
	},
})

// coalesceFunc is OpenTofu's coalesce(): the first argument that is neither null
// nor, when the arguments unify to strings, the empty string. The library function
// returns an empty string, which OpenTofu and Terragrunt skip.
var coalesceFunc = function.New(&function.Spec{
	VarParam: &function.Parameter{Name: "vals", Type: cty.DynamicPseudoType, AllowNull: true, AllowDynamicType: true},
	Type: func(args []cty.Value) (cty.Type, error) {
		types := make([]cty.Type, len(args))
		for i, a := range args {
			types[i] = a.Type()
		}
		t, _ := convert.UnifyUnsafe(types)
		if t == cty.NilType {
			return cty.NilType, errUnknown
		}
		return t, nil
	},
	Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
		for _, a := range args {
			v, err := convert.Convert(a, retType)
			if err != nil {
				return cty.NilVal, err
			}
			if v.IsNull() {
				continue
			}
			if retType == cty.String && v.RawEquals(cty.StringVal("")) {
				continue
			}
			return v, nil
		}
		return cty.NilVal, errUnknown
	},
})

// markAware wraps a function so that an argument carrying pathMark makes the
// result unknown, unless the function is transparent, in which case the result
// carries every mark of its arguments.
func markAware(f function.Function, transparent bool) function.Function {
	params := f.Params()
	ps := make([]function.Parameter, len(params))
	for i, p := range params {
		p.AllowMarked = true
		ps[i] = p
	}
	var vp *function.Parameter
	if v := f.VarParam(); v != nil {
		c := *v
		c.AllowMarked = true
		vp = &c
	}
	opaque := func(args []cty.Value) bool {
		if transparent {
			return false
		}
		for _, a := range args {
			if hasPathMark(a) {
				return true
			}
		}
		return false
	}
	unmark := func(args []cty.Value) ([]cty.Value, []cty.ValueMarks) {
		out := make([]cty.Value, len(args))
		var marks []cty.ValueMarks
		for i, a := range args {
			u, pvm := a.UnmarkDeepWithPaths()
			out[i] = u
			for _, p := range pvm {
				marks = append(marks, p.Marks)
			}
		}
		return out, marks
	}
	return function.New(&function.Spec{
		Params:   ps,
		VarParam: vp,
		Type: func(args []cty.Value) (cty.Type, error) {
			if opaque(args) {
				return cty.DynamicPseudoType, nil
			}
			un, _ := unmark(args)
			return f.ReturnTypeForValues(un)
		},
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			if opaque(args) {
				return cty.DynamicVal, nil
			}
			un, marks := unmark(args)
			v, err := f.Call(un)
			if err != nil {
				return cty.NilVal, err
			}
			return v.WithMarks(marks...), nil
		},
	})
}

// formatFunc is format() that passes a path through only when the format string
// is unmarked and uses nothing but plain %s and %v verbs, which copy their
// arguments whole. Widths, precisions, and flags can cut a path's text, so with
// those a marked argument makes the result unknown.
func formatFunc() function.Function {
	plain := markAware(stdlib.FormatFunc, false)
	through := markAware(stdlib.FormatFunc, true)
	return function.New(&function.Spec{
		Params:   []function.Parameter{{Name: "format", Type: cty.String, AllowMarked: true}},
		VarParam: &function.Parameter{Name: "args", Type: cty.DynamicPseudoType, AllowNull: true, AllowMarked: true},
		Type: func(args []cty.Value) (cty.Type, error) {
			return pickFormat(args, plain, through).ReturnTypeForValues(args)
		},
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			return pickFormat(args, plain, through).Call(args)
		},
	})
}

func pickFormat(args []cty.Value, plain, through function.Function) function.Function {
	if len(args) == 0 || hasPathMark(args[0]) || !args[0].IsKnown() || args[0].IsNull() {
		return plain
	}
	f, _ := args[0].Unmark()
	if f.Type() != cty.String || !plainVerbs(f.AsString()) {
		return plain
	}
	return through
}

// plainVerbs reports whether a format string has only %s, %v, and %% verbs.
func plainVerbs(f string) bool {
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			continue
		}
		if i+1 >= len(f) {
			return false
		}
		switch f[i+1] {
		case 's', 'v', '%':
			i++
		default:
			return false
		}
	}
	return true
}

// findResult is how a find_in_parent_folders search ended.
type findResult int

const (
	// findFile: the nearest match is a file in the bundle. Terragrunt finds the
	// same file, because it looks in the same directories in the same order.
	findFile findResult = iota
	// findMiss: nothing in the bundle matches. Terragrunt does not stop at the
	// bundle root: it goes on to the directories above it, up to the filesystem
	// root, and returns the fallback only when nothing there matches either. What
	// is above the bundle is the runner's filesystem, which the check cannot see.
	findMiss
	// findDir: the nearest match is a directory. Terragrunt returns a directory
	// like a file (and read_terragrunt_config then reads the terragrunt.hcl inside
	// it); the check does not follow that.
	findDir
	// findAmbiguous: no name was given and a directory holds both terragrunt.hcl
	// and terragrunt.hcl.json.
	findAmbiguous
	// findToolDir: the name goes through a directory tools create while they run
	// (.git, .terraform, .terragrunt-cache), so what is there is not in the bundle.
	findToolDir
)

// hasDir reports whether rel is a directory of the bundle. A bundle carries
// files only, so its directories are exactly the parents of its files.
func (b *bundle) hasDir(rel string) bool {
	if b.dirs == nil {
		b.dirs = map[string]bool{".": true}
		for f := range b.files {
			for d := path.Dir(f); !b.dirs[d]; d = path.Dir(d) {
				b.dirs[d] = true
			}
		}
	}
	return b.dirs[rel]
}

// searchParents models find_in_parent_folders: it looks for name in each
// directory above the unit's, nearest first, and stops at the bundle root. An
// empty name is the default one: Terragrunt then looks for terragrunt.hcl or
// terragrunt.hcl.json. Only findFile comes with a path, which is relative to the
// bundle.
//
// A search that leaves the bundle never comes back into it (a name can only climb
// further out as the search goes up), so everything after the first candidate
// outside the bundle is the runner's filesystem: a miss.
func (s *scope) searchParents(name string) (string, findResult) {
	for _, seg := range strings.Split(name, "/") {
		if _, tool := ToolDir(seg); tool {
			return "", findToolDir
		}
	}
	names := []string{name}
	if name == "" {
		names = []string{"terragrunt.hcl", "terragrunt.hcl.json"}
	}
	dir, ok := s.b.rel(s.tgDir)
	if !ok {
		return "", findMiss
	}
	for dir != "." {
		dir = path.Dir(dir)
		found, hits := "", 0
		for _, n := range names {
			r, ok := s.b.rel(s.b.virt(path.Join(dir, n)))
			if !ok {
				return "", findMiss
			}
			if s.b.hasDir(r) {
				return "", findDir
			}
			if _, isFile := s.b.files[r]; isFile {
				found = r
				hits++
			}
		}
		switch hits {
		case 0:
		case 1:
			return found, findFile
		default:
			return "", findAmbiguous
		}
	}
	return "", findMiss
}

// findInParentFolders answers find_in_parent_folders from the bundle only (see
// searchParents). The value is known only when the nearest match is a file in the
// bundle. Anything else is unknown, with or without a fallback: where the bundle
// has no match, Terragrunt searches the directories above the bundle before it
// uses the fallback, so the fallback is not what the call is sure to return. A
// name computed from a path function is unknown too: the search would inspect the
// root's text.
func (s *scope) findInParentFolders() function.Function {
	return function.New(&function.Spec{
		Params:   []function.Parameter{},
		VarParam: &function.Parameter{Name: "args", Type: cty.String, AllowMarked: true},
		Type:     function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			for _, a := range args {
				if hasPathMark(a) {
					return cty.UnknownVal(cty.String), nil
				}
			}
			if len(args) > 2 {
				return cty.NilVal, errUnknown
			}
			name := ""
			if len(args) > 0 {
				name = args[0].AsString()
			}
			r, res := s.searchParents(name)
			if res != findFile {
				return cty.NilVal, errUnknown
			}
			return cty.StringVal(s.b.virt(r)).Mark(pathMark), nil
		},
	})
}

// fileFunc reads a file from the bundle only. The path may be built from path
// functions: it is resolved against the virtual root, so the file read is the one
// the real tool reads. The contents do not depend on the root and are not marked.
func (s *scope) fileFunc() function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{{Name: "path", Type: cty.String, AllowMarked: true}},
		Type:   function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			a, _ := args[0].Unmark()
			p := a.AsString()
			if !path.IsAbs(p) {
				p = path.Join(s.file, p)
			}
			r, ok := s.b.rel(p)
			if !ok {
				return cty.NilVal, errUnknown
			}
			src, ok := s.b.files[r]
			if !ok {
				return cty.NilVal, errUnknown
			}
			return cty.StringVal(string(src)), nil
		},
	})
}

type unknownError struct{}

func (unknownError) Error() string { return "value is not static" }

var errUnknown error = unknownError{}

// maxWorlds bounds how many combinations of arms one expression may explore; an
// expression with more is unknown.
const maxWorlds = 64

// evalAll returns every value e can take: one per combination of arms of the
// conditionals (and for-filters, and multi-valued locals) whose condition is
// unknown. It reports false when any combination is not wholly known, or there
// are too many. Values may carry pathMark.
func (s *scope) evalAll(e hclsyntax.Expression) ([]cty.Value, bool) {
	if e == nil {
		return nil, false
	}
	x := &explorer{}
	expr := s.rewrite(e, x)
	ctx := s.ctx()
	var out []cty.Value
	for runs := 0; ; runs++ {
		if runs >= maxWorlds {
			return nil, false
		}
		x.start()
		v, diags := expr.Value(ctx)
		if diags.HasErrors() || !v.IsWhollyKnown() {
			return nil, false
		}
		out = appendUnique(out, v)
		if !x.next() {
			return out, true
		}
	}
}

func appendUnique(vs []cty.Value, v cty.Value) []cty.Value {
	for _, u := range vs {
		if u.RawEquals(v) {
			return vs
		}
	}
	return append(vs, v)
}

// values returns every value e can take, for a rule that needs a value other
// than a path: a value computed from a path function is unknown there.
func (s *scope) values(e hclsyntax.Expression) ([]cty.Value, bool) {
	vs, ok := s.evalAll(e)
	if !ok {
		return nil, false
	}
	out := make([]cty.Value, 0, len(vs))
	for _, v := range vs {
		if hasPathMark(v) {
			return nil, false
		}
		u, _ := v.UnmarkDeep()
		out = append(out, u)
	}
	return out, true
}

// strings returns every string e can take, for a rule that needs a value other
// than a path.
func (s *scope) strings(e hclsyntax.Expression) ([]string, bool) {
	vs, ok := s.values(e)
	if !ok {
		return nil, false
	}
	return toStrings(vs)
}

// pathStrings returns every string e can take, for a rule that resolves the
// string as a path (or reads it as generated text): it may be built from path
// functions.
func (s *scope) pathStrings(e hclsyntax.Expression) ([]string, bool) {
	vs, ok := s.evalAll(e)
	if !ok {
		return nil, false
	}
	un := make([]cty.Value, len(vs))
	for i, v := range vs {
		un[i], _ = v.UnmarkDeep()
	}
	return toStrings(un)
}

func toStrings(vs []cty.Value) ([]string, bool) {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if v.IsNull() {
			return nil, false
		}
		sv, err := convertToString(v)
		if err != nil {
			return nil, false
		}
		out = append(out, sv.AsString())
	}
	return out, true
}

// bools returns every bool e can take; strings "true" and "false" convert, as
// they do in Terragrunt.
func (s *scope) bools(e hclsyntax.Expression) ([]bool, bool) {
	vs, ok := s.values(e)
	if !ok {
		return nil, false
	}
	var out []bool
	for _, v := range vs {
		if v.IsNull() {
			return nil, false
		}
		bv, err := convert.Convert(v, cty.Bool)
		if err != nil {
			return nil, false
		}
		out = append(out, bv.True())
	}
	return out, true
}

func convertToString(v cty.Value) (cty.Value, error) {
	if v.Type() == cty.String {
		return v, nil
	}
	if v.Type() == cty.Number || v.Type() == cty.Bool {
		return convert.Convert(v, cty.String)
	}
	return cty.NilVal, errUnknown
}

// withLocals evaluates the static subset of a set of locals, repeating until no
// more become known, so locals may refer to each other in any order.
func (s *scope) withLocals(attrs []*Attr) *scope {
	out := *s
	out.locals = map[string]cty.Value{}
	out.multi = map[string][]cty.Value{}
	// Each local is evaluated once, after the locals it refers to, so the cost
	// stays linear however the locals are ordered. Locals in a cycle stay unknown.
	byName := map[string][]*Attr{}
	deps := map[*Attr][]string{}
	for _, a := range attrs {
		byName[a.Name] = append(byName[a.Name], a)
		for _, tr := range hclsyntax.Variables(a.Expr) {
			if tr.RootName() != "local" || len(tr) < 2 {
				continue
			}
			if step, ok := tr[1].(hcl.TraverseAttr); ok {
				deps[a] = append(deps[a], step.Name)
			}
		}
	}
	state := map[*Attr]int{} // 0 new, 1 in progress, 2 done
	var visit func(a *Attr)
	visit = func(a *Attr) {
		if state[a] != 0 {
			return
		}
		state[a] = 1
		for _, d := range deps[a] {
			for _, b := range byName[d] {
				visit(b)
			}
		}
		state[a] = 2
		vs, ok := out.evalAll(a.Expr)
		switch {
		case !ok:
		case len(vs) == 1:
			out.locals[a.Name] = vs[0]
		default:
			out.multi[a.Name] = vs
		}
	}
	for _, a := range attrs {
		visit(a)
	}
	return &out
}

// relativePath returns the relative path from directory from to directory to,
// both relative to the bundle root.
func relativePath(from, to string) string {
	f := splitPath(from)
	t := splitPath(to)
	i := 0
	for i < len(f) && i < len(t) && f[i] == t[i] {
		i++
	}
	var parts []string
	for range f[i:] {
		parts = append(parts, "..")
	}
	parts = append(parts, t[i:]...)
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

func splitPath(p string) []string {
	p = path.Clean(p)
	if p == "." || p == "" {
		return nil
	}
	return strings.Split(p, "/")
}
