package runner

import (
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadSettings(t *testing.T) {
	base := map[string]string{
		"SPECPLAN_STATE_LOCATIONS": `[{"cloud":"gcp","backend":"gcs","bucket":"b","prefix":"p/","workspace":"ws-one"}]`,
	}
	s, err := LoadSettings(envOf(base))
	if err != nil {
		t.Fatal(err)
	}
	if s.Timeout != 30*time.Minute || s.ToolUser != nil || s.PolicyBlocking || s.Tools.Tofu != "/usr/local/bin/tofu" || len(s.Locations) != 1 {
		t.Fatalf("defaults: %+v", s)
	}

	full := map[string]string{ // #nosec G101 -- configuration names, not secrets
		"SPECPLAN_STATE_LOCATIONS":         base["SPECPLAN_STATE_LOCATIONS"],
		"SPECPLAN_THIRD_PARTY_CREDENTIALS": `{"MONGODB_ATLAS_PUBLIC_KEY":"atlas-public"}`,
		"SPECPLAN_RUN_TIMEOUT":             "10m",
		"SPECPLAN_PLAN_POLICY_BLOCKING":    "true",
		"SPECPLAN_TOOL_UID":                "10001",
		"SPECPLAN_TOOL_GID":                "10001",
	}
	s, err = LoadSettings(envOf(full))
	if err != nil {
		t.Fatal(err)
	}
	if s.Timeout != 10*time.Minute || !s.PolicyBlocking || s.ToolUser == nil || s.ToolUser.UID != 10001 || s.Credentials["MONGODB_ATLAS_PUBLIC_KEY"] != "atlas-public" {
		t.Fatalf("parsed: %+v", s)
	}

	for name, mutate := range map[string]func(map[string]string){
		"no locations":         func(m map[string]string) { delete(m, "SPECPLAN_STATE_LOCATIONS") },
		"bad locations":        func(m map[string]string) { m["SPECPLAN_STATE_LOCATIONS"] = "[" },
		"forbidden credential": func(m map[string]string) { m["SPECPLAN_THIRD_PARTY_CREDENTIALS"] = `{"TF_CLI_ARGS":"x"}` },
		"bad timeout":          func(m map[string]string) { m["SPECPLAN_RUN_TIMEOUT"] = "-1m" },
		"bad blocking":         func(m map[string]string) { m["SPECPLAN_PLAN_POLICY_BLOCKING"] = "yes" },
		"root tool user":       func(m map[string]string) { m["SPECPLAN_TOOL_UID"] = "0" },
		"half a tool user":     func(m map[string]string) { delete(m, "SPECPLAN_TOOL_GID") },
		"relative tool path":   func(m map[string]string) { m["SPECPLAN_TOFU"] = "tofu" },
	} {
		m := map[string]string{}
		for k, v := range full {
			m[k] = v
		}
		mutate(m)
		if _, err := LoadSettings(envOf(m)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestProductionWiring(t *testing.T) {
	host, _ := memory.NewHost(nil)
	s := Settings{Tools: Tools{Gitleaks: "/usr/local/bin/gitleaks"}, ToolUser: &ToolUser{UID: 10001, GID: 10001}}
	cfg, deps := Production(host, s, model.ApprovedCatalog{Providers: []string{"registry.opentofu.org/hashicorp/random"}}, "ws-one", testRunID, t.TempDir(), nil, nil)
	if len(cfg.Catalog.Providers) != 1 {
		t.Fatalf("the approved catalog must reach the source check: %+v", cfg.Catalog)
	}
	if cfg.Workspace != "ws-one" || deps.Checker == nil || deps.Locator == nil || deps.Scanner == nil || deps.ChownTree == nil {
		t.Fatalf("incomplete wiring: %+v %+v", cfg, deps)
	}
	if p, ok := deps.Proc.(OSProc); !ok || p.ToolUser == nil {
		t.Fatalf("processes must run as the tool user: %+v", deps.Proc)
	}
	// State copies stand in for backends on the memory host only.
	if deps.StateCopies != nil {
		t.Fatal("production wiring must never plan against state copies")
	}
}
