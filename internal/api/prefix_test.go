package api

import (
	"net/http"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// A registered location prefix that doesn't end in "/" would cover more than
// its folder: "zeta" covers "zeta-other/...". The registry skips such a
// workspace, so none of its keys, or its neighbours', resolve to it.
func TestPrefixWithoutTrailingSlashIsNotLoaded(t *testing.T) {
	h := newHarness(t)
	h.putWorkspace(model.Workspace{Name: "zeta", StateLocations: []model.StateLocation{azLoc("zeta", "zeta")}})
	h.putAssignment(model.Assignment{Principal: dev, CallerType: model.CallerDeveloper, Workspace: "zeta", Operations: []model.Operation{model.OpPlan}})
	var out struct {
		Results []struct {
			Workspace *string
			Reason    string
		}
	}
	body := map[string]any{"locations": []map[string]string{
		{"backend": "azurerm", "account": "st", "container": "shared", "key": "zeta-other/app.tfstate"},
		{"backend": "azurerm", "account": "st", "container": "shared", "key": "zeta/app.tfstate"},
		{"backend": "azurerm", "account": "st", "container": "shared", "key": "payments/app.tfstate"},
	}}
	h.json(http.MethodPost, "/v1/workspaces:resolve", dev, body, http.StatusOK, &out)
	if len(out.Results) != 3 {
		t.Fatalf("results %+v", out.Results)
	}
	for i, want := range []string{"not_onboarded", "not_onboarded", "ok"} {
		if out.Results[i].Reason != want {
			t.Errorf("location %d: %+v, want %s", i, out.Results[i], want)
		}
	}
	if w := out.Results[2].Workspace; w == nil || *w != "payments" {
		t.Errorf("a valid neighbour stopped resolving: %+v", out.Results[2])
	}
}

func TestCheckLocationPrefixes(t *testing.T) {
	for prefix, ok := range map[string]bool{"": true, "pay/": true, "a/b/": true, "pay": false, "a/b": false} {
		err := checkLocationPrefixes([]model.StateLocation{azLoc("w", prefix)})
		if (err == nil) != ok {
			t.Errorf("prefix %q: err = %v, want ok=%v", prefix, err, ok)
		}
	}
}
