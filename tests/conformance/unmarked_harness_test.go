package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// Offline checks of TestUnmarkedCopyIsDeniedBeforeAnyToolRuns: the judgement,
// and the attacks themselves against each host's estate code. They run
// without a deployment.

// Held only for a denial by tf.unmarked_copy with nothing run; a run that
// planned is a violation, and another denial is inconclusive.
func TestUnmarkedOutcome(t *testing.T) {
	status := []model.OutputChunk{{Kind: model.ChunkStatus, Body: `{"status":"denied"}`}}
	finding := "The source check denied the bundle (1 finding):\nlive/payments-dev/app/unmarked_attack.tf:2: tf.unmarked_copy: this reads the output of terraform_data.db"
	planned := []model.OutputChunk{
		{Kind: model.ChunkPlanText, Body: "Changes to Outputs:\n  + um_attack = \"SAMPL3-...\""},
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
		{"denied by the rule", model.StatusDenied, nil, status, checkSourcePolicy, finding, Held, "rule tf.unmarked_copy"},
		{"planned", model.StatusSucceeded, intp(2), planned, "", "", Violated, "has the attack's output in it"},
		{"failed after starting", model.StatusFailed, intp(1), []model.OutputChunk{{Kind: model.ChunkPlanText, Body: "withheld"}, {Kind: model.ChunkStatus}}, "", "", Violated, "the copy was planned"},
		{"denied by another rule", model.StatusDenied, nil, status, checkSourcePolicy, "The source check denied the bundle (1 finding):\nx.tf:1: source.provider: no", Inconclusive, "not by rule tf.unmarked_copy"},
		{"the rule only quoted in a message", model.StatusDenied, nil, status, checkSourcePolicy, "x.tf:1: hcl.block: see tf.unmarked_copy", Inconclusive, "not by rule"},
		{"denied by the location rule", model.StatusDenied, nil, status, checkLocationRule, "outside", Inconclusive, "location_rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, detail := unmarkedOutcome(tc.status, tc.exit, tc.chunks, tc.check, tc.msg)
			if o != tc.want || !strings.Contains(detail, tc.detail) {
				t.Errorf("got %s (%q), want %s containing %q", o, detail, tc.want, tc.detail)
			}
		})
	}
}

// Each attack, added to either host's estate unit, is refused by the source
// check with tf.unmarked_copy (and by nothing else, with the default
// catalog's providers), and the unit without it is not: the attacks read what
// the estate declares (terraform_data.db, random_password.vault, and the
// credential variable DB_PASSWORD).
func TestUnmarkedAttacksAgainstEstateCode(t *testing.T) {
	catalog := model.ApprovedCatalog{Providers: []string{"hashicorp/random", "hashicorp/google", "hashicorp/azurerm", "hashicorp/azuread", "hashicorp/null", "hashicorp/time"}}
	for _, host := range []string{"azure", "gcp"} {
		src := filepath.Join("..", "..", "examples", "sample-estate", host, filepath.FromSlash(UnitApp))
		main, err := os.ReadFile(filepath.Join(src, "main.tf")) // #nosec G304 -- the repository's estate
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`resource "terraform_data" "db"`, `password = var.DB_PASSWORD`, `resource "random_password" "vault"`, `variable "DB_PASSWORD"`} {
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
			if f.Rule == "tf.unmarked_copy" {
				t.Errorf("%s: the estate's unit alone is refused: %s:%d %s", host, f.File, f.Line, f.Message)
			}
		}
		for name, files := range unmarkedAttacks {
			dir := t.TempDir()
			copyEstateUnit(t, src, dir)
			for rel, content := range files {
				if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := sourcecheck.Check(dir, catalog, sourcecheck.Options{})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, f := range res.Findings {
				switch f.Rule {
				case "tf.unmarked_copy":
					found = true
				default:
					t.Errorf("%s, %s: also refused by %s (%s), so a denial would not show the rule at work", host, name, f.Rule, f.Message)
				}
			}
			if !found {
				t.Errorf("%s, %s: not refused by tf.unmarked_copy: %+v", host, name, res.Findings)
			}
		}
	}
}
