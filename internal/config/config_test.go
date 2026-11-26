package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) Getenv { return func(k string) string { return m[k] } }

func TestLoadAPIDefaultsForMemoryHost(t *testing.T) {
	cfg, err := LoadAPI(env(map[string]string{"SPECPLAN_HOST": "memory"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.Profile != "minimal" {
		t.Errorf("defaults: listen %q profile %q", cfg.Listen, cfg.Profile)
	}
	if cfg.Limits.MaxFileBytes != 1<<20 {
		t.Errorf("MaxFileBytes = %d, want 1 MiB", cfg.Limits.MaxFileBytes)
	}
	if cfg.Retention.Output != 30*24*time.Hour || cfg.Retention.Audit != 365*24*time.Hour {
		t.Errorf("retention = %+v", cfg.Retention)
	}
}

func TestLoadAPIFull(t *testing.T) {
	cfg, err := LoadAPI(env(map[string]string{
		"SPECPLAN_HOST":             "azure",
		"SPECPLAN_PROFILE":          "hardened",
		"SPECPLAN_ISSUERS":          `[{"issuer":"https://login.example/v2.0","audiences":["api://x"],"kind":"entra"}]`,
		"SPECPLAN_STORES":           `{"records":"https://st.table.example","blobs":"https://st.blob.example"}`,
		"SPECPLAN_CATALOG":          `{"providers":["registry.opentofu.org/hashicorp/azurerm"],"env_allowlist":["TF_VAR_region"]}`,
		"SPECPLAN_ADMINS":           " entra:a , entra:b ,",
		"SPECPLAN_AGENT_CLIENT_IDS": "client-1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Issuers) != 1 || cfg.Issuers[0].Kind != "entra" {
		t.Errorf("issuers = %+v", cfg.Issuers)
	}
	if cfg.Stores["records"] == "" || len(cfg.Catalog.Providers) != 1 || cfg.Catalog.EnvAllowlist[0] != "TF_VAR_region" {
		t.Errorf("stores %v catalog %+v", cfg.Stores, cfg.Catalog)
	}
	if len(cfg.Admins) != 2 || cfg.Admins[1] != "entra:b" {
		t.Errorf("admins = %v", cfg.Admins)
	}
}

func TestLoadAPIRejectsBadInput(t *testing.T) {
	issuers := `[{"issuer":"https://login.example","audiences":["a"],"kind":"entra"}]`
	cases := map[string]map[string]string{
		"missing host":            {},
		"unknown host":            {"SPECPLAN_HOST": "aws"},
		"bad profile":             {"SPECPLAN_HOST": "memory", "SPECPLAN_PROFILE": "paranoid"},
		"cloud host, no issuers":  {"SPECPLAN_HOST": "gcp"},
		"issuer not https":        {"SPECPLAN_HOST": "gcp", "SPECPLAN_ISSUERS": `[{"issuer":"http://x","audiences":["a"],"kind":"google"}]`},
		"issuer without audience": {"SPECPLAN_HOST": "gcp", "SPECPLAN_ISSUERS": `[{"issuer":"https://x","kind":"google"}]`},
		"invalid JSON":            {"SPECPLAN_HOST": "azure", "SPECPLAN_ISSUERS": `[`},
		"non-numeric limit":       {"SPECPLAN_HOST": "azure", "SPECPLAN_ISSUERS": issuers, "SPECPLAN_RATE_REQUESTS_PER_MINUTE": "lots"},
		"zero limit":              {"SPECPLAN_HOST": "azure", "SPECPLAN_ISSUERS": issuers, "SPECPLAN_BUNDLE_MAX_BYTES": "0"},
	}
	for name, vars := range cases {
		if _, err := LoadAPI(env(vars)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGcloudSignInSwitch(t *testing.T) {
	for v, refuse := range map[string]bool{"": false, "true": false, " true ": false, "false": true} {
		cfg, err := LoadAPI(env(map[string]string{"SPECPLAN_HOST": "memory", "SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN": v}))
		if err != nil || cfg.RefuseGcloudSignIn != refuse {
			t.Errorf("%q: refuse %v, %v; want %v", v, cfg.RefuseGcloudSignIn, err, refuse)
		}
	}
	for _, v := range []string{"no", "0", "False", "yes"} {
		_, err := LoadAPI(env(map[string]string{"SPECPLAN_HOST": "memory", "SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN": v}))
		if err == nil || !strings.Contains(err.Error(), "GCP_ALLOW_GCLOUD_SIGNIN") {
			t.Errorf("%q: err = %v, want a configuration error", v, err)
		}
	}
}

func TestSweepPrincipals(t *testing.T) {
	cfg, err := LoadAPI(env(map[string]string{"SPECPLAN_HOST": "memory", "SPECPLAN_SWEEP_PRINCIPALS": "google:sweeper@p.iam.gserviceaccount.com, entra:oid-1"}))
	if err != nil || len(cfg.SweepPrincipals) != 2 || cfg.SweepPrincipals[1] != "entra:oid-1" {
		t.Errorf("sweep principals %v, %v", cfg.SweepPrincipals, err)
	}
}

func TestLoadRunner(t *testing.T) {
	cfg, err := LoadRunner(env(map[string]string{"SPECPLAN_HOST": "gcp", "SPECPLAN_WORKSPACE": "payments-dev", "SPECPLAN_RUN_ID": "r1"}))
	if err != nil || cfg.Workspace != "payments-dev" || cfg.RunID != "r1" {
		t.Fatalf("cfg = %+v, err %v", cfg, err)
	}
	_, err = LoadRunner(env(map[string]string{"SPECPLAN_HOST": "gcp"}))
	if err == nil || !strings.Contains(err.Error(), "WORKSPACE") {
		t.Fatalf("missing workspace: err = %v", err)
	}
}

// The deployment roots set SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE from
// rate_limits.service_max_concurrent_per_workspace.
func TestServiceMaxConcurrentPerWorkspace(t *testing.T) {
	for v, want := range map[string]int{"": 3, "5": 5, " 2 ": 2, "0": 0, "-1": -1} {
		cfg, err := LoadAPI(env(map[string]string{"SPECPLAN_HOST": "memory", "SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE": v}))
		if err != nil || cfg.Limits.ServiceMaxConcurrentPerWorkspace != want {
			t.Errorf("%q: %d, %v; want %d", v, cfg.Limits.ServiceMaxConcurrentPerWorkspace, err, want)
		}
	}
	_, err := LoadAPI(env(map[string]string{"SPECPLAN_HOST": "memory", "SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE": "many"}))
	if err == nil || !strings.Contains(err.Error(), "SERVICE_MAX_CONCURRENT_PER_WORKSPACE") {
		t.Errorf("non-numeric value: err = %v", err)
	}
}

// SPECPLAN_RUNNER_MODE and SPECPLAN_RUN_CLAIM (FR-059). Unset, a runner is a
// job that claims nothing, exactly as before the switch existed.
func TestLoadRunnerWarmSwitch(t *testing.T) {
	base := func(extra map[string]string) Getenv {
		m := map[string]string{"SPECPLAN_HOST": "azure", "SPECPLAN_WORKSPACE": "payments-dev"}
		for k, v := range extra {
			m[k] = v
		}
		return env(m)
	}
	cfg, err := LoadRunner(base(nil))
	if err != nil || cfg.Mode != ModeJob || cfg.RunClaim {
		t.Fatalf("defaults: mode %q claim %v, %v", cfg.Mode, cfg.RunClaim, err)
	}
	for _, ok := range []struct {
		vars  map[string]string
		mode  RunnerMode
		claim bool
	}{
		{map[string]string{"SPECPLAN_RUN_CLAIM": "true"}, ModeJob, true},
		{map[string]string{"SPECPLAN_RUN_CLAIM": "false"}, ModeJob, false},
		{map[string]string{"SPECPLAN_RUNNER_MODE": "job", "SPECPLAN_RUN_ID": "r1", "SPECPLAN_RUN_CLAIM": "true"}, ModeJob, true},
		{map[string]string{"SPECPLAN_RUNNER_MODE": " warm ", "SPECPLAN_RUN_CLAIM": "true"}, ModeWarm, true},
	} {
		cfg, err := LoadRunner(base(ok.vars))
		if err != nil || cfg.Mode != ok.mode || cfg.RunClaim != ok.claim {
			t.Errorf("%v: mode %q claim %v, %v", ok.vars, cfg.Mode, cfg.RunClaim, err)
		}
	}
	for name, bad := range map[string]map[string]string{
		"warm without claims":     {"SPECPLAN_RUNNER_MODE": "warm"},
		"warm, claims off":        {"SPECPLAN_RUNNER_MODE": "warm", "SPECPLAN_RUN_CLAIM": "false"},
		"warm with a run ID":      {"SPECPLAN_RUNNER_MODE": "warm", "SPECPLAN_RUN_CLAIM": "true", "SPECPLAN_RUN_ID": "01jd3k8v2m4n6p8q0r2s4t6v8w"},
		"unknown mode":            {"SPECPLAN_RUNNER_MODE": "hot", "SPECPLAN_RUN_CLAIM": "true"},
		"mode in capitals":        {"SPECPLAN_RUNNER_MODE": "WARM", "SPECPLAN_RUN_CLAIM": "true"},
		"claim not a boolean":     {"SPECPLAN_RUN_CLAIM": "yes"},
		"claim in capitals":       {"SPECPLAN_RUN_CLAIM": "TRUE"},
		"claim as a number":       {"SPECPLAN_RUN_CLAIM": "1"},
		"warm, claim not boolean": {"SPECPLAN_RUNNER_MODE": "warm", "SPECPLAN_RUN_CLAIM": "on"},
	} {
		if _, err := LoadRunner(base(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
