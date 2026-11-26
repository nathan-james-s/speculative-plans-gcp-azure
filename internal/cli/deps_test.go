package cli

import (
	"context"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// The CLI routes a Terragrunt unit by rendering it on the developer's machine.
// Terragrunt logs warnings while rendering, for example for a dependency with no
// mock outputs under --no-dependency-outputs; a warning must not make the CLI
// lose the unit's state location. (Found on the real GCP deployment:
// docs/validation-gcp.md.)
func TestDefaultLocatorToleratesRenderWarnings(t *testing.T) {
	testtools.Require(t, "terragrunt")
	repo := makeRepo(t, map[string]string{
		"live/network/terragrunt.hcl": "inputs = {}\n",
		"live/network/main.tf":        "output \"id\" { value = \"n\" }\n",
		"live/api/terragrunt.hcl": `remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "state", prefix = "team-a/live/api" }
}
dependency "network" {
  config_path = "../network"
}
inputs = { network_id = dependency.network.outputs.id }
`,
		"live/api/main.tf": "variable \"network_id\" { type = string }\n",
	})
	ref, err := defaultLocator{}.StateRef(context.Background(), repo, locate.Unit{Dir: "live/api", Terragrunt: true})
	if err != nil {
		t.Fatalf("StateRef: %v", err)
	}
	if ref.Backend != model.BackendGCS || ref.Bucket != "state" || ref.Key != "team-a/live/api" {
		t.Errorf("ref %+v", ref)
	}
}
