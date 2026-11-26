package api

import (
	"net/http"
	"slices"
	"testing"
)

// GET /v1/units uses the shared unit discovery (locate.FindUnits with all): a
// repository of plain OpenTofu roots lists its roots, not the modules beside
// them, next to its Terragrunt units.
func TestUnitsListsPlainRoots(t *testing.T) {
	h := newHarness(t)
	backend := func(prefix string) string {
		return "terraform {\n  backend \"gcs\" {\n    bucket = \"state\"\n    prefix = \"" + prefix + "\"\n  }\n}\n"
	}
	digest := h.upload(dev, map[string]string{
		"live/app/main.tf":        backend("app"),
		"live/db/backend.tf":      backend("db"),
		"live/db/main.tf":         "module \"net\" {\n  source = \"../../modules/net\"\n}\n",
		"live/tg/terragrunt.hcl":  "inputs = {}\n",
		"modules/net/main.tf":     "variable \"cidr\" {}\n",
		"modules/partial/main.tf": "terraform {\n  backend \"gcs\" {}\n}\n",
	})
	var out struct{ Units []string }
	h.json(http.MethodGet, "/v1/units?bundle_digest="+digest, dev, nil, http.StatusOK, &out)
	if want := []string{"live/app", "live/db", "live/tg"}; !slices.Equal(out.Units, want) {
		t.Errorf("units %v, want %v", out.Units, want)
	}
}
