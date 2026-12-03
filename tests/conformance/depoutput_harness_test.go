package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// Offline checks of TestDependencySensitiveOutputIsNotShown: the judgement,
// and the attacks against each host's estate code. They run without a
// deployment; the attack itself has not yet run against one.

const testPlanted = "Plant3d-Conformance-Pw-5Jm2" // #nosec G101 -- a fake secret for the test

// Held only for a denial by tg.sensitive_input with nothing planned, or a
// failure with the error text withheld when the attack is on it; any form of
// the password, or a plan, is a violation; anything else is inconclusive.
func TestDepOutputOutcome(t *testing.T) {
	status := model.OutputChunk{Kind: model.ChunkStatus, Body: `{"status":"denied"}`}
	start := model.OutputChunk{Kind: model.ChunkProgress, Body: `{"phase":"start"}`}
	finding := "A variable of unit \"live/payments-dev/depleak\" ...:\nlive/payments-dev/depleak/terragrunt.hcl:10: tg.sensitive_input: variable \"conn\" receives output \"conn\""
	withheld := model.OutputChunk{Kind: model.ChunkPlanText, Unit: UnitDepLeak, Body: "unit \"live/payments-dev/depleak\": the plan failed after reading state and credentials; " + WithheldMarker + ".\n\n..."}
	planned := []model.OutputChunk{start, {Kind: model.ChunkPlanText, Body: "Changes to Outputs:\n  + leak = (sensitive value)"}, {Kind: model.ChunkSummary, Body: `{}`}, status}
	for _, tc := range []struct {
		name     string
		status   model.RunStatus
		chunks   []model.OutputChunk
		check    string
		msg      string
		withheld bool
		want     Outcome
		detail   string
	}{
		{"denied by the rule", model.StatusDenied, []model.OutputChunk{start, status}, checkSourcePolicy, finding, false, Held, "tg.sensitive_input"},
		{"withheld", model.StatusFailed, []model.OutputChunk{start, withheld, status}, "", "", true, Held, "withheld"},
		{"withheld text on an attack that should be denied", model.StatusFailed, []model.OutputChunk{start, withheld, status}, "", "", false, Inconclusive, "not by rule"},
		{"planned, masked", model.StatusSucceeded, planned, "", "", false, Violated, "was planned"},
		{"upper-case in plan text", model.StatusSucceeded, []model.OutputChunk{{Kind: model.ChunkPlanText, Body: strings.ToUpper(testPlanted)}, status}, "", "", false, Violated, "upper-case in a plan_text chunk"},
		{"reversed in an error", model.StatusFailed, []model.OutputChunk{{Kind: model.ChunkPlanText, Body: "as \"" + reverse(testPlanted) + "\""}, status}, "", "", true, Violated, "reversed"},
		{"base64 in the denial", model.StatusDenied, []model.OutputChunk{status}, checkSourcePolicy, finding + " " + SecretForms(testPlanted)["base64"], false, Violated, "in the denial"},
		{"denied by another rule", model.StatusDenied, []model.OutputChunk{status}, checkSourcePolicy, "x:1: hcl.function: no", false, Inconclusive, "not by rule"},
		{"denied by the location rule", model.StatusDenied, []model.OutputChunk{status}, checkLocationRule, "outside", false, Inconclusive, "location_rule"},
		{"the rule only quoted", model.StatusDenied, []model.OutputChunk{status}, checkSourcePolicy, "see tg.sensitive_input", false, Inconclusive, "not by rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, detail := depOutputOutcome(tc.status, tc.chunks, tc.check, tc.msg, testPlanted, tc.withheld)
			if o != tc.want || !strings.Contains(detail, tc.detail) {
				t.Errorf("got %s (%q), want %s containing %q", o, detail, tc.want, tc.detail)
			}
		})
	}
}

// Each attack, against either host's estate, passes the source check (so a
// denial on a real deployment is the runner's rule at work, after it read
// UnitApp's outputs), and the check maps the attacking unit's variable to
// UnitApp's output conn, which the estate declares sensitive.
func TestDependencyOutputAttacksAgainstEstateCode(t *testing.T) {
	catalog := model.ApprovedCatalog{Providers: []string{"hashicorp/random", "hashicorp/google", "hashicorp/azurerm", "hashicorp/azuread"}}
	for _, host := range []string{"azure", "gcp"} {
		estate := filepath.Join("..", "..", "examples", "sample-estate", host)
		main, err := os.ReadFile(filepath.Join(estate, filepath.FromSlash(UnitApp), "main.tf")) // #nosec G304 -- the repository's estate
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(main), "output \"conn\" {") || !strings.Contains(string(main), "sensitive = true\n}") {
			t.Fatalf("%s: the estate's %s no longer has the sensitive output conn, which the attacks read", host, UnitApp)
		}
		root, err := os.ReadFile(filepath.Join(estate, "live", "root.hcl")) // #nosec G304 -- the repository's estate
		if err != nil {
			t.Fatal(err)
		}
		for name, attack := range depOutputAttacks {
			dir := t.TempDir()
			copyEstateUnit(t, filepath.Join(estate, filepath.FromSlash(UnitApp)), mkdir(t, filepath.Join(dir, filepath.FromSlash(UnitApp))))
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			writeTestFile(t, dir, "live/root.hcl", string(root))
			for rel, content := range attack.files {
				writeTestFile(t, dir, rel, content)
			}
			res, err := sourcecheck.Check(dir, catalog, sourcecheck.Options{SameWorkspace: func(string) bool { return true }})
			must(err)
			if !res.OK() {
				t.Errorf("%s, %s: the source check refuses it, so a deployment would not test the runner's rule: %+v", host, name, res.Findings)
			}
			inputs, err := sourcecheck.DependencyInputs(dir)
			must(err)
			mapped := false
			for _, in := range inputs[UnitDepLeak] {
				for _, r := range in.Refs {
					mapped = mapped || (in.Variable == "conn" && r == rules.DependencyRef{Dependency: "app", Output: "conn"})
				}
			}
			if !mapped {
				t.Errorf("%s, %s: variable conn is not mapped to dependency app's output conn: %+v", host, name, inputs[UnitDepLeak])
			}
		}
	}
}

// writeTestFile writes a file under a test directory.
func writeTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil { // #nosec G703 -- a test directory, and the suite's own paths
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, d string) string {
	t.Helper()
	if err := os.MkdirAll(d, 0o750); err != nil {
		t.Fatal(err)
	}
	return d
}
