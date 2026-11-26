package cli

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// A recorded commit's unit listing (`iac units --revision`, GET /v1/units, the
// remote list_units) returns only the units an upload named for the workspace:
// the Plan API can't tell a unit's workspace itself, because that means
// rendering it. So `iac drift`, which has the commit's tree and has checked it,
// resolves every other unit of the commit and sends those that belong to a
// workspace it is checking as the request's commit_units. It is best effort: a
// unit that can't be resolved is left out of the listing, never a reason to
// fail the check.

const (
	// maxCommitUnits and resolveBatch are the API's limits.
	maxCommitUnits = 1000
	resolveBatch   = 500
	// renderWorkers bounds concurrent Terragrunt renders.
	renderWorkers = 4
)

type commitUnit = struct {
	Unit      string `json:"unit"`
	Workspace string `json:"workspace"`
}

// commitUnits returns the commit's units beyond targets that keep their state
// in one of the targets' workspaces.
func (a *App) commitUnits(ctx context.Context, c *Client, t *workTree, targets []target) *[]commitUnit {
	all, err := a.Locator.FindUnits(t.dir, ".", true)
	if err != nil {
		a.warn("could not list the commit's units (%v); only the checked units will be in the workspace's unit listing", err)
		return nil
	}
	checking := map[string]bool{}
	targeted := map[string]bool{}
	for _, x := range targets {
		checking[x.Workspace], targeted[x.Unit] = true, true
	}
	all = slices.DeleteFunc(slices.Clone(all), func(u locate.Unit) bool { return targeted[u.Dir] })
	if len(all) == 0 {
		return nil
	}
	fmt.Fprintf(a.Stderr, "resolving the workspace of the commit's %d other unit(s) for the unit listing (--no-unit-list skips this)\n", len(all))

	refs := make([]*model.StateRef, len(all))
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(renderWorkers, len(all)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if ref, err := a.Locator.StateRef(ctx, t.dir, all[i]); err == nil {
					refs[i] = &ref
				}
			}
		}()
	}
	for i := range all {
		next <- i
	}
	close(next)
	wg.Wait()

	var locs []gen.StateLocationRef
	var idx []int
	for i, ref := range refs {
		if ref != nil {
			locs = append(locs, stateRefToAPI(*ref))
			idx = append(idx, i)
		}
	}
	unresolved := len(all) - len(locs)
	out := []commitUnit{}
	for start := 0; start < len(locs); start += resolveBatch {
		end := min(start+resolveBatch, len(locs))
		res, err := c.Resolve(ctx, locs[start:end])
		if err != nil {
			a.warn("could not resolve the commit's other units (%v); they are left out of the workspace's unit listing", err)
			unresolved += len(locs) - start
			break
		}
		for k, r := range res {
			// Units of other workspaces are not this request's to name.
			if r.Reason == "ok" && checking[deref(r.Workspace)] {
				out = append(out, commitUnit{Unit: all[idx[start+k]].Dir, Workspace: *r.Workspace})
			}
		}
	}
	if unresolved > 0 {
		a.warn("the state location of %d unit(s) in the commit could not be resolved; they are left out of the workspace's unit listing", unresolved)
	}
	if len(out) > maxCommitUnits {
		a.warn("the commit has more than %d other units in the checked workspace; the first %d are sent for the unit listing", maxCommitUnits, maxCommitUnits)
		out = out[:maxCommitUnits]
	}
	if len(out) == 0 {
		return nil
	}
	return &out
}
