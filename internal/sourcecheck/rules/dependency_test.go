package rules

import (
	"strings"
	"testing"
)

func strp(s string) *string { return &s }
func boolp(b bool) *bool    { return &b }

func TestMockProblem(t *testing.T) {
	cases := []struct {
		name string
		m    MockSettings
		want string // substring; "" means no problem
	}{
		{"no mocks", MockSettings{}, "add mock outputs"},
		{"mocks for every command", MockSettings{HasMocks: true}, ""},
		{"mocks for plan", MockSettings{HasMocks: true, AllowedCommands: []string{"validate", "plan"}}, ""},
		{"mocks not for plan", MockSettings{HasMocks: true, AllowedCommands: []string{"validate"}}, `include "plan"`},
		{"empty command list", MockSettings{HasMocks: true, AllowedCommands: []string{}}, `include "plan"`},
		{"command list not static", MockSettings{HasMocks: true, AllowedCommandsUnknown: true}, "literal list"},
		{"skip outputs", MockSettings{SkipOutputs: true}, ""},
		{"merge strategy no_merge", MockSettings{HasMocks: true, MergeStrategy: strp("no_merge")}, ""},
		{"merge strategy shallow", MockSettings{HasMocks: true, MergeStrategy: strp("shallow")}, "mock_outputs_merge_strategy_with_state"},
		{"merge strategy unknown", MockSettings{HasMocks: true, MergeStrategyUnknown: true}, "mock_outputs_merge_strategy_with_state"},
		{"merge with state false", MockSettings{HasMocks: true, MergeWithState: boolp(false)}, ""},
		{"merge with state true", MockSettings{HasMocks: true, MergeWithState: boolp(true)}, "mock_outputs_merge_with_state"},
		{"merge with state unknown", MockSettings{HasMocks: true, MergeWithStateUnknown: true}, "mock_outputs_merge_with_state"},
	}
	for _, c := range cases {
		got := MockProblem(c.m)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: MockProblem = %q, want %q", c.name, got, c.want)
		}
	}
}

// The static rule and the runner build the same message.
func TestDependencyRuleMessage(t *testing.T) {
	files := map[string][]byte{
		"live/app/terragrunt.hcl": []byte(`dependency "net" {
  config_path = "../../other/net"
}
dependency "dns" {
  config_path                             = "../../other/dns"
  mock_outputs                            = { zone = "mock" }
  mock_outputs_allowed_terraform_commands = ["plan"]
  mock_outputs_merge_with_state           = null
}
`),
		"other/net/terragrunt.hcl": []byte("inputs = {}\n"),
		"other/dns/terragrunt.hcl": []byte("inputs = {}\n"),
	}
	var asked []string
	findings := Run(Input{Files: files, Workspace: "payments-dev", SameWorkspace: func(dir string) bool {
		asked = append(asked, dir)
		return false
	}})
	want := DependencyMessage("net", "other/net", OtherWorkspaceReason("payments-dev"), MockFix)
	var got []string
	for _, f := range findings {
		got = append(got, f.Rule+": "+f.Message)
	}
	// dns sets mock_outputs_merge_with_state to null, which is not a static bool.
	if len(findings) != 2 || findings[0].Message != want || findings[0].Rule != TGDependencyMocks ||
		!strings.Contains(findings[1].Message, "mock_outputs_merge_with_state") {
		t.Fatalf("findings:\n%s\nwant first: %s", strings.Join(got, "\n"), want)
	}
	if !strings.Contains(want, "add mock outputs") || !strings.Contains(want, "payments-dev") {
		t.Errorf("message %q", want)
	}
	// The predicate is asked about every dependency target, which is how the
	// runner learns every unit whose outputs Terragrunt could read.
	if strings.Join(asked, ",") != "other/net,other/dns" {
		t.Errorf("SameWorkspace asked about %v", asked)
	}
}
