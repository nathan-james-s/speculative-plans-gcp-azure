package summary

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// A mask mirrors a value: true marks the whole value sensitive (or unknown), a map
// or list holds masks for the value's members, and anything else marks nothing.

func maskIsTrue(m any) bool {
	b, ok := m.(bool)
	return ok && b
}

// maskChild returns the mask for one member of a value.
func maskChild(m any, key any) any {
	if maskIsTrue(m) {
		return true
	}
	switch t := m.(type) {
	case map[string]any:
		if k, ok := key.(string); ok {
			return t[k]
		}
	case []any:
		if i, ok := key.(int); ok && i >= 0 && i < len(t) {
			return t[i]
		}
	}
	return nil
}

// maskAny reports whether any part of the mask is set.
func maskAny(m any) bool {
	switch t := m.(type) {
	case bool:
		return t
	case map[string]any:
		for _, v := range t {
			if maskAny(v) {
				return true
			}
		}
	case []any:
		for _, v := range t {
			if maskAny(v) {
				return true
			}
		}
	}
	return false
}

// mergeMasks returns a mask that is set wherever either input is.
func mergeMasks(a, b any) any {
	if maskIsTrue(a) || maskIsTrue(b) {
		return true
	}
	switch at := a.(type) {
	case map[string]any:
		bt, _ := b.(map[string]any)
		out := map[string]any{}
		for k, v := range at {
			out[k] = mergeMasks(v, bt[k])
		}
		for k, v := range bt {
			if _, ok := out[k]; !ok {
				out[k] = v
			}
		}
		return out
	case []any:
		bt, _ := b.([]any)
		n := max(len(at), len(bt))
		out := make([]any, n)
		for i := range n {
			var x, y any
			if i < len(at) {
				x = at[i]
			}
			if i < len(bt) {
				y = bt[i]
			}
			out[i] = mergeMasks(x, y)
		}
		return out
	}
	return b
}

// Schemas holds the attributes each provider's schema marks sensitive, so that a
// provider value is masked even if plan data failed to mark it.
type Schemas struct {
	// blocks maps "<provider>|<mode>|<type>" to the resource's schema block.
	blocks map[string]*schemaBlock
}

type schemaBlock struct {
	Attributes map[string]*schemaAttribute `json:"attributes"`
	BlockTypes map[string]*schemaBlockType `json:"block_types"`
}

type schemaAttribute struct {
	Sensitive  bool            `json:"sensitive"`
	Type       json.RawMessage `json:"type"`
	NestedType *schemaNested   `json:"nested_type"`
}

type schemaNested struct {
	Attributes  map[string]*schemaAttribute `json:"attributes"`
	NestingMode string                      `json:"nesting_mode"`
}

type schemaBlockType struct {
	NestingMode string       `json:"nesting_mode"`
	Block       *schemaBlock `json:"block"`
}

type providerSchemas struct {
	ProviderSchemas map[string]struct {
		ResourceSchemas   map[string]struct{ Block *schemaBlock } `json:"resource_schemas"`
		DataSourceSchemas map[string]struct{ Block *schemaBlock } `json:"data_source_schemas"`
	} `json:"provider_schemas"`
}

// ParseSchemas decodes `providers schema -json` output.
func ParseSchemas(data []byte) (*Schemas, error) {
	var ps providerSchemas
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&ps); err != nil {
		return nil, fmt.Errorf("summary: provider schemas are not valid JSON: %w", err)
	}
	s := &Schemas{blocks: map[string]*schemaBlock{}}
	for provider, p := range ps.ProviderSchemas {
		for typ, r := range p.ResourceSchemas {
			s.blocks[provider+"|managed|"+typ] = r.Block
		}
		for typ, r := range p.DataSourceSchemas {
			s.blocks[provider+"|data|"+typ] = r.Block
		}
	}
	return s, nil
}

// typeOf returns the type of a resource's values, in OpenTofu's JSON type
// notation, from its schema; nil when the schema is unknown.
func (s *Schemas) typeOf(provider, mode, typ string) any {
	if s == nil {
		return nil
	}
	b := s.blocks[provider+"|"+mode+"|"+typ]
	if b == nil {
		return nil
	}
	return b.typ()
}

// typ is a block's type: an object of its attributes and nested blocks.
func (b *schemaBlock) typ() any {
	attrs := map[string]any{}
	for name, a := range b.Attributes {
		if a != nil {
			attrs[name] = a.typ()
		}
	}
	for name, bt := range b.BlockTypes {
		if bt != nil && bt.Block != nil {
			attrs[name] = nestedType(bt.NestingMode, bt.Block.typ())
		}
	}
	return []any{"object", attrs}
}

func (a *schemaAttribute) typ() any {
	if a.NestedType != nil {
		return nestedType(a.NestedType.NestingMode, (&schemaBlock{Attributes: a.NestedType.Attributes}).typ())
	}
	var t any
	if len(a.Type) == 0 || json.Unmarshal(a.Type, &t) != nil {
		return nil
	}
	return t
}

// nestedType wraps a nested block's object type in its nesting mode.
func nestedType(mode string, obj any) any {
	switch mode {
	case "single", "group":
		return obj
	case "list", "set", "map":
		return []any{mode, obj}
	}
	return nil
}

// typeKind returns the kind of a type in OpenTofu's JSON type notation: "map",
// "object", "list", "set", "tuple", or a primitive's name; "" when the type is
// unknown or dynamic.
func typeKind(t any) string {
	switch x := t.(type) {
	case string:
		if x == "dynamic" {
			return ""
		}
		return x
	case []any:
		if len(x) > 0 {
			if k, ok := x[0].(string); ok {
				return k
			}
		}
	}
	return ""
}

// typeChild returns the type of one member of a value of type t, or nil.
func typeChild(t any, key any) any {
	x, ok := t.([]any)
	if !ok || len(x) < 2 {
		return nil
	}
	switch x[0] {
	case "map", "list", "set":
		return x[1]
	case "object":
		attrs, _ := x[1].(map[string]any)
		if k, ok := key.(string); ok {
			return attrs[k]
		}
	case "tuple":
		elems, _ := x[1].([]any)
		if i, ok := key.(int); ok && i >= 0 && i < len(elems) {
			return elems[i]
		}
	}
	return nil
}

// valueMask is the mask a resource's value is rendered and collected with: the
// plan's own mask, the provider schema's, and the copies derivedMask knows.
func (s *Schemas) valueMask(provider, mode, typ string, planMask, v any) any {
	return derivedMask(provider, mode, typ, mergeMasks(planMask, s.mask(provider, mode, typ, v)))
}

// derivedMask gives a copy the mask of what it copies. A value a provider
// computes is never marked sensitive, whatever it was computed from: the mark
// does not cross the provider. terraform_data's output is a copy of its input,
// and every apply stores it in state unmarked, so it gets input's mask here.
// (Code cannot read the copy itself: the source check refuses it, rule
// tf.unmarked_copy.)
func derivedMask(provider, mode, typ string, m any) any {
	obj, ok := m.(map[string]any)
	if !ok || mode != "managed" || typ != "terraform_data" || provider != "terraform.io/builtin/terraform" || !maskAny(obj["input"]) {
		return m
	}
	out := make(map[string]any, len(obj)+1)
	for k, v := range obj {
		out[k] = v
	}
	out["output"] = mergeMasks(obj["output"], obj["input"])
	return out
}

// mask returns the schema-derived mask for a value of the given resource.
func (s *Schemas) mask(provider, mode, typ string, v any) any {
	if s == nil {
		return nil
	}
	b := s.blocks[provider+"|"+mode+"|"+typ]
	if b == nil {
		return nil
	}
	return b.mask(v)
}

func (b *schemaBlock) mask(v any) any {
	obj, ok := v.(map[string]any)
	if !ok || b == nil {
		return nil
	}
	out := map[string]any{}
	for name, a := range b.Attributes {
		if a == nil {
			continue
		}
		if a.Sensitive {
			out[name] = true
			continue
		}
		if a.NestedType != nil {
			nb := &schemaBlock{Attributes: a.NestedType.Attributes}
			if m := nestedMask(a.NestedType.NestingMode, nb, obj[name]); m != nil {
				out[name] = m
			}
		}
	}
	for name, bt := range b.BlockTypes {
		if bt == nil || bt.Block == nil {
			continue
		}
		if m := nestedMask(bt.NestingMode, bt.Block, obj[name]); m != nil {
			out[name] = m
		}
	}
	return out
}

func nestedMask(mode string, b *schemaBlock, v any) any {
	switch mode {
	case "single", "group":
		return b.mask(v)
	case "list", "set":
		items, ok := v.([]any)
		if !ok {
			return nil
		}
		out := make([]any, len(items))
		for i, it := range items {
			out[i] = b.mask(it)
		}
		return out
	case "map":
		items, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		out := map[string]any{}
		for k, it := range items {
			out[k] = b.mask(it)
		}
		return out
	}
	return nil
}
