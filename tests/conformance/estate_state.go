package conformance

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// What preparing the estate needs of a unit's state and of the deployment's
// catalog, shared by both hosts.

// stateOnlySecret is the resource in payments-dev/app's state whose value exists
// only in state (secrets_test.go plants and looks for it). A state written before
// the unit had it lacks it, so the unit is applied again.
const (
	stateOnlySecretType = "random_password"
	stateOnlySecretName = "vault"
)

// stateHasResource reports whether a state holds a managed resource of the type
// and name with at least one instance.
func stateHasResource(state []byte, typ, name string) (bool, error) {
	var st struct {
		Resources []struct {
			Mode      string            `json:"mode"`
			Type      string            `json:"type"`
			Name      string            `json:"name"`
			Instances []json.RawMessage `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(state, &st); err != nil {
		return false, fmt.Errorf("reading state: %w", err)
	}
	for _, r := range st.Resources {
		if r.Mode != "data" && r.Type == typ && r.Name == name && len(r.Instances) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// needsApply reports whether the estate must apply a unit whose state is as
// given (nil when there is none): always when there is no state, and for
// payments-dev/app also when its state lacks the state-only secret.
func needsApply(unit string, state []byte) (bool, error) {
	if state == nil {
		return true, nil
	}
	if unit != UnitApp {
		return false, nil
	}
	has, err := stateHasResource(state, stateOnlySecretType, stateOnlySecretName)
	return !has, err
}

// estateProviders are the providers the sample estate's units use beyond the
// host's own: payments-dev/app's state-only secret comes from hashicorp/random.
var estateProviders = []string{"hashicorp/random"}

// checkEstateCatalog fails when the deployment's catalog does not allow a
// provider the estate needs: the runner would deny every plan of that unit, and
// the suite would report it as a broken guarantee rather than a setup problem.
func checkEstateCatalog(cat model.ApprovedCatalog) error {
	for _, want := range estateProviders {
		if !catalogAllows(cat, want) {
			return fmt.Errorf("the deployment's catalog.providers does not allow %s, which the sample estate uses; add it to the deployment's catalog (the default catalog has it)", want)
		}
	}
	return nil
}

// catalogAllows reports whether a catalog lists a provider, with or without a
// registry host.
func catalogAllows(cat model.ApprovedCatalog, provider string) bool {
	for _, p := range cat.Providers {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == provider || strings.HasSuffix(p, "/"+provider) && strings.Count(p, "/") == 2 {
			return true
		}
	}
	return false
}
