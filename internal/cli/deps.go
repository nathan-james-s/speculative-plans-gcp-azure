package cli

import (
	"context"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// SourceChecker runs the static source check. The default calls sourcecheck.Check.
type SourceChecker interface {
	Check(root string, catalog model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error)
}

// Locator finds units and their state locations. The default calls package locate.
type Locator interface {
	FindUnits(root, scope string, all bool) ([]locate.Unit, error)
	// StateRef must only be called on a tree that passed the source check.
	StateRef(ctx context.Context, root string, unit locate.Unit) (model.StateRef, error)
}

type defaultChecker struct{}

func (defaultChecker) Check(root string, cat model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error) {
	return sourcecheck.Check(root, cat, opts)
}

type defaultLocator struct{}

// FindUnits finds the unit at scope through package locate. With all it uses the
// CLI's own discovery, which also finds plain OpenTofu roots (see discoverUnits).
func (defaultLocator) FindUnits(root, scope string, all bool) ([]locate.Unit, error) {
	if all {
		return discoverUnits(root, scope)
	}
	return locate.FindUnits(root, scope, false)
}

// StateRef extracts the unit's state location. Terragrunt units are rendered
// the way the runner renders them (locate.ExecRenderer): JSON logs, no colour,
// no hooks, a sanitized environment, so a warning (for example a dependency
// that has no outputs yet) is told apart from an error.
func (defaultLocator) StateRef(ctx context.Context, root string, u locate.Unit) (model.StateRef, error) {
	var r locate.Renderer
	if u.Terragrunt {
		r = locate.ExecRenderer{}
	}
	return locate.StateRef(ctx, root, u, r)
}
