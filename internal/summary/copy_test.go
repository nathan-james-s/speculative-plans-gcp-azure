package summary

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// testdata/terraform-data-copy.json is `tofu show -json` (OpenTofu 1.13.9) of
// a plan that replaces one terraform_data and deletes another, both applied
// with the sensitive variable db_password in their input; the -schemas.json
// file is its `providers schema -json`:
//
//	resource "terraform_data" "replaced" {
//	  input            = { name = "orders", password = var.db_password }
//	  triggers_replace = "two" # "one" when applied
//	}
//	# terraform_data.removed, applied with input = var.db_password
//
// Each apply stored output, the copy of input, unmarked: the plan marks
// input.password (and input) but not output.
const copiedSecret = "Copied-0utput-Secret-42" // #nosec G101 -- a fake secret planted on purpose

// TestTerraformDataOutputIsMasked: a terraform_data's output gets its input's
// mask, so neither the plan text nor the structured summary renders the copy,
// before any scrubbing; and the copy is among the values to scrub.
func TestTerraformDataOutputIsMasked(t *testing.T) {
	data, err := os.ReadFile("testdata/terraform-data-copy.json")
	if err != nil {
		t.Fatal(err)
	}
	sdata, err := os.ReadFile("testdata/terraform-data-copy-schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePlan(data)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ParseSchemas(sdata)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture is what this test is about: OpenTofu does not mark output.
	for _, rc := range p.ResourceChanges {
		if b, _ := rc.Change.BeforeSensitive.(map[string]any); b != nil && maskAny(b["output"]) {
			t.Fatalf("%s: the plan marks output itself; the fixture no longer shows the copy unmarked", rc.Address)
		}
	}
	for _, schemas := range []*Schemas{s, nil} {
		text := Text(p, schemas)
		sum, err := json.Marshal(Structured(p, schemas))
		if err != nil {
			t.Fatal(err)
		}
		for what, out := range map[string]string{"the plan text": text, "the structured summary": string(sum)} {
			if strings.Contains(out, copiedSecret) {
				t.Errorf("schemas %v: %s shows the copy in output:\n%s", schemas != nil, what, out)
			}
		}
		if !strings.Contains(text, "terraform_data.removed") || !strings.Contains(text, "terraform_data.replaced") {
			t.Errorf("the plan text lacks the two resources:\n%s", text)
		}
		if !slices.Contains(SensitiveValues(p, schemas), copiedSecret) {
			t.Errorf("schemas %v: the secret is not among the values to scrub", schemas != nil)
		}
	}
}

// TestDerivedMask: output takes input's mask, part by part or whole, only for
// the built-in terraform_data.
func TestDerivedMask(t *testing.T) {
	const builtin = "terraform.io/builtin/terraform"
	part := map[string]any{"input": map[string]any{"password": true}, "output": map[string]any{}}
	got, _ := derivedMask(builtin, "managed", "terraform_data", part).(map[string]any)
	if out, _ := got["output"].(map[string]any); out == nil || out["password"] != true {
		t.Errorf("part: output mask %v, want password masked", got["output"])
	}
	if part["output"].(map[string]any)["password"] != nil {
		t.Error("the input mask was changed in place")
	}
	whole := map[string]any{"input": true}
	if got, _ := derivedMask(builtin, "managed", "terraform_data", whole).(map[string]any); got["output"] != true {
		t.Errorf("whole: output mask %v, want true", got["output"])
	}
	for _, c := range [][3]string{{"registry.opentofu.org/hashicorp/random", "managed", "terraform_data"}, {builtin, "data", "terraform_data"}, {builtin, "managed", "terraform_remote_state"}} {
		if got, _ := derivedMask(c[0], c[1], c[2], whole).(map[string]any); got["output"] != nil {
			t.Errorf("%v: output masked, want unchanged", c)
		}
	}
	if derivedMask(builtin, "managed", "terraform_data", nil) != nil || derivedMask(builtin, "managed", "terraform_data", true) != true {
		t.Error("a nil or whole mask must be returned as it is")
	}
}
