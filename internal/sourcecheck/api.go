// Package sourcecheck is the static source check: an allowlist walk over the HCL
// syntax tree of every file in a bundle. It runs before any Terragrunt or OpenTofu
// command touches the bundle, including `render`, and it fails closed.
//
// This file is the package's agreed API. The runner and the CLI are built against
// it in parallel, so its signatures must not change without the coordinator.
// See research.md R1 and R2.
package sourcecheck

import (
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Options tunes a check. The zero value is the strictest setting.
type Options struct {
	// Workspace is the workspace the bundle will be planned in, when known. It is
	// used in messages only.
	Workspace string
	// SameWorkspace reports whether the unit at a repo-relative directory belongs
	// to the same workspace as the unit being checked. A `dependency` on a unit
	// for which it returns false must set mock outputs that are allowed for plan.
	// When nil, every dependency is treated as cross-workspace.
	SameWorkspace func(unitDir string) bool
}

// Result is the outcome of a check.
type Result struct {
	// Findings lists every rule violation. Paths are relative to the bundle root.
	Findings []apierr.Finding
}

// OK reports whether the bundle passed.
func (r Result) OK() bool { return len(r.Findings) == 0 }

// Check statically checks every file under root, the root directory of an
// extracted bundle. It never executes anything and never reads outside root.
//
// A returned error means the check itself could not run and the bundle must be
// treated as denied. A parse error in a submitted file is a Finding, not an error.
func Check(root string, catalog model.ApprovedCatalog, opts Options) (Result, error) {
	return check(root, catalog, opts)
}
