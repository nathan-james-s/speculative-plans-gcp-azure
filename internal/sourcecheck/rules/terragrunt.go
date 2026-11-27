package rules

import (
	"fmt"
	"path"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

var tgTopLabels = map[string]int{
	"include": -1, "locals": 0, "terraform": 0, "remote_state": 0, "generate": 1,
	"dependency": 1, "dependencies": 0, "feature": 1, "exclude": 0, "engine": 0, "errors": 0,
	"catalog": 0,
}

var stackLabels = map[string]int{"locals": 0, "unit": 1, "stack": 1}

// tgDeniedAttrs are top-level Terragrunt arguments with a specific rule.
var tgDeniedAttrs = map[string][2]string{
	"download_dir":                 {TGDownloadDir, "download_dir moves Terragrunt's working files outside the unit; remove it"},
	"terraform_binary":             {TGTerraformBinary, "terraform_binary chooses the program Terragrunt runs; remove it"},
	"iam_role":                     {TGIAM, "iam_role changes the identity the plan runs as; remove it"},
	"iam_assume_role_duration":     {TGIAM, "iam_* settings change the identity the plan runs as; remove it"},
	"iam_assume_role_session_name": {TGIAM, "iam_* settings change the identity the plan runs as; remove it"},
	"iam_web_identity_token":       {TGIAM, "iam_* settings change the identity the plan runs as; remove it"},
	"retryable_errors":             {TGErrors, "retry settings re-run commands; remove them"},
	"retry_max_attempts":           {TGErrors, "retry settings re-run commands; remove them"},
	"retry_sleep_interval_sec":     {TGErrors, "retry settings re-run commands; remove them"},
}

var tgAllowedAttrs = setOf("inputs", "prevent_destroy", "terraform_version_constraint",
	"terragrunt_version_constraint", "remote_state")

// tgInfo holds the parts of a Terragrunt file that need an evaluation context.
type tgInfo struct {
	f            *File
	locals       []*Attr
	includes     []*Attr  // path arguments of include blocks
	includeNames []string // the label of each of includes
	sources      []*Attr  // terraform.source
	dependencies []*Block
	depPaths     []*Attr // dependencies.paths
	generates    []*Block
	rsGenerate   []hclsyntax.Expression // remote_state generate objects
	rsConfig     []*Attr                // remote_state config values, by argument
	stackItems   []*Block
	inputs       []*Attr // the inputs argument
}

// checkTerragrunt checks every Terragrunt file: structure once, and everything that
// depends on where it is evaluated once per evaluation context.
func (b *bundle) checkTerragrunt() {
	b.terragruntContexts()
}

// tgCtx is one context a Terragrunt file is evaluated in.
type tgCtx struct {
	file string
	s    *scope
}

func (b *bundle) tgInfos() (map[string]*tgInfo, []string) {
	infos := map[string]*tgInfo{}
	var names []string
	for _, rel := range b.sortedParsed() {
		f := b.parsed[rel]
		switch {
		case f.Kind.IsTerragrunt():
			infos[rel] = b.tgStructure(f)
		case f.Kind == KindStack:
			infos[rel] = b.stackStructure(f)
		case f.Kind == KindValues:
			infos[rel] = &tgInfo{f: f}
			_, blocks := b.split(f.Path, f.Body, nil)
			for _, blk := range blocks {
				b.report.add(f.Path, blk.Range.Start.Line, BlockNotAllowed, "a values file may contain only arguments")
			}
		default:
			continue
		}
		names = append(names, rel)
	}
	return infos, names
}

// terragruntContexts runs the context-dependent rules for every Terragrunt file
// in every context Terragrunt can evaluate it in, and returns those contexts.
//
// A unit is evaluated in its own directory, and get_original_terragrunt_dir is
// that directory everywhere below it. A file it includes is evaluated with the
// unit's directory as get_terragrunt_dir and the included file's directory as
// get_parent_terragrunt_dir. A file read with read_terragrunt_config is evaluated
// as a configuration in its own directory (its get_terragrunt_dir and
// get_parent_terragrunt_dir), but get_original_terragrunt_dir is still the unit
// Terragrunt was run in. Includes and reads are followed from every context, so a
// file is checked in every context any chain of them can reach. A file no unit
// reaches is checked once in its own directory.
func (b *bundle) terragruntContexts() []tgCtx {
	infos, names := b.tgInfos()
	b.tgInfo = infos
	var done, queue []tgCtx
	seen := map[[5]string]bool{}
	reached := map[string]bool{}
	push := func(file string, s *scope) {
		k := [5]string{file, s.tgDir, s.parent, s.orig, s.file}
		if seen[k] {
			return
		}
		seen[k] = true
		reached[file] = true
		queue = append(queue, tgCtx{file: file, s: s})
	}
	run := func() {
		for len(queue) > 0 {
			c := queue[0]
			queue = queue[1:]
			incs, reads := b.tgContext(infos[c.file], c.s)
			done = append(done, c)
			for _, t := range incs {
				if info := infos[t]; info != nil {
					d := b.virt(path.Dir(t))
					push(t, (&scope{b: b, tgDir: c.s.tgDir, orig: c.s.orig, parent: d, file: d}).withLocals(info.locals))
				}
			}
			for _, t := range reads {
				if info := infos[t]; info != nil {
					push(t, b.ownScope(info, c.s.orig))
				}
			}
		}
	}
	for _, rel := range names {
		if isUnitFile(rel) && infos[rel].f.Kind.IsTerragrunt() {
			push(rel, b.ownScope(infos[rel], b.virt(path.Dir(rel))))
		}
	}
	run()
	for _, rel := range names {
		if !reached[rel] {
			push(rel, b.ownScope(infos[rel], b.virt(path.Dir(rel))))
			run()
		}
	}
	return done
}

// ownScope is the scope of a configuration evaluated in its own directory: a
// unit, or a file read with read_terragrunt_config. Its first include decides
// get_parent_terragrunt_dir. orig is the unit Terragrunt was run in.
func (b *bundle) ownScope(info *tgInfo, orig string) *scope {
	dir := b.virt(path.Dir(info.f.Path))
	s := (&scope{b: b, tgDir: dir, parent: dir, file: dir, orig: orig}).withLocals(info.locals)
	quiet := func(int, string, string) {}
	for _, inc := range info.includes {
		for _, target := range b.tgPath(inc.Expr, s, s.file, "include path", inc.Range.Start.Line, quiet) {
			if KindOf(target).IsTerragrunt() && b.parsed[target] != nil {
				s.parent = b.virt(path.Dir(target))
				return s.withLocals(info.locals)
			}
		}
	}
	return s
}

func isUnitFile(rel string) bool {
	n := path.Base(rel)
	return n == "terragrunt.hcl" || n == "terragrunt.hcl.json"
}

func (b *bundle) adder(file string) func(int, string, string) {
	return func(line int, rule, msg string) { b.report.add(file, line, rule, msg) }
}

// tgStructure checks the context-free structure of a Terragrunt file.
func (b *bundle) tgStructure(f *File) *tgInfo {
	info := &tgInfo{f: f}
	add := b.adder(f.Path)
	attrs, blocks := b.split(f.Path, f.Body, tgTopLabels)
	for _, a := range attrs {
		line := a.Range.Start.Line
		if d, ok := tgDeniedAttrs[a.Name]; ok {
			add(line, d[0], d[1])
			continue
		}
		if !tgAllowedAttrs[a.Name] {
			add(line, AttributeNotAllowed, fmt.Sprintf("%s is not an allowed Terragrunt argument", a.Name))
			continue
		}
		if a.Name == "remote_state" {
			b.remoteStateObject(f.Path, a.Expr, info)
		}
		if a.Name == "inputs" {
			info.inputs = append(info.inputs, a)
		}
	}
	for _, blk := range blocks {
		line := blk.Range.Start.Line
		switch blk.Type {
		case "include":
			ia := b.tgSimple(f.Path, blk, setOf("path", "expose", "merge_strategy"))
			if a := ia["path"]; a != nil {
				info.includes = append(info.includes, a)
				label := ""
				if len(blk.Labels) > 0 {
					label = blk.Labels[0]
				}
				info.includeNames = append(info.includeNames, label)
			} else {
				add(line, PathTarget, "include needs a path")
			}
		case "locals":
			la, _ := b.split(f.Path, blk.Body, nil)
			info.locals = append(info.locals, la...)
		case "terraform":
			b.tgTerraform(f.Path, blk, info)
		case "remote_state":
			b.remoteStateBlock(f.Path, blk, info)
		case "generate":
			b.tgSimple(f.Path, blk, setOf("path", "if_exists", "contents", "comment_prefix",
				"disable_signature", "disable", "if_disabled", "hcl_fmt"))
			info.generates = append(info.generates, blk)
		case "dependency":
			b.tgSimple(f.Path, blk, setOf("config_path", "mock_outputs", "mock_outputs_allowed_terraform_commands",
				"mock_outputs_merge_strategy_with_state", "mock_outputs_merge_with_state", "skip_outputs", "enabled"))
			info.dependencies = append(info.dependencies, blk)
		case "dependencies":
			da := b.tgSimple(f.Path, blk, setOf("paths"))
			if a := da["paths"]; a != nil {
				info.depPaths = append(info.depPaths, a)
			}
		case "feature":
			b.tgSimple(f.Path, blk, setOf("default"))
		case "exclude":
			b.tgSimple(f.Path, blk, setOf("if", "actions", "exclude_dependencies", "no_run"))
		case "engine":
			add(line, TGEngine, "engine replaces the program Terragrunt runs with a plugin; remove it")
		case "errors":
			add(line, TGErrors, "errors blocks retry or ignore failing commands; remove it")
		default:
			add(line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed", blk.Type))
		}
	}
	// After every block, so the file's locals are all known (volatile.go).
	b.checkVolatileStructure(f.Path, info)
	return info
}

// tgSimple checks a block that takes only the given arguments and no nested blocks.
func (b *bundle) tgSimple(file string, blk *Block, allowed map[string]bool) map[string]*Attr {
	attrs, blocks := b.split(file, blk.Body, nil)
	out := map[string]*Attr{}
	for _, n := range blocks {
		b.report.add(file, n.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a %s block", n.Type, blk.Type))
	}
	for _, a := range attrs {
		if !allowed[a.Name] {
			b.report.add(file, a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a %s block", a.Name, blk.Type))
			continue
		}
		out[a.Name] = a
	}
	return out
}

func (b *bundle) tgTerraform(file string, blk *Block, info *tgInfo) {
	attrs, blocks := b.split(file, blk.Body, map[string]int{
		"extra_arguments": 1, "before_hook": 1, "after_hook": 1, "error_hook": 1,
	})
	for _, n := range blocks {
		line := n.Range.Start.Line
		switch n.Type {
		case "extra_arguments":
			b.report.add(file, line, TGExtraArguments, "extra_arguments can pass flags, variable files, and environment variables to OpenTofu; remove it")
		case "before_hook", "after_hook", "error_hook":
			b.report.add(file, line, TGHook, "hooks run commands; remove the "+n.Type)
		default:
			b.report.add(file, line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in the terraform block", n.Type))
		}
	}
	for _, a := range attrs {
		switch a.Name {
		case "source":
			info.sources = append(info.sources, a)
		case "copy_terraform_lock_file":
		default:
			b.report.add(file, a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in the terraform block", a.Name))
		}
	}
}

func (b *bundle) remoteStateBlock(file string, blk *Block, info *tgInfo) {
	attrs, blocks := b.split(file, blk.Body, nil)
	for _, n := range blocks {
		b.report.add(file, n.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in remote_state", n.Type))
	}
	fields := map[string]hclsyntax.Expression{}
	lines := map[string]int{}
	for _, a := range attrs {
		fields[a.Name] = a.Expr
		lines[a.Name] = a.Range.Start.Line
	}
	b.remoteState(file, blk.Range.Start.Line, fields, lines, info)
}

func (b *bundle) remoteStateObject(file string, e hclsyntax.Expression, info *tgInfo) {
	obj, ok := e.(*hclsyntax.ObjectConsExpr)
	if !ok {
		b.report.add(file, e.Range().Start.Line, BackendNonLiteral, "remote_state must be written as an object or block so its arguments can be checked")
		return
	}
	fields := map[string]hclsyntax.Expression{}
	lines := map[string]int{}
	for _, it := range obj.Items {
		k, ok := objectKey(it)
		if !ok {
			b.report.add(file, it.KeyExpr.Range().Start.Line, BackendNonLiteral, "remote_state keys must be literal names")
			continue
		}
		fields[k] = it.ValueExpr
		lines[k] = it.KeyExpr.Range().Start.Line
	}
	b.remoteState(file, e.Range().Start.Line, fields, lines, info)
}

func (b *bundle) remoteState(file string, line int, fields map[string]hclsyntax.Expression, lines map[string]int, info *tgInfo) {
	add := b.adder(file)
	for k := range fields {
		switch k {
		case "backend", "config", "generate", "disable_init", "disable_dependency_optimization":
		case "encryption":
			add(lines[k], TFEncryption, "state encryption key providers can run commands during plan; remove encryption")
		default:
			add(lines[k], AttributeNotAllowed, fmt.Sprintf("%s is not allowed in remote_state", k))
		}
	}
	typ, ok := literalString(fields["backend"])
	if !ok {
		add(line, BackendNonLiteral, "remote_state backend must be a literal: azurerm or gcs")
		return
	}
	if _, ok := BackendAttributes[typ]; !ok {
		add(lines["backend"], BackendType, fmt.Sprintf("backend %q is not supported; use azurerm or gcs", typ))
		return
	}
	if g := fields["generate"]; g != nil {
		info.rsGenerate = append(info.rsGenerate, g)
	}
	cfg, ok := fields["config"].(*hclsyntax.ObjectConsExpr)
	if !ok {
		add(line, BackendNonLiteral, "remote_state config must be written as an object so its arguments can be checked")
		return
	}
	for _, it := range cfg.Items {
		k, ok := objectKey(it)
		l := it.KeyExpr.Range().Start.Line
		if !ok {
			add(l, BackendNonLiteral, "remote_state config keys must be literal names")
			continue
		}
		if !BackendAttributes[typ][k] && !RemoteStateExtra[typ][k] {
			add(l, BackendAttribute, fmt.Sprintf("backend argument %s is not allowed: the platform supplies credentials and endpoints; allowed arguments are %s", k, strings.Join(backendAttrList(typ), ", ")))
		}
		info.rsConfig = append(info.rsConfig, &Attr{Name: k, Expr: it.ValueExpr, Range: it.KeyExpr.Range()})
	}
}

func (b *bundle) stackStructure(f *File) *tgInfo {
	info := &tgInfo{f: f}
	attrs, blocks := b.split(f.Path, f.Body, stackLabels)
	for _, a := range attrs {
		b.report.add(f.Path, a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a stack file", a.Name))
	}
	for _, blk := range blocks {
		switch blk.Type {
		case "locals":
			la, _ := b.split(f.Path, blk.Body, nil)
			info.locals = append(info.locals, la...)
		case "unit", "stack":
			b.tgSimple(f.Path, blk, setOf("source", "path", "values", "no_dot_terragrunt_stack", "no_validation"))
			info.stackItems = append(info.stackItems, blk)
		default:
			b.report.add(f.Path, blk.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a stack file", blk.Type))
		}
	}
	return info
}

// tgContext runs every context-dependent rule for one file in one scope. It
// returns the Terragrunt files the context includes and reads, which are
// evaluated in contexts of their own.
func (b *bundle) tgContext(info *tgInfo, s *scope) (includes, reads []string) {
	f := info.f
	add := b.adder(f.Path)
	for _, c := range fileCalls(b, f) {
		reads = append(reads, b.tgCall(f.Path, c, s)...)
	}
	for _, inc := range info.includes {
		for _, target := range b.tgPath(inc.Expr, s, s.file, "include path", inc.Range.Start.Line, add) {
			if !KindOf(target).IsTerragrunt() || b.parsed[target] == nil {
				add(inc.Range.Start.Line, PathTarget, fmt.Sprintf("include path %s is not a Terragrunt configuration file (.hcl or .hcl.json) in the bundle", target))
				continue
			}
			includes = append(includes, target)
		}
	}
	for _, src := range info.sources {
		b.tgSource(f.Path, src, s, []string{s.tgDir, s.file})
	}
	for _, blk := range info.stackItems {
		attrs, _, _ := blk.Body.Split(nil)
		for _, a := range attrs {
			switch a.Name {
			case "source":
				b.tgSource(f.Path, a, s, []string{s.file})
			case "path":
				ps, ok := s.strings(a.Expr)
				for _, p := range ps {
					ok = ok && tofuPathProblem(p) == ""
				}
				if !ok {
					add(a.Range.Start.Line, TGStackPath, "a stack unit path must be a static relative path without \"..\"")
				}
			}
		}
	}
	for _, d := range info.dependencies {
		b.tgDependency(f.Path, d, s)
	}
	for _, a := range info.depPaths {
		b.tgDependencyPaths(f.Path, a, s)
	}
	for _, g := range info.generates {
		b.tgGenerate(f.Path, g, s, info.locals)
	}
	for _, g := range info.rsGenerate {
		b.rsGenerate(f.Path, g, s)
	}
	if f.Kind.IsTerragrunt() {
		b.tgDependencyOutputs(info, s)
		b.unitInputsFor(info, s)
	}
	return includes, reads
}

// tgPath evaluates a path and requires every value it can take to resolve inside
// the bundle. Relative paths resolve against base. It returns the bundle-relative
// paths that passed.
func (b *bundle) tgPath(e hclsyntax.Expression, s *scope, base, what string, line int, add func(int, string, string)) []string {
	ps, ok := s.pathStrings(e)
	if !ok {
		add(line, PathNotStatic, fmt.Sprintf("the %s must be static (literals, locals, and path functions) so the check can see what it reads", what))
		return nil
	}
	var out []string
	for _, p := range ps {
		if rel, ok := b.resolvePath(p, base, what, line, add); ok {
			out = append(out, rel)
		}
	}
	return out
}

func (b *bundle) resolvePath(p, base, what string, line int, add func(int, string, string)) (string, bool) {
	if strings.Contains(p, "\\") {
		add(line, PathOutsideBundle, fmt.Sprintf("the %s %q contains a backslash; use forward slashes", what, p))
		return "", false
	}
	if !path.IsAbs(p) {
		p = path.Join(base, p)
	}
	rel, ok := b.rel(p)
	if !ok {
		add(line, PathOutsideBundle, fmt.Sprintf("the %s points outside the bundle; use a path inside the repository", what))
		return "", false
	}
	for _, seg := range strings.Split(rel, "/") {
		if _, tool := ToolDir(seg); tool {
			add(line, PathOutsideBundle, fmt.Sprintf("the %s reads %s, a tool directory where tools keep backend settings and credentials", what, seg))
			return "", false
		}
	}
	return rel, true
}

// tgCall checks one function call. It returns the files a read_terragrunt_config
// call reads.
func (b *bundle) tgCall(file string, c *hclsyntax.FunctionCallExpr, s *scope) (reads []string) {
	line := c.NameRange.Start.Line
	add := b.adder(file)
	name := c.Name
	arg := func(i int) hclsyntax.Expression {
		if i < len(c.Args) {
			return c.Args[i]
		}
		return nil
	}
	switch {
	case strings.Contains(name, "::"):
		add(line, ProviderFunction, fmt.Sprintf("namespaced function %s is not allowed", name))
	case name == "run_cmd":
		add(line, TGRunCmd, "run_cmd runs a command; remove it and pass the value as a literal or input")
	case name == "sops_decrypt_file":
		add(line, TGSops, "sops_decrypt_file decrypts secrets with the runner's keys; remove it and use a third-party credential mapping")
	case tgCloudFuncs[name]:
		add(line, TGCloudCall, fmt.Sprintf("%s calls a cloud API with the runner's credentials; remove it", name))
	case name == "get_env":
		envs, ok := s.strings(arg(0))
		if !ok {
			add(line, TGGetEnv, "get_env needs a literal variable name")
		}
		for _, env := range envs {
			if !b.envAllowed[env] {
				add(line, TGGetEnv, fmt.Sprintf("get_env(%q) reads an environment variable that is not on the allowlist; use a literal or an input instead", env))
			}
		}
	case name == "nonsensitive":
		add(line, TFNonsensitive, "nonsensitive() reveals secret values; remove it")
	case fileFuncs[name]:
		if arg(0) == nil {
			add(line, PathNotStatic, name+"() needs a path")
			return nil
		}
		for _, rel := range b.tgPath(arg(0), s, s.file, "path given to "+name+"()", line, add) {
			if name == "templatefile" {
				b.checkTemplate(rel, nil, true, line, add)
			}
		}
		if name == "fileset" && arg(1) != nil {
			pats, ok := s.strings(arg(1))
			for _, pat := range pats {
				ok = ok && tofuPathProblem(pat) == ""
			}
			if !ok {
				add(line, PathParent, "the fileset() pattern must be static, relative, and free of \"..\"")
			}
		}
	case tgReadFuncs[name] != nil:
		if arg(0) == nil {
			add(line, PathNotStatic, name+"() needs a path")
			return nil
		}
		for _, rel := range b.tgPath(arg(0), s, s.file, "path given to "+name+"()", line, add) {
			if !tgReadFuncs[name](KindOf(rel)) || b.parsed[rel] == nil {
				add(line, PathTarget, fmt.Sprintf("%s() may only read a checked file of the matching kind in the bundle, not %s", name, rel))
				continue
			}
			if name == "read_terragrunt_config" {
				reads = append(reads, rel)
			}
		}
	case deniedFuncs[name] != "":
		add(line, FunctionNotAllowed, fmt.Sprintf("%s() is not allowed: %s", name, deniedFuncs[name]))
	case name == "find_in_parent_folders":
		b.tgFindInParents(c, s, line, add)
	case tgFuncs[name] || tofuFuncs[name]:
	default:
		add(line, FunctionNotAllowed, fmt.Sprintf("function %s() is not on the allowlist", name))
	}
	return reads
}

// tgFindInParents refuses a find_in_parent_folders call whose search does not
// end at a file in the bundle, wherever the call is written and whatever uses its
// value. The value of such a call is unknown as well (eval.go), so a rule that
// needs it refuses on its own; this finding says why. A name the check cannot
// compute is left to those rules.
func (b *bundle) tgFindInParents(c *hclsyntax.FunctionCallExpr, s *scope, line int, add func(int, string, string)) {
	names := []string{""}
	if len(c.Args) > 0 {
		var ok bool
		if names, ok = s.strings(c.Args[0]); !ok {
			return
		}
	}
	for _, name := range names {
		shown := "find_in_parent_folders()"
		if len(c.Args) > 0 {
			shown = fmt.Sprintf("find_in_parent_folders(%q)", name)
		}
		switch _, res := s.searchParents(name); res {
		case findFile:
		case findMiss:
			add(line, PathOutsideBundle, shown+" finds no such file above the unit inside the bundle, so Terragrunt goes on searching the directories above the bundle, and only then uses a fallback; name a file that is in the repository above the unit")
		case findDir:
			add(line, PathTarget, shown+" finds a directory of that name before any file; name a file")
		case findAmbiguous:
			add(line, PathTarget, shown+" finds both terragrunt.hcl and terragrunt.hcl.json in one directory; name the file to find")
		case findToolDir:
			add(line, PathOutsideBundle, shown+" searches a tool directory, where tools keep backend settings and credentials; name a file that is in the repository")
		}
	}
}

// tgSource checks terraform.source and stack sources. A local source must stay in
// the bundle from every directory Terragrunt might resolve it against.
func (b *bundle) tgSource(file string, a *Attr, s *scope, bases []string) {
	line := a.Range.Start.Line
	add := b.adder(file)
	srcs, ok := s.pathStrings(a.Expr)
	if !ok {
		add(line, PathNotStatic, "the source must be static (literals, locals, and path functions) so the check can see where code comes from")
		return
	}
	for _, src := range srcs {
		b.tgSourceValue(src, bases, line, add)
	}
}

func (b *bundle) tgSourceValue(src string, bases []string, line int, add func(int, string, string)) {
	kind := classifyTGSource(src)
	if kind == sourceRemote {
		b.checkSource(src, kind, ".", false, line, add)
		return
	}
	basePart, sub := splitSubdir(src)
	for _, dir := range bases {
		p := basePart
		if !path.IsAbs(p) {
			p = path.Join(dir, p)
		}
		_, inside := b.rel(p)
		if inside && sub != "" {
			_, inside = b.rel(path.Join(p, sub))
			inside = inside && !strings.Contains("/"+sub+"/", "/../")
		}
		if !inside {
			add(line, PathOutsideBundle, fmt.Sprintf("module source %q points outside the bundle; use a path inside the repository", src))
			return
		}
	}
}

func (b *bundle) tgDependencyPaths(file string, a *Attr, s *scope) {
	add := b.adder(file)
	vs, ok := s.evalAll(a.Expr)
	if !ok {
		add(a.Range.Start.Line, PathNotStatic, "dependencies paths must be a static list")
		return
	}
	for _, v := range vs {
		v, _ = v.UnmarkDeep()
		if v.IsNull() || !v.CanIterateElements() {
			add(a.Range.Start.Line, PathNotStatic, "dependencies paths must be a static list")
			continue
		}
		for it := v.ElementIterator(); it.Next(); {
			_, e := it.Element()
			if e.IsNull() || e.Type() != cty.String {
				add(a.Range.Start.Line, PathNotStatic, "dependencies paths must be strings")
				continue
			}
			p := e.AsString()
			if !path.IsAbs(p) {
				p = path.Join(s.tgDir, p)
			}
			if _, ok := b.rel(p); !ok {
				add(a.Range.Start.Line, PathOutsideBundle, "a dependencies path points outside the bundle")
			}
		}
	}
}

var ifExists = setOf("overwrite", "overwrite_terragrunt", "skip", "error")
var ifDisabled = setOf("remove", "remove_terragrunt", "skip")
var commentPrefixes = setOf("# ", "#", "// ", "//")

// generatedName checks the file name a generate block writes: a plain .tf file in
// the unit, not an override file.
func generatedName(p string) string {
	switch {
	case p == "" || strings.ContainsAny(p, "/\\") || p == "." || p == "..":
		return "must be a plain file name in the unit's directory"
	case !strings.HasSuffix(p, ".tf"):
		return "must end in .tf"
	}
	if rule, _ := CheckPath(p, false); rule != "" {
		return "is a denied file name (" + rule + ")"
	}
	return ""
}

// tgGenerate checks a generate block: its name, its options, and the OpenTofu code
// it writes, which is computed statically and checked like any other file.
//
// Everything is checked whatever disable says. A disable the check can evaluate
// could still differ from the real one, and checking a disabled block costs
// nothing but a finding on code that would not have run. A block that writes a
// backend must also write the same one for every command (volatile.go).
func (b *bundle) tgGenerate(file string, g *Block, s *scope, locals []*Attr) {
	add := b.adder(file)
	line := g.Range.Start.Line
	label := ""
	if len(g.Labels) > 0 {
		label = g.Labels[0]
	}
	attrs, _, _ := g.Body.Split(nil)
	by := map[string]*Attr{}
	for _, a := range attrs {
		by[a.Name] = a
	}
	for _, name := range []string{"comment_prefix", "if_disabled", "if_exists"} {
		allowed := map[string]map[string]bool{"if_exists": ifExists, "if_disabled": ifDisabled, "comment_prefix": commentPrefixes}[name]
		if a := by[name]; a != nil {
			vs, ok := s.strings(a.Expr)
			for _, v := range vs {
				ok = ok && allowed[v]
			}
			if !ok {
				add(a.Range.Start.Line, TGGenerate, fmt.Sprintf("generate %q: %s must be one of %s", label, name, strings.Join(sortedKeys(allowed), ", ")))
			}
		}
	}
	name := label + ".tf"
	if pa := by["path"]; pa == nil {
		add(line, TGGenerate, fmt.Sprintf("generate %q needs a path", label))
	} else if names, ok := s.strings(pa.Expr); !ok {
		add(pa.Range.Start.Line, TGGenerate, fmt.Sprintf("generate %q: path must be static", label))
	} else {
		for i, n := range names {
			if p := generatedName(n); p != "" {
				add(pa.Range.Start.Line, TGGenerate, fmt.Sprintf("generate %q: path %q %s", label, n, p))
			} else if i == 0 {
				name = n
			}
		}
	}
	ca := by["contents"]
	if ca == nil {
		add(line, TGGenerate, fmt.Sprintf("generate %q needs contents", label))
		return
	}
	contents, ok := s.pathStrings(ca.Expr)
	if !ok {
		add(ca.Range.Start.Line, TGGenerate, fmt.Sprintf("generate %q: contents must be computable from literals, static locals, files in the bundle, and path functions, so the code it writes can be checked", label))
		return
	}
	for _, c := range contents {
		b.checkGenerated(label, name, c, line, ca.Range.Start.Line, s, add)
	}
	b.checkGeneratedBackend(label, line, by, contents, locals, add)
}

// checkGenerated checks the OpenTofu code one generate block writes.
func (b *bundle) checkGenerated(label, name, contents string, line, contentsLine int, s *scope, add func(int, string, string)) {
	unitDir, _ := b.rel(s.tgDir)
	virtual := path.Join(unitDir, name)
	hf, diags := hclsyntax.ParseConfig([]byte(contents), virtual, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		add(contentsLine, TGGenerate, fmt.Sprintf("generate %q writes %s, which does not parse as OpenTofu configuration: %s", label, name, firstLine(diags.Error())))
		return
	}
	body, ok := hf.Body.(*hclsyntax.Body)
	if !ok {
		return
	}
	gf := &File{Path: virtual, Kind: KindTofu, Src: []byte(contents), Body: &Body{native: body, file: virtual, Range: body.SrcRange}}
	// The generated file belongs to the unit's module, but literals in it that
	// hold the virtual root came from path functions and keep their mark.
	mod := *b.moduleFor(unitDir)
	gs := &scope{b: b, tofu: true}
	if mod.scope != nil {
		c := *mod.scope
		gs = &c
	}
	gs.rootText = true
	mod.scope = gs
	t := &tofuCheck{b: b, file: virtual, mod: &mod}
	t.add = func(l int, rule, msg string) {
		add(line, rule, fmt.Sprintf("generate %q writes %s; line %d of that file: %s", label, name, l, msg))
	}
	t.check(gf)
	b.generated = append(b.generated, shapeGenerated{dir: unitDir, f: gf, add: t.add})
}

// rsGenerate checks remote_state's generate = { path, if_exists }.
func (b *bundle) rsGenerate(file string, e hclsyntax.Expression, s *scope) {
	add := b.adder(file)
	line := e.Range().Start.Line
	vs, ok := s.values(e)
	if !ok {
		add(line, TGGenerate, "remote_state generate must be a static object with path and if_exists")
		return
	}
	for _, v := range vs {
		if v.IsNull() || !v.Type().IsObjectType() && !v.Type().IsMapType() {
			add(line, TGGenerate, "remote_state generate must be a static object with path and if_exists")
			continue
		}
		for it := v.ElementIterator(); it.Next(); {
			k, val := it.Element()
			key := k.AsString()
			if val.IsNull() || val.Type() != cty.String {
				add(line, TGGenerate, fmt.Sprintf("remote_state generate %s must be a string", key))
				continue
			}
			switch key {
			case "path":
				if p := generatedName(val.AsString()); p != "" {
					add(line, TGGenerate, fmt.Sprintf("remote_state generate path %q %s", val.AsString(), p))
				}
			case "if_exists":
				if !ifExists[val.AsString()] {
					add(line, TGGenerate, "remote_state generate if_exists must be one of "+strings.Join(sortedKeys(ifExists), ", "))
				}
			default:
				add(line, TGGenerate, fmt.Sprintf("%s is not allowed in remote_state generate", key))
			}
		}
	}
}
