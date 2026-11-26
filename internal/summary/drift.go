package summary

import (
	"fmt"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Drift: what a refresh found changed outside OpenTofu since the last apply. A
// refresh-only plan has no resource changes; its data is resource_drift (each
// object's stored values before and refreshed values after, with their masks) and
// the output values that change with them. The same structural rules as for a
// plan apply: nothing under a mask or a schema-sensitive attribute is rendered.

// driftHeadings name what happened to an object outside OpenTofu, in OpenTofu's
// own words.
var driftHeadings = map[string]string{
	ActionUpdate: "has changed",
	ActionDelete: "has been deleted",
}

// driftCounts counts the objects changed and deleted outside OpenTofu.
func driftCounts(rs []resource) (changed, deleted int) {
	for _, r := range rs {
		if r.action == ActionDelete {
			deleted++
		} else {
			changed++
		}
	}
	return changed, deleted
}

// DriftSection renders the objects that changed outside OpenTofu, or "" when
// none did. The result is untruncated; redact it, then truncate it.
func DriftSection(p *Plan, s *Schemas) string {
	rs := resourcesOf(p.ResourceDrift, s)
	if len(rs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Objects have changed outside of OpenTofu since the last apply:\n")
	for _, r := range rs {
		b.WriteString("\n")
		writeDriftResource(&b, r)
	}
	return b.String()
}

// writeDriftResource is writeResource with the drift heading: the attribute
// lines, and the masks they honour, are the plan's.
func writeDriftResource(b *strings.Builder, r resource) {
	var body strings.Builder
	writeResource(&body, r)
	lines := body.String()
	if i := strings.IndexByte(lines, '\n'); i >= 0 {
		lines = lines[i+1:]
	}
	heading, ok := driftHeadings[r.action]
	if !ok {
		heading = "has changed"
	}
	fmt.Fprintf(b, "  # %s %s\n", cleanText(r.rc.Address), heading)
	b.WriteString(lines)
}

// DriftText renders the result of a refresh-only drift check for one unit: the
// objects that changed outside OpenTofu and the output values that change with
// them. It never renders a value under a mask. The result is untruncated;
// redact it, then truncate it.
func DriftText(p *Plan, s *Schemas) string {
	rs := resourcesOf(p.ResourceDrift, s)
	outputs := outputChanges(p)
	if len(rs) == 0 && len(outputs) == 0 {
		return "No drift. Live infrastructure matches the recorded state.\n"
	}
	var b strings.Builder
	b.WriteString(DriftSection(p, s))
	if len(outputs) > 0 {
		if len(rs) > 0 {
			b.WriteString("\n")
		}
		b.WriteString("Output values that change with the refreshed state:\n")
		for _, o := range outputs {
			b.WriteString(o)
		}
	}
	changed, deleted := driftCounts(rs)
	fmt.Fprintf(&b, "\nDrift: %d changed and %d deleted outside OpenTofu, %d output value(s) changed. State was not modified.\n",
		changed, deleted, len(outputs))
	return b.String()
}

// DriftStructured is the structured summary of a refresh-only drift check: one
// entry per object that changed (action update) or was deleted (action delete)
// outside OpenTofu, with the names of the changed attributes and only
// non-sensitive values. Counts: change for changed objects, destroy for deleted
// ones. Values are copied untruncated; apply Limit after redaction.
func DriftStructured(p *Plan, s *Schemas) model.StructuredSummary {
	rs := resourcesOf(p.ResourceDrift, s)
	out := model.StructuredSummary{Resources: []model.ResourceChange{}}
	out.Counts.Change, out.Counts.Destroy = driftCounts(rs)
	for _, r := range rs {
		action := r.action
		if action != ActionDelete {
			// Anything else a refresh reports is a change to the object.
			action = ActionUpdate
			r.action = ActionUpdate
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
