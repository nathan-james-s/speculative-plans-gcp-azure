package runner

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func intp(i int) *int { return &i }

// T017: no tool process starts before the source check passes. The fake locator
// renders through the runner's renderer, as the real one does, so this also
// proves `terragrunt render` runs only after the check. The fixture's secret
// scanner is the production one (redact.Gitleaks), started through the same
// fake process runner as every tool, so every process the run starts is in
// the trace; TestOnlyTheScannerRunsBeforeTheSourceCheck covers a run that
// stops before the check.
func TestNoToolProcessBeforeSourceCheck(t *testing.T) {
	f := newFixture(t)
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	events := f.tr.all()
	check := slices.Index(events, "sourcecheck")
	if check < 0 {
		t.Fatalf("the source check never ran: %v", events)
	}
	for i, e := range events {
		if strings.HasPrefix(e, "VIOLATION") {
			t.Fatalf("%s: %v", e, events)
		}
		if strings.HasPrefix(e, "proc:") && i < check {
			t.Fatalf("%s ran before the source check: %v", e, events)
		}
	}
	if !slices.Contains(events, "proc:gitleaks:dir") {
		t.Fatalf("the secret scan did not go through the process runner: %v", events)
	}
	// And the order of the remaining gates is fixed.
	order := []string{"sourcecheck", "find-units", "state-ref", "proc:terragrunt:render", "proc:terragrunt:init", "proc:terragrunt:plan", "proc:terragrunt:show", "proc:terragrunt:providers"}
	last := -1
	for _, want := range order {
		i := slices.Index(events, want)
		if i <= last {
			t.Fatalf("%q out of order in %v", want, events)
		}
		last = i
	}
}

// The gate refuses a process outright while closed, so a reordering bug fails
// closed rather than running code from an unchecked bundle.
func TestGateRefusesProcessesWhileClosed(t *testing.T) {
	tr := &trace{}
	inner := &fakeProc{tr: tr}
	g := &gate{}
	p := gatedProc{gate: g, inner: inner}
	if _, err := p.Run(context.Background(), Cmd{Path: "terragrunt", Args: []string{"render"}}); !errors.Is(err, ErrGateClosed) {
		t.Fatalf("closed gate: err = %v", err)
	}
	if inner.count() != 0 {
		t.Fatal("a process started through a closed gate")
	}
	g.openGate()
	if _, err := p.Run(context.Background(), Cmd{Path: "terragrunt", Args: []string{"render"}}); err != nil {
		t.Fatal(err)
	}
}

// Each gate failure maps to the status and check in contracts/runner.md, and the
// gates before the source check never start a process.
func TestGateFailuresMapToStatusAndCheck(t *testing.T) {
	denied := func(check apierr.Check) model.RunOutcome {
		return model.RunOutcome{Status: model.StatusDenied, Denial: &model.Denial{Check: string(check)}}
	}
	// A runner that refuses a request or bundle reports denied with check
	// bundle_validation. It never reports rejected: that status means the API
	// refused the request before any runner started.
	badBundle := denied(apierr.CheckBundleValidation)
	failed := model.RunOutcome{Status: model.StatusFailed, ExitCode: intp(1)}

	cases := []struct {
		name      string
		setup     func(*fixture)
		want      model.RunOutcome
		noProcess bool
	}{
		{"bundle missing", func(f *fixture) { f.noBundle = true }, badBundle, true},
		{"bundle path escape", func(f *fixture) { f.bundle["../escape.tf"] = "x" }, badBundle, true},
		{"bundle ships .git", func(f *fixture) { f.bundle[".git/config"] = "x" }, badBundle, true},
		{"bundle ships .terraform", func(f *fixture) { f.bundle["app/.terraform/providers/x"] = "x" }, badBundle, true},
		{"request not JSON", func(f *fixture) { f.rawReq = []byte("{") }, badBundle, true},
		{"request for another run", func(f *fixture) { f.req.RunID = "run-0002-zzzzzz" }, badBundle, true},
		{"unknown operation", func(f *fixture) { f.req.Operation = "apply" }, badBundle, true},
		{"plan without a bundle", func(f *fixture) { f.req.HasBundle = false }, badBundle, true},
		{"unit escapes", func(f *fixture) { f.req.Units = []string{"app", "../../etc"} }, badBundle, true},
		{"request for another workspace", func(f *fixture) { f.req.Workspace = "other-ws" }, denied(apierr.CheckAuthorization), true},
		{"generate for a cloud agent", func(f *fixture) {
			f.req.Operation, f.req.CallerType = model.RunGenerate, model.CallerCloudAgent
		}, denied(apierr.CheckOperationNotAllowed), true},
		{"scope escapes", func(f *fixture) { f.req.Scope = "../other" }, badBundle, true},
		{"source check findings", func(f *fixture) {
			f.checker.findings = []apierr.Finding{{File: "app/main.tf", Line: 3, Rule: "run_cmd", Message: "run_cmd is not allowed"}}
		}, denied(apierr.CheckSourcePolicy), true},
		{"source check could not run", func(f *fixture) { f.checker.err = errors.New("parser crashed") }, denied(apierr.CheckSourcePolicy), true},
		{"no units", func(f *fixture) { f.locator.findErr = locate.ErrNoBackend }, denied(apierr.CheckLocationRule), false},
		{"state location not extractable", func(f *fixture) { f.locator.refErr = locate.ErrNoBackend }, denied(apierr.CheckLocationRule), false},
		{"state of another workspace", func(f *fixture) {
			f.locator.ref = model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "other-team/app"}
		}, denied(apierr.CheckLocationRule), false},
		{"state in an unregistered store", func(f *fixture) {
			f.locator.ref = model.StateRef{Backend: model.BackendAzureRM, Account: "st", Container: "c", Key: "payments-dev/app"}
		}, denied(apierr.CheckLocationRule), false},
		{"third-party credential missing", func(f *fixture) { f.cfg.Credentials["TF_VAR_missing"] = "no-such-secret" }, failed, false},
		{"credential mapping sets a lockdown variable", func(f *fixture) { f.cfg.Credentials["TF_CLI_ARGS"] = "api-token" }, failed, false},
		{"state existence can't be checked", func(f *fixture) { f.identity = stateErrIdentity{} }, failed, false},
		{"tool error", func(f *fixture) { f.proc.planExit = 1 }, failed, false},
		{"show fails", func(f *fixture) { f.proc.failShow = true }, failed, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tc.want.Status {
				t.Fatalf("status = %q, want %q (outcome %+v)", got.Status, tc.want.Status, got)
			}
			if (got.Denial == nil) != (tc.want.Denial == nil) || (got.Denial != nil && got.Denial.Check != tc.want.Denial.Check) {
				t.Fatalf("denial = %+v, want check %+v", got.Denial, tc.want.Denial)
			}
			if tc.want.ExitCode != nil && (got.ExitCode == nil || *got.ExitCode != *tc.want.ExitCode) {
				t.Fatalf("exit code = %v, want %d", got.ExitCode, *tc.want.ExitCode)
			}
			if got.Status == model.StatusRejected || !model.CanTransition(model.StatusRunning, got.Status) {
				t.Fatalf("status %q is not one a running run can move to", got.Status)
			}
			if tc.noProcess && f.proc.count() != 0 {
				t.Fatalf("a process ran although the run stopped at an earlier gate: %v", f.tr.all())
			}
			f.assertStatusLast(got)
			for _, c := range f.chunks() {
				if strings.Contains(c.Body, planted) || strings.Contains(c.Body, "raw stderr") && !strings.Contains(c.Body, "[REDACTED]") {
					t.Errorf("chunk %d leaks: %s", c.Index, c.Body)
				}
			}
		})
	}
}

func TestSourceCheckSeesOnlySubmittedFiles(t *testing.T) {
	f := newFixture(t)
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	if f.checker.sawGit {
		t.Fatal("the runner's .git metadata existed while the source check ran")
	}
}

func TestInvalidRunIDWritesNothing(t *testing.T) {
	for _, id := range []string{"", "short", "../../other-ws/runs/x", "run/../../x", strings.Repeat("a", 80), "run id with spaces"} {
		f := newFixture(t)
		f.cfg.RunID = id
		if _, err := f.run(); err == nil {
			t.Errorf("run ID %q accepted", id)
		}
		if n := len(f.chunks()); n != 0 {
			t.Errorf("run ID %q: %d chunks written", id, n)
		}
	}
}

func TestMisconfiguredRunnerRefuses(t *testing.T) {
	f := newFixture(t)
	f.cfg.Locations = []model.StateLocation{{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "b", Workspace: "someone-else"}}
	if _, err := f.run(); err == nil {
		t.Fatal("a runner configured with another workspace's location ran")
	}
}

// The status chunk is written once: a second execution of the same run (a host
// retry) can't overwrite the first's output.
func TestSecondExecutionCannotOverwrite(t *testing.T) {
	f := newFixture(t)
	first, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	before := f.chunks()
	// Run again against the same store, as a host retry would.
	_, err = Run(context.Background(), f.cfg, Deps{
		Blobs: f.blobs, Secrets: f.secrets, Identity: f.identity,
		Checker: f.checker, Locator: f.locator, Proc: f.proc, Scanner: f.scanner,
	})
	if err == nil {
		t.Fatal("a second execution wrote a status chunk over the first")
	}
	after := f.chunks()
	if len(after) != len(before) || after[len(after)-1].Body != before[len(before)-1].Body {
		t.Fatalf("chunks changed: %d -> %d", len(before), len(after))
	}
	if first.Status != model.StatusSucceeded {
		t.Fatalf("first run: %+v", first)
	}
}

func TestPlanSucceedsWithChanges(t *testing.T) {
	f := newFixture(t)
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(model.RunOutcome{Status: model.StatusSucceeded, ExitCode: intp(2)})
	if got.ExitCode == nil || *got.ExitCode != 2 {
		t.Fatalf("exit = %v", got.ExitCode)
	}
	if n := len(f.chunksOf(model.ChunkPlanText)); n != 1 {
		t.Errorf("plan_text chunks = %d", n)
	}
	sums := f.chunksOf(model.ChunkSummary)
	if len(sums) != 1 || sums[0].Unit != "app" {
		t.Fatalf("summary chunks = %+v", sums)
	}
	var s model.StructuredSummary
	if err := json.Unmarshal([]byte(sums[0].Body), &s); err != nil {
		t.Fatal(err)
	}
	if s.Counts != (model.SummaryCounts{Add: 1, Change: 1, Destroy: 1}) {
		t.Errorf("counts = %+v", s.Counts)
	}
	// Progress carries phases, addresses, and counts only.
	var phases []string
	for _, c := range f.chunksOf(model.ChunkProgress) {
		var p map[string]any
		if err := json.Unmarshal([]byte(c.Body), &p); err != nil {
			t.Fatal(err)
		}
		for k := range p {
			// elapsed_s is a planning heartbeat's (failure.go).
			if !slices.Contains([]string{"phase", "address", "action", "count", "counts", "exit_code", "elapsed_s"}, k) {
				t.Errorf("progress chunk has field %q: %s", k, c.Body)
			}
		}
		phases = append(phases, p["phase"].(string))
	}
	for _, want := range []string{PhaseStart, PhaseRefresh, PhasePlan, PhaseSummary, PhaseDone} {
		if !slices.Contains(phases, want) {
			t.Errorf("no %q progress in %v", want, phases)
		}
	}
}

// The planted secret, loaded as a third-party credential and present in plan data
// under a mask, in cleartext in a computed attribute, base64-encoded in a resource
// being destroyed, and in a sensitive output, never appears in any chunk in any
// encoding. Tool stderr that quotes it is never written raw.
func TestPlantedSecretNeverInAnyChunk(t *testing.T) {
	f := newFixture(t)
	// The db password is not loaded as a credential here: only plan masks can
	// teach the scrubber about it.
	delete(f.cfg.Credentials, "TF_VAR_db_password")
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	assertNoSecretInChunks(t, f.chunks(), planted, "tok/en+with space&x=1")
}

func assertNoSecretInChunks(t *testing.T, chunks []model.OutputChunk, secrets ...string) {
	t.Helper()
	if len(chunks) == 0 {
		t.Fatal("no chunks")
	}
	for _, secret := range secrets {
		forms := map[string]string{
			"plain":      secret,
			"base64":     base64.StdEncoding.EncodeToString([]byte(secret)),
			"base64 raw": base64.RawStdEncoding.EncodeToString([]byte(secret)),
			"base64 url": base64.URLEncoding.EncodeToString([]byte(secret)),
			"hex":        hex.EncodeToString([]byte(secret)),
			"url":        url.QueryEscape(secret),
			"path":       url.PathEscape(secret),
		}
		for _, c := range chunks {
			b, _ := json.Marshal(c)
			for name, form := range forms {
				if strings.Contains(c.Body, form) || strings.Contains(string(b), form) {
					t.Errorf("chunk %d (%s) contains the secret (%s): %s", c.Index, c.Kind, name, c.Body)
				}
			}
		}
	}
}

func TestRedactionFailureWritesNoOutput(t *testing.T) {
	f := newFixture(t)
	f.scanner = failingScanner{}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusFailed {
		t.Fatalf("status = %q", got.Status)
	}
	if n := len(f.chunksOf(model.ChunkSummary)); n != 0 {
		t.Errorf("summary written after redaction failed")
	}
	for _, c := range f.chunksOf(model.ChunkPlanText) {
		if strings.Contains(c.Body, "resource") {
			t.Errorf("plan text written after redaction failed: %s", c.Body)
		}
	}
}

type failingScanner struct{}

func (failingScanner) Scan(context.Context, []string) ([]string, error) {
	return nil, errors.New("gitleaks crashed")
}

// A secret only the scanner finds is scrubbed from every chunk.
func TestScannerFindingsAreScrubbed(t *testing.T) {
	f := newFixture(t)
	f.scanner = foundScanner{"terraform_data.leaky"}
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.chunksOf(model.ChunkPlanText) {
		if strings.Contains(c.Body, "terraform_data.leaky") {
			t.Errorf("scanner finding not scrubbed: %s", c.Body)
		}
	}
}

type foundScanner []string

func (s foundScanner) Scan(context.Context, []string) ([]string, error) { return s, nil }

func TestTimeoutReportsTimedOut(t *testing.T) {
	f := newFixture(t)
	f.proc.block = true
	f.cfg.Timeout = 100 * time.Millisecond
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(model.RunOutcome{Status: model.StatusTimedOut})
	if got.Status != model.StatusTimedOut {
		t.Fatalf("status = %q", got.Status)
	}
}

func TestPolicyResults(t *testing.T) {
	policyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(policyDir, "p.rego"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fail := `[{"filename":"-","namespace":"main","failures":[{"msg":"deleting terraform_data.leaky with ` + planted + `"}],"warnings":[{"msg":"careful"}]}]`
	for _, tc := range []struct {
		name     string
		out      string
		blocking bool
		status   model.RunStatus
		result   string
	}{
		{"pass", `[{"filename":"-","namespace":"main","successes":2}]`, true, model.StatusSucceeded, PolicyPass},
		{"warn", `[{"filename":"-","namespace":"main","warnings":[{"msg":"careful"}]}]`, true, model.StatusSucceeded, PolicyWarn},
		{"fail advisory", fail, false, model.StatusSucceeded, PolicyFail},
		{"fail blocking", fail, true, model.StatusDenied, PolicyFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.cfg.PolicyDir, f.cfg.PolicyBlocking = policyDir, tc.blocking
			f.proc.policyOut = tc.out
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tc.status || got.PolicyResult != tc.result {
				t.Fatalf("outcome = %+v", got)
			}
			if tc.status == model.StatusDenied && (got.Denial == nil || got.Denial.Check != string(apierr.CheckPlanPolicy)) {
				t.Fatalf("denial = %+v", got.Denial)
			}
			ps := f.chunksOf(model.ChunkPolicy)
			if len(ps) != 1 {
				t.Fatalf("policy chunks = %d", len(ps))
			}
			var rep PolicyReport
			if err := json.Unmarshal([]byte(ps[0].Body), &rep); err != nil {
				t.Fatal(err)
			}
			if rep.Result != tc.result {
				t.Errorf("report = %+v", rep)
			}
			assertNoSecretInChunks(t, f.chunks(), planted)
		})
	}
}

// Every tool process gets the locked-down environment, never the runner's own,
// and every plan runs with -lock=false -input=false.
func TestToolEnvironmentIsLockedDown(t *testing.T) {
	f := newFixture(t)
	// With a plan policy, so that conftest is one of the tools.
	f.cfg.PolicyDir = t.TempDir()
	must(t, os.WriteFile(filepath.Join(f.cfg.PolicyDir, "p.rego"), []byte("package main\n"), 0o600))
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	cmds := f.proc.commands()
	if len(cmds) == 0 {
		t.Fatal("no commands")
	}
	policyRuns := 0
	for _, c := range cmds {
		env := map[string]string{}
		for _, kv := range c.Env {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		for k := range env {
			if strings.HasPrefix(k, "TF_CLI_ARGS") || strings.HasPrefix(k, "TF_LOG") || k == "TF_PLUGIN_CACHE_DIR" || k == "SECRET_OF_RUNNER" {
				t.Errorf("%s %v got %s", c.Path, c.Args, k)
			}
		}
		// Every tool, conftest included: none runs as the runner's own user.
		if !c.Untrusted {
			t.Errorf("%s %v is not marked to run as the tool user", c.Path, c.Args)
		}
		if c.Path == f.cfg.Tools.Conftest {
			// conftest gets only PATH and a HOME, and both its HOME and its
			// working directory are the runner's scratch directory, which no
			// tool can write: not the bundle, and not the other tools' HOME.
			policyRuns++
			scratch := filepath.Join(f.cfg.WorkDir, "scratch")
			if c.Dir != scratch || !slices.Equal(c.Env, []string{"PATH=/usr/bin:/bin", "HOME=" + scratch}) {
				t.Errorf("conftest ran in %s with %v, want the scratch directory and only PATH and HOME there", c.Dir, c.Env)
			}
			continue
		}
		if env["TG_TF_PATH"] == "/evil" || env["HOME"] == "" || !strings.HasPrefix(env["HOME"], f.cfg.WorkDir) {
			t.Errorf("bad lockdown env for %v: %v", c.Args, env)
		}
		if env["TF_CLI_CONFIG_FILE"] == "" || env["TG_NO_HOOKS"] != "true" || env["TG_NON_INTERACTIVE"] != "true" {
			t.Errorf("lockdown settings missing for %v: %v", c.Args, env)
		}
		if env["HTTPS_PROXY"] != "http://proxy:3128" {
			t.Errorf("platform proxy not passed through")
		}
		if sub(c) == "plan" {
			for _, want := range []string{"-lock=false", "-input=false", "-detailed-exitcode"} {
				if !slices.Contains(c.Args, want) {
					t.Errorf("plan without %s: %v", want, c.Args)
				}
			}
			if env["TF_VAR_api_token"] == "" {
				t.Errorf("third-party credential not passed to the plan")
			}
		}
		if sub(c) == "render" && env["TF_VAR_api_token"] != "" {
			t.Errorf("render ran with credentials loaded")
		}
	}
	if policyRuns == 0 {
		t.Error("conftest did not run, so the policy step was not covered")
	}
	cfgFile := ""
	for _, kv := range cmds[0].Env {
		if v, ok := strings.CutPrefix(kv, "TF_CLI_CONFIG_FILE="); ok {
			cfgFile = v
		}
	}
	data, err := os.ReadFile(cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `exclude = ["*/*/*"]`) || !strings.Contains(string(data), "/opt/specplan/providers") {
		t.Errorf("CLI config does not lock providers to the mirror:\n%s", data)
	}
}

func TestFastAddsRefreshFalse(t *testing.T) {
	f := newFixture(t)
	f.req.Fast = true
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.proc.commands() {
		if sub(c) == "plan" && !slices.Contains(c.Args, "-refresh=false") {
			t.Errorf("fast plan without -refresh=false: %v", c.Args)
		}
	}
}

// T030: a unit whose state object doesn't exist is planned on an in-run local
// backend; Terragrunt units also get the shim that drops -backend-config.
func TestNoStateRewritesToLocalBackend(t *testing.T) {
	f := newFixture(t)
	f.identity = noStateIdentity{}
	f.locator.units = []locate.Unit{{Dir: "app", Terragrunt: true}, {Dir: "plain", Terragrunt: false}}
	f.bundle["plain/main.tf"] = "terraform {}\n"
	f.req.All = true
	f.req.Scope = "."
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v", got)
	}
	for _, dir := range []string{"app", "plain"} {
		data, err := os.ReadFile(filepath.Join(f.cfg.WorkDir, "bundle", dir, localBackendFile)) // #nosec G304 -- test temp dir
		if err != nil {
			t.Fatalf("%s: no local backend override: %v", dir, err)
		}
		if !strings.Contains(string(data), `backend "local"`) || !strings.Contains(string(data), filepath.Join(f.cfg.WorkDir, "state")) {
			t.Errorf("%s: override:\n%s", dir, data)
		}
	}
	for _, c := range f.proc.commands() {
		if sub(c) != "plan" {
			continue
		}
		var tf string
		for _, kv := range c.Env {
			if v, ok := strings.CutPrefix(kv, "TG_TF_PATH="); ok {
				tf = v
			}
		}
		if strings.Contains(c.Path, "terragrunt") && !strings.HasSuffix(tf, "tofu-no-state") {
			t.Errorf("terragrunt unit with no state not using the shim: %q", tf)
		}
	}
}

type noStateIdentity struct{}

func (noStateIdentity) PrepareAzure(context.Context, string) (map[string]string, error) {
	return nil, errors.New("no azure here")
}
func (noStateIdentity) PrepareGCP(context.Context, string) (map[string]string, error) {
	// #nosec G101 -- a fake token planted on purpose
	return map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": "/x/creds.json", "GOOGLE_OAUTH_ACCESS_TOKEN": "ya29.secret-token-value"}, nil
}
func (noStateIdentity) StateExists(context.Context, model.StateRef) (bool, error) { return false, nil }

// stateErrIdentity can't tell whether a state object exists (the storage API
// failed). The run fails before any init or plan: whether to rewrite a unit to a
// local backend can't be decided.
type stateErrIdentity struct{ noStateIdentity }

func (stateErrIdentity) StateExists(context.Context, model.StateRef) (bool, error) {
	return false, errors.New("storage: 503 for " + planted)
}

func TestNoStateRefusesSubmittedOverride(t *testing.T) {
	f := newFixture(t)
	f.identity = noStateIdentity{}
	f.bundle["app/backend_override.tf"] = "terraform {}\n"
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckSourcePolicy) {
		t.Fatalf("outcome = %+v", got)
	}
}

// Identity variables that look like secrets are scrubbed; a forbidden identity
// variable fails the run.
func TestIdentitySecretsScrubbed(t *testing.T) {
	f := newFixture(t)
	f.proc.planEvents = `{"type":"planned_change","change":{"resource":{"addr":"x.ya29.secret-token-value"},"action":"create"}}` + "\n"
	f.identity = noStateIdentity{}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome %+v", got)
	}
	for _, c := range f.chunks() {
		if strings.Contains(c.Body, "ya29.secret-token-value") {
			t.Errorf("identity token leaked: %s", c.Body)
		}
	}
}
