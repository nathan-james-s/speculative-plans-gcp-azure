package summary

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	sensitiveText = "(sensitive value)"
	unknownText   = "(known after apply)"
)

// Text renders the plan text for one unit from plan data. It never renders a value
// under a mask. The result is untruncated; redact it, then truncate it.
func Text(p *Plan, s *Schemas) string {
	rs := resources(p, s)
	var b strings.Builder
	outputs := outputChanges(p)
	if len(rs) == 0 && len(outputs) == 0 {
		b.WriteString("No changes. Your infrastructure matches the configuration.\n")
		return b.String()
	}
	if len(rs) > 0 {
		b.WriteString("OpenTofu will perform the following actions:\n")
		for _, r := range rs {
			b.WriteString("\n")
			writeResource(&b, r)
		}
	}
	if len(outputs) > 0 {
		b.WriteString("\nChanges to Outputs:\n")
		for _, o := range outputs {
			b.WriteString(o)
		}
	}
	c := counts(rs)
	b.WriteString("\nPlan: ")
	if c.Import > 0 {
		fmt.Fprintf(&b, "%d to import, ", c.Import)
	}
	fmt.Fprintf(&b, "%d to add, %d to change, %d to destroy.\n", c.Add, c.Change, c.Destroy)
	return b.String()
}

var headings = map[string]struct{ verb, symbol string }{
	ActionCreate:  {"will be created", "+"},
	ActionUpdate:  {"will be updated in-place", "~"},
	ActionDelete:  {"will be destroyed", "-"},
	ActionReplace: {"must be replaced", "-/+"},
	ActionRead:    {"will be read during apply", "<="},
	ActionNoOp:    {"will be imported", " "},
	actionForget:  {"will be removed from state but not destroyed", "."},
}

func writeResource(b *strings.Builder, r resource) {
	h := headings[r.action]
	c := r.rc.Change
	fmt.Fprintf(b, "  # %s %s\n", cleanText(r.rc.Address), h.verb)
	if c.Importing != nil && r.action != ActionNoOp {
		b.WriteString("  # (imported)\n")
	}
	kind := "resource"
	if r.rc.Mode == "data" {
		kind = "data"
	}
	fmt.Fprintf(b, "  %s %s %s %s {\n", h.symbol, kind, quote(r.rc.Type), quote(r.rc.Name))

	before, _ := c.Before.(map[string]any)
	after, _ := c.After.(map[string]any)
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
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)

	unchanged := 0
	for _, k := range names {
		bv, av := before[k], after[k]
		bm, am := maskChild(r.beforeMask, k), maskChild(r.afterMask, k)
		au := maskChild(c.AfterUnknown, k)
		unknown := maskAny(au)
		switch r.action {
		case ActionCreate, ActionRead:
			if av == nil && !unknown {
				continue
			}
			fmt.Fprintf(b, "      + %s = %s\n", key(k), render(av, am, au))
		case ActionDelete, actionForget:
			if bv == nil {
				continue
			}
			fmt.Fprintf(b, "      - %s = %s\n", key(k), render(bv, bm, nil))
		default: // update, replace, import
			if !unknown && jsonEqual(bv, av) && maskAny(bm) == maskAny(am) {
				unchanged++
				continue
			}
			switch {
			case bv == nil:
				fmt.Fprintf(b, "      + %s = %s\n", key(k), render(av, am, au))
			case av == nil && !unknown:
				fmt.Fprintf(b, "      - %s = %s\n", key(k), render(bv, bm, nil))
			default:
				fmt.Fprintf(b, "      ~ %s = %s -> %s\n", key(k), render(bv, bm, nil), render(av, am, au))
			}
		}
	}
	if unchanged > 0 {
		fmt.Fprintf(b, "        # (%d unchanged attributes hidden)\n", unchanged)
	}
	b.WriteString("    }\n")
}

func outputChanges(p *Plan) []string {
	names := make([]string, 0, len(p.OutputChanges))
	for n, oc := range p.OutputChanges {
		if a := classify(oc); a != ActionNoOp {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		oc := p.OutputChanges[n]
		switch classify(oc) {
		case ActionCreate:
			out = append(out, fmt.Sprintf("  + %s = %s\n", key(n), render(oc.After, oc.AfterSensitive, oc.AfterUnknown)))
		case ActionDelete:
			out = append(out, fmt.Sprintf("  - %s = %s\n", key(n), render(oc.Before, oc.BeforeSensitive, nil)))
		default:
			out = append(out, fmt.Sprintf("  ~ %s = %s -> %s\n", key(n),
				render(oc.Before, oc.BeforeSensitive, nil), render(oc.After, oc.AfterSensitive, oc.AfterUnknown)))
		}
	}
	return out
}

// render prints a value on one line, never printing anything under a mask.
func render(v any, mask, unknown any) string {
	if maskIsTrue(mask) {
		return sensitiveText
	}
	if maskIsTrue(unknown) {
		return unknownText
	}
	switch t := v.(type) {
	case nil:
		return "null"
	case string:
		return quote(t)
	case json.Number:
		return cleanText(string(t))
	case bool:
		if t {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			parts[i] = render(e, maskChild(mask, i), maskChild(unknown, i))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		ks := make([]string, 0, len(t))
		for k := range t {
			ks = append(ks, k)
		}
		if u, ok := unknown.(map[string]any); ok {
			for k := range u {
				if _, seen := t[k]; !seen && maskAny(u[k]) {
					ks = append(ks, k)
				}
			}
		}
		sort.Strings(ks)
		parts := make([]string, len(ks))
		for i, k := range ks {
			parts[i] = key(k) + " = " + render(t[k], maskChild(mask, k), maskChild(unknown, k))
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	return quote(fmt.Sprint(v))
}

func jsonEqual(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

func key(k string) string {
	if identifier.MatchString(k) {
		return k
	}
	return quote(k)
}

// quote prints a string as a JSON string literal, so control characters, quotes,
// and line separators can't break out of it, and escapes bidirectional controls.
func quote(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // encoding a string can't fail
	return escapeBidi(strings.TrimSuffix(buf.String(), "\n"))
}

// cleanText escapes control, line-separator, and bidirectional characters in text
// that is printed unquoted, such as resource addresses.
func cleanText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || isBidiOrSeparator(r) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func escapeBidi(s string) string {
	if !strings.ContainsFunc(s, isBidiOrSeparator) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isBidiOrSeparator(r) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isBidiOrSeparator(r rune) bool {
	switch {
	case r == 0x2028, r == 0x2029, r == 0x200e, r == 0x200f, r == 0x061c:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}
