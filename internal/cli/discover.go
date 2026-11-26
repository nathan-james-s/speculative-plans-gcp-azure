package cli

import (
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
)

// discoverUnits lists every unit under scope, a bundle-relative directory, as the
// spec defines a unit: a Terragrunt unit or a plain OpenTofu root. The rule lives
// in package locate (FindUnits with all), so the CLI, the API's unit listing, and
// the runner find the same units.
func discoverUnits(root, scope string) ([]locate.Unit, error) {
	return locate.FindUnits(root, scope, true)
}
