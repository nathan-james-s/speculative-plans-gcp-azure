package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// errUnitsUnavailable stands in for any failure to list a directory's units.
var errUnitsUnavailable = errors.New("test: units can't be listed")

var sampleRepo = map[string]string{
	"root.hcl":                 "remote_state {}\n",
	"live/app/terragrunt.hcl":  "include \"root\" { path = find_in_parent_folders(\"root.hcl\") }\n",
	"live/app/main.tf":         "resource \"null_resource\" \"a\" {}\n",
	"live/app/README.md":       "not infrastructure\n",
	"live/app/.terraform/x.tf": "cache\n",
}

func whoamiWith(workspaces ...string) gen.WhoAmI {
	ops := []gen.WhoAmIAssignmentsOperations{"plan"}
	as := make([]struct {
		Operations *[]gen.WhoAmIAssignmentsOperations `json:"operations,omitempty"`
		Workspace  *string                            `json:"workspace,omitempty"`
	}, len(workspaces))
	for i, w := range workspaces {
		as[i].Workspace = ptr(w)
		as[i].Operations = &ops
	}
	return gen.WhoAmI{Principal: ptr("dev@example.com"), CallerType: ptr(gen.WhoAmICallerType("developer")), Assignments: &as}
}

// whoamiOps is a caller assigned to one workspace with the given operations.
func whoamiOps(ws string, ops ...gen.WhoAmIAssignmentsOperations) gen.WhoAmI {
	w := whoamiWith(ws)
	(*w.Assignments)[0].Operations = &ops
	return w
}

func okResolve(ws string) func([]gen.StateLocationRef) []ResolveResult {
	return func(locs []gen.StateLocationRef) []ResolveResult {
		out := make([]ResolveResult, len(locs))
		for i := range locs {
			out[i] = ResolveResult{Workspace: ptr(ws), Reason: "ok"}
		}
		return out
	}
}

func TestPlanEndToEndWithDroppedStream(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("team-a")
	f.runs = []*fakeRun{planRun("run-1", "team-a", "live/app", model.ExitChanges)}
	f.dropAfter = 4 // drop in the middle of the plan text
	f.overlap = true
	f.notReadyCount = 1
	// The server already has main.tf's content.
	f.have[digestOf("resource \"null_resource\" \"a\" {}\n")] = true

	ta := newTestApp(t, srv.URL)
	shared := &syncBuffer{}
	ta.Stdout, ta.Stderr = shared, shared
	ta.Locator = &fakeLocator{
		units: []locate.Unit{{Dir: "live/app", Terragrunt: true}},
		refs:  map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "state", Key: "live/app"}},
	}
	code := ta.run("plan", filepath.Join(repo, "live", "app"))
	out := shared.String()
	if code != ExitChanges {
		t.Fatalf("exit %d, want %d\n%s", code, ExitChanges, out)
	}

	// The local check saw exactly the bundled files.
	checked := ta.Checker.(*fakeChecker).checked
	slices.Sort(checked)
	if want := []string{"live/app/main.tf", "live/app/terragrunt.hcl", "root.hcl"}; !slices.Equal(checked, want) {
		t.Errorf("checked %v, want %v", checked, want)
	}
	// Only the missing content was uploaded.
	if len(f.uploaded) != 2 {
		t.Errorf("uploaded %d blobs, want 2", len(f.uploaded))
	}
	if _, ok := f.uploaded[digestOf("resource \"null_resource\" \"a\" {}\n")]; ok {
		t.Error("uploaded content the server already had")
	}
	// The run request carries the scope and resolved targets.
	if f.runReq == nil || deref(f.runReq.Scope) != "live/app" || f.runReq.Targets == nil ||
		len(*f.runReq.Targets) != 1 || (*f.runReq.Targets)[0].Workspace != "team-a" {
		t.Errorf("run request = %+v", f.runReq)
	}
	// Reconnected once with Last-Event-ID of the last event seen.
	if !slices.Equal(f.lastEventIDs, []string{"", "3"}) {
		t.Errorf("Last-Event-ID headers %q", f.lastEventIDs)
	}
	// Run ID first, then progress, plan text without gaps or duplicates, then policy.
	order := []string{"run run-1 started", "[live/app] init", "=== plan: live/app ===",
		"# null_resource.a will be created", "Plan: 1 to add", "=== policy: live/app ===", "result: pass", "changes present"}
	pos := -1
	for _, s := range order {
		i := strings.Index(out, s)
		if i < 0 || i < pos {
			t.Fatalf("%q missing or out of order in:\n%s", s, out)
		}
		pos = i
	}
	if strings.Count(out, "will be created") != 1 || strings.Count(out, "Plan: 1 to add") != 1 {
		t.Errorf("duplicated output after reconnect:\n%s", out)
	}
	for _, req := range f.requestLog() {
		if strings.HasPrefix(req, "DELETE") {
			t.Errorf("unexpected %s", req)
		}
	}
}

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestPlanJSONPrintsRunResult(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-2", "team-a", "live/app", model.ExitNoChanges)}
	ta := newTestApp(t, srv.URL)
	code := ta.run("plan", "--json", "--workspace", "team-a", filepath.Join(repo, "live", "app"))
	if code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	var res gen.RunResult
	if err := json.Unmarshal([]byte(ta.out.String()), &res); err != nil {
		t.Fatalf("stdout is not a RunResult: %v\n%s", err, ta.out.String())
	}
	if deref(res.Run.Id) != "run-2" {
		t.Errorf("result run %v", res.Run)
	}
	// --workspace skips resolution entirely.
	for _, r := range f.requestLog() {
		if strings.Contains(r, "resolve") || strings.Contains(r, "whoami") {
			t.Errorf("unexpected %s with --workspace", r)
		}
	}
	if !strings.Contains(ta.err.String(), "run run-2 started") {
		t.Errorf("run ID not printed on stderr:\n%s", ta.err.String())
	}
}

func TestPlanLocalCheckFailureSendsNothing(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	ta := newTestApp(t, srv.URL)
	ta.Checker = &fakeChecker{findings: []apierr.Finding{{File: "live/app/main.tf", Line: 3, Rule: "provisioner", Message: "provisioners are not allowed"}}}
	code := ta.run("plan", filepath.Join(repo, "live", "app"))
	if code != ExitDenied {
		t.Fatalf("exit %d, want %d", code, ExitDenied)
	}
	if !strings.Contains(ta.err.String(), "live/app/main.tf:3: provisioner: provisioners are not allowed") {
		t.Errorf("findings not shown:\n%s", ta.err.String())
	}
	if n := len(f.requestLog()); n != 0 {
		t.Errorf("%d requests sent after a failed source check", n)
	}
}

func TestPlanCheckerErrorFailsClosed(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	ta := newTestApp(t, srv.URL)
	ta.Checker = &fakeChecker{err: errors.New("sourcecheck: not implemented yet")}
	if code := ta.run("plan", filepath.Join(repo, "live", "app")); code != ExitError {
		t.Fatalf("exit %d, want %d", code, ExitError)
	}
	if n := len(f.requestLog()); n != 0 {
		t.Errorf("%d requests sent when the check could not run", n)
	}
}

func TestWorkspaceFallbacks(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	dir := filepath.Join(repo, "live", "app")

	t.Run("single workspace when extraction fails", func(t *testing.T) {
		f, srv := newFakeAPI(t)
		f.whoami = whoamiWith("only-ws")
		f.runs = []*fakeRun{planRun("r", "only-ws", "live/app", 0)}
		ta := newTestApp(t, srv.URL)
		ta.Locator = &fakeLocator{units: []locate.Unit{{Dir: "live/app"}}, refErr: locate.ErrNoBackend}
		if code := ta.run("plan", dir); code != 0 {
			t.Fatalf("exit %d\n%s", code, ta.err.String())
		}
		if (*f.runReq.Targets)[0].Workspace != "only-ws" {
			t.Errorf("targets %+v", *f.runReq.Targets)
		}
		if !strings.Contains(ta.err.String(), "using your only workspace only-ws") {
			t.Errorf("fallback not explained:\n%s", ta.err.String())
		}
	})

	t.Run("not onboarded and several workspaces asks for --workspace", func(t *testing.T) {
		f, srv := newFakeAPI(t)
		f.whoami = whoamiWith("a", "b")
		f.resolve = func(locs []gen.StateLocationRef) []ResolveResult {
			return []ResolveResult{{Reason: "not_onboarded"}}
		}
		ta := newTestApp(t, srv.URL)
		ta.Locator = &fakeLocator{
			units: []locate.Unit{{Dir: "live/app"}},
			refs:  map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "x", Key: "y"}},
		}
		if code := ta.run("plan", dir); code != ExitUsage {
			t.Fatalf("exit %d, want %d", code, ExitUsage)
		}
		msg := ta.err.String()
		for _, s := range []string{"pass --workspace", "yours: a, b", "not onboarded"} {
			if !strings.Contains(msg, s) {
				t.Errorf("message lacks %q:\n%s", s, msg)
			}
		}
		if f.runReq != nil {
			t.Error("a run was created")
		}
	})

	// An unassigned caller, or one with no plan assignment, is refused as an
	// authorization failure (4) with or without --workspace, never as a usage
	// error (5), and nothing is uploaded.
	t.Run("no workspace that allows plan is an authorization failure", func(t *testing.T) {
		for name, who := range map[string]gen.WhoAmI{
			"unassigned":    whoamiWith(),
			"null":          {Principal: ptr("entra:nobody")},
			"drift only":    whoamiOps("ws", "drift"),
			"generate only": whoamiOps("ws", "generate"),
		} {
			for _, loc := range []*fakeLocator{
				{units: []locate.Unit{{Dir: "live/app"}}, refErr: locate.ErrNoBackend},
				{units: []locate.Unit{{Dir: "live/app"}}, refs: map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "x", Key: "y"}}},
			} {
				f, srv := newFakeAPI(t)
				f.whoami = who
				f.resolve = func([]gen.StateLocationRef) []ResolveResult { return []ResolveResult{{Reason: "not_assigned"}} }
				ta := newTestApp(t, srv.URL)
				ta.Locator = loc
				if code := ta.run("plan", dir); code != ExitAuth {
					t.Errorf("%s (ref error %v): exit %d, want %d\n%s", name, loc.refErr, code, ExitAuth, ta.err.String())
				}
				if !strings.Contains(ta.err.String(), "assign") {
					t.Errorf("%s: the refusal does not say why:\n%s", name, ta.err.String())
				}
				for _, r := range f.requestLog() {
					if strings.Contains(r, "/v1/bundles") || strings.Contains(r, "/v1/runs") {
						t.Errorf("%s: sent %s", name, r)
					}
				}
			}
		}
	})

	// A unit whose state belongs to a workspace the caller isn't assigned to
	// never falls back to the caller's only workspace (spec US2 scenario 5):
	// it is an authorization failure and nothing is uploaded or started.
	t.Run("not assigned never falls back to the only workspace", func(t *testing.T) {
		f, srv := newFakeAPI(t)
		f.whoami = whoamiWith("only-ws")
		f.resolve = func([]gen.StateLocationRef) []ResolveResult { return []ResolveResult{{Reason: "not_assigned"}} }
		ta := newTestApp(t, srv.URL)
		ta.Locator = &fakeLocator{
			units: []locate.Unit{{Dir: "live/app"}},
			refs:  map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "x", Key: "y"}},
		}
		if code := ta.run("plan", dir); code != ExitAuth {
			t.Fatalf("exit %d, want %d\n%s", code, ExitAuth, ta.err.String())
		}
		if strings.Contains(ta.err.String(), "using your only workspace") || !strings.Contains(ta.err.String(), "not assigned") {
			t.Errorf("message:\n%s", ta.err.String())
		}
		for _, r := range f.requestLog() {
			if strings.Contains(r, "/v1/bundles") || strings.Contains(r, "/v1/runs") {
				t.Errorf("sent %s", r)
			}
		}
	})

	t.Run("unit listing failure plans the directory as one unit", func(t *testing.T) {
		f, srv := newFakeAPI(t)
		f.runs = []*fakeRun{planRun("r", "w", "live/app", 0)}
		ta := newTestApp(t, srv.URL)
		ta.Locator = &fakeLocator{unitsErr: errUnitsUnavailable}
		if code := ta.run("plan", "--workspace", "w", dir); code != 0 {
			t.Fatalf("exit %d\n%s", code, ta.err.String())
		}
		if (*f.runReq.Targets)[0].Unit != "live/app" {
			t.Errorf("targets %+v", *f.runReq.Targets)
		}
	})

	t.Run("--all needs unit listing", func(t *testing.T) {
		_, srv := newFakeAPI(t)
		ta := newTestApp(t, srv.URL)
		ta.Locator = &fakeLocator{unitsErr: errUnitsUnavailable}
		if code := ta.run("plan", "--all", "--workspace", "w", dir); code != ExitError {
			t.Fatalf("exit %d", code)
		}
	})
}

func TestPlanDeniedByServer(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	dir := filepath.Join(repo, "live", "app")
	cases := []struct {
		check  string
		status int
		want   int
	}{
		{"operation_not_allowed", 403, ExitAuth},
		{"authorization", 403, ExitAuth},
		{"location_rule", 422, ExitDenied},
		{"rate_limit", 429, ExitDenied},
	}
	for _, c := range cases {
		t.Run(c.check, func(t *testing.T) {
			f, srv := newFakeAPI(t)
			detail := "you may not do that here"
			findings := []struct {
				File    *string `json:"file,omitempty"`
				Line    *int    `json:"line,omitempty"`
				Message *string `json:"message,omitempty"`
				Rule    *string `json:"rule,omitempty"`
			}{{File: ptr("live/app/main.tf"), Line: ptr(2), Rule: ptr("backend"), Message: ptr("state outside workspace")}}
			f.runError = &gen.Problem{Status: c.status, Check: gen.ProblemCheck(c.check), Title: "Denied", Detail: &detail, Findings: &findings}
			ta := newTestApp(t, srv.URL)
			if code := ta.run("plan", "--workspace", "w", dir); code != c.want {
				t.Fatalf("exit %d, want %d", code, c.want)
			}
			msg := ta.err.String()
			for _, s := range []string{`denied by check "` + c.check + `"`, detail, "live/app/main.tf:2: backend: state outside workspace"} {
				if !strings.Contains(msg, s) {
					t.Errorf("message lacks %q:\n%s", s, msg)
				}
			}
		})
	}
}

func TestRunOutcomeExitCodes(t *testing.T) {
	cases := []struct {
		status string
		exit   *int
		check  string
		want   int
	}{
		{"succeeded", ptr(0), "", ExitNoChanges},
		{"succeeded", ptr(2), "", ExitChanges},
		{"succeeded", ptr(1), "", ExitError},
		{"failed", nil, "", ExitError},
		{"timed_out", nil, "", ExitError},
		{"denied", nil, "plan_policy", ExitDenied},
		{"denied", nil, "source_policy", ExitDenied},
		{"rejected", nil, "operation_not_allowed", ExitAuth},
		{"rejected", nil, "", ExitDenied},
		{"running", nil, "", ExitError},
	}
	for _, c := range cases {
		run := gen.Run{Status: ptr(gen.RunStatus(c.status)), ExitCode: c.exit}
		if c.check != "" {
			run.Denial = &struct {
				Check   *string `json:"check,omitempty"`
				Message *string `json:"message,omitempty"`
			}{Check: ptr(c.check)}
		}
		if got := runExitCode(&run); got != c.want {
			t.Errorf("%s/%v/%s: exit %d, want %d", c.status, c.exit, c.check, got, c.want)
		}
	}
	if got := combineExit([]int{0, 2, 1}); got != ExitError {
		t.Errorf("combine = %d", got)
	}
	if got := combineExit([]int{2, 3, 0}); got != ExitDenied {
		t.Errorf("combine = %d", got)
	}
}

func TestPlanGroupedRunsJSONArray(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = func(locs []gen.StateLocationRef) []ResolveResult {
		return []ResolveResult{{Workspace: ptr("a"), Reason: "ok"}, {Workspace: ptr("b"), Reason: "ok"}}
	}
	f.runs = []*fakeRun{planRun("ra", "a", "live/app", 0), planRun("rb", "b", "live/db", 2)}
	ta := newTestApp(t, srv.URL)
	ta.Locator = &fakeLocator{
		units: []locate.Unit{{Dir: "live/app"}, {Dir: "live/db"}},
		refs: map[string]model.StateRef{
			"live/app": {Backend: model.BackendGCS, Bucket: "s", Key: "a"},
			"live/db":  {Backend: model.BackendAzureRM, Account: "acct", Container: "c", Key: "b"},
		},
	}
	code := ta.run("plan", "--all", "--json", repo)
	if code != ExitChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	var res []gen.RunResult
	if err := json.Unmarshal([]byte(ta.out.String()), &res); err != nil || len(res) != 2 {
		t.Fatalf("want a JSON array of 2 results: %v\n%s", err, ta.out.String())
	}
	// --all sends the discovered units as explicit targets with all=false: a
	// runner given all=true would rediscover every unit in scope, including the
	// other workspace's.
	if deref(f.runReq.Scope) != "." || *f.runReq.All || f.runReq.Targets == nil || len(*f.runReq.Targets) != 2 {
		t.Errorf("run request %+v", f.runReq)
	}
}

func TestInterruptDoesNotCancelRun(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-x", "w", "live/app", 0)}
	f.stallFirst = true
	ta := newTestApp(t, srv.URL)
	ta.IdleTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for !strings.Contains(ta.err.String(), "run run-x started") {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	code := ta.Run(ctx, []string{"plan", "--workspace", "w", filepath.Join(repo, "live", "app")})
	if code != ExitInterrupted {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "iac attach run-x") {
		t.Errorf("no attach hint:\n%s", ta.err.String())
	}
	for _, r := range f.requestLog() {
		if !strings.HasPrefix(r, "GET") && !strings.HasPrefix(r, "POST /v1/bundles") &&
			!strings.HasPrefix(r, "PUT /v1/bundles") && r != "POST /v1/runs" {
			t.Errorf("unexpected request %s", r)
		}
	}
}

func TestIdleStreamReconnects(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-i", "w", "u", 2)}
	f.stallFirst = true
	ta := newTestApp(t, srv.URL)
	ta.IdleTimeout = 100 * time.Millisecond
	if code := ta.run("attach", "run-i"); code != ExitChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if f.connections != 2 {
		t.Errorf("connections = %d, want 2", f.connections)
	}
}

// A connection whose response headers never arrive is abandoned after the idle
// timeout too. Seen on a real deployment: the API finished streaming a run in
// 75 s, the CLI never received the response, and with no timer before the
// headers it waited 29 minutes for the connection to fail.
func TestStreamWithNoResponseReconnects(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-h", "w", "u", 2)}
	f.silentFirst = true
	ta := newTestApp(t, srv.URL)
	ta.IdleTimeout = 100 * time.Millisecond
	done := make(chan int, 1)
	go func() { done <- ta.run("attach", "run-h") }()
	select {
	case code := <-done:
		if code != ExitChanges {
			t.Fatalf("exit %d\n%s", code, ta.err.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attach still waiting on a connection that never answered")
	}
	if f.connections != 2 {
		t.Errorf("connections = %d, want 2", f.connections)
	}
}

func TestStreamGivesUpAfterMaxReconnects(t *testing.T) {
	f, srv := newFakeAPI(t)
	run := planRun("run-g", "w", "u", 0)
	run.chunks = run.chunks[:2] // never sends a status event
	f.runs = []*fakeRun{run}
	ta := newTestApp(t, srv.URL)
	if code := ta.run("attach", "run-g"); code != ExitError {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(ta.err.String(), "gave up after 3 reconnects") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
}

// --fast reaches the run request, and is off unless asked for.
func TestPlanFastFlagReachesTheRunRequest(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	unit := filepath.Join(repo, "live", "app")
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"plan", "--workspace", "w", unit}, false},
		{[]string{"plan", "--fast", "--workspace", "w", unit}, true},
		{[]string{"plan", "--workspace", "w", unit, "--fast"}, true}, // flags may follow the directory
		{[]string{"plan", "--fast=false", "--workspace", "w", unit}, false},
	} {
		f, srv := newFakeAPI(t)
		f.runs = []*fakeRun{planRun("run-1", "w", "live/app", 0)}
		ta := newTestApp(t, srv.URL)
		if code := ta.run(tc.args...); code != ExitNoChanges {
			t.Fatalf("iac %v: exit %d\n%s", tc.args[:len(tc.args)-1], code, ta.err.String())
		}
		if f.runReq == nil || f.runReq.Fast == nil {
			t.Fatalf("iac %v: the run request has no fast field: %+v", tc.args, f.runReq)
		}
		if *f.runReq.Fast != tc.want {
			t.Errorf("iac %v: the run request says fast=%v, want %v", tc.args, *f.runReq.Fast, tc.want)
		}
		if op := f.runReq.Operation; op != "plan" {
			t.Errorf("operation %q", op)
		}
	}
}
