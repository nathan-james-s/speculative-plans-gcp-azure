package cli

import (
	"context"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// depUnits is a Terragrunt unit with a same-workspace dependency that has no
// stand-in outputs, beside the unit it depends on.
var depUnits = map[string]string{
	"live/network/terragrunt.hcl": `remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "state", prefix = "payments-dev/network" }
}
`,
	"live/network/main.tf": "output \"subnet_id\" { value = \"s\" }\n",
	"live/api/terragrunt.hcl": `dependency "network" {
  config_path = "../network"
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "state", prefix = "payments-dev/api" }
}

inputs = {
  subnet_id = dependency.network.outputs.subnet_id
}
`,
	"live/api/main.tf": "variable \"subnet_id\" { type = string }\n",
}

// Rendering a unit whose dependency has no outputs makes Terragrunt log a
// warning. The local render must take the state location from the rendered
// configuration, not treat the warning as an error and fall back to guessing a
// workspace.
func TestLocalRenderToleratesWarnings(t *testing.T) {
	testtools.Require(t, "terragrunt")
	root := t.TempDir()
	writeFiles(t, root, depUnits)
	ref, err := defaultLocator{}.StateRef(context.Background(), root, locate.Unit{Dir: "live/api", Terragrunt: true})
	if err != nil {
		t.Fatalf("render with a dependency warning failed: %v", err)
	}
	want := model.StateRef{Backend: model.BackendGCS, Bucket: "state", Key: "payments-dev/api"}
	if ref.Backend != want.Backend || ref.Bucket != want.Bucket || ref.Key != want.Key {
		t.Errorf("state location %+v, want %+v", ref, want)
	}
	// A real error still fails.
	writeFiles(t, root, map[string]string{"live/api/terragrunt.hcl": "inputs = { x = local.missing }\n"})
	if _, err := (defaultLocator{}).StateRef(context.Background(), root, locate.Unit{Dir: "live/api", Terragrunt: true}); err == nil {
		t.Error("a broken unit rendered without error")
	}
}
