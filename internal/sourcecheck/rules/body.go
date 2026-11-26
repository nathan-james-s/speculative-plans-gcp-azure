package rules

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/zclconf/go-cty/cty"
)

// File is one parsed configuration file.
type File struct {
	Path string // relative to the bundle root, forward slashes
	Kind Kind
	Src  []byte
	Body *Body
}

// Body is a block body in either syntax. Native bodies split into attributes and
// blocks by syntax; JSON bodies only split once the caller says which names are
// blocks in that position, the same way the HCL JSON decoder works.
type Body struct {
	native *hclsyntax.Body
	json   *jsonValue
	file   string
	Range  hcl.Range
}

// Attr is one argument. JSON values are converted to native expressions so every
// rule walks one kind of syntax tree.
type Attr struct {
	Name  string
	Expr  hclsyntax.Expression
	Range hcl.Range
}

// Block is one nested block.
type Block struct {
	Type   string
	Labels []string
	Body   *Body
	Range  hcl.Range
}

// IsJSON reports whether the body uses JSON syntax.
func (b *Body) IsJSON() bool { return b.json != nil }

// Split returns the body's attributes and blocks. labels maps each name that is a
// block in this position to its label count; for JSON bodies every other name is an
// attribute. The JSON "//" comment key is dropped, as the HCL JSON decoder does.
func (b *Body) Split(labels map[string]int) ([]*Attr, []*Block, error) {
	if b.native != nil {
		var attrs []*Attr
		for _, a := range b.native.Attributes {
			attrs = append(attrs, &Attr{Name: a.Name, Expr: a.Expr, Range: a.NameRange})
		}
		sort.Slice(attrs, func(i, j int) bool { return attrs[i].Range.Start.Byte < attrs[j].Range.Start.Byte })
		var blocks []*Block
		for _, blk := range b.native.Blocks {
			blocks = append(blocks, &Block{
				Type:   blk.Type,
				Labels: blk.Labels,
				Body:   &Body{native: blk.Body, file: b.file, Range: blk.Body.SrcRange},
				Range:  blk.DefRange(),
			})
		}
		return attrs, blocks, nil
	}
	if b.json == nil {
		return nil, nil, nil
	}
	var attrs []*Attr
	var blocks []*Block
	var errs []error
	for _, p := range b.json.props {
		if p.key == "//" {
			continue
		}
		if n, ok := labels[p.key]; ok {
			bs, err := jsonBlocks(b.file, p.key, p.value, n, nil, p.keyRng)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			blocks = append(blocks, bs...)
			continue
		}
		e, err := jsonExpr(b.file, p.value)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		attrs = append(attrs, &Attr{Name: p.key, Expr: e, Range: p.keyRng})
	}
	return attrs, blocks, errors.Join(errs...)
}

func jsonBlocks(file, typ string, v *jsonValue, n int, labels []string, rng hcl.Range) ([]*Block, error) {
	switch v.kind {
	case jsonArray:
		var out []*Block
		for _, item := range v.items {
			bs, err := jsonBlocks(file, typ, item, n, labels, rng)
			if err != nil {
				return nil, err
			}
			out = append(out, bs...)
		}
		return out, nil
	case jsonObject:
		if n < 0 {
			// Terragrunt's include takes an optional label: a body with a path
			// argument is unlabelled, anything else is keyed by its label.
			n = 1
			for _, p := range v.props {
				if p.key == "path" {
					n = 0
				}
			}
		}
		if n == 0 {
			return []*Block{{
				Type:   typ,
				Labels: append([]string(nil), labels...),
				Body:   &Body{json: v, file: file, Range: v.rng},
				Range:  rng,
			}}, nil
		}
		var out []*Block
		for _, p := range v.props {
			bs, err := jsonBlocks(file, typ, p.value, n-1, append(append([]string(nil), labels...), p.key), p.keyRng)
			if err != nil {
				return nil, err
			}
			out = append(out, bs...)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s:%d: %q must be a JSON object", file, v.rng.Start.Line, typ)
	}
}

// jsonExpr converts a JSON value into the native expression HCL evaluates it as:
// strings are templates, and object keys are templates too.
func jsonExpr(file string, v *jsonValue) (hclsyntax.Expression, error) {
	switch v.kind {
	case jsonString:
		return jsonTemplate(file, v.str, v.rng)
	case jsonNumber:
		n, err := cty.ParseNumberVal(v.str)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: invalid number %q", file, v.rng.Start.Line, v.str)
		}
		return &hclsyntax.LiteralValueExpr{Val: n, SrcRange: v.rng}, nil
	case jsonBool:
		return &hclsyntax.LiteralValueExpr{Val: cty.BoolVal(v.bool), SrcRange: v.rng}, nil
	case jsonNull:
		return &hclsyntax.LiteralValueExpr{Val: cty.NullVal(cty.DynamicPseudoType), SrcRange: v.rng}, nil
	case jsonArray:
		t := &hclsyntax.TupleConsExpr{SrcRange: v.rng, OpenRange: v.rng}
		for _, item := range v.items {
			e, err := jsonExpr(file, item)
			if err != nil {
				return nil, err
			}
			t.Exprs = append(t.Exprs, e)
		}
		return t, nil
	case jsonObject:
		o := &hclsyntax.ObjectConsExpr{SrcRange: v.rng, OpenRange: v.rng}
		for _, p := range v.props {
			k, err := jsonTemplate(file, p.key, p.keyRng)
			if err != nil {
				return nil, err
			}
			val, err := jsonExpr(file, p.value)
			if err != nil {
				return nil, err
			}
			o.Items = append(o.Items, hclsyntax.ObjectConsItem{
				KeyExpr:   &hclsyntax.ObjectConsKeyExpr{Wrapped: k},
				ValueExpr: val,
			})
		}
		return o, nil
	}
	return nil, fmt.Errorf("%s:%d: unknown JSON value", file, v.rng.Start.Line)
}

func jsonTemplate(file, s string, rng hcl.Range) (hclsyntax.Expression, error) {
	start := rng.Start
	start.Column++ // past the opening quote
	e, diags := hclsyntax.ParseTemplate([]byte(s), file, start)
	if diags.HasErrors() {
		return nil, errors.New(diags.Error())
	}
	return e, nil
}

// ParseFile parses one file of an HCL kind. A returned error is a parse finding.
func ParseFile(rel string, kind Kind, src []byte) (*File, error) {
	if !utf8.Valid(src) || bytes.IndexByte(src, 0) >= 0 {
		return nil, errEncoding
	}
	f := &File{Path: rel, Kind: kind, Src: src}
	if kind.IsJSON() {
		// Both parsers must accept the file, so a difference between them can't
		// hide content from the check.
		if _, diags := hcljson.Parse(src, rel); diags.HasErrors() {
			return nil, errors.New(diags.Error())
		}
		v, err := parseJSON(rel, src)
		if err != nil {
			return nil, err
		}
		if v.kind != jsonObject {
			return nil, fmt.Errorf("%s: the top level must be a JSON object", rel)
		}
		f.Body = &Body{json: v, file: rel, Range: v.rng}
		return f, nil
	}
	hf, diags := hclsyntax.ParseConfig(src, rel, hcl.Pos{Line: 1, Column: 1, Byte: 0})
	if diags.HasErrors() {
		return nil, errors.New(diags.Error())
	}
	body, ok := hf.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("%s: unexpected body type", rel)
	}
	f.Body = &Body{native: body, file: rel, Range: body.SrcRange}
	return f, nil
}

var errEncoding = errors.New("not valid UTF-8 text")

// walkCalls calls fn for every function call in e, at any depth, including calls
// inside templates, heredocs, for expressions, and try() or can() arguments.
func walkCalls(e hclsyntax.Expression, fn func(*hclsyntax.FunctionCallExpr)) {
	if e == nil {
		return
	}
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		if c, ok := n.(*hclsyntax.FunctionCallExpr); ok {
			fn(c)
		}
		return nil
	})
}

// isLiteral reports whether e is a constant: a literal, a template without
// interpolation, or a tuple or object built only from those.
func isLiteral(e hclsyntax.Expression) bool {
	switch x := e.(type) {
	case *hclsyntax.LiteralValueExpr:
		return true
	case *hclsyntax.UnaryOpExpr:
		return isLiteral(x.Val)
	case *hclsyntax.ParenthesesExpr:
		return isLiteral(x.Expression)
	case *hclsyntax.TemplateExpr:
		for _, p := range x.Parts {
			if _, ok := p.(*hclsyntax.LiteralValueExpr); !ok {
				return false
			}
		}
		return true
	case *hclsyntax.TupleConsExpr:
		for _, it := range x.Exprs {
			if !isLiteral(it) {
				return false
			}
		}
		return true
	case *hclsyntax.ObjectConsExpr:
		for _, it := range x.Items {
			if _, ok := objectKey(it); !ok {
				return false
			}
			if !isLiteral(it.ValueExpr) {
				return false
			}
		}
		return true
	}
	return false
}

// literalString returns e's value when it is a constant string.
func literalString(e hclsyntax.Expression) (string, bool) {
	if !isLiteral(e) {
		return "", false
	}
	v, diags := e.Value(nil)
	if diags.HasErrors() || v.IsNull() || !v.IsKnown() || v.Type() != cty.String {
		return "", false
	}
	return v.AsString(), true
}

// objectKey returns the static key of an object constructor item.
func objectKey(it hclsyntax.ObjectConsItem) (string, bool) {
	k, ok := it.KeyExpr.(*hclsyntax.ObjectConsKeyExpr)
	if !ok {
		return "", false
	}
	if kw := hcl.ExprAsKeyword(k.Wrapped); kw != "" {
		return kw, true
	}
	return literalString(k.Wrapped)
}
