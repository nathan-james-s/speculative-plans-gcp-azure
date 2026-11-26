package cli

import (
	"context"
	"path"
	"slices"
	"sort"
	"sync"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// Terragrunt dependencies and the local check (FR-043; spec US5 scenario 6).
//
// A `dependency` on a unit in another workspace must supply stand-in outputs
// that a plan may use, because a plan identity can't read another workspace's
// state. A dependency inside the workspace needs none: the runner reads the
// real outputs from state. Which it is depends on the dependency's state
// location, which is known only after rendering, and rendering may only run
// after the source check has passed. So the CLI, like the runner
// (internal/runner/dependency.go), checks in two steps:
//
//  1. The source check runs with a SameWorkspace predicate that records every
//     dependency target and leaves the decision open. Every other rule applies
//     in full, and nothing is rendered unless this pass is clean.
//  2. Once each planned unit's workspace is resolved, the CLI renders each
//     dependency target locally, resolves its state location, and runs the
//     check again for each planned workspace with a predicate that says "other
//     workspace" only when that is certain: the target's location resolves to a
//     different workspace, to one the caller is not assigned to, or to none.
//     Findings of the dependency rule in a planned unit's own files are then
//     reported, and nothing is sent.
//
// Anything the CLI can't know is left to the runner, which applies the rule
// again with the real state locations before anything reads state: a target
// whose location can't be determined or resolved, a dependency declared in a
// shared included file, a target in the workspace with no state yet, and
// Terragrunt's rule that one target outside the workspace means no outputs are
// read at all.

// depRecorder is the first pass's SameWorkspace predicate: it records each
// dependency target and defers the decision.
type depRecorder struct {
	mu   sync.Mutex
	dirs map[string]bool
}

func (r *depRecorder) record(dir string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dirs == nil {
		r.dirs = map[string]bool{}
	}
	r.dirs[dir] = true
	return true
}

func (r *depRecorder) targets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.dirs))
	for d := range r.dirs {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// depWorkspace is what the CLI knows about a dependency target's workspace.
type depWorkspace struct {
	known     bool
	workspace string // "" when known: in no workspace the caller holds, or in none
}

// differs reports whether the target is certainly outside workspace ws.
func (d depWorkspace) differs(ws string) bool {
	return d.known && d.workspace != ws
}

// dependencyCheck is the second step: it denies, with the source check's own
// findings, a dependency of a planned unit whose target is certainly in another
// workspace and has no usable stand-in outputs. It must only run on a tree whose
// first check passed.
func (a *App) dependencyCheck(ctx context.Context, c *Client, t *workTree, cfg Config, targets []target) error {
	deps := t.deps.targets()
	if len(deps) == 0 {
		return nil
	}
	where := a.dependencyWorkspaces(ctx, c, t, deps)
	cat, err := cfg.catalog()
	if err != nil {
		return err
	}
	unitsByWS := map[string][]string{}
	for _, x := range targets {
		unitsByWS[x.Workspace] = append(unitsByWS[x.Workspace], x.Unit)
	}
	var findings []apierr.Finding
	for _, ws := range sortedKeys(unitsByWS) {
		res, err := a.Checker.Check(t.dir, cat, sourcecheck.Options{
			Workspace:     ws,
			SameWorkspace: func(dir string) bool { return !where[dir].differs(ws) },
		})
		if err != nil {
			return withCode(ExitError, err)
		}
		for _, f := range res.Findings {
			if f.Rule == rules.TGDependencyMocks && slices.Contains(unitsByWS[ws], path.Dir(f.File)) {
				findings = append(findings, f)
			}
		}
	}
	if len(findings) > 0 {
		return withCode(ExitDenied, &checkFailedError{findings: findings})
	}
	return nil
}

// dependencyWorkspaces renders each dependency target and resolves its state
// location. A target whose location can't be found or resolved is unknown.
func (a *App) dependencyWorkspaces(ctx context.Context, c *Client, t *workTree, deps []string) map[string]depWorkspace {
	out := map[string]depWorkspace{}
	var locs []gen.StateLocationRef
	var dirs []string
	for _, d := range deps {
		ref, err := a.Locator.StateRef(ctx, t.dir, locate.Unit{Dir: d, Terragrunt: true})
		if err != nil {
			a.warn("dependency %s: state location not found (%v); the platform checks it", d, err)
			continue
		}
		locs = append(locs, stateRefToAPI(ref))
		dirs = append(dirs, d)
	}
	if len(locs) == 0 {
		return out
	}
	res, err := c.Resolve(ctx, locs)
	if err != nil || len(res) != len(locs) {
		a.warn("could not resolve the workspaces of dependencies; the platform checks them")
		return out
	}
	for i, r := range res {
		switch r.Reason {
		case "ok":
			if ws := deref(r.Workspace); ws != "" {
				out[dirs[i]] = depWorkspace{known: true, workspace: ws}
			}
		case "not_assigned", "not_onboarded":
			// In a workspace the caller doesn't hold, or in none: certainly not
			// the workspace of any unit it plans.
			out[dirs[i]] = depWorkspace{known: true}
		}
	}
	return out
}
