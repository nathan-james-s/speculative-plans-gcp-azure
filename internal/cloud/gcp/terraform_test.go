package gcp

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// These tests pin what modules/gcp-workspace writes to what the Go code reads.
// The literals here are the ones modules/gcp-workspace/tests/records.tftest.hcl
// asserts Terraform produces; inTFTest fails when that file stops holding them.

const workspaceTFTest = "../../../modules/gcp-workspace/tests/records.tftest.hcl"

// inTFTest reports whether the tftest contains s as an HCL string literal.
func inTFTest(t *testing.T, s string) bool {
	t.Helper()
	b, err := os.ReadFile(workspaceTFTest)
	if err != nil {
		t.Fatalf("reading the module's test: %v", err)
	}
	return bytes.Contains(b, []byte(`"`+strings.ReplaceAll(s, `"`, `\"`)+`"`))
}

func TestTerraformAssignmentDocumentIDs(t *testing.T) {
	const ws = "ws-a"
	for _, c := range []struct{ principal, key, docID string }{
		{"entra:00000000-0000-0000-0000-000000000001", "entra%3A00000000-0000-0000-0000-000000000001~ws-a", "~ZW50cmElM0EwMDAwMDAwMC0wMDAwLTAwMDAtMDAwMC0wMDAwMDAwMDAwMDF-d3MtYQ"},
		{"google:first.last+plan@example.com", "google%3Afirst.last%2Bplan@example.com~ws-a", "~Z29vZ2xlJTNBZmlyc3QubGFzdCUyQnBsYW5AZXhhbXBsZS5jb21-d3MtYQ"},
		{"github:12/34", "github%3A12%2F34~ws-a", "~Z2l0aHViJTNBMTIlMkYzNH53cy1h"},
	} {
		key := authz.AssignmentKey(c.principal, ws)
		if key != c.key {
			t.Errorf("AssignmentKey(%q, %q) = %q, the module's test expects %q", c.principal, ws, key, c.key)
		}
		if got := EncodeDocID(key); got != c.docID {
			t.Errorf("EncodeDocID(%q) = %q, the module's test expects %q", key, got, c.docID)
		}
		for _, lit := range []string{c.principal, c.key, c.docID} {
			if !inTFTest(t, lit) {
				t.Errorf("%s no longer contains %q: update both tests together", workspaceTFTest, lit)
			}
		}
	}
}

// The module escapes ':', '/', and '+' and its variable validation admits only
// those beyond the characters PrincipalKey keeps. This checks that claim.
func TestTerraformPrincipalEscapingIsComplete(t *testing.T) {
	const admitted = "abcdefghijklmnopqrstuvwxyz0123456789.@_-:/+"
	hcl := strings.NewReplacer(":", "%3A", "/", "%2F", "+", "%2B")
	for _, r := range admitted {
		p := "google:x" + string(r)
		if got, want := hcl.Replace(p), authz.PrincipalKey(p); got != want {
			t.Errorf("module escapes %q as %q, PrincipalKey gives %q", p, got, want)
		}
	}
	if !inTFTest(t, "google:First.Last@example.com") || !inTFTest(t, "google:a%b~c@example.com") {
		t.Errorf("%s must keep its cases for principals the module rejects", workspaceTFTest)
	}
}

func TestTerraformRunnerEnvironmentLoads(t *testing.T) {
	env := map[string]string{ //nolint:gosec // variable names and a secret's name, no secret values
		"SPECPLAN_HOST":                    "gcp",
		"SPECPLAN_PROFILE":                 "minimal",
		"SPECPLAN_WORKSPACE":               "ws-a",
		"SPECPLAN_STORES":                  `{"blobs":"platform-bucket","secrets":"projects/example-project"}`,
		"SPECPLAN_CATALOG":                 `{"data_http_hosts":[],"egress_destinations":[],"env_allowlist":[],"module_sources":[],"providers":[]}`,
		"SPECPLAN_STATE_LOCATIONS":         `[{"backend":"gcs","bucket":"state","cloud":"gcp","prefix":"ws-a/","workspace":"ws-a"},{"account":"acct","backend":"azurerm","cloud":"azure","container":"tfstate","prefix":"ws-a/","workspace":"ws-a"}]`,
		"SPECPLAN_THIRD_PARTY_CREDENTIALS": `{"DATADOG_SITE_TOKEN":"ws-a-dd"}`,
		"SPECPLAN_RUN_TIMEOUT":             "45m",
		"SPECPLAN_PLAN_POLICY_BLOCKING":    "true",
	}
	for name, value := range env {
		if !inTFTest(t, value) {
			t.Errorf("%s no longer expects %s = %s: update both tests together", workspaceTFTest, name, value)
		}
	}
	getenv := func(k string) string { return env[k] }

	// Every field Terraform writes must be one model.StateLocation knows.
	var strict []model.StateLocation
	dec := json.NewDecoder(strings.NewReader(env["SPECPLAN_STATE_LOCATIONS"]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&strict); err != nil {
		t.Fatalf("state locations use a field model.StateLocation lacks: %v", err)
	}

	s, err := runner.LoadSettings(getenv)
	if err != nil {
		t.Fatalf("runner.LoadSettings rejects the job's environment: %v", err)
	}
	want := []model.StateLocation{
		{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "state", Prefix: "ws-a/", Workspace: "ws-a"},
		{Cloud: model.CloudAzure, Backend: model.BackendAzureRM, Account: "acct", Container: "tfstate", Prefix: "ws-a/", Workspace: "ws-a"},
	}
	if !slices.Equal(s.Locations, want) {
		t.Errorf("locations = %+v, want %+v", s.Locations, want)
	}
	if err := model.ValidateLocations(s.Locations); err != nil {
		t.Errorf("locations do not validate: %v", err)
	}
	if !reflect.DeepEqual(s.Credentials, map[string]string{"DATADOG_SITE_TOKEN": "ws-a-dd"}) {
		t.Errorf("credentials = %v", s.Credentials)
	}
	if s.Timeout != 45*time.Minute {
		t.Errorf("timeout = %v, want 45m", s.Timeout)
	}
	if !s.PolicyBlocking {
		t.Error("policy blocking = false, want true")
	}

	cfg, err := config.LoadRunner(getenv)
	if err != nil {
		t.Fatalf("config.LoadRunner rejects the job's environment: %v", err)
	}
	if cfg.Host != config.HostGCP || cfg.Workspace != "ws-a" {
		t.Errorf("host %q workspace %q", cfg.Host, cfg.Workspace)
	}
	if _, err := ParseStores(cfg.Stores, true); err != nil {
		t.Errorf("stores do not parse: %v", err)
	}

	// The module's defaults: no credentials, 30 minutes, advisory policy.
	env["SPECPLAN_THIRD_PARTY_CREDENTIALS"], env["SPECPLAN_RUN_TIMEOUT"], env["SPECPLAN_PLAN_POLICY_BLOCKING"] = "{}", "30m", "false"
	s, err = runner.LoadSettings(getenv)
	if err != nil {
		t.Fatalf("runner.LoadSettings rejects the module's defaults: %v", err)
	}
	if len(s.Credentials) != 0 || s.Timeout != 30*time.Minute || s.PolicyBlocking {
		t.Errorf("defaults loaded as %+v", s)
	}
}

func TestTerraformWorkspaceRecordFields(t *testing.T) {
	// The field names the module's test asserts the workspace record holds.
	written := []string{
		"extra_read_actions", "identity_ref", "name",
		"run_timeout", "runner_ref", "state_locations", "third_party_credentials",
	}
	hcl, err := os.ReadFile(workspaceTFTest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(hcl, []byte(`"`+strings.Join(written, `", "`)+`",`)) {
		t.Errorf("%s no longer lists these workspace record fields: update both tests together", workspaceTFTest)
	}
	var tags []string
	for i := range reflect.TypeFor[model.Workspace]().NumField() {
		name, _, _ := strings.Cut(reflect.TypeFor[model.Workspace]().Field(i).Tag.Get("json"), ",")
		tags = append(tags, name)
	}
	slices.Sort(tags)
	if !slices.Equal(written, tags) {
		t.Errorf("module writes %v, model.Workspace has %v", written, tags)
	}

	// A record shaped as the module writes it decodes and validates.
	rec := `{"extra_read_actions":[],"identity_ref":"sa@example-project.iam.gserviceaccount.com","name":"ws-a","run_timeout":2700000000000,"runner_ref":"projects/example-project/locations/us-central1/jobs/specplan-ws-ws-a","state_locations":[{"backend":"gcs","bucket":"state","cloud":"gcp","prefix":"ws-a/","workspace":"ws-a"}],"third_party_credentials":{"DATADOG_SITE_TOKEN":"ws-a-dd"}}`
	var w model.Workspace
	dec := json.NewDecoder(strings.NewReader(rec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		t.Fatalf("decoding the record: %v", err)
	}
	if err := w.Validate(); err != nil {
		t.Errorf("record does not validate: %v", err)
	}
	if w.Timeout() != 45*time.Minute {
		t.Errorf("timeout = %v, want 45m", w.Timeout())
	}

	// A record written by an earlier version of the module, which also wrote an
	// always-empty module_source_allowlist, still reads as the API reads
	// records (json.Unmarshal, internal/api/records.go) until the next apply
	// rewrites it.
	old := strings.Replace(rec, `"name":"ws-a"`, `"module_source_allowlist":[],"name":"ws-a"`, 1)
	if old == rec {
		t.Fatal("the old record was not built")
	}
	var ow model.Workspace
	if err := json.Unmarshal([]byte(old), &ow); err != nil {
		t.Fatalf("decoding a record with module_source_allowlist: %v", err)
	}
	if err := ow.Validate(); err != nil || ow.Name != "ws-a" || ow.Timeout() != 45*time.Minute {
		t.Errorf("a record with module_source_allowlist reads as %+v (%v)", ow, err)
	}
}
