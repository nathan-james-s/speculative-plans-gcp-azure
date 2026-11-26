package summary

import (
	"encoding/json"
	"slices"
	"sort"
)

// SensitiveValues returns every scalar in the plan data that sits under a
// sensitivity mask or a schema-sensitive attribute, and every key of a map
// under one: resource changes, resource drift, output changes, prior state,
// planned values, and sensitive input variables. The runner adds them all to
// the scrub set, so a copy of a masked value that appears somewhere unmasked
// (a computed attribute, a nonsensitive() output, an encoded blob) is still
// removed.
//
// Keys are collected only where the value's type says they are data: the
// keys of a map, or of a value whose type is unknown or dynamic. The keys of
// an object are attribute names such as "password", and scrubbing those
// everywhere would wreck the output; the structural layer never renders any
// part of a sensitive value anyway. Types come from the provider schemas
// (resources), the declared type (variables), and the plan's own output
// types.
//
// Limits, all recorded in docs/security-model.md: booleans and nulls are
// never collected, so a sensitive true or false copied elsewhere stays
// visible; the scrubber skips values shorter than redact.MinMaskedLen; and
// only the encodings redact.Variants lists are scrubbed.
func SensitiveValues(p *Plan, s *Schemas) []string {
	set := map[string]struct{}{}
	add := func(v, mask, typ any) { collect(v, mask, typ, false, set) }

	for _, rc := range slices.Concat(p.ResourceChanges, p.ResourceDrift) {
		c := rc.Change
		typ := s.typeOf(rc.ProviderName, rc.Mode, rc.Type)
		add(c.Before, mergeMasks(c.BeforeSensitive, s.mask(rc.ProviderName, rc.Mode, rc.Type, c.Before)), typ)
		add(c.After, mergeMasks(c.AfterSensitive, s.mask(rc.ProviderName, rc.Mode, rc.Type, c.After)), typ)
	}
	for name, oc := range p.OutputChanges {
		typ := outputType(p, name)
		add(oc.Before, oc.BeforeSensitive, typ)
		add(oc.After, oc.AfterSensitive, typ)
	}
	for _, vals := range []*Values{p.PlannedValues, stateValues(p.PriorState)} {
		if vals == nil {
			continue
		}
		for _, o := range vals.Outputs {
			if o.Sensitive {
				add(o.Value, true, o.Type)
			}
		}
		walkModule(vals.RootModule, func(r Resource) {
			add(r.Values, mergeMasks(r.SensitiveValues, s.mask(r.ProviderName, r.Mode, r.Type, r.Values)), s.typeOf(r.ProviderName, r.Mode, r.Type))
		})
	}
	if p.Configuration != nil {
		for name, decl := range p.Configuration.RootModule.Variables {
			if decl.Sensitive {
				if v, ok := p.Variables[name]; ok {
					add(v.Value, true, decl.Type)
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// outputType returns a root output's type from the planned values or the
// prior state, or nil.
func outputType(p *Plan, name string) any {
	for _, vals := range []*Values{p.PlannedValues, stateValues(p.PriorState)} {
		if vals == nil {
			continue
		}
		if o, ok := vals.Outputs[name]; ok && o.Type != nil {
			return o.Type
		}
	}
	return nil
}

func stateValues(s *State) *Values {
	if s == nil {
		return nil
	}
	return s.Values
}

func walkModule(m Module, f func(Resource)) {
	for _, r := range m.Resources {
		f(r)
	}
	for _, c := range m.ChildModules {
		walkModule(c, f)
	}
}

// collect adds every scalar leaf of v that is under a set mask, and the keys
// of every map under one (typ, v's type, says which values are maps).
func collect(v any, mask any, typ any, under bool, set map[string]struct{}) {
	under = under || maskIsTrue(mask)
	switch t := v.(type) {
	case map[string]any:
		keys := under && typeKind(typ) != "object"
		for k, e := range t {
			if keys && k != "" {
				set[k] = struct{}{}
			}
			collect(e, maskChild(mask, k), typeChild(typ, k), under, set)
		}
	case []any:
		for i, e := range t {
			collect(e, maskChild(mask, i), typeChild(typ, i), under, set)
		}
	case string:
		if under && t != "" {
			set[t] = struct{}{}
		}
	case json.Number:
		if under {
			set[string(t)] = struct{}{}
		}
	}
}
