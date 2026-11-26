package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// Post-processing of the configuration `plan -generate-config-out` writes
// (research.md R11, docs/spikes/generate-config.md). It is the structural layer
// of redaction for generated configuration, before the same exact-value scrub
// and secret scan as plan output:
//
//  1. Every attribute the provider schema marks sensitive or write-only, and
//     every attribute OpenTofu itself marked "# sensitive" or "# write-only",
//     becomes a reference to a new input variable, declared after the
//     resources with sensitive = true (and ephemeral = true when write-only).
//     OpenTofu 1.13 already writes null for those; replacing whatever is there
//     also covers a generator or provider that does not.
//  2. Every comment is removed. OpenTofu's header comment for each resource
//     carries the import ID, which for some resources (random_password) is the
//     secret itself.
//
// The result must parse as HCL, or nothing is returned.

// genSchemas is the part of `providers schema -json` this needs: for each
// resource type, which attributes are sensitive or write-only.
type genSchemas struct {
	byType map[string][]*genBlock
}

type genBlock struct {
	Attributes map[string]*genAttr      `json:"attributes"`
	BlockTypes map[string]*genBlockType `json:"block_types"`
}

type genAttr struct {
	Type       json.RawMessage `json:"type"`
	Sensitive  bool            `json:"sensitive"`
	WriteOnly  bool            `json:"write_only"`
	NestedType *genBlock       `json:"nested_type"`
}

type genBlockType struct {
	Block *genBlock `json:"block"`
}

// parseGenSchemas decodes provider schemas. Resource types are matched by name
// across every provider, so a type two providers both define gets the union of
// their sensitive attributes.
func parseGenSchemas(data []byte) (*genSchemas, error) {
	var ps struct {
		ProviderSchemas map[string]struct {
			ResourceSchemas map[string]struct {
				Block *genBlock `json:"block"`
			} `json:"resource_schemas"`
		} `json:"provider_schemas"`
	}
	if err := json.Unmarshal(data, &ps); err != nil {
		return nil, fmt.Errorf("provider schemas are not valid JSON: %w", err)
	}
	s := &genSchemas{byType: map[string][]*genBlock{}}
	for _, p := range ps.ProviderSchemas {
		for typ, r := range p.ResourceSchemas {
			if r.Block != nil {
				s.byType[typ] = append(s.byType[typ], r.Block)
			}
		}
	}
	return s, nil
}

// schemaAttr describes one attribute across every schema of a resource type.
type schemaAttr struct {
	sensitive, writeOnly bool
	typ                  json.RawMessage
	// inner names the sensitive or write-only attributes of a nested
	// attribute type, at any depth.
	inner map[string]bool
}

func attrIn(blocks []*genBlock, name string) schemaAttr {
	out := schemaAttr{inner: map[string]bool{}}
	for _, b := range blocks {
		a := b.Attributes[name]
		if a == nil {
			continue
		}
		out.sensitive = out.sensitive || a.Sensitive
		out.writeOnly = out.writeOnly || a.WriteOnly
		if out.typ == nil {
			out.typ = a.Type
		}
		innerSensitive(a.NestedType, out.inner)
	}
	return out
}

func innerSensitive(b *genBlock, into map[string]bool) {
	if b == nil {
		return
	}
	for n, a := range b.Attributes {
		if a == nil {
			continue
		}
		if a.Sensitive || a.WriteOnly {
			into[n] = true
		}
		innerSensitive(a.NestedType, into)
	}
}

// innerSafe reports whether every attribute in names that is assigned inside
// the expression is assigned a variable reference.
func innerSafe(toks hclwrite.Tokens, names map[string]bool) bool {
	for i := 0; i+2 < len(toks); i++ {
		if toks[i].Type != hclsyntax.TokenIdent || !names[string(toks[i].Bytes)] {
			continue
		}
		if toks[i+1].Type != hclsyntax.TokenEqual && toks[i+1].Type != hclsyntax.TokenColon {
			continue
		}
		if !bytes.HasPrefix(toks[i+2].Bytes, []byte("var.")) {
			return false
		}
	}
	return true
}

func blockIn(blocks []*genBlock, name string) []*genBlock {
	var out []*genBlock
	for _, b := range blocks {
		if bt := b.BlockTypes[name]; bt != nil && bt.Block != nil {
			out = append(out, bt.Block)
		}
	}
	return out
}

// genVariable is an input variable that replaces a sensitive or write-only value.
type genVariable struct {
	name      string
	addr      string // resource address
	attr      string // attribute path within the resource
	typ       string // HCL type expression, or "" for any
	writeOnly bool
}

// genResult is processed generated configuration.
type genResult struct {
	config    string
	variables []genVariable
	// withheld lists values inside a collection that OpenTofu marked sensitive
	// and left empty, which no variable can stand for.
	withheld  []string
	resources int
}

// errGeneratedSyntax means the generated configuration did not parse, before or
// after processing. Nothing of it is returned.
var errGeneratedSyntax = errors.New("the generated configuration does not parse")

// processGenerated applies the structural layer to one generated file.
func processGenerated(src []byte, schemas *genSchemas) (genResult, error) {
	f, diags := hclwrite.ParseConfig(src, "generated.tf", hcl.InitialPos)
	if diags.HasErrors() {
		return genResult{}, errGeneratedSyntax
	}
	g := &genRewriter{schemas: schemas, used: map[string]bool{}}
	for _, blk := range f.Body().Blocks() {
		labels := blk.Labels()
		if blk.Type() != "resource" || len(labels) != 2 {
			// OpenTofu generates resource blocks only. Anything else is
			// still stripped of comments, and scrubbed like the rest.
			continue
		}
		g.res.resources++
		var blocks []*genBlock
		if schemas != nil {
			blocks = schemas.byType[labels[0]]
		}
		g.body(blk.Body(), blocks, labels[0]+"."+labels[1], labels[0]+"_"+labels[1], "")
	}

	out := stripComments(f.BuildTokens(nil)).Bytes()
	out = hclwrite.Format(out)
	if len(g.res.variables) > 0 {
		out = append(bytes.TrimRight(out, "\n"), '\n', '\n')
		out = append(out, variableBlocks(g.res.variables)...)
	}
	out = tidy(out)
	if _, diags := hclsyntax.ParseConfig(out, "generated.tf", hcl.InitialPos); diags.HasErrors() {
		return genResult{}, errGeneratedSyntax
	}
	g.res.config = string(out)
	return g.res, nil
}

type genRewriter struct {
	schemas *genSchemas
	used    map[string]bool
	res     genResult
}

// body rewrites one resource body or nested block body. path is the attribute
// path of the body within the resource, "" at the top.
func (g *genRewriter) body(b *hclwrite.Body, schema []*genBlock, addr, prefix, path string) {
	attrs := b.Attributes()
	names := make([]string, 0, len(attrs))
	for n := range attrs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		attr := attrs[name]
		sa := attrIn(schema, name)
		marked, markedWO := markers(attr.LineComments())
		if sa.sensitive || sa.writeOnly || marked || markedWO {
			// The whole value goes, whatever OpenTofu wrote for it.
			v := g.variable(prefix, name, addr, path+name, sa.typ, sa.writeOnly || markedWO)
			b.SetAttributeTraversal(name, hcl.Traversal{hcl.TraverseRoot{Name: "var"}, hcl.TraverseAttr{Name: v}})
			continue
		}
		// Sensitive parts of a nested attribute: "name = null # sensitive"
		// inside an object, or an element OpenTofu left empty.
		before, withheld := len(g.res.variables), len(g.res.withheld)
		g.inner(attr.Expr().BuildTokens(nil), addr, prefix+"_"+name, path+name)
		if len(sa.inner) > 0 && !innerSafe(attr.Expr().BuildTokens(nil), sa.inner) {
			// The schema says part of this value is sensitive and the generator
			// did not mark it: the whole value goes.
			g.forget(before)
			g.res.withheld = g.res.withheld[:withheld]
			v := g.variable(prefix, name, addr, path+name, sa.typ, false)
			b.SetAttributeTraversal(name, hcl.Traversal{hcl.TraverseRoot{Name: "var"}, hcl.TraverseAttr{Name: v}})
		}
	}
	for _, nb := range b.Blocks() {
		g.body(nb.Body(), blockIn(schema, nb.Type()), addr, prefix+"_"+nb.Type(), path+nb.Type()+".")
	}
}

// inner replaces values OpenTofu marked sensitive or write-only inside an
// expression, in place: "x = null # sensitive", "x = {} # sensitive", and
// "x = [] # sensitive" become "x = var.<name>". A marked element with no name
// ("{}, # sensitive") was left empty by OpenTofu; it is recorded as withheld.
func (g *genRewriter) inner(toks hclwrite.Tokens, addr, prefix, path string) {
	for i, t := range toks {
		if t.Type != hclsyntax.TokenComment {
			continue
		}
		sens, wo := markers(hclwrite.Tokens{t})
		if !sens && !wo {
			continue
		}
		// Walk back over the value: null, {} or [].
		j := i - 1
		var value []*hclwrite.Token
		switch {
		case j >= 0 && toks[j].Type == hclsyntax.TokenIdent && string(toks[j].Bytes) == "null":
			value = []*hclwrite.Token{toks[j]}
		case j >= 1 && (toks[j].Type == hclsyntax.TokenCBrace && toks[j-1].Type == hclsyntax.TokenOBrace ||
			toks[j].Type == hclsyntax.TokenCBrack && toks[j-1].Type == hclsyntax.TokenOBrack):
			value = []*hclwrite.Token{toks[j-1], toks[j]}
		}
		k := j - len(value)
		if len(value) == 0 || k < 1 || toks[k].Type != hclsyntax.TokenEqual || toks[k-1].Type != hclsyntax.TokenIdent {
			g.res.withheld = append(g.res.withheld, addr+"."+path)
			continue
		}
		name := string(toks[k-1].Bytes)
		v := g.variable(prefix, name, addr, path+"."+name, nil, wo)
		value[0].Bytes = []byte("var." + v)
		for _, rest := range value[1:] {
			rest.Bytes = nil
		}
	}
}

// markers reports whether comments carry OpenTofu's "sensitive" or
// "write-only" marker.
func markers(comments hclwrite.Tokens) (sensitive, writeOnly bool) {
	for _, c := range comments {
		if c.Type != hclsyntax.TokenComment {
			continue
		}
		s := string(c.Bytes)
		sensitive = sensitive || strings.Contains(s, "sensitive")
		writeOnly = writeOnly || strings.Contains(s, "write-only")
	}
	return sensitive, writeOnly
}

var notIdent = regexp.MustCompile(`[^A-Za-z0-9_]+`)

// variable records a new variable and returns its unique name.
func (g *genRewriter) variable(prefix, attr, addr, path string, typ json.RawMessage, writeOnly bool) string {
	base := strings.Trim(notIdent.ReplaceAllString(prefix+"_"+attr, "_"), "_")
	if base == "" || (base[0] >= '0' && base[0] <= '9') {
		base = "v_" + base
	}
	name := base
	for n := 2; g.used[name]; n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	g.used[name] = true
	g.res.variables = append(g.res.variables, genVariable{name: name, addr: addr, attr: path, typ: hclType(typ), writeOnly: writeOnly})
	return name
}

// forget drops the variables recorded since index n, whose references are about
// to be replaced.
func (g *genRewriter) forget(n int) {
	for _, v := range g.res.variables[n:] {
		delete(g.used, v.name)
	}
	g.res.variables = g.res.variables[:n]
}

// hclType turns a schema's JSON type into an HCL type expression, or "" when
// it can't.
func hclType(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	ty, err := ctyjson.UnmarshalType(raw)
	if err != nil || ty == cty.NilType || ty == cty.DynamicPseudoType {
		return ""
	}
	return typeexpr.TypeString(ty)
}

// variableBlocks declares the variables that replaced sensitive values.
func variableBlocks(vs []genVariable) []byte {
	f := hclwrite.NewEmptyFile()
	body := f.Body()
	for i, v := range vs {
		if i > 0 {
			body.AppendNewline()
		}
		b := body.AppendNewBlock("variable", []string{v.name}).Body()
		kind, why := "Sensitive", "its value is not returned by configuration generation"
		if v.writeOnly {
			kind, why = "Write-only", "the provider never returns its value"
		}
		b.SetAttributeValue("description", cty.StringVal(fmt.Sprintf("%s attribute %s of %s: %s. Supply it.", kind, v.attr, v.addr, why)))
		if v.typ != "" {
			if expr, diags := hclwrite.ParseConfig([]byte("x = "+v.typ+"\n"), "t", hcl.InitialPos); !diags.HasErrors() {
				b.SetAttributeRaw("type", expr.Body().GetAttribute("x").Expr().BuildTokens(nil))
			}
		}
		b.SetAttributeValue("sensitive", cty.True)
		if v.writeOnly {
			b.SetAttributeValue("ephemeral", cty.True)
		}
	}
	return hclwrite.Format(f.Bytes())
}

// stripComments drops every comment token. A line comment's token includes the
// newline that ends it, which is kept.
func stripComments(toks hclwrite.Tokens) hclwrite.Tokens {
	out := make(hclwrite.Tokens, 0, len(toks))
	for _, t := range toks {
		if t.Type != hclsyntax.TokenComment {
			out = append(out, t)
			continue
		}
		if bytes.HasSuffix(t.Bytes, []byte("\n")) {
			out = append(out, &hclwrite.Token{Type: hclsyntax.TokenNewline, Bytes: []byte("\n")})
		}
	}
	return out
}

var blankRuns = regexp.MustCompile(`\n{3,}`)

// tidy trims blank lines left where comments were.
func tidy(b []byte) []byte {
	lines := bytes.Split(b, []byte("\n"))
	for i, l := range lines {
		lines[i] = bytes.TrimRight(l, " \t")
	}
	b = bytes.Join(lines, []byte("\n"))
	b = blankRuns.ReplaceAll(b, []byte("\n\n"))
	b = bytes.TrimLeft(b, "\n")
	if len(b) > 0 {
		b = append(bytes.TrimRight(b, "\n"), '\n')
	}
	return b
}
