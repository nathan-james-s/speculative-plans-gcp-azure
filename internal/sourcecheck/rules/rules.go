package rules

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Input is everything the rules need: the bundle's files, already read into memory,
// and the settings that drive the allowlists.
type Input struct {
	// Files maps every regular file's bundle-relative path (forward slashes) to its
	// contents.
	Files map[string][]byte
	// Catalog drives the provider, module source, data "http" host, and get_env
	// allowlists.
	Catalog model.ApprovedCatalog
	// Workspace is used in messages only.
	Workspace string
	// SameWorkspace reports whether a unit directory is in the same workspace. Nil
	// treats every dependency as cross-workspace.
	SameWorkspace func(unitDir string) bool
	// DataSourceAllowlist names data source types that are refused by default
	// (see datasources.go) but that this platform allows: the catalog's
	// data_source_allowlist.
	DataSourceAllowlist []string
	// SkipShapes leaves out the shape rule (shape.go). The check of a
	// downloaded package sets it: it sees only that package, and the runner
	// applies the rule to the whole module tree instead (Shapes).
	SkipShapes bool
	// ModuleDirs, when set, resolves a module call (the calling module's
	// directory and the call's name) to the directories of the modules it
	// calls, from OpenTofu's module manifest. Shapes uses it; nil resolves
	// local sources by path.
	ModuleDirs func(dir, name string) []string

	// root replaces the random virtual root; tests use it to show that no verdict
	// depends on the root's text.
	root string
}

// Run applies every rule to the files and returns the findings, sorted by file,
// line, and rule.
func Run(in Input) []apierr.Finding {
	b := newBundle(in)
	b.fileRules()
	b.parseAll()
	b.collectModules()
	for _, rel := range b.sortedParsed() {
		f := b.parsed[rel]
		switch {
		case f.Kind.IsTofu():
			b.checkTofuFile(f)
		case f.Kind == KindTfvars || f.Kind == KindTfvarsJSON:
			b.checkTfvars(f)
		case f.Kind == KindLock:
			b.checkLock(f)
		}
	}
	b.checkTerragrunt()
	if !in.SkipShapes {
		b.checkShapes()
	}
	return b.report.sorted()
}

// bundle is the state of one check.
type bundle struct {
	in      Input
	files   map[string][]byte
	parsed  map[string]*File
	vroot   string
	report  report
	modules map[string]*module
	dirs    map[string]bool // the bundle's directories; see hasDir

	approvedProviders map[string]bool
	envAllowed        map[string]bool
	dataAllowed       map[string]bool

	// For the shape rule (shape.go): files generate blocks write, Terragrunt
	// inputs by unit, and each unit's root module directories.
	generated  []shapeGenerated
	unitInputs []tgInputs
	unitRoots  map[string]map[string]bool

	// For the dependency outputs rule (depoutputs.go): every Terragrunt file's
	// structure, and which files read dependency outputs.
	tgInfo  map[string]*tgInfo
	hasDeps map[string]bool
}

func newBundle(in Input) *bundle {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		panic(fmt.Sprintf("sourcecheck: no randomness: %v", err))
	}
	vroot := "/__bundle_" + hex.EncodeToString(nonce[:])
	if in.root != "" {
		vroot = in.root
	}
	b := &bundle{
		in:                in,
		files:             in.Files,
		parsed:            map[string]*File{},
		vroot:             vroot,
		report:            report{vroot: vroot},
		modules:           map[string]*module{},
		unitRoots:         map[string]map[string]bool{},
		approvedProviders: map[string]bool{builtinProvider: true},
		envAllowed:        setOf(in.Catalog.EnvAllowlist...),
		dataAllowed:       setOf(append(append([]string{}, in.Catalog.DataSourceAllowlist...), in.DataSourceAllowlist...)...),
	}
	for _, p := range in.Catalog.Providers {
		if n, err := NormalizeProvider(p); err == nil {
			b.approvedProviders[n] = true
		}
	}
	return b
}

func (b *bundle) sortedParsed() []string {
	out := make([]string, 0, len(b.parsed))
	for k := range b.parsed {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// report collects findings once each. Messages never show the virtual root: a
// path under it is shown relative to the bundle.
type report struct {
	vroot string
	list  []apierr.Finding
	seen  map[apierr.Finding]bool
}

func (r *report) add(file string, line int, rule, msg string) {
	msg = hideRoot(msg, r.vroot)
	f := apierr.Finding{File: file, Line: line, Rule: rule, Message: msg}
	if r.seen == nil {
		r.seen = map[apierr.Finding]bool{}
	}
	if r.seen[f] {
		return
	}
	r.seen[f] = true
	r.list = append(r.list, f)
}

// hideRoot replaces the virtual root where it is a whole path element in msg:
// not followed by a character that could continue the element's name.
func hideRoot(msg, root string) string {
	if root == "" {
		return msg
	}
	var b strings.Builder
	for {
		i := strings.Index(msg, root)
		if i < 0 {
			b.WriteString(msg)
			return b.String()
		}
		end := i + len(root)
		b.WriteString(msg[:i])
		if end == len(msg) || !nameChar(msg[end]) {
			b.WriteString("<bundle>")
		} else {
			b.WriteString(root)
		}
		msg = msg[end:]
	}
}

func nameChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.'
}

func (r *report) sorted() []apierr.Finding {
	out := append([]apierr.Finding(nil), r.list...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Message < b.Message
	})
	return out
}

// CheckPath applies the name-only rules to one bundle path: denied names, override
// files, tool directories, characters, and unknown types. It returns the rule and
// message of the first violation, or "" when the path is acceptable.
func CheckPath(rel string, isDir bool) (rule, msg string) {
	if !utf8.ValidString(rel) {
		return FileEncoding, "the path is not valid UTF-8; rename it"
	}
	for _, r := range rel {
		if unicode.IsControl(r) || strings.ContainsRune("\"\\$`{}", r) {
			return FilePathChars, fmt.Sprintf("the path contains %q, which can change the meaning of generated code; rename it", r)
		}
	}
	name := path.Base(rel)
	if isDir {
		if d, ok := ToolDir(name); ok {
			return FileToolDir, fmt.Sprintf("%s is %s; remove it from the bundle", name, d)
		}
		return "", ""
	}
	if rule, desc, ok := DeniedName(name); ok {
		return rule, fmt.Sprintf("%s is %s; remove it from the bundle", name, desc)
	}
	kind := KindOf(rel)
	if kind.IsTofu() {
		if stem, _ := tofuStem(name); stem == "override" || strings.HasSuffix(stem, "_override") {
			return FileOverride, fmt.Sprintf("%s is an override file, which silently replaces checked configuration; merge it into the regular files", name)
		}
	}
	if kind == KindUnknown {
		return FileUnknownType, fmt.Sprintf("%s is not an infrastructure or data file type the platform accepts; remove it from the bundle", name)
	}
	return "", ""
}

// fileRules applies the path rules and the .tofu shadowing rule.
func (b *bundle) fileRules() {
	for rel := range b.files {
		if rule, msg := CheckPath(rel, false); rule != "" {
			b.report.add(rel, 0, rule, msg)
		}
		name := path.Base(rel)
		stem, isTofu := tofuStem(name)
		if !KindOf(rel).IsTofu() || !isTofu {
			continue
		}
		ext := strings.TrimPrefix(name, stem)
		shadowed := path.Join(path.Dir(rel), stem+strings.Replace(ext, ".tofu", ".tf", 1))
		if _, ok := b.files[shadowed]; ok {
			b.report.add(shadowed, 0, FileShadow, fmt.Sprintf("%s hides this file from OpenTofu, so the code that runs differs from the code reviewed; keep only one of them", name))
		}
	}
}

// parseAll parses every file of an HCL kind.
func (b *bundle) parseAll() {
	for rel, src := range b.files {
		kind := KindOf(rel)
		switch kind {
		case KindTofu, KindTofuJSON, KindTerragrunt, KindTerragruntJSON, KindStack, KindValues,
			KindLock, KindTfvars, KindTfvarsJSON:
		default:
			if !utf8.Valid(src) {
				b.report.add(rel, 0, FileEncoding, "the file is not valid UTF-8 text; remove it from the bundle")
			}
			continue
		}
		f, err := ParseFile(rel, kind, src)
		if err != nil {
			if errors.Is(err, errEncoding) {
				b.report.add(rel, 0, FileEncoding, "the file is not valid UTF-8 text or contains a NUL byte; save it as UTF-8")
				continue
			}
			b.report.add(rel, 0, FileParse, "the file could not be parsed, so it cannot be checked; fix the syntax: "+firstLine(err.Error()))
			continue
		}
		b.parsed[rel] = f
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// splitOrReport splits a body and reports JSON shape errors as parse findings.
func (b *bundle) split(file string, body *Body, labels map[string]int) ([]*Attr, []*Block) {
	attrs, blocks, err := body.Split(labels)
	if err != nil {
		b.report.add(file, body.Range.Start.Line, FileParse, "the JSON structure is not valid configuration: "+firstLine(err.Error()))
	}
	return attrs, blocks
}

// checkTfvars allows only constant values: variable files are evaluated without
// functions or references.
func (b *bundle) checkTfvars(f *File) {
	attrs, blocks := b.split(f.Path, f.Body, nil)
	for _, blk := range blocks {
		b.report.add(f.Path, blk.Range.Start.Line, TfvarsExpression, "variable files may contain only name = value assignments; remove the block")
	}
	for _, a := range attrs {
		if !isLiteral(a.Expr) {
			b.report.add(f.Path, a.Range.Start.Line, TfvarsExpression, fmt.Sprintf("%s must be a constant value; variable files cannot call functions or refer to other values", a.Name))
		}
	}
}

// checkLock allows provider blocks with version, constraints, and hashes.
func (b *bundle) checkLock(f *File) {
	attrs, blocks := b.split(f.Path, f.Body, map[string]int{"provider": 1})
	for _, a := range attrs {
		b.report.add(f.Path, a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a lock file", a.Name))
	}
	for _, blk := range blocks {
		if blk.Type != "provider" {
			b.report.add(f.Path, blk.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a lock file", blk.Type))
			continue
		}
		in, nested := b.split(f.Path, blk.Body, nil)
		for _, n := range nested {
			b.report.add(f.Path, n.Range.Start.Line, BlockNotAllowed, fmt.Sprintf("a %s block is not allowed in a lock file", n.Type))
		}
		for _, a := range in {
			switch a.Name {
			case "version", "constraints", "hashes":
				if !isLiteral(a.Expr) {
					b.report.add(f.Path, a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s must be a constant in a lock file", a.Name))
				}
			default:
				b.report.add(f.Path, a.Range.Start.Line, AttributeNotAllowed, fmt.Sprintf("%s is not allowed in a lock file", a.Name))
			}
		}
	}
}
