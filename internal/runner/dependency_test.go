package runner

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

var (
	netRef   = model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/net"}
	otherRef = model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "other-team/core"}
)

// depFixture is one Terragrunt unit, app, whose rendered configuration is
// rendered, next to units net (this workspace) and other (another workspace).
func depFixture(t *testing.T, rendered string, existing ...model.StateRef) *fixture {
	t.Helper()
	f := newFixture(t)
	f.locator.units = []locate.Unit{{Dir: "app", Terragrunt: true}}
	f.locator.refs = map[string]model.StateRef{"app": testRef, "net": netRef, "other": otherRef}
	f.proc.renders = map[string]string{"app": rendered}
	f.bundle["net/terragrunt.hcl"] = "inputs = {}\n"
	f.bundle["other/terragrunt.hcl"] = "inputs = {}\n"
	f.identity = &tracingIdentity{tr: f.tr, existing: existing}
	return f
}

const renderNoMocks = `{"dependency":{"net":{"config_path":"../net","enabled":null,"mock_outputs":null,
"mock_outputs_allowed_terraform_commands":null,"mock_outputs_merge_strategy_with_state":null,"mock_outputs_merge_with_state":null,"skip":null}}}`

const renderWithMocks = `{"dependency":{"net":{"config_path":"../net","mock_outputs":{"id":"mock"},
"mock_outputs_allowed_terraform_commands":["plan"]}}}`

// terragruntRuns returns every `terragrunt run` the pipeline started, with its
// environment as a map.
func terragruntRuns(f *fixture) (args [][]string, envs []map[string]string) {
	for _, c := range f.proc.commands() {
		if !strings.Contains(c.Path, "terragrunt") || len(c.Args) == 0 || c.Args[0] != "run" {
			continue
		}
		env := map[string]string{}
		for _, kv := range c.Env {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		args = append(args, c.Args)
		envs = append(envs, env)
	}
	return args, envs
}

// A same-workspace dependency with state is read from real state: Terragrunt
// runs without --no-dependency-outputs, and every init it starts, including the
// dependency's, gets -lock=false from the environment only the runner sets.
func TestDependencyReadsRealOutputsOnlyWhenEveryTargetIsReadable(t *testing.T) {
	f := depFixture(t, renderNoMocks, testRef, netRef)
	f.checker.depTargets = []string{"net"}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v; trace %v", got, f.tr.all())
	}
	args, envs := terragruntRuns(f)
	// The static tier's preparation (static.go) first: dependency outputs
	// skipped, and no credential in reach.
	if len(args) == 0 || !strings.HasPrefix(filepath.Base(envs[0]["TG_TF_PATH"]), staticShimName) ||
		!slices.Contains(args[0], "--no-dependency-outputs") || envs[0]["TF_VAR_db_password"] != "" || envs[0]["TF_VAR_api_token"] != "" {
		t.Fatalf("terragrunt runs: %v", args)
	}
	args, envs = args[1:], envs[1:]
	// Preparation (generated.go), then init, plan, show, providers schema.
	if len(args) != 5 {
		t.Fatalf("terragrunt runs: %v", args)
	}
	for i, a := range args {
		sep := slices.Index(a, "--")
		flags := a[:sep]
		if slices.Contains(flags, "--no-dependency-outputs") || slices.Contains(flags, "--no-auto-init") ||
			!slices.Contains(flags, "--no-dependency-fetch-output-from-state") {
			t.Errorf("flags %v", flags)
		}
		if envs[i]["TF_CLI_ARGS_init"] != "-lock=false" {
			t.Errorf("TF_CLI_ARGS_init = %q", envs[i]["TF_CLI_ARGS_init"])
		}
		if a[sep+1] == "init" && !slices.Contains(a, "-lock=false") {
			t.Errorf("init without -lock=false: %v", a)
		}
	}
	// The runner's own TF_CLI_ARGS_init never reaches render, which runs with
	// dependency outputs skipped.
	for _, c := range f.proc.commands() {
		if sub(c) == "render" && slices.ContainsFunc(c.Env, func(kv string) bool { return strings.HasPrefix(kv, "TF_CLI_ARGS") }) {
			t.Errorf("render got TF_CLI_ARGS: %v", c.Env)
		}
	}
}

// Fail closed: if the source check did not report the dependency target, its
// list of targets is not known to be complete, so no outputs are read.
func TestDependencyUnseenBySourceCheckUsesMocks(t *testing.T) {
	f := depFixture(t, renderWithMocks, testRef, netRef)
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v", got)
	}
	args, envs := terragruntRuns(f)
	for i, a := range args {
		if !slices.Contains(a, "--no-dependency-outputs") || !slices.Contains(a, "--no-auto-init") {
			t.Errorf("flags %v", a)
		}
		if _, ok := envs[i]["TF_CLI_ARGS_init"]; ok {
			t.Error("TF_CLI_ARGS_init set for a unit that uses mocks")
		}
	}

	f = depFixture(t, renderNoMocks, testRef, netRef)
	got, _ = f.run()
	if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) ||
		!strings.Contains(got.Denial.Message, "add mock outputs") {
		t.Fatalf("outcome = %+v", got)
	}
}

// Another workspace's state is never even checked for existence, and the run
// stops before credentials load and before any init.
func TestDependencyOnOtherWorkspaceStopsBeforeState(t *testing.T) {
	render := strings.ReplaceAll(renderNoMocks, "../net", "../other")
	f := depFixture(t, render, testRef, otherRef)
	f.checker.depTargets = []string{"other"}
	var logs bytes.Buffer
	f.log = slog.New(slog.NewJSONHandler(&logs, nil))
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(got)
	if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) {
		t.Fatalf("outcome = %+v", got)
	}
	for _, want := range []string{`dependency "net"`, "other", "add mock outputs", "workspace other than " + testWS} {
		if !strings.Contains(got.Denial.Message, want) {
			t.Errorf("denial lacks %q: %s", want, got.Denial.Message)
		}
	}
	for _, e := range f.tr.all() {
		if strings.HasPrefix(e, "state-exists:") || (strings.HasPrefix(e, "proc:") && !strings.HasSuffix(e, ":render") && e != "proc:gitleaks:dir") {
			t.Errorf("ran %s for a denied run", e)
		}
	}
	gates := loggedGates(t, logs.String())
	if last := gates[len(gates)-1]; last != "dependencies:denied" {
		t.Errorf("gates logged: %v", gates)
	}
}

func TestDependencyRenderedConfigurationMustBeReadable(t *testing.T) {
	for name, render := range map[string]string{
		"not JSON":          `{"dependency":`,
		"no config_path":    `{"dependency":{"net":{"mock_outputs":null}}}`,
		"outside the root":  `{"dependency":{"net":{"config_path":"/etc"}}}`,
		"relative escape":   `{"dependency":{"net":{"config_path":"../../x"}}}`,
		"wrong type enable": `{"dependency":{"net":{"config_path":"../net","enabled":"no"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := depFixture(t, render, testRef, netRef)
			f.checker.depTargets = []string{"net"}
			got, _ := f.run()
			if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) {
				t.Fatalf("outcome = %+v", got)
			}
		})
	}
	// A disabled dependency is not read and needs nothing.
	f := depFixture(t, `{"dependency":{"net":{"config_path":"../other","enabled":false}}}`, testRef)
	if got, _ := f.run(); got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v", got)
	}
}

func TestDependencyDir(t *testing.T) {
	roots := []string{"/w/bundle", "/private/w/bundle"}
	cases := map[string]string{
		"../net":                          "live/net",
		"../net/terragrunt.hcl":           "live/net",
		"/w/bundle/live/net":              "live/net",
		"/private/w/bundle/live/app/../x": "live/x",
		"../../top":                       "top",
		"/w/bundle":                       ".",
	}
	for in, want := range cases {
		if got, ok := dependencyDir(in, roots, "live/app"); !ok || got != want {
			t.Errorf("dependencyDir(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"../../../x", "/w/other", "/w/bundle/../x", "/etc"} {
		if got, ok := dependencyDir(bad, roots, "live/app"); ok {
			t.Errorf("dependencyDir(%q) = %q, want rejected", bad, got)
		}
	}
}

// loggedGates returns "gate:result" for each gate line in a JSON log.
func loggedGates(t *testing.T, log string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if g, ok := rec["gate"].(string); ok {
			out = append(out, g+":"+rec["result"].(string))
			if _, ok := rec["duration_ms"]; !ok {
				t.Errorf("gate line without a duration: %s", line)
			}
		}
	}
	return out
}

// The log says where a run went: one line when it starts and one per gate, in
// order. A denied run logs the gate that denied it and no later gate. No line
// carries a planted secret, in any form, or bundle content.
func TestGateLogging(t *testing.T) {
	forms := []string{planted, base64.StdEncoding.EncodeToString([]byte(planted)), "tok/en+with space&x=1"}
	noLeak := func(t *testing.T, log string) {
		t.Helper()
		for _, s := range append(forms, "terraform_data", "remote_state") {
			if strings.Contains(log, s) {
				t.Errorf("the log contains %q:\n%s", s, log)
			}
		}
	}

	t.Run("passes every gate", func(t *testing.T) {
		f := newFixture(t)
		var logs bytes.Buffer
		f.log = slog.New(slog.NewJSONHandler(&logs, nil))
		if got, err := f.run(); err != nil || got.Status != model.StatusSucceeded {
			t.Fatalf("outcome = %+v, %v", got, err)
		}
		want := []string{"prepare:passed", "plan_policy:passed", "request:passed", "bundle:passed", "source_check:passed", "working_copy:passed",
			"location_rule:passed", "dependencies:passed", "static_check:passed", "credentials:passed", "state:passed", "plan:passed"}
		if got := loggedGates(t, logs.String()); !slices.Equal(got, want) {
			t.Errorf("gates logged:\n%v\nwant\n%v", got, want)
		}
		for _, w := range []string{`"msg":"run started"`, `"run_id":"` + testRunID + `"`, `"workspace":"` + testWS + `"`} {
			if !strings.Contains(logs.String(), w) {
				t.Errorf("log lacks %s", w)
			}
		}
		noLeak(t, logs.String())
	})

	t.Run("denied by the source check", func(t *testing.T) {
		f := newFixture(t)
		f.bundle["app/main.tf"] = `resource "terraform_data" "x" { input = "` + planted + `" }` + "\n"
		f.checker.findings = []apierr.Finding{{File: "app/main.tf", Line: 1, Rule: "tf.secret", Message: "found " + planted}}
		var logs bytes.Buffer
		f.log = slog.New(slog.NewJSONHandler(&logs, nil))
		got, err := f.run()
		if err != nil || got.Status != model.StatusDenied {
			t.Fatalf("outcome = %+v, %v", got, err)
		}
		want := []string{"prepare:passed", "plan_policy:passed", "request:passed", "bundle:passed", "source_check:denied"}
		if got := loggedGates(t, logs.String()); !slices.Equal(got, want) {
			t.Errorf("gates logged %v, want %v", got, want)
		}
		if !strings.Contains(logs.String(), `"check":"source_policy"`) {
			t.Errorf("the denying check is not logged:\n%s", logs.String())
		}
		noLeak(t, logs.String())
	})

	t.Run("denied by the location rule", func(t *testing.T) {
		f := newFixture(t)
		f.locator.ref = otherRef
		var logs bytes.Buffer
		f.log = slog.New(slog.NewJSONHandler(&logs, nil))
		got, _ := f.run()
		if got.Status != model.StatusDenied {
			t.Fatalf("outcome = %+v", got)
		}
		gates := loggedGates(t, logs.String())
		if gates[len(gates)-1] != "location_rule:denied" || slices.Contains(gates, "credentials:passed") {
			t.Errorf("gates logged %v", gates)
		}
		noLeak(t, logs.String())
	})

	t.Run("a failed plan", func(t *testing.T) {
		f := newFixture(t)
		f.proc.planExit = 1
		var logs bytes.Buffer
		f.log = slog.New(slog.NewJSONHandler(&logs, nil))
		got, _ := f.run()
		if got.Status != model.StatusFailed {
			t.Fatalf("outcome = %+v", got)
		}
		if gates := loggedGates(t, logs.String()); gates[len(gates)-1] != "plan:failed" {
			t.Errorf("gates logged %v", gates)
		}
		noLeak(t, logs.String())
	})
}
