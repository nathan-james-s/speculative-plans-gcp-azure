package summary

import (
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"unicode/utf8"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Kinds of change, as named in the structured summary.
const (
	ActionCreate  = "create"
	ActionUpdate  = "update"
	ActionDelete  = "delete"
	ActionReplace = "replace"
	ActionRead    = "read"
	ActionImport  = "import"
	ActionNoOp    = "no-op"
	actionForget  = "forget" // plan text only; reported as no-op in the summary
)

func classify(c Change) string {
	a := c.Actions
	switch {
	case slices.Equal(a, []string{"create"}):
		return ActionCreate
	case slices.Equal(a, []string{"update"}):
		return ActionUpdate
	case slices.Equal(a, []string{"delete"}):
		return ActionDelete
	case slices.Equal(a, []string{"delete", "create"}), slices.Equal(a, []string{"create", "delete"}):
		return ActionReplace
	case slices.Equal(a, []string{"read"}):
		return ActionRead
	case slices.Equal(a, []string{"forget"}):
		return actionForget
	}
	return ActionNoOp
}

// resource is one resource change with its effective masks.
type resource struct {
	rc         ResourceChange
	action     string
	beforeMask any
	afterMask  any
}

func resources(p *Plan, s *Schemas) []resource { return resourcesOf(p.ResourceChanges, s) }

// resourcesOf returns the entries of rcs that do something, with their masks.
func resourcesOf(rcs []ResourceChange, s *Schemas) []resource {
	var out []resource
	for _, rc := range rcs {
		action := classify(rc.Change)
		if action == ActionNoOp && rc.Change.Importing == nil {
			continue
		}
		out = append(out, resource{
			rc:         rc,
			action:     action,
			beforeMask: mergeMasks(rc.Change.BeforeSensitive, s.mask(rc.ProviderName, rc.Mode, rc.Type, rc.Change.Before)),
			afterMask:  mergeMasks(rc.Change.AfterSensitive, s.mask(rc.ProviderName, rc.Mode, rc.Type, rc.Change.After)),
		})
	}
	return out
}

func counts(rs []resource) model.SummaryCounts {
	var c model.SummaryCounts
	for _, r := range rs {
		switch r.action {
		case ActionCreate:
			c.Add++
		case ActionUpdate:
			c.Change++
		case ActionDelete:
			c.Destroy++
		case ActionReplace:
			c.Add++
			c.Destroy++
		}
		if r.rc.Change.Importing != nil {
			c.Import++
		}
	}
	return c
}

// Structured builds the structured summary. Values are copied untruncated; apply
// Limit after redaction, never before, so a cut can't expose part of a secret the
// scrubber would no longer recognise.
func Structured(p *Plan, s *Schemas) model.StructuredSummary {
	rs := resources(p, s)
	out := model.StructuredSummary{Counts: counts(rs), Resources: []model.ResourceChange{}}
	for _, r := range rs {
		action := r.action
		switch {
		case action == actionForget:
			action = ActionNoOp
		case action == ActionNoOp && r.rc.Change.Importing != nil:
			action = ActionImport
		}
		out.Resources = append(out.Resources, model.ResourceChange{
			Address:           r.rc.Address,
			Action:            action,
			ChangedAttributes: changedAttributes(r),
			Values:            safeValues(r),
		})
	}
	return out
}

// changedAttributes lists the top-level attributes whose value changes, including
// those that become unknown.
func changedAttributes(r resource) []string {
	c := r.rc.Change
	before, _ := c.Before.(map[string]any)
	after, _ := c.After.(map[string]any)
	var names []string
	switch r.action {
	case ActionCreate, ActionUpdate, ActionReplace, ActionRead:
		keys := map[string]bool{}
		for k := range before {
			keys[k] = true
		}
		for k := range after {
			keys[k] = true
		}
		if u, ok := c.AfterUnknown.(map[string]any); ok {
			for k := range u {
				keys[k] = true
			}
		}
		for k := range keys {
			unknown := maskAny(maskChild(c.AfterUnknown, k))
			if r.action == ActionCreate {
				if after[k] != nil || unknown {
					names = append(names, k)
				}
				continue
			}
			if unknown || !reflect.DeepEqual(before[k], after[k]) {
				names = append(names, k)
			}
		}
	}
	sort.Strings(names)
	if names == nil {
		names = []string{}
	}
	return names
}

// safeValues returns the top-level attributes that carry no sensitivity mark, no
// schema sensitivity, and no unknown part anywhere inside them. For a delete these
// are the prior values; otherwise the planned ones.
func safeValues(r resource) map[string]any {
	c := r.rc.Change
	val, mask, unknown := c.After, r.afterMask, c.AfterUnknown
	if r.action == ActionDelete || r.action == actionForget {
		val, mask, unknown = c.Before, r.beforeMask, nil
	}
	if maskIsTrue(mask) || maskIsTrue(unknown) {
		return nil
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]any{}
	for k, v := range obj {
		if v == nil || maskAny(maskChild(mask, k)) || maskAny(maskChild(unknown, k)) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Limits bounds the size of what a unit returns.
type Limits struct {
	// MaxResources caps the resources listed in the structured summary.
	MaxResources int
	// MaxValues caps the values kept per resource.
	MaxValues int
	// MaxString caps every string in the structured summary, in bytes.
	MaxString int
	// MaxDepth caps nesting inside a value.
	MaxDepth int
	// MaxChangedAttributes caps changed_attributes per resource.
	MaxChangedAttributes int
	// MaxText caps the plan text, in bytes.
	MaxText int
}

// DefaultLimits are the limits the runner applies.
var DefaultLimits = Limits{
	MaxResources:         5000,
	MaxValues:            100,
	MaxString:            256,
	MaxDepth:             6,
	MaxChangedAttributes: 200,
	MaxText:              1 << 20,
}

// Limit applies length limits to a redacted structured summary.
func Limit(s model.StructuredSummary, lim Limits) model.StructuredSummary {
	if len(s.Resources) > lim.MaxResources {
		s.Resources = s.Resources[:lim.MaxResources]
	}
	for i := range s.Resources {
		r := &s.Resources[i]
		r.Address = cutString(r.Address, lim.MaxString)
		if len(r.ChangedAttributes) > lim.MaxChangedAttributes {
			r.ChangedAttributes = r.ChangedAttributes[:lim.MaxChangedAttributes]
		}
		for j, a := range r.ChangedAttributes {
			r.ChangedAttributes[j] = cutString(a, lim.MaxString)
		}
		if r.Values == nil {
			continue
		}
		keys := make([]string, 0, len(r.Values))
		for k := range r.Values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		vals := map[string]any{}
		for _, k := range keys {
			if len(vals) == lim.MaxValues {
				break
			}
			vals[cutString(k, lim.MaxString)] = limitValue(r.Values[k], lim, 1)
		}
		r.Values = vals
	}
	return s
}

const truncatedValue = "(truncated)"

func limitValue(v any, lim Limits, depth int) any {
	switch t := v.(type) {
	case string:
		return cutString(t, lim.MaxString)
	case json.Number:
		return json.Number(cutString(string(t), lim.MaxString))
	case map[string]any:
		if depth >= lim.MaxDepth {
			return truncatedValue
		}
		out := map[string]any{}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if len(out) == lim.MaxValues {
				break
			}
			out[cutString(k, lim.MaxString)] = limitValue(t[k], lim, depth+1)
		}
		return out
	case []any:
		if depth >= lim.MaxDepth {
			return truncatedValue
		}
		n := min(len(t), lim.MaxValues)
		out := make([]any, n)
		for i := range n {
			out[i] = limitValue(t[i], lim, depth+1)
		}
		return out
	}
	return v
}

func cutString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "...(truncated)"
	cut := max(n-len(mark), 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}
