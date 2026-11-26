package conformance

import (
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The host-neutral parts of preparing the estate, which itself needs a live
// deployment: payments-dev/app is applied again when its state predates the
// state-only secret, and a catalog without hashicorp/random is refused up front.
func TestEstateNeedsApply(t *testing.T) {
	withVault := []byte(`{"resources":[{"mode":"managed","type":"terraform_data","name":"db","instances":[{}]},
		{"mode":"managed","type":"random_password","name":"vault","instances":[{"attributes":{}}]}]}`)
	without := []byte(`{"resources":[{"mode":"managed","type":"terraform_data","name":"db","instances":[{}]}]}`)
	emptyInstances := []byte(`{"resources":[{"mode":"managed","type":"random_password","name":"vault","instances":[]}]}`)
	dataSource := []byte(`{"resources":[{"mode":"data","type":"random_password","name":"vault","instances":[{}]}]}`)
	for name, tc := range map[string]struct {
		unit  string
		state []byte
		want  bool
	}{
		"no state":                       {UnitApp, nil, true},
		"app with the secret":            {UnitApp, withVault, false},
		"app without the secret":         {UnitApp, without, true},
		"app with an empty resource":     {UnitApp, emptyInstances, true},
		"app with only a data source":    {UnitApp, dataSource, true},
		"other unit without the secret":  {UnitNetwork, without, false},
		"other unit with no state":       {UnitOtherCore, nil, true},
		"app with an empty state object": {UnitApp, []byte(`{}`), true},
	} {
		got, err := needsApply(tc.unit, tc.state)
		if err != nil || got != tc.want {
			t.Errorf("%s: %v, %v; want %v", name, got, err, tc.want)
		}
	}
	if _, err := needsApply(UnitApp, []byte("not json")); err == nil {
		t.Error("unreadable state accepted")
	}
}

func TestEstateCatalog(t *testing.T) {
	for _, providers := range [][]string{
		{"hashicorp/azurerm", "hashicorp/random"},
		{"registry.opentofu.org/hashicorp/random"},
		{"Registry.Terraform.io/HashiCorp/Random"},
	} {
		if err := checkEstateCatalog(model.ApprovedCatalog{Providers: providers}); err != nil {
			t.Errorf("%v: %v", providers, err)
		}
	}
	for _, providers := range [][]string{
		nil,
		{"hashicorp/azurerm"},
		{"example.com/hashicorp/randomness"},
		{"other/hashicorp/random/extra"},
	} {
		if err := checkEstateCatalog(model.ApprovedCatalog{Providers: providers}); err == nil {
			t.Errorf("%v: accepted", providers)
		}
	}
}
