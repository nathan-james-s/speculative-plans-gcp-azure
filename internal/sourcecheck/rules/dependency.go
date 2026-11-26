package rules

import (
	"fmt"
	"path"
	"slices"

	"github.com/zclconf/go-cty/cty"
)

// The cross-workspace dependency rule (FR-014, FR-043; spec US5 scenario 6).
//
// A Terragrunt `dependency` reads the outputs of another unit from that unit's
// state. A plan identity can read only its own workspace's state, so a
// dependency on a unit of another workspace must supply stand-in outputs
// (mock_outputs) that Terragrunt may use for `plan`. Dependencies inside the
// workspace resolve from real state instead.
//
// The static check applies the rule wherever it can tell the workspaces apart
// (Input.SameWorkspace). The runner applies the same rule again after
// rendering, when it knows every dependency's real state location; it uses
// MockProblem and DependencyMessage so both say the same thing.

// MockFix is the instruction every message ends with when a dependency has no
// usable stand-in outputs.
const MockFix = `add mock outputs: mock_outputs = { ... } and mock_outputs_allowed_terraform_commands = ["plan"]`

// MockSettings are a dependency block's stand-in output settings.
type MockSettings struct {
	// SkipOutputs is skip_outputs = true: Terragrunt never reads the outputs.
	SkipOutputs bool
	// HasMocks reports that mock_outputs is set and not null.
	HasMocks bool
	// AllowedCommands is mock_outputs_allowed_terraform_commands. Nil means
	// unset, which Terragrunt treats as "every command".
	AllowedCommands []string
	// AllowedCommandsUnknown means the list is set but is not a static list of
	// strings.
	AllowedCommandsUnknown bool
	// MergeStrategy is mock_outputs_merge_strategy_with_state; nil when unset.
	MergeStrategy *string
	// MergeStrategyUnknown means it is set but is not a static string.
	MergeStrategyUnknown bool
	// MergeWithState is mock_outputs_merge_with_state; nil when unset.
	MergeWithState *bool
	// MergeWithStateUnknown means it is set but is not a static bool.
	MergeWithStateUnknown bool
}

// MockProblem says what a dependency whose real outputs can't be read must
// change so that a plan uses its stand-in outputs, or "" if nothing.
func MockProblem(m MockSettings) string {
	if m.SkipOutputs {
		return ""
	}
	if !m.HasMocks {
		return MockFix
	}
	if m.AllowedCommandsUnknown {
		return `set mock_outputs_allowed_terraform_commands to a literal list that includes "plan"`
	}
	if m.AllowedCommands != nil && !slices.Contains(m.AllowedCommands, "plan") {
		return `include "plan" in mock_outputs_allowed_terraform_commands`
	}
	if m.MergeStrategyUnknown || (m.MergeStrategy != nil && *m.MergeStrategy != "no_merge") {
		return `remove mock_outputs_merge_strategy_with_state, which reads the dependency's state`
	}
	if m.MergeWithStateUnknown || (m.MergeWithState != nil && *m.MergeWithState) {
		return `remove mock_outputs_merge_with_state, which reads the dependency's state`
	}
	return ""
}

// OtherWorkspaceReason explains why a dependency's outputs can't be read: its
// unit belongs to another workspace. workspace is the workspace being planned,
// or "" when it isn't known.
func OtherWorkspaceReason(workspace string) string {
	if workspace == "" {
		return "which is in another workspace and whose state this plan cannot read"
	}
	return fmt.Sprintf("which is in a workspace other than %s and whose state this plan cannot read", workspace)
}

// DependencyMessage is the message for a dependency whose outputs can't be read
// and whose stand-in outputs can't be used. reason starts with "which".
func DependencyMessage(name, target, reason, problem string) string {
	return fmt.Sprintf("dependency %q reads outputs of %s, %s; %s", name, target, reason, problem)
}

// tgDependency resolves a dependency's unit and applies the cross-workspace rule:
// outputs of a unit in another workspace can't be read, so the dependency must
// supply mock outputs that are allowed for plan.
func (b *bundle) tgDependency(file string, d *Block, s *scope) {
	add := b.adder(file)
	line := d.Range.Start.Line
	name := ""
	if len(d.Labels) > 0 {
		name = d.Labels[0]
	}
	attrs, _, _ := d.Body.Split(nil)
	by := map[string]*Attr{}
	for _, a := range attrs {
		by[a.Name] = a
	}
	// A dependency is skipped only when enabled is false in every way the check can
	// evaluate it. An enabled flag it cannot evaluate, or that was computed from a
	// path function, may be true when Terragrunt runs, so the dependency is checked.
	if en := by["enabled"]; en != nil {
		if vs, ok := s.bools(en.Expr); ok && !slices.Contains(vs, true) {
			return
		}
	}
	cp := by["config_path"]
	if cp == nil {
		add(line, PathTarget, fmt.Sprintf("dependency %q needs a config_path", name))
		return
	}
	var problem *string
	for _, target := range b.tgPath(cp.Expr, s, s.tgDir, "config_path of dependency "+name, cp.Range.Start.Line, add) {
		if KindOf(target).IsTerragrunt() && b.parsed[target] != nil {
			target = path.Dir(target)
		}
		if b.parsed[path.Join(target, "terragrunt.hcl")] == nil && b.parsed[path.Join(target, "terragrunt.hcl.json")] == nil {
			add(cp.Range.Start.Line, PathTarget, fmt.Sprintf("dependency %q points at %s, which has no terragrunt.hcl in the bundle", name, target))
			continue
		}
		if b.in.SameWorkspace != nil && b.in.SameWorkspace(target) {
			continue
		}
		if problem == nil {
			p := MockProblem(staticMockSettings(by, s))
			problem = &p
		}
		if *problem != "" {
			add(line, TGDependencyMocks, DependencyMessage(name, target, OtherWorkspaceReason(b.in.Workspace), *problem))
		}
	}
}

// staticMockSettings reads a dependency block's mock settings from its syntax.
// A setting that can't be evaluated statically, or that can take more than one
// value, is reported as unknown, except mock_outputs itself, whose content
// Terragrunt evaluates later; there, every value must be non-null. A value
// computed from a path function is unknown.
func staticMockSettings(by map[string]*Attr, s *scope) MockSettings {
	var m MockSettings
	if so := by["skip_outputs"]; so != nil {
		if vs, ok := s.bools(so.Expr); ok && !slices.Contains(vs, false) {
			m.SkipOutputs = true
		}
	}
	if mo := by["mock_outputs"]; mo != nil {
		m.HasMocks = true
		if vs, ok := s.evalAll(mo.Expr); ok {
			for _, v := range vs {
				if v.IsNull() {
					m.HasMocks = false
				}
			}
		}
	}
	if cmds := by["mock_outputs_allowed_terraform_commands"]; cmds != nil {
		vs, ok := s.values(cmds.Expr)
		if !ok || len(vs) != 1 || vs[0].IsNull() || !vs[0].CanIterateElements() {
			m.AllowedCommandsUnknown = true
		} else {
			m.AllowedCommands = []string{}
			for it := vs[0].ElementIterator(); it.Next(); {
				_, e := it.Element()
				if e.IsNull() || e.Type() != cty.String {
					m.AllowedCommandsUnknown = true
					continue
				}
				m.AllowedCommands = append(m.AllowedCommands, e.AsString())
			}
		}
	}
	if ms := by["mock_outputs_merge_strategy_with_state"]; ms != nil {
		if vs, ok := s.strings(ms.Expr); ok && len(vs) == 1 {
			m.MergeStrategy = &vs[0]
		} else {
			m.MergeStrategyUnknown = true
		}
	}
	if mw := by["mock_outputs_merge_with_state"]; mw != nil {
		if vs, ok := s.values(mw.Expr); ok && len(vs) == 1 && !vs[0].IsNull() && vs[0].Type() == cty.Bool {
			b := vs[0].True()
			m.MergeWithState = &b
		} else {
			m.MergeWithStateUnknown = true
		}
	}
	return m
}
