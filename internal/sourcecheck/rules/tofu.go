package rules

import (
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// module is one directory of OpenTofu files.
type module struct {
	dir       string
	providers map[string]string // local name -> normalized source address
	locals    []*Attr
	scope     *scope
}

var tofuTopLabels = map[string]int{
	"terraform": 0, "provider": 1, "variable": 1, "output": 1, "locals": 0, "module": 1,
	"resource": 2, "data": 2, "ephemeral": 2, "check": 1, "import": 0, "moved": 0, "removed": 0,
}

var terraformLabels = map[string]int{
	"required_providers": 0, "backend": 1, "cloud": 0, "encryption": 0, "provider_meta": 1,
}

// resourceLabels are the meta-blocks OpenTofu recognizes inside resource and data
// bodies; in JSON every other name is treated as an argument and still walked.
var resourceLabels = map[string]int{"lifecycle": 0, "provisioner": 1, "connection": 0, "dynamic": 1}

func (b *bundle) moduleFor(dir string) *module {
	m, ok := b.modules[dir]
	if !ok {
		m = &module{dir: dir, providers: map[string]string{}}
		b.modules[dir] = m
	}
	return m
}

// collectModules gathers each module's provider requirements and locals, which
// rules in any of its files need.
func (b *bundle) collectModules() {
	for _, rel := range b.sortedParsed() {
		f := b.parsed[rel]
		if !f.Kind.IsTofu() {
			continue
		}
		b.collectInto(b.moduleFor(path.Dir(rel)), f.Body)
	}
	for _, m := range b.modules {
		m.scope = (&scope{b: b, tofu: true}).withLocals(m.locals)
	}
}

func (b *bundle) collectInto(m *module, body *Body) {
	attrs, blocks, _ := body.Split(tofuTopLabels)
	_ = attrs
	for _, blk := range blocks {
		switch blk.Type {
		case "locals":
			la, _, _ := blk.Body.Split(nil)
			m.locals = append(m.locals, la...)
		case "terraform":
			_, tb, _ := blk.Body.Split(terraformLabels)
			for _, rp := range tb {
				if rp.Type != "required_providers" {
					continue
				}
				pa, _, _ := rp.Body.Split(nil)
				for _, a := range pa {
					m.providers[a.Name] = requiredSource(a.Name, a.Expr)
				}
			}
		}
	}
}

// requiredSource returns the normalized source of a required_providers entry, or ""
// when it is not a literal.
func requiredSource(name string, e hclsyntax.Expression) string {
	if _, ok := literalString(e); ok {
		// Legacy form: name = "version constraint".
		n, _ := NormalizeProvider(name)
		return n
	}
	obj, ok := e.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return ""
	}
	for _, it := range obj.Items {
		if k, ok := objectKey(it); ok && k == "source" {
			s, ok := literalString(it.ValueExpr)
			if !ok {
				return ""
			}
			n, err := NormalizeProvider(s)
			if err != nil {
				return ""
			}
			return n
		}
	}
	n, _ := NormalizeProvider(name)
	return n
}

// tofuCheck checks one OpenTofu file, or text a Terragrunt generate block writes.
type tofuCheck struct {
	b    *bundle
	file string
	mod  *module
	add  func(line int, rule, msg string)
}

func (b *bundle) checkTofuFile(f *File) {
	t := &tofuCheck{b: b, file: f.Path, mod: b.moduleFor(path.Dir(f.Path))}
	t.add = func(line int, rule, msg string) { b.report.add(f.Path, line, rule, msg) }
	t.check(f)
}

func (t *tofuCheck) check(f *File) {
	skip := t.top(f.Body)
	t.calls(f, skip)
	t.unmarkedReads(f)
}

// calls checks every function call anywhere in the file. It walks the whole syntax
// tree rather than only the blocks the structural rules visit, so no call escapes.
func (t *tofuCheck) calls(f *File, skip []hcl.Range) {
	for _, c := range fileCalls(t.b, f) {
		if within(c.Range(), skip) {
			continue
		}
		t.call(c)
	}
}

// fileCalls returns every function call in a file.
func fileCalls(b *bundle, f *File) []*hclsyntax.FunctionCallExpr {
	var out []*hclsyntax.FunctionCallExpr
	collect := func(n hclsyntax.Node) hcl.Diagnostics {
		if c, ok := n.(*hclsyntax.FunctionCallExpr); ok {
			out = append(out, c)
		}
		return nil
	}
	if f.Body.native != nil {
		_ = hclsyntax.VisitAll(f.Body.native, collect)
		return out
	}
	e, err := jsonExpr(f.Path, f.Body.json)
	if err != nil {
		b.report.add(f.Path, 0, FileParse, "a string could not be parsed as a template: "+firstLine(err.Error()))
		return nil
	}
	_ = hclsyntax.VisitAll(e, collect)
	return out
}

func within(r hcl.Range, outer []hcl.Range) bool {
	for _, o := range outer {
		if r.Filename == o.Filename && r.Start.Byte >= o.Start.Byte && r.End.Byte <= o.End.Byte {
			return true
		}
	}
	return false
}

// top checks the top-level structure and returns the ranges of type expressions,
// whose list(...) and object(...) are type constructors, not function calls.
func (t *tofuCheck) top(body *Body) (typeExprs []hcl.Range) {
	attrs, blocks := t.b.split(t.file, body, tofuTopLabels)
	for _, a := range attrs {
		t.add(a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not a valid top-level argument; remove it", a.Name))
	}
	for _, blk := range blocks {
		line := blk.Range.Start.Line
		switch blk.Type {
		case "terraform":
			t.terraform(blk)
		case "provider":
			t.provider(blk)
		case "variable":
			typeExprs = append(typeExprs, t.variable(blk)...)
		case "output":
			t.simple(blk, setOf("value", "description", "sensitive", "ephemeral", "depends_on", "deprecated"),
				map[string]map[string]bool{"precondition": conditionAttrs})
		case "locals":
			t.simple(blk, nil, nil)
		case "module":
			t.module(blk)
		case "resource", "data":
			t.resource(blk)
		case "ephemeral":
			t.add(line, TFEphemeral, "ephemeral resources run during plan and are not supported; use a data source")
		case "check":
			t.check_(blk)
		case "import":
			t.simple(blk, setOf("to", "id", "identity", "for_each", "provider"), nil)
		case "moved":
			t.simple(blk, setOf("from", "to"), nil)
		case "removed":
			t.removed(blk)
		default:
			t.add(line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed", blk.Type))
		}
	}
	return typeExprs
}

var conditionAttrs = setOf("condition", "error_message")

// simple checks a block against an allowlist of arguments (nil allows any) and of
// nested blocks with their own argument allowlists.
func (t *tofuCheck) simple(blk *Block, allowed map[string]bool, nested map[string]map[string]bool) {
	labels := map[string]int{}
	for k := range nested {
		labels[k] = 0
	}
	attrs, blocks := t.b.split(t.file, blk.Body, labels)
	for _, a := range attrs {
		if allowed != nil && !allowed[a.Name] {
			t.add(a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a %s block", a.Name, blk.Type))
		}
	}
	for _, n := range blocks {
		na, ok := nested[n.Type]
		if !ok {
			t.add(n.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a %s block", n.Type, blk.Type))
			continue
		}
		t.simple(n, na, nil)
	}
}

func (t *tofuCheck) variable(blk *Block) []hcl.Range {
	var types []hcl.Range
	attrs, _ := t.b.split(t.file, blk.Body, map[string]int{"validation": 0})
	for _, a := range attrs {
		if a.Name == "type" {
			types = append(types, a.Expr.Range())
		}
	}
	t.simple(blk, setOf("type", "default", "description", "sensitive", "nullable", "ephemeral", "deprecated"),
		map[string]map[string]bool{"validation": conditionAttrs})
	return types
}

func (t *tofuCheck) terraform(blk *Block) {
	attrs, blocks := t.b.split(t.file, blk.Body, terraformLabels)
	for _, a := range attrs {
		if a.Name != "required_version" {
			t.add(a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in the terraform block", a.Name))
		}
	}
	for _, n := range blocks {
		line := n.Range.Start.Line
		switch n.Type {
		case "required_providers":
			t.requiredProviders(n)
		case "backend":
			typ := ""
			if len(n.Labels) == 1 {
				typ = n.Labels[0]
			}
			na, nb := t.b.split(t.file, n.Body, nil)
			checkBackend(typ, line, na, nb, true, t.add)
		case "cloud":
			t.add(line, BackendType, "the cloud block sends state to a remote service; use an azurerm or gcs backend")
		case "encryption":
			t.add(line, TFEncryption, "state encryption key providers can run commands during plan; remove the encryption block")
		default:
			t.add(line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in the terraform block", n.Type))
		}
	}
}

func (t *tofuCheck) requiredProviders(blk *Block) {
	attrs, blocks := t.b.split(t.file, blk.Body, nil)
	for _, n := range blocks {
		t.add(n.Range.Start.Line, BlockNotAllowed, "required_providers takes name = { source, version } entries only")
	}
	for _, a := range attrs {
		src := requiredSource(a.Name, a.Expr)
		if src == "" {
			t.add(a.Range.Start.Line, ProviderNotApproved, fmt.Sprintf("the source of provider %s must be a literal provider address", a.Name))
			continue
		}
		if obj, ok := a.Expr.(*hclsyntax.ObjectConsExpr); ok {
			for _, it := range obj.Items {
				k, _ := objectKey(it)
				switch k {
				case "source", "version", "configuration_aliases":
				default:
					t.add(a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%q is not allowed in the required_providers entry for %s", k, a.Name))
				}
			}
		}
		if !t.b.approvedProviders[src] {
			t.add(a.Range.Start.Line, ProviderNotApproved, fmt.Sprintf("provider %s (%s) is not in the approved catalog; use an approved provider or ask an admin to add it", a.Name, src))
		}
	}
}

// providerSource resolves a provider local name in this module.
func (t *tofuCheck) providerSource(local string) string {
	if local == "terraform" {
		return builtinProvider
	}
	if s, ok := t.mod.providers[local]; ok {
		return s
	}
	n, _ := NormalizeProvider(local)
	return n
}

func (t *tofuCheck) requireProvider(local string, line int) {
	src := t.providerSource(local)
	if src == "" || !t.b.approvedProviders[src] {
		t.add(line, ProviderNotApproved, fmt.Sprintf("provider %s (%s) is not in the approved catalog; use an approved provider or ask an admin to add it", local, src))
	}
}

func (t *tofuCheck) provider(blk *Block) {
	line := blk.Range.Start.Line
	if len(blk.Labels) != 1 {
		t.add(line, BlockNotAllowed, "a provider block needs exactly one label")
		return
	}
	local := blk.Labels[0]
	t.requireProvider(local, line)
	src := t.providerSource(local)
	typ := src[strings.LastIndex(src, "/")+1:]
	allowed := providerArgs[typ]
	if allowed == nil {
		allowed = setOf("alias")
	}
	labels := map[string]int{"dynamic": 1}
	for k := range providerBlocks {
		labels[k] = 0
	}
	attrs, blocks := t.b.split(t.file, blk.Body, labels)
	for _, a := range attrs {
		if !allowed[a.Name] || providerBlocks[a.Name] && !blk.Body.IsJSON() {
			t.add(a.Range.Start.Line, TFProviderConfig, fmt.Sprintf("provider argument %s is not allowed: the platform supplies credentials, identities, and endpoints; remove it", a.Name))
		}
	}
	for _, n := range blocks {
		name := n.Type
		if name == "dynamic" && len(n.Labels) == 1 {
			name = n.Labels[0]
		}
		if !allowed[name] || !providerBlocks[name] {
			t.add(n.Range.Start.Line, TFProviderConfig, fmt.Sprintf("provider block %s is not allowed: the platform supplies credentials, identities, and endpoints; remove it", name))
		}
	}
}

func (t *tofuCheck) module(blk *Block) {
	attrs, blocks := t.b.split(t.file, blk.Body, nil)
	for _, n := range blocks {
		t.add(n.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a module call", n.Type))
	}
	for _, a := range attrs {
		if a.Name != "source" {
			continue
		}
		src, ok := literalString(a.Expr)
		if !ok {
			t.add(a.Range.Start.Line, TFModuleSource, "a module source must be a literal string; variables and locals cannot choose where code comes from")
			continue
		}
		t.b.checkSource(src, classifyTofuSource(src), t.mod.dir, true, a.Range.Start.Line, t.add)
	}
}

// checkSource checks a module or Terragrunt source. Local sources must stay in the
// bundle; remote sources must match the module source allowlist.
func (b *bundle) checkSource(src string, kind sourceKind, baseDir string, tofuRegistry bool, line int, add func(int, string, string)) {
	if kind == sourceLocal {
		base, sub := splitSubdir(src)
		p := base
		if !path.IsAbs(p) {
			p = path.Join(b.virt(baseDir), p)
		}
		root, ok := b.rel(p)
		if !ok {
			add(line, PathOutsideBundle, fmt.Sprintf("module source %q points outside the bundle; use a path inside the repository", src))
			return
		}
		if sub != "" {
			if _, ok := b.rel(path.Join(b.virt(root), sub)); !ok || strings.Contains("/"+sub+"/", "/../") {
				add(line, PathOutsideBundle, fmt.Sprintf("module source %q points outside the bundle; use a path inside the repository", src))
			}
		}
		return
	}
	canon, err := canonicalRemote(src, tofuRegistry)
	if err != nil {
		add(line, ModuleSource, fmt.Sprintf("module source %q is not allowed: %v", src, err))
		return
	}
	if !sourceAllowed(canon, b.in.Catalog.ModuleSources) {
		add(line, ModuleSource, fmt.Sprintf("module source %q (%s) is not on the module source allowlist; use a module in the repository or an approved source", src, canon))
	}
}

// checkBackend checks a backend's type and arguments. literal requires every
// argument to be a constant, as in OpenTofu files, where early evaluation would
// otherwise let variables choose the state location.
func checkBackend(typ string, line int, attrs []*Attr, blocks []*Block, literal bool, add func(int, string, string)) {
	allowed, ok := BackendAttributes[typ]
	if !ok {
		add(line, BackendType, fmt.Sprintf("backend %q is not supported; use azurerm or gcs", typ))
		return
	}
	for _, n := range blocks {
		add(n.Range.Start.Line, BackendAttribute, fmt.Sprintf("a %s block is not allowed in the %s backend", n.Type, typ))
	}
	for _, a := range attrs {
		if !allowed[a.Name] {
			add(a.Range.Start.Line, BackendAttribute, fmt.Sprintf("backend argument %s is not allowed: the platform supplies credentials and endpoints; allowed arguments are %s", a.Name, strings.Join(backendAttrList(typ), ", ")))
			continue
		}
		if literal && !isLiteral(a.Expr) {
			add(a.Range.Start.Line, BackendNonLiteral, fmt.Sprintf("backend argument %s must be a literal value; variables, locals, and functions cannot choose the state location", a.Name))
		}
	}
}

func (t *tofuCheck) resource(blk *Block) {
	line := blk.Range.Start.Line
	if len(blk.Labels) != 2 {
		t.add(line, BlockNotAllowed, fmt.Sprintf("a %s block needs a type and a name", blk.Type))
		return
	}
	typ := blk.Labels[0]
	attrs, _ := t.b.split(t.file, blk.Body, resourceLabels)
	local := typ
	if i := strings.IndexByte(typ, '_'); i > 0 {
		local = typ[:i]
	}
	for _, a := range attrs {
		if a.Name == "provider" {
			if p := providerRef(a.Expr); p != "" {
				local = p
			}
		}
	}
	t.requireProvider(local, line)
	if blk.Type == "data" {
		t.dataRules(typ, line, attrs)
	} else if typ == "terraform_remote_state" {
		t.add(line, TFRemoteState, "terraform_remote_state reads another configuration's state; pass values in with variables or a dependency instead")
	}
	t.resourceBody(blk.Type, blk.Body)
}

// providerRef returns the local name in a provider meta-argument.
func providerRef(e hclsyntax.Expression) string {
	if tr, diags := hcl.AbsTraversalForExpr(e); !diags.HasErrors() {
		return tr.RootName()
	}
	if s, ok := literalString(e); ok {
		return strings.SplitN(s, ".", 2)[0]
	}
	return ""
}

// resourceBody checks meta-blocks at any depth: provisioners and connections are
// denied, lifecycle is allowlisted, and dynamic blocks are checked as the block type
// they generate.
func (t *tofuCheck) resourceBody(kind string, body *Body) {
	_, blocks := t.b.split(t.file, body, resourceLabels)
	for _, n := range blocks {
		t.metaBlock(kind, n.Type, n)
	}
}

func (t *tofuCheck) metaBlock(kind, typ string, n *Block) {
	line := n.Range.Start.Line
	switch typ {
	case "provisioner", "connection":
		t.add(line, TFProvisioner, "provisioners run commands; remove the "+typ+" block")
	case "lifecycle":
		t.simple(n, setOf("create_before_destroy", "prevent_destroy", "ignore_changes", "replace_triggered_by", "enabled"),
			map[string]map[string]bool{"precondition": conditionAttrs, "postcondition": conditionAttrs})
	case "dynamic":
		if len(n.Labels) != 1 {
			t.add(line, BlockNotAllowed, "a dynamic block needs exactly one label")
			return
		}
		attrs, blocks := t.b.split(t.file, n.Body, map[string]int{"content": 0})
		for _, a := range attrs {
			switch a.Name {
			case "for_each", "iterator", "labels":
			default:
				t.add(a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a dynamic block", a.Name))
			}
		}
		for _, c := range blocks {
			if c.Type != "content" {
				t.add(c.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a dynamic block", c.Type))
				continue
			}
			t.metaBlock(kind, n.Labels[0], c)
		}
	default:
		t.resourceBody(kind, n.Body)
	}
}

func (t *tofuCheck) dataRules(typ string, line int, attrs []*Attr) {
	byName := map[string]*Attr{}
	for _, a := range attrs {
		byName[a.Name] = a
	}
	if reason, ok := contentDataSources[typ]; ok && !t.b.dataAllowed[typ] {
		t.add(line, TFDataContent, fmt.Sprintf("data %q %s, which would put it in plan output that redaction cannot recognize; remove it, or ask an admin to add the type to the catalog's data_source_allowlist", typ, reason))
	}
	switch typ {
	case "external":
		t.add(line, TFDataExternal, `data "external" runs a program; remove it`)
	case "local_command":
		// hashicorp/local 2.6.0 and later: reading it runs command, with the
		// environment of the OpenTofu process. Nothing in the catalog allows it:
		// approving the provider approves what its other types do.
		t.add(line, TFDataLocalCommand, `data "local_command" runs a program; remove it`)
	case "terraform_remote_state":
		t.add(line, TFRemoteState, "terraform_remote_state reads another configuration's state; pass values in with variables or a dependency instead")
	case "null_data_source":
		// Not even an adopter's allowlist allows it: it is nonsensitive() by
		// another name (unmarked.go).
		t.add(line, TFUnmarkedCopy, `data "null_data_source" copies its inputs to its outputs without their sensitivity, so code could show a secret through it; it is deprecated: use locals instead`)
	case "http":
		t.dataHTTP(line, byName["url"])
	case "local_file", "local_sensitive_file":
		t.tofuPaths(byName["filename"], "filename", line)
	case "archive_file":
		for _, k := range []string{"source_file", "source_dir", "output_path"} {
			if a := byName[k]; a != nil {
				t.tofuPaths(a, k, line)
			}
		}
	case "tls_certificate":
		if a := byName["url"]; a != nil {
			t.add(a.Range.Start.Line, TFDataURL, "tls_certificate with url connects to a remote host; pass the certificate with content instead")
		}
	}
}

func (t *tofuCheck) dataHTTP(line int, a *Attr) {
	if a == nil {
		t.add(line, TFDataHTTP, `data "http" needs a url`)
		return
	}
	urls, ok := t.mod.scope.strings(a.Expr)
	if !ok {
		t.add(a.Range.Start.Line, TFDataHTTP, `the url of data "http" must be static so its host can be checked`)
		return
	}
	for _, s := range urls {
		t.dataHTTPURL(a, s)
	}
}

func (t *tofuCheck) dataHTTPURL(a *Attr, s string) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		t.add(a.Range.Start.Line, TFDataHTTP, `the url of data "http" must be an https URL without credentials`)
		return
	}
	host := strings.ToLower(u.Host)
	for _, h := range t.b.in.Catalog.DataHTTPHosts {
		if strings.EqualFold(h, host) || strings.EqualFold(h, u.Hostname()) && u.Port() == "" {
			return
		}
	}
	t.add(a.Range.Start.Line, TFDataHTTP, fmt.Sprintf(`data "http" host %s is not on the allowlist; remove the data source or ask an admin to allow the host`, host))
}

func (t *tofuCheck) check_(blk *Block) {
	attrs, blocks := t.b.split(t.file, blk.Body, map[string]int{"data": 2, "assert": 0})
	for _, a := range attrs {
		t.add(a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a check block", a.Name))
	}
	for _, n := range blocks {
		switch n.Type {
		case "data":
			t.resource(n)
		case "assert":
			t.simple(n, conditionAttrs, nil)
		default:
			t.add(n.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a check block", n.Type))
		}
	}
}

func (t *tofuCheck) removed(blk *Block) {
	attrs, blocks := t.b.split(t.file, blk.Body, resourceLabels)
	for _, a := range attrs {
		if a.Name != "from" {
			t.add(a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a removed block", a.Name))
		}
	}
	for _, n := range blocks {
		switch n.Type {
		case "lifecycle":
			t.simple(n, setOf("destroy"), nil)
		case "provisioner", "connection":
			t.add(n.Range.Start.Line, TFProvisioner, "provisioners run commands; remove the "+n.Type+" block")
		default:
			t.add(n.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a removed block", n.Type))
		}
	}
}

// call checks one function call in OpenTofu code.
func (t *tofuCheck) call(c *hclsyntax.FunctionCallExpr) {
	line := c.NameRange.Start.Line
	name := strings.TrimPrefix(c.Name, "core::")
	switch {
	case strings.Contains(name, "::"):
		t.add(line, ProviderFunction, fmt.Sprintf("provider-defined function %s is not allowed; use built-in functions", c.Name))
	case name == "nonsensitive":
		t.add(line, TFNonsensitive, "nonsensitive() reveals secret values in plan output; remove it")
	case fileFuncs[name]:
		var arg *Attr
		if len(c.Args) > 0 {
			arg = &Attr{Name: name, Expr: c.Args[0], Range: c.Args[0].Range()}
		}
		for _, p := range t.tofuPaths(arg, name+"()", line) {
			if name == "templatefile" {
				t.b.checkTemplate(path.Join(t.mod.dir, p), t.mod, false, line, t.add)
			}
		}
		if name == "fileset" && len(c.Args) > 1 {
			pats, ok := t.mod.scope.strings(c.Args[1])
			for _, pat := range pats {
				ok = ok && tofuPathProblem(pat) == ""
			}
			if !ok {
				t.add(line, PathParent, "the fileset() pattern must be static, relative, and free of \"..\"")
			}
		}
	case deniedFuncs[name] != "":
		t.add(line, FunctionNotAllowed, fmt.Sprintf("%s() is not allowed: %s", name, deniedFuncs[name]))
	case !tofuFuncs[name]:
		t.add(line, FunctionNotAllowed, fmt.Sprintf("function %s() is not on the allowlist; use a built-in pure function", c.Name))
	}
}

// tofuPaths checks a path that OpenTofu reads: every value it can take must be
// static, relative to the module, and free of "..". It returns the values that
// are acceptable.
func (t *tofuCheck) tofuPaths(a *Attr, what string, line int) []string {
	if a == nil {
		t.add(line, PathNotStatic, fmt.Sprintf("%s needs a path", what))
		return nil
	}
	ps, ok := t.mod.scope.pathStrings(a.Expr)
	if !ok {
		t.add(a.Range.Start.Line, PathNotStatic, fmt.Sprintf("the path given to %s must be static (literals, path.module, and static locals) so the check can see what it reads", what))
		return nil
	}
	var out []string
	for _, p := range ps {
		if bad := tofuPathProblem(p); bad != "" {
			t.add(a.Range.Start.Line, PathParent, fmt.Sprintf("the path %q given to %s %s; use a path inside the module", p, what, bad))
			continue
		}
		out = append(out, path.Clean(p))
	}
	return out
}

func tofuPathProblem(p string) string {
	switch {
	case p == "":
		return "is empty"
	case strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.Contains(p, "\\") || strings.Contains(p, ":"):
		return "is absolute or machine-specific"
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return `uses ".."`
		}
		if _, tool := ToolDir(seg); tool {
			return "reads a tool directory, where tools keep backend settings and credentials"
		}
	}
	return ""
}

// checkTemplate checks the functions a template file calls. Templates may call any
// function OpenTofu allows, including file functions, so their text is checked like
// configuration.
func (b *bundle) checkTemplate(rel string, mod *module, tg bool, line int, add func(int, string, string)) {
	src, ok := b.files[rel]
	if !ok {
		add(line, PathTarget, fmt.Sprintf("template %s is not in the bundle", rel))
		return
	}
	e, diags := hclsyntax.ParseTemplate(src, rel, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		b.report.add(rel, 0, FileParse, "the template could not be parsed, so it cannot be checked: "+firstLine(diags.Error()))
		return
	}
	tm := &module{dir: path.Dir(rel), providers: map[string]string{}, scope: &scope{b: b, tofu: true}}
	if mod != nil && !tg {
		tm.dir = mod.dir
	}
	t := &tofuCheck{b: b, file: rel, mod: tm}
	t.add = func(l int, rule, msg string) { b.report.add(rel, l, rule, msg) }
	walkCalls(e, func(c *hclsyntax.FunctionCallExpr) {
		if strings.TrimPrefix(c.Name, "core::") == "templatefile" {
			t.add(c.NameRange.Start.Line, FunctionNotAllowed, "templates cannot call templatefile()")
			return
		}
		t.call(c)
	})
}

// sortedKeys is a small helper for stable messages.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
