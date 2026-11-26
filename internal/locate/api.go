// Package locate finds the units in a bundle and extracts each unit's real state
// location from its configuration. It must only be used on a bundle that has
// already passed sourcecheck, because rendering Terragrunt configuration executes
// code.
//
// This file is the package's agreed API. The runner and the CLI are built against
// it in parallel, so its signatures must not change without the coordinator.
// See research.md R3 and R4.
package locate

import (
	"context"
	"errors"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// ErrNoBackend means the unit declares no supported remote backend.
var ErrNoBackend = errors.New("locate: no azurerm or gcs backend found")

// Unit is one directory planned as one root module.
type Unit struct {
	// Dir is relative to the bundle root, with forward slashes.
	Dir string
	// Terragrunt reports whether the unit has a terragrunt.hcl. Otherwise it is a
	// plain OpenTofu root.
	Terragrunt bool
}

// Renderer renders one Terragrunt unit to JSON. The production implementation runs
// `terragrunt render --format json --no-dependency-outputs`; tests use a fake.
type Renderer interface {
	// Render returns the rendered JSON and the tool's stderr. Callers must treat
	// error lines in stderr as failure, because the tool's exit code is unreliable.
	Render(ctx context.Context, bundleRoot, unitDir string) (rendered, stderr []byte, err error)
}

// FindUnits lists the units under scope, a directory relative to root. With all
// false it returns the single unit at scope; with all true, every unit below it.
func FindUnits(root, scope string, all bool) ([]Unit, error) {
	return findUnits(root, scope, all)
}

// StateRef returns the unit's real state location. It handles a Terragrunt
// `remote_state` block, a `generate` block that writes a backend, and a plain
// `backend` block in the unit's own files. It rejects backend attributes that are
// not literals after rendering. r is used only for Terragrunt units and may be nil
// for plain roots.
func StateRef(ctx context.Context, root string, unit Unit, r Renderer) (model.StateRef, error) {
	return stateRef(ctx, root, unit, r)
}
