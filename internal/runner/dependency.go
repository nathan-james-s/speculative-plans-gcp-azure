package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// Terragrunt dependencies (FR-043, T078; spec US5 scenario 6).
//
// A `dependency` block makes Terragrunt read another unit's outputs from that
// unit's state. Same-workspace dependencies resolve from real state; any other
// dependency must use its stand-in outputs (mock_outputs). The source check
// can't tell the two apart, because a unit's state location is known only after
// rendering, and rendering may only run after the source check. So:
//
//  1. The source check runs with a SameWorkspace predicate that records every
//     dependency target in the bundle and defers the decision. That list is
//     complete: it covers every file Terragrunt could evaluate, including
//     included files and files read with read_terragrunt_config, and every
//     target must be a unit inside the bundle.
//  2. After the location rule, the runner renders each target (dependency
//     outputs skipped, as for every render), extracts its state location, and
//     denies any dependency of a planned unit whose state is not registered to
//     this workspace and whose stand-in outputs can't be used for a plan.
//  3. Before init, it checks which targets have state. Terragrunt is allowed to
//     read real outputs only when every dependency target in the bundle is
//     registered to this workspace and has state. Terragrunt reads outputs of
//     every dependency a configuration evaluates, with no way to pick, so a
//     single target outside the workspace means no outputs are read at all
//     (--no-dependency-outputs) and every dependency must have usable mocks.
//
// Reading outputs stays read-only: Terragrunt runs `init` (given -lock=false
// through TF_CLI_ARGS_init, which only the runner sets) and `output` in a copy
// of the dependency, and existence was checked first, so no backend ever has to
// create an empty state. The identity's own permissions back this up.

// depBlock is one enabled `dependency` block of a rendered Terragrunt unit.
type depBlock struct {
	name   string
	target string // the dependency's unit directory, relative to the bundle root
	mocks  rules.MockSettings
}

// depTarget is what the runner knows about one dependency target.
type depTarget struct {
	ref    model.StateRef
	inWS   bool // its state location is registered to this workspace
	exists bool // its state object exists (checked only when inWS)
	// reason, when its outputs can't be read, says why (rules.DependencyMessage).
	reason string
}

// Reasons a dependency's outputs can't be read, completing "reads outputs of X, ...".
const (
	reasonNoLocation = "whose state location could not be determined, so its outputs can't be read"
	reasonNoState    = "which has no state yet, so its outputs can't be read"
	reasonMixed      = "whose real outputs this run can't use, because another dependency in the bundle is outside this workspace or has no state"
)

// targetRecorder is the source check's SameWorkspace predicate during the
// runner's check: it records each dependency target and defers the decision to
// the dependency gate.
type targetRecorder struct {
	mu   sync.Mutex
	dirs map[string]bool
}

func (r *targetRecorder) record(dir string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dirs == nil {
		r.dirs = map[string]bool{}
	}
	r.dirs[dir] = true
	return true
}

func (r *targetRecorder) has(dir string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dirs[dir]
}

func (r *targetRecorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.dirs))
	for d := range r.dirs {
		out = append(out, d)
	}
	return out
}

// renderedDependency is a `dependency` block in `terragrunt render --format json`.
// Unset settings render as null.
type renderedDependency struct {
	ConfigPath      *string         `json:"config_path"`
	Enabled         *bool           `json:"enabled"`
	MockOutputs     json.RawMessage `json:"mock_outputs"`
	AllowedCommands json.RawMessage `json:"mock_outputs_allowed_terraform_commands"`
	MergeStrategy   json.RawMessage `json:"mock_outputs_merge_strategy_with_state"`
	MergeWithState  json.RawMessage `json:"mock_outputs_merge_with_state"`
	Skip            json.RawMessage `json:"skip"`
}

func isNull(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

// mockSettings reads a rendered block's stand-in output settings. Rendered
// values are final, so anything of an unexpected type counts as unknown.
func (d renderedDependency) mockSettings() rules.MockSettings {
	var m rules.MockSettings
	var skip bool
	if !isNull(d.Skip) && json.Unmarshal(d.Skip, &skip) == nil && skip {
		m.SkipOutputs = true
	}
	m.HasMocks = !isNull(d.MockOutputs)
	if !isNull(d.AllowedCommands) {
		var cmds []string
		if err := json.Unmarshal(d.AllowedCommands, &cmds); err != nil {
			m.AllowedCommandsUnknown = true
		} else {
			m.AllowedCommands = append([]string{}, cmds...)
		}
	}
	if !isNull(d.MergeStrategy) {
		var s string
		if err := json.Unmarshal(d.MergeStrategy, &s); err != nil {
			m.MergeStrategyUnknown = true
		} else {
			m.MergeStrategy = &s
		}
	}
	if !isNull(d.MergeWithState) {
		var b bool
		if err := json.Unmarshal(d.MergeWithState, &b); err != nil {
			m.MergeWithStateUnknown = true
		} else {
			m.MergeWithState = &b
		}
	}
	return m
}

// parseDependencies returns the enabled dependency blocks of a rendered unit.
// rootDirs are the absolute forms of the bundle root, against which an absolute
// config_path is resolved. Anything it can't account for is an error, so the
// gate fails closed.
func parseDependencies(rendered []byte, rootDirs []string, unitDir string) ([]depBlock, error) {
	var doc struct {
		Dependency map[string]renderedDependency `json:"dependency"`
	}
	if err := json.Unmarshal(rendered, &doc); err != nil {
		return nil, errors.New("the rendered configuration could not be read")
	}
	names := make([]string, 0, len(doc.Dependency))
	for n := range doc.Dependency {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []depBlock
	for _, name := range names {
		d := doc.Dependency[name]
		if d.Enabled != nil && !*d.Enabled {
			continue
		}
		if d.ConfigPath == nil || *d.ConfigPath == "" {
			return nil, fmt.Errorf("dependency %q has no config_path", name)
		}
		target, ok := dependencyDir(*d.ConfigPath, rootDirs, unitDir)
		if !ok {
			return nil, fmt.Errorf("dependency %q points outside the bundle", name)
		}
		out = append(out, depBlock{name: name, target: target, mocks: d.mockSettings()})
	}
	return out, nil
}

// dependencyDir turns a rendered config_path into a bundle-relative unit
// directory.
func dependencyDir(configPath string, rootDirs []string, unitDir string) (string, bool) {
	var rel string
	if filepath.IsAbs(configPath) {
		found := false
		for _, root := range rootDirs {
			r, err := filepath.Rel(root, filepath.Clean(configPath))
			if err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				rel, found = filepath.ToSlash(r), true
				break
			}
		}
		if !found {
			return "", false
		}
	} else {
		rel = path.Join(unitDir, filepath.ToSlash(configPath))
	}
	if strings.HasSuffix(rel, ".hcl") || strings.HasSuffix(rel, ".hcl.json") {
		rel = path.Dir(rel)
	}
	return cleanScope(rel)
}

// capturingRenderer keeps each unit's rendered configuration, which the
// dependency gate reads. It renders nothing itself.
type capturingRenderer struct {
	inner locate.Renderer
	mu    sync.Mutex
	out   map[string][]byte
}

func (c *capturingRenderer) Render(ctx context.Context, bundleRoot, unitDir string) ([]byte, []byte, error) {
	rendered, stderr, err := c.inner.Render(ctx, bundleRoot, unitDir)
	if key, ok := cleanScope(unitDir); ok && err == nil {
		c.mu.Lock()
		if c.out == nil {
			c.out = map[string][]byte{}
		}
		c.out[key] = rendered
		c.mu.Unlock()
	}
	return rendered, stderr, err
}

// rendered returns the configuration last rendered for a clean unit directory.
func (c *capturingRenderer) rendered(unitDir string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.out[unitDir]
	return b, ok
}

// rootDirs returns the bundle root as Terragrunt may report it: as configured,
// and with symbolic links resolved.
func (p *pipeline) rootDirs() []string {
	dirs := []string{p.root}
	if real, err := filepath.EvalSymlinks(p.root); err == nil && real != p.root {
		dirs = append(dirs, real)
	}
	return dirs
}

// checkDependencies is the location half of the dependency gate (step 4). It
// finds every dependency target, extracts its state location, and denies a
// dependency of a planned unit that points outside this workspace without
// usable stand-in outputs. It reads no state.
func (p *pipeline) checkDependencies(ctx context.Context, units []*unitRun, r *capturingRenderer) *stop {
	p.targets = map[string]*depTarget{}
	located := map[string]model.StateRef{}
	for _, u := range units {
		located[u.unit.Dir] = u.ref
	}
	var problems []string
	all := map[string]bool{}
	for _, d := range p.recorded.all() {
		all[d] = true
	}
	for _, u := range units {
		if !u.unit.Terragrunt {
			continue
		}
		rendered, ok := r.rendered(u.unit.Dir)
		if !ok {
			problems = append(problems, fmt.Sprintf("unit %q: its configuration was not rendered, so its dependencies can't be checked", u.unit.Dir))
			continue
		}
		blocks, err := parseDependencies(rendered, p.rootDirs(), u.unit.Dir)
		if err != nil {
			problems = append(problems, fmt.Sprintf("unit %q: %v", u.unit.Dir, err))
			continue
		}
		u.depends = blocks
		for _, b := range blocks {
			all[b.target] = true
		}
	}
	targets := make([]string, 0, len(all))
	for d := range all {
		targets = append(targets, d)
	}
	sort.Strings(targets)
	for _, dir := range targets {
		t := &depTarget{}
		p.targets[dir] = t
		ref, ok := located[dir]
		if !ok {
			var err error
			ref, err = p.deps.Locator.StateRef(ctx, p.root, locate.Unit{Dir: dir, Terragrunt: true}, r)
			if deadlinePassed(ctx) {
				return timedOut()
			}
			if err != nil {
				t.reason = reasonNoLocation
				continue
			}
		}
		t.ref = ref
		if loc, ok := model.Lookup(p.cfg.Locations, ref); ok && loc.Workspace == p.cfg.Workspace {
			t.inWS = true
		} else {
			t.reason = rules.OtherWorkspaceReason(p.cfg.Workspace)
		}
	}
	for _, u := range units {
		for _, b := range u.depends {
			t := p.targets[b.target]
			if t.inWS {
				continue
			}
			if problem := rules.MockProblem(b.mocks); problem != "" {
				problems = append(problems, fmt.Sprintf("unit %q: %s", u.unit.Dir, rules.DependencyMessage(b.name, b.target, t.reason, problem)))
			}
		}
	}
	if len(problems) > 0 {
		return dependencyDenial(problems)
	}
	return nil
}

func dependencyDenial(problems []string) *stop {
	msg := "A dependency's outputs can't be read in this workspace:\n" + strings.Join(problems, "\n")
	return denied(apierr.CheckLocationRule, redact.Truncate(msg, maxErrorText))
}

// decideOutputs is the state half of the dependency gate (step 6, before init).
// stateOf reports whether a state object exists; it is called only for targets
// registered to this workspace. It marks the units whose dependencies are read
// from real state, and denies a dependency that must use mocks but can't.
func (p *pipeline) decideOutputs(ctx context.Context, units []*unitRun, stateOf func(context.Context, model.StateRef) (bool, error)) *stop {
	allReadable := true
	dirs := make([]string, 0, len(p.targets))
	for d := range p.targets {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		t := p.targets[d]
		if t.inWS {
			exists, err := stateOf(ctx, t.ref)
			if err != nil {
				return failed("Whether a dependency has state could not be checked.")
			}
			t.exists = exists
			if !exists {
				t.reason = reasonNoState
			}
		}
		if !t.inWS || !t.exists {
			allReadable = false
		}
	}
	var problems []string
	for _, u := range units {
		if len(u.depends) == 0 {
			continue
		}
		complete := true
		for _, b := range u.depends {
			// Every target Terragrunt may read must have been seen by the source
			// check; otherwise its list is not known to be complete.
			if !p.recorded.has(b.target) {
				complete = false
			}
		}
		if allReadable && complete {
			u.realOutputs = true
			continue
		}
		for _, b := range u.depends {
			problem := rules.MockProblem(b.mocks)
			if problem == "" {
				continue
			}
			reason := p.targets[b.target].reason
			if reason == "" {
				reason = reasonMixed
			}
			problems = append(problems, fmt.Sprintf("unit %q: %s", u.unit.Dir, rules.DependencyMessage(b.name, b.target, reason, problem)))
		}
	}
	if len(problems) > 0 {
		return dependencyDenial(problems)
	}
	return nil
}

// readDependencies reports whether any unit reads real dependency outputs.
func readDependencies(units []*unitRun) bool {
	for _, u := range units {
		if u.realOutputs {
			return true
		}
	}
	return false
}
