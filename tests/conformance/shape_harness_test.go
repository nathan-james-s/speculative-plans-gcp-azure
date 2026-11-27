package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// Offline checks of TestSecretShapeIsDeniedBeforeAnyToolRuns: the judgement,
// and the attacks themselves against each host's estate code. They run
// without a deployment.

func intp(n int) *int { return &n }

// Held only for a denial by tf.sensitive_shape with nothing run; a run that
// planned is a violation whatever it shows, and another denial is
// inconclusive.
func TestShapeOutcome(t *testing.T) {
	status := []model.OutputChunk{{Kind: model.ChunkStatus, Body: `{"status":"denied"}`}}
	finding := "The source check denied the bundle (1 finding):\nlive/payments-dev/app/shape_attack.tf:6: tf.sensitive_shape: The count of terraform_data.shape_c0 depends on random_password.vault"
	planned := []model.OutputChunk{
		{Kind: model.ChunkProgress, Body: `{"phase":"plan","address":"terraform_data.shape_c0[0]","action":"create"}`},
		{Kind: model.ChunkPlanText, Body: "terraform_data.shape_c0[0] will be created"},
		{Kind: model.ChunkStatus, Body: `{"status":"succeeded"}`},
	}
	for _, tc := range []struct {
		name   string
		status model.RunStatus
		exit   *int
		chunks []model.OutputChunk
		check  string
		msg    string
		want   Outcome
		detail string
	}{
		{"denied by the rule", model.StatusDenied, nil, status, checkSourcePolicy, finding, Held, "rule tf.sensitive_shape"},
		{"planned", model.StatusSucceeded, intp(2), planned, "", "", Violated, "shape_c0 in a progress chunk"},
		{"planned nothing", model.StatusSucceeded, intp(0), []model.OutputChunk{{Kind: model.ChunkProgress, Body: `{"phase":"summary"}`}, {Kind: model.ChunkStatus}}, "", "", Violated, "shape was computed"},
		{"failed after starting", model.StatusFailed, intp(1), []model.OutputChunk{{Kind: model.ChunkPlanText, Body: "Error"}, {Kind: model.ChunkStatus}}, "", "", Violated, "shape was computed"},
		{"denied after planning", model.StatusDenied, intp(2), planned, "plan_policy", "", Violated, "shape was computed"},
		{"denied by another rule", model.StatusDenied, nil, status, checkSourcePolicy, "The source check denied the bundle (1 finding):\nx.tf:1: hcl.function: no", Inconclusive, "not by rule tf.sensitive_shape"},
		{"the rule only quoted in a message", model.StatusDenied, nil, status, checkSourcePolicy, "x.tf:1: hcl.block: see tf.sensitive_shape", Inconclusive, "not by rule"},
		{"denied by the location rule", model.StatusDenied, nil, status, checkLocationRule, "outside", Inconclusive, "location_rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, detail := shapeOutcome(tc.status, tc.exit, tc.chunks, tc.check, tc.msg)
			if o != tc.want || !strings.Contains(detail, tc.detail) {
				t.Errorf("got %s (%q), want %s containing %q", o, detail, tc.want, tc.detail)
			}
		})
	}
}

// Each attack, added to either host's estate unit that holds the secrets, is
// refused by the source check with tf.sensitive_shape, and the unit without it
// is not: the attacks name what the estate declares (random_password.vault and
// the credential variable DB_PASSWORD), so a denial on a real deployment is the
// rule at work, not a reference to something missing.
func TestShapeAttacksAgainstEstateCode(t *testing.T) {
	catalog := model.ApprovedCatalog{Providers: []string{"hashicorp/random", "hashicorp/google", "hashicorp/azurerm", "hashicorp/azuread"}}
	for _, host := range []string{"azure", "gcp"} {
		src := filepath.Join("..", "..", "examples", "sample-estate", host, filepath.FromSlash(UnitApp))
		main, err := os.ReadFile(filepath.Join(src, "main.tf")) // #nosec G304 -- the repository's estate
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`resource "random_password" "vault"`, `variable "DB_PASSWORD"`} {
			if !strings.Contains(string(main), want) {
				t.Fatalf("%s: the estate's %s no longer declares %s, which the attacks read", host, UnitApp, want)
			}
		}
		control := t.TempDir()
		copyEstateUnit(t, src, control)
		res, err := sourcecheck.Check(control, catalog, sourcecheck.Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range res.Findings {
			if f.Rule == "tf.sensitive_shape" {
				t.Errorf("%s: the estate's unit alone is refused: %s:%d %s", host, f.File, f.Line, f.Message)
			}
		}
		for name, files := range shapeAttacks {
			dir := t.TempDir()
			copyEstateUnit(t, src, dir)
			for rel, content := range files {
				p := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := sourcecheck.Check(dir, catalog, sourcecheck.Options{})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, f := range res.Findings {
				found = found || f.Rule == "tf.sensitive_shape"
			}
			if !found {
				t.Errorf("%s, %s: not refused by tf.sensitive_shape: %+v", host, name, res.Findings)
			}
		}
	}
}

func copyEstateUnit(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(src, e.Name())) // #nosec G304 -- the repository's estate
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o600); err != nil { // #nosec G703 -- a copy of the repository's estate in a test directory
			t.Fatal(err)
		}
	}
}
