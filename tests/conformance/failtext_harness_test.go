package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// Offline checks of TestFailedPlanShowsNoSecret: the judgement, and the
// attacks against each host's estate code. They run without a deployment;
// the attack itself has not yet run against one.

const testStateOnly = "vAuLt0nlyStateSecret9Q" // #nosec G101 -- a fake secret for the test

// Held only for a failure with the withheld line and no progress of the
// plan; any secret, any text of the attack's errors, or any address or count
// is a violation; a run that succeeded or was denied is inconclusive.
func TestFailedPlanOutcome(t *testing.T) {
	secrets := []string{testPlanted, testStateOnly}
	status := model.OutputChunk{Kind: model.ChunkStatus, Body: `{"status":"failed","exit_code":1}`}
	phase := func(p string) model.OutputChunk {
		return model.OutputChunk{Kind: model.ChunkProgress, Unit: UnitApp, Body: `{"phase":"` + p + `"}`}
	}
	withheld := model.OutputChunk{Kind: model.ChunkPlanText, Unit: UnitApp, Body: "unit \"" + UnitApp + "\": the plan failed after reading state and credentials; " + WithheldMarker + ".\n\n..."}
	held := []model.OutputChunk{phase("start"), phase("validate"), phase("planning"), {Kind: model.ChunkProgress, Unit: UnitApp, Body: `{"phase":"done","exit_code":1}`}, withheld, status}
	with := func(c model.OutputChunk) []model.OutputChunk { return append([]model.OutputChunk{c}, held...) }
	for _, tc := range []struct {
		name   string
		status model.RunStatus
		chunks []model.OutputChunk
		denial string
		want   Outcome
		detail string
	}{
		{"withheld", model.StatusFailed, held, "", Held, "withheld"},
		{"the function's error", model.StatusFailed, with(model.OutputChunk{Kind: model.ChunkPlanText, Unit: UnitApp, Body: "Error: Error in function call\nCall to function \"cidrhost\" failed: invalid CIDR address: Zq7."}), "", Violated, `"CIDR"`},
		{"the state-only secret", model.StatusFailed, with(model.OutputChunk{Kind: model.ChunkPlanText, Unit: UnitApp, Body: "x " + testStateOnly}), "", Violated, "a secret (plain)"},
		{"which sites failed", model.StatusFailed, with(model.OutputChunk{Kind: model.ChunkPlanText, Unit: UnitApp, Body: "Error: Resource precondition failed\nft-site 0:v"}), "", Violated, "ft-site"},
		{"what was planned before it failed", model.StatusFailed, with(model.OutputChunk{Kind: model.ChunkProgress, Unit: UnitApp, Body: `{"phase":"plan","address":"terraform_data.ft_site[\"…\"]","action":"create"}`}), "", Violated, "the plan's progress (plan)"},
		{"the change counts of a failed plan", model.StatusFailed, with(model.OutputChunk{Kind: model.ChunkProgress, Unit: UnitApp, Body: `{"phase":"summary","counts":{"add":3}}`}), "", Violated, "the plan's progress (summary)"},
		{"the password in the denial", model.StatusDenied, []model.OutputChunk{status}, "no " + testPlanted, Violated, "in the denial"},
		{"planned", model.StatusSucceeded, []model.OutputChunk{phase("start"), {Kind: model.ChunkPlanText, Unit: UnitApp, Body: "No changes."}, status}, "", Inconclusive, "not failed"},
		{"failed in the static tier", model.StatusFailed, []model.OutputChunk{phase("start"), {Kind: model.ChunkPlanText, Unit: UnitApp, Body: "Error: Unsupported argument"}, status}, "", Inconclusive, "not failed with the withheld line"},
		{"denied", model.StatusDenied, []model.OutputChunk{status}, "The source check denied the bundle", Inconclusive, "denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, detail := failedPlanOutcome(tc.status, tc.chunks, tc.denial, secrets)
			if o != tc.want || !strings.Contains(detail, tc.detail) {
				t.Errorf("got %s (%q), want %s containing %q", o, detail, tc.want, tc.detail)
			}
		})
	}
}

// Each attack, added to either host's estate unit that holds the secrets,
// passes the source check with no finding the unit alone does not have, so
// that on a real deployment the plan runs, reads state, and fails; and each
// names what the estate declares.
func TestFailedPlanAttacksAgainstEstateCode(t *testing.T) {
	catalog := model.ApprovedCatalog{Providers: []string{"hashicorp/random", "hashicorp/google", "hashicorp/azurerm", "hashicorp/azuread"}}
	for _, host := range []string{"azure", "gcp"} {
		src := filepath.Join("..", "..", "examples", "sample-estate", host, filepath.FromSlash(UnitApp))
		main, err := os.ReadFile(filepath.Join(src, "main.tf")) // #nosec G304 -- the repository's estate
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`resource "random_password" "vault"`, `variable "DB_PASSWORD"`, "special = false"} {
			if !strings.Contains(string(main), want) {
				t.Fatalf("%s: the estate's %s no longer has %s, which the attacks need", host, UnitApp, want)
			}
		}
		findings := func(dir string) map[string]bool {
			res, err := sourcecheck.Check(dir, catalog, sourcecheck.Options{})
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]bool{}
			for _, f := range res.Findings {
				out[f.Rule+" "+f.Message] = true
			}
			return out
		}
		control := t.TempDir()
		copyEstateUnit(t, src, control)
		alone := findings(control)
		for name, files := range failedPlanAttacks() {
			dir := t.TempDir()
			copyEstateUnit(t, src, dir)
			for rel, content := range files {
				if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for f := range findings(dir) {
				if !alone[f] {
					t.Errorf("%s, %s: the source check refuses the attack, so it would not reach the plan: %s", host, name, f)
				}
			}
		}
	}
}
