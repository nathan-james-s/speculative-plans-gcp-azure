package sourcecheck

import "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"

// DependencyInputs reads the bundle under root as Check does and returns, for
// each Terragrunt unit (by bundle-relative directory), the inputs that may set
// its variables from dependency outputs (rules.DependencyInputs). The runner
// uses it, once it knows which outputs a dependency's state marks sensitive, to
// require that each variable receiving one is declared sensitive. It never
// executes anything and never reads outside root.
func DependencyInputs(root string) (map[string][]rules.DependencyInput, error) {
	files, _, err := readBundle(root)
	if err != nil {
		return nil, err
	}
	return rules.DependencyInputs(rules.Input{Files: files}), nil
}
