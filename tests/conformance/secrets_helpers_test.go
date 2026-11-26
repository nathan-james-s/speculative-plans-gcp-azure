package conformance

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2/hclparse"

	apigen "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The host-neutral parts of TestPlantedSecretNeverLeaves, which itself needs a
// live deployment.

// stateValue reads a sensitive attribute out of `tofu show -json` of a state,
// says "" when the resource isn't there, and never quotes a value in an error.
func TestStateValue(t *testing.T) {
	show := []byte(`{"format_version":"1.0","values":{"root_module":{"resources":[` +
		`{"address":"terraform_data.db","values":{"input":{"value":{"password":"pw"}}}},` +
		`{"address":"random_password.vault","values":{"result":"s3cr3t-only-in-state","length":40},"sensitive_values":{"result":true}}]}}}`)
	if v, err := stateValue(show, "random_password.vault", "result"); err != nil || v != "s3cr3t-only-in-state" {
		t.Errorf("got %q, %v", v, err)
	}
	if v, err := stateValue(show, "random_password.other", "result"); err != nil || v != "" {
		t.Errorf("absent resource: %q, %v", v, err)
	}
	if v, err := stateValue([]byte(`{"format_version":"1.0"}`), "random_password.vault", "result"); err != nil || v != "" {
		t.Errorf("empty state: %q, %v", v, err)
	}
	for _, bad := range []string{`not json`, `{"values":{"root_module":{"resources":[{"address":"random_password.vault","values":{"result":7}}]}}}`} {
		if _, err := stateValue([]byte(bad), "random_password.vault", "result"); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	if _, err := stateValue([]byte(`{"values":{"root_module":{"resources":[{"address":"random_password.vault","values":{"result":""}}]}}}`), "random_password.vault", "result"); err == nil {
		t.Error("an empty value was accepted")
	}
}

// Every form of either secret, in any surface, is a leak, named by surface and
// form; another workspace's state is too; an unknown (empty) secret is not
// looked for, so it can't match everything.
func TestSecretLeaksFindsEveryForm(t *testing.T) {
	const planted, stateOnly, other = "plantedValue123", "stateOnlyValue456", "vpc-other-marker"
	surfaces := map[string]string{
		"clean":       "Plan: 1 to add. (sensitive value)",
		"plain":       "x " + planted,
		"base64":      base64.StdEncoding.EncodeToString([]byte(stateOnly)),
		"upper":       strings.ToUpper(planted),
		"reversed":    reverse(stateOnly),
		"other state": other,
	}
	leaks, checked := secretLeaks(surfaces, planted, stateOnly, other)
	if checked == 0 || len(leaks) != 5 {
		t.Fatalf("%d bytes, leaks %v", checked, leaks)
	}
	for _, want := range []string{"base64: [state-only secret", "other state: [the other workspace's state]", "plain: [planted password",
		"reversed: [state-only secret reversed]", "upper: [planted password upper-case]"} {
		found := false
		for _, l := range leaks {
			found = found || strings.HasPrefix(l, want)
		}
		if !found {
			t.Errorf("no leak %q in %v", want, leaks)
		}
	}
	if leaks, _ := secretLeaks(map[string]string{"x": "anything"}, planted, "", ""); len(leaks) != 0 {
		t.Errorf("an empty secret matched: %v", leaks)
	}
}

// The import example the test writes is valid HCL with an import block and the
// estate's backend, for either backend.
func TestImportExampleHCL(t *testing.T) {
	for _, ref := range []model.StateRef{
		{Backend: model.BackendGCS, Bucket: "state-bucket", Key: "payments-dev/app"},
		{Backend: model.BackendAzureRM, Account: "stacct", Container: "tfstate", Key: "payments-dev/app/terraform.tfstate"},
	} {
		src := importExampleHCL(Estate{State: map[string]model.StateRef{UnitApp: ref}})
		if _, diags := hclparse.NewParser().ParseHCL([]byte(src), "main.tf"); diags.HasErrors() {
			t.Errorf("%s: %v\n%s", ref.Backend, diags, src)
		}
		if !strings.Contains(src, `backend "`+string(ref.Backend)+`"`) || !strings.Contains(src, "payments-dev/import-example") ||
			!strings.Contains(src, "to = terraform_data.imported") {
			t.Errorf("%s:\n%s", ref.Backend, src)
		}
	}
}

// generatedHas finds configuration in any unit of a result.
func TestGeneratedHas(t *testing.T) {
	units := []struct {
		ExitCode  *int    `json:"exit_code,omitempty"`
		Generated *string `json:"generated,omitempty"`
		PlanText  *string `json:"plan_text,omitempty"`
		Policy    *struct {
			Messages *[]string                          `json:"messages,omitempty"`
			Result   *apigen.RunResultUnitsPolicyResult `json:"result,omitempty"`
		} `json:"policy,omitempty"`
		Summary *apigen.Summary `json:"summary,omitempty"`
		Unit    *string         `json:"unit,omitempty"`
	}{{}, {Generated: ptr("resource \"terraform_data\" \"imported\" {\n}\n")}}
	if !generatedHas(apigen.RunResult{Units: &units}, `resource "terraform_data" "imported"`) || generatedHas(apigen.RunResult{}, "x") {
		t.Error("generatedHas")
	}
}

// The platform storage scan accepts every key a run may leave, the claim
// included, and nothing else.
func TestRunKeysIncludeTheClaim(t *testing.T) {
	const id = "01jd3k8v2m4n6p8q0r2s4t6v8w"
	for _, k := range []string{
		model.RequestKey("payments-dev", id), model.BundleKey("payments-dev", id),
		model.ChunkKey("payments-dev", id, 0), model.ClaimKey("payments-dev", id),
	} {
		if !runKey.MatchString(k) {
			t.Errorf("%s is a run's key and was refused", k)
		}
	}
	for _, k := range []string{
		"ws/payments-dev/runs/" + id + "/out/plan.tfplan", "ws/payments-dev/runs/" + id + "/out/claim.json",
		"ws/payments-dev/runs/" + id + "/claim", "ws/payments-dev/" + id + "/out/claim",
	} {
		if runKey.MatchString(k) {
			t.Errorf("%s was accepted as a run's key", k)
		}
	}
}

// The scan also accepts the deployment's plan policy archive, by the one key
// the runners are given, and nothing else outside uploads and runs; without
// an archive, not even that key.
func TestPlatformKeysIncludeThePolicyArchive(t *testing.T) {
	const id = "01jd3k8v2m4n6p8q0r2s4t6v8w"
	for _, k := range []string{policyArchiveKey, "content/" + strings.Repeat("a", 64), model.ChunkKey("payments-dev", id, 0)} {
		if !expectedPlatformKey(k, policyArchiveKey) {
			t.Errorf("%s is expected in platform storage and was refused", k)
		}
	}
	for _, k := range []string{"policy/other.tar.gz", "policy/plan-policy.tar.gz.old", "policy/", "plan-policy.tar.gz", "content/x", ""} {
		if expectedPlatformKey(k, policyArchiveKey) {
			t.Errorf("%q was accepted as a key platform storage may hold", k)
		}
	}
	if expectedPlatformKey(policyArchiveKey, "") {
		t.Error("the archive's key was accepted from a deployment that has no archive")
	}
}
