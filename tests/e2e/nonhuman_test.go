package e2e

// nonhuman_test.go runs user story 9 (cloud agents and scheduled services plan
// without stored secrets, scenarios 1-5) against the dev harness, with the Plan
// API validating real signed tokens: two local OIDC issuers (internal/auth/
// authtest) stand in for GitHub Actions and Entra ID, and every caller,
// developers included, signs in with a token one of them signed. Nothing else is
// configured on either side: the API holds issuer URLs and audiences, and a
// caller holds its token.
//
// What can't be shown here is the real issuers' behaviour (GitHub's claim
// formats, Entra's agent-identity facets) and the Entra Agent ID provisioning
// with a named sponsor (scenario 3), which needs a tenant; see the report of
// each test.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const (
	apiAudience = "api://specplan-e2e"
	// agentApp is an Entra agent identity's application (client) ID.
	agentApp   = "11112222-bbbb-3333-cccc-4444dddd5555"
	agentPrinc = "entra:agent:" + agentApp
	mainSub    = "repo:octo-org/octo-repo:ref:refs/heads/main"
)

// issuers are the two local OIDC issuers the API trusts.
type issuers struct {
	t         *testing.T
	gh, entra *authtest.Issuer
}

// newNonHumanHarness starts the dev harness with the API trusting the two test
// issuers and no development tokens. maxConcurrent, when positive, is every
// caller's concurrent-run cap.
func newNonHumanHarness(t *testing.T, maxConcurrent int) (*devHarness, *issuers) {
	t.Helper()
	is := &issuers{t: t, gh: authtest.New(t), entra: authtest.New(t)}
	h := newDevHarnessWith(t, func(c *config.API, o *api.Options) {
		c.Issuers = []model.TrustedIssuer{
			{Issuer: is.gh.URL, Audiences: []string{apiAudience}, Kind: model.IssuerGitHub},
			{Issuer: is.entra.URL, Audiences: []string{apiAudience}, Kind: model.IssuerEntra},
		}
		if maxConcurrent > 0 {
			c.Limits.MaxConcurrentRuns = maxConcurrent
		}
		// Both issuers serve TLS from httptest; this client trusts both.
		o.HTTPClient = is.gh.Client()
		o.HTTPClient.Transport.(*http.Transport).TLSClientConfig.RootCAs.AddCert(is.entra.Server.Certificate())
	})
	return h, is
}

// github signs a GitHub Actions token of repository 1/<repoID>. sha is the
// commit the workflow runs on ("" for none). The ref and event_name claims
// follow the subject, as GitHub sets them: a "ref:<ref>" subject is a push to
// that ref, a "pull_request" subject a pull request's merge ref.
func (is *issuers) github(repoID, sub, sha string, mods ...func(map[string]any)) string {
	c := is.gh.Claims(apiAudience, sub)
	c["repository"], c["repository_owner"] = "octo-org/octo-repo", "octo-org"
	c["repository_owner_id"], c["repository_id"] = "1", repoID
	if sha != "" {
		c["sha"] = sha
	}
	if _, ref, ok := strings.Cut(sub, ":ref:"); ok {
		c["ref"], c["event_name"] = ref, "push"
	} else if strings.HasSuffix(sub, ":pull_request") {
		c["ref"], c["event_name"] = "refs/pull/7/merge", "pull_request"
	}
	for _, m := range mods {
		m(c)
	}
	return is.gh.Sign(is.t, c, "")
}

// entraUser signs an Entra token of a user, managed identity, or service
// principal with object ID oid: principal entra:<oid>.
func (is *issuers) entraUser(oid string, mods ...func(map[string]any)) string {
	c := is.entra.Claims(apiAudience, oid+"-subject")
	c["oid"], c["azp"] = oid, "00000000-0000-0000-0000-0000000000c1"
	for _, m := range mods {
		m(c)
	}
	return is.entra.Sign(is.t, c, "")
}

// entraAgent signs an Entra agent identity's app-only token: principal
// entra:agent:<agentApp>.
func (is *issuers) entraAgent(mods ...func(map[string]any)) string {
	c := is.entra.Claims(apiAudience, "agent-subject")
	c["azp"], c["oid"], c["idtyp"], c["xms_act_fct"], c["xms_sub_fct"] = agentApp, "agent-sp-oid", "app", "11", "11"
	for _, m := range mods {
		m(c)
	}
	return is.entra.Sign(is.t, c, "")
}

// lookupRun reads a run record without failing the test, for use off the test's
// goroutine.
func (h *devHarness) lookupRun(id string) (model.Run, bool) {
	var r model.Run
	_, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindRun, id, &r)
	return r, err == nil
}

// holdRuns makes the runner wait, before it starts, on every run whose
// requester is one of types, until the returned release is called. Release is
// also called when the test ends.
func (h *devHarness) holdRuns(types ...model.CallerType) (release func()) {
	ch := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(ch) }) }
	h.t.Cleanup(release)
	h.mu.Lock()
	h.gate = func(_, runID string) {
		if r, ok := h.lookupRun(runID); ok && slices.Contains(types, r.Requester.CallerType) {
			<-ch
		}
	}
	h.mu.Unlock()
	return release
}

// waitDispatched waits until n runs have been dispatched in all.
func (h *devHarness) waitDispatched(n int) {
	h.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for len(h.dispatcher.Seen()) < n {
		if time.Now().After(deadline) {
			h.t.Fatalf("%d runs dispatched, want %d", len(h.dispatcher.Seen()), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// toolText is a tool result's structured content as JSON text.
func toolText(res *sdk.CallToolResult) string {
	data, _ := json.Marshal(res.StructuredContent)
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*sdk.TextContent); ok {
			return string(data) + tc.Text
		}
	}
	return string(data)
}

// startDrift calls start_full_drift and returns the result and the run ID.
func startDrift(t *testing.T, cs *sdk.ClientSession, args map[string]any) (*sdk.CallToolResult, string) {
	t.Helper()
	res, v := callTool(t, cs, mcp.ToolStartFullDrift, args)
	if res.IsError {
		return res, ""
	}
	var st mcp.StartFullDriftOutput
	decodeInto(t, v, &st)
	return res, deref(st.Run.Id)
}

// Scenarios 1 and 2: a GitHub Actions job of an assigned repository plans with
// its OIDC token and nothing else, and is recorded as a cloud agent; a token
// that is expired, for another audience, signed by an unknown key or issuer, or
// that names its repository inconsistently, is refused, and so is a valid
// token of any repository that isn't assigned, including one with the same name
// and a different ID. Its drift upload is recorded only for the commit its token
// names: a pull request's token can't record the default branch. Generate is
// refused.
func TestNonHumanGitHubCloudAgent(t *testing.T) {
	h, is := newNonHumanHarness(t, 0)
	const principal = "github:1/2"
	h.assign(model.Assignment{Principal: principal, CallerType: model.CallerCloudAgent, Workspace: "payments-dev", Operations: []model.Operation{model.OpPlan, model.OpDrift}})
	head := h.withOrigin()
	token := is.github("2", mainSub, head)
	var outs []cliResult

	// The job holds its token and the API URL; nothing else is configured or
	// written, and the token is all the API needs.
	cfgDir := t.TempDir()
	app := func(tok string) *cli.App {
		env := map[string]string{"IAC_API_URL": h.url, "IAC_TOKEN": tok, "IAC_CONFIG": filepath.Join(cfgDir, "config.toml")}
		return &cli.App{Getenv: func(k string) string { return env[k] }, RetryDelay: 50 * time.Millisecond}
	}
	h.edit("live/app/main.tf", `default = "orders"`, `default = "orders-v2"`)
	r := h.iacWith(app(token), "plan", "live/app")
	outs = append(outs, r)
	if r.code != cli.ExitChanges || !strings.Contains(r.stdout, "terraform_data.db will be updated in-place") {
		t.Fatalf("plan: exit %d\n%s", r.code, r.both)
	}
	run := h.onlyRun()
	if run.Requester.Principal != principal || run.Requester.CallerType != model.CallerCloudAgent || run.Status != model.StatusSucceeded {
		t.Errorf("run %+v", run)
	}
	for _, a := range h.audits() {
		if a.RunID == run.ID && (a.CallerType != model.CallerCloudAgent || a.Issuer != is.gh.URL || a.Principal != principal) {
			t.Errorf("audit record %+v", a)
		}
	}
	if entries, err := os.ReadDir(cfgDir); err != nil || len(entries) != 0 {
		t.Errorf("the CLI wrote to its configuration directory: %v %v", entries, err)
	}
	var who struct {
		Principal  string `json:"principal"`
		CallerType string `json:"caller_type"`
	}
	if status, body := h.apiCall(token, http.MethodGet, "/v1/whoami", nil); status != http.StatusOK || json.Unmarshal(body, &who) != nil ||
		who.Principal != principal || who.CallerType != "cloud_agent" {
		t.Errorf("whoami: %d %s", status, body)
	}

	// Tokens that must not work. Each is refused before anything is uploaded
	// or dispatched.
	now := time.Now()
	otherIssuer := authtest.New(t)
	unpublished := is.gh.AddKey(t, "RS256", false)
	forged := map[string]string{
		"expired": is.github("2", mainSub, head, func(c map[string]any) {
			c["iat"], c["nbf"], c["exp"] = now.Add(-2*time.Hour).Unix(), now.Add(-2*time.Hour).Unix(), now.Add(-time.Hour).Unix()
		}),
		"another audience": is.github("2", mainSub, head, func(c map[string]any) { c["aud"] = "api://another-service" }),
		"unpublished key": func() string {
			c := is.gh.Claims(apiAudience, mainSub)
			c["repository"], c["repository_owner"], c["repository_owner_id"], c["repository_id"] = "octo-org/octo-repo", "octo-org", "1", "2"
			return is.gh.Sign(t, c, unpublished)
		}(),
		"untrusted issuer": func() string {
			c := otherIssuer.Claims(apiAudience, mainSub)
			c["repository"], c["repository_owner"], c["repository_owner_id"], c["repository_id"] = "octo-org/octo-repo", "octo-org", "1", "2"
			return otherIssuer.Sign(t, c, "")
		}(),
		"subject IDs disagree":             is.github("2", "repo:octo-org@1/octo-repo@3:ref:refs/heads/main", head),
		"subject names another repository": is.github("2", "repo:octo-org/other-repo:ref:refs/heads/main", head),
		// Scenario 2: valid tokens of repositories that are not assigned.
		"same name, re-created repository": is.github("3", mainSub, head),
		"another owner's repository 2":     is.github("2", mainSub, head, func(c map[string]any) { c["repository_owner_id"] = "9" }),
	}
	seen, runs := len(h.dispatcher.Seen()), len(h.runs())
	for name, tok := range forged {
		r := h.iacWith(app(tok), "plan", "--workspace", "payments-dev", "live/app")
		outs = append(outs, r)
		if r.code != cli.ExitAuth {
			t.Errorf("%s: exit %d\n%s", name, r.code, r.both)
		}
	}
	if n := len(h.dispatcher.Seen()); n != seen {
		t.Errorf("%d runs dispatched for refused tokens", n-seen)
	}
	for _, run := range h.newRuns(runs) {
		if run.Status != model.StatusRejected {
			t.Errorf("run %+v", run)
		}
	}
	// A signed-in but unassigned repository's refusal is audited.
	audited := false
	for _, a := range h.audits() {
		if a.Principal == "github:1/3" && a.Action == model.AuditRefused && a.Status == model.StatusRejected {
			audited = true
		}
	}
	if !audited {
		t.Error("no audit record of the unassigned repository's refusal")
	}

	// Generate is refused, whatever the request.
	gen := h.iacWith(app(token), "generate", "--workspace", "payments-dev", h.addImportExample())
	outs = append(outs, gen)
	if gen.code != cli.ExitAuth || !strings.Contains(gen.stderr, "operation_not_allowed") {
		t.Errorf("generate: exit %d\n%s", gen.code, gen.both)
	}

	// Drift: the job on the default branch records the commit its token names.
	git(t, h.repo, "checkout", "--", ".")
	if err := os.RemoveAll(h.abs(importExample)); err != nil {
		t.Fatal(err)
	}
	d := h.iacWith(app(token), "drift", "--full", "live/network")
	outs = append(outs, d)
	if d.code != cli.ExitNoChanges || !strings.Contains(d.stderr, "uploaded by "+principal) ||
		!strings.Contains(d.stderr, "recorded as the workspace's latest default-branch commit") {
		t.Errorf("drift on the default branch: exit %d\n%s", d.code, d.stderr)
	}
	// A new commit lands on the default branch. A pull request's job, whose
	// token names the pull request's merge commit, can't record it, and the
	// recorded latest stays where it was.
	h.write("live/network/NOTES.md", "A newer commit.\n")
	newHead := h.push("a newer commit")
	mergeCommit := strings.Repeat("7c", 20)
	prToken := is.github("2", "repo:octo-org/octo-repo:pull_request", mergeCommit)
	pr := h.iacWith(app(prToken), "drift", "--full", "live/network")
	outs = append(outs, pr)
	if pr.code != cli.ExitAuth || !strings.Contains(pr.stderr, "issued for commit "+mergeCommit) {
		t.Errorf("drift from a pull request: exit %d\n%s", pr.code, pr.stderr)
	}
	var latest struct {
		Revision string `json:"revision"`
	}
	if _, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindRevision, "ws~payments-dev~latest", &latest); err != nil || latest.Revision != head {
		t.Errorf("latest recorded commit %q (%v), want %s", latest.Revision, err, head)
	}
	// The push's own job records it.
	pushed := h.iacWith(app(is.github("2", mainSub, newHead)), "drift", "--full", "live/network")
	outs = append(outs, pushed)
	if pushed.code != cli.ExitNoChanges || !strings.Contains(pushed.stderr, newHead) {
		t.Errorf("drift of the pushed commit: exit %d\n%s", pushed.code, pushed.stderr)
	}
	h.checkInvariants(outs...)
}

// Scenario 3, the part that doesn't need a tenant: an Entra agent identity's
// app-only token is the principal entra:agent:<client id> and always a cloud
// agent, even when an admin assigns it as a developer with generate; it is
// limited to its workspace. The same agent acting for a signed-in developer, an
// agent's user account, a malformed facet claim, and an agent token without
// the facet claims (which is an ordinary app token with no assignment) get
// nothing. The named human sponsor is set where the agent identity is
// provisioned, which needs a tenant.
func TestNonHumanEntraAgentIdentity(t *testing.T) {
	h, is := newNonHumanHarness(t, 0)
	// An admin's mistake: the assignment says developer and grants generate.
	h.assign(model.Assignment{Principal: agentPrinc, CallerType: model.CallerDeveloper, Workspace: "payments-dev",
		Operations: []model.Operation{model.OpPlan, model.OpGenerate}})
	token := is.entraAgent()
	var outs []cliResult

	var who struct {
		Principal   string `json:"principal"`
		CallerType  string `json:"caller_type"`
		Assignments []struct {
			Workspace  string   `json:"workspace"`
			Operations []string `json:"operations"`
		} `json:"assignments"`
	}
	if status, body := h.apiCall(token, http.MethodGet, "/v1/whoami", nil); status != http.StatusOK || json.Unmarshal(body, &who) != nil ||
		who.Principal != agentPrinc || who.CallerType != "cloud_agent" || len(who.Assignments) != 1 || !slices.Equal(who.Assignments[0].Operations, []string{"plan"}) {
		t.Errorf("whoami: %d %s", status, body)
	}
	r := h.iac(token, "plan", "live/new")
	outs = append(outs, r)
	if r.code != cli.ExitChanges {
		t.Fatalf("plan: exit %d\n%s", r.code, r.both)
	}
	if run := h.onlyRun(); run.Requester.Principal != agentPrinc || run.Requester.CallerType != model.CallerCloudAgent {
		t.Errorf("run requester %+v", run.Requester)
	}
	// Another workspace's unit, unnamed: the CLI is told the location belongs
	// to a workspace the agent isn't assigned to, and stops with an
	// authorization failure; it never falls back to the agent's own workspace,
	// so nothing runs and no other workspace's state is read.
	touched, dispatched := len(h.states.touched()), len(h.dispatcher.Seen())
	r = h.iac(token, "plan", "network-prod/core")
	outs = append(outs, r)
	if r.code != cli.ExitAuth || !strings.Contains(r.both, "not assigned") {
		t.Errorf("another workspace's unit: exit %d\n%s", r.code, r.both)
	}
	if n := len(h.dispatcher.Seen()); n != dispatched {
		t.Errorf("another workspace's unit was dispatched (%d new)", n-dispatched)
	}
	if got := h.touchedUnder(touched, "network-prod/"); len(got) != 0 {
		t.Errorf("network-prod state touched: %v", got)
	}
	seen := len(h.dispatcher.Seen())
	for name, args := range map[string][]string{
		"generate":          {"generate", "--workspace", "payments-dev", h.addImportExample()},
		"another workspace": {"plan", "--workspace=network-prod", "network-prod/core"},
	} {
		r := h.iac(token, args...)
		outs = append(outs, r)
		if r.code != cli.ExitAuth {
			t.Errorf("%s: exit %d\n%s", name, r.code, r.both)
		}
	}
	refusedGenerate := false
	for _, a := range h.audits() {
		if a.Principal == agentPrinc && a.Operation == model.RunGenerate {
			refusedGenerate = a.Decision == "operation_not_allowed" && a.CallerType == model.CallerCloudAgent
		}
	}
	if !refusedGenerate {
		t.Error("no audit record of the agent's refused generate")
	}

	// Tokens of the same agent application that must not act as anything. The
	// on-behalf-of token carries alice's object ID: accepting it would hand
	// the agent her assignments.
	for name, tok := range map[string]string{
		"on behalf of a developer": is.entraUser("dev-alice", func(c map[string]any) {
			c["azp"], c["idtyp"], c["xms_act_fct"], c["scp"] = agentApp, "user", "11", "access_as_user"
		}),
		"the agent's user account": is.entraAgent(func(c map[string]any) { c["xms_sub_fct"] = "13" }),
		"a malformed facet claim":  is.entraAgent(func(c map[string]any) { c["xms_act_fct"] = "11 x" }),
		"no facet claims": is.entraAgent(func(c map[string]any) {
			delete(c, "xms_act_fct")
			delete(c, "xms_sub_fct")
		}),
	} {
		r := h.iac(tok, "plan", "--workspace", "payments-dev", "live/new")
		outs = append(outs, r)
		if r.code != cli.ExitAuth {
			t.Errorf("%s: exit %d\n%s", name, r.code, r.both)
		}
	}
	if n := len(h.dispatcher.Seen()); n != seen {
		t.Errorf("%d runs dispatched for refused requests", n-seen)
	}
	h.checkInvariants(outs...)
}

// Scenario 4: service callers at their quotas are refused, not queued, and an
// interactive plan starts at once. Scheduled load is held at the runner, so it
// stays unfinished: one service caller at its concurrency quota, the
// workspace's shared service pool full, and a GitHub Actions job (a cloud
// agent, not a service caller) at its per-caller cap. Then a service caller's
// hourly quota is used up; refused requests never counted toward it.
func TestNonHumanServiceQuotaLeavesRoomForInteractive(t *testing.T) {
	h, is := newNonHumanHarness(t, 2)
	aliceTok := is.entraUser("dev-alice")
	h.withOrigin()
	if r := h.iac(aliceTok, "drift", "live/network"); r.code != cli.ExitNoChanges {
		t.Fatalf("recording the default branch: exit %d\n%s", r.code, r.both)
	}
	quota := &model.Quota{RunsPerHour: 3, MaxConcurrent: 1}
	svc := map[string]*sdk.ClientSession{}
	for _, name := range []string{"svc-1", "svc-2", "svc-3", "svc-4"} {
		h.assign(model.Assignment{Principal: "entra:" + name, CallerType: model.CallerService, Workspace: "payments-dev",
			Operations: []model.Operation{model.OpDrift}, Quota: quota})
		svc[name] = h.remoteMCP(is.entraUser(name))
	}
	h.assign(model.Assignment{Principal: "github:1/2", CallerType: model.CallerCloudAgent, Workspace: "payments-dev", Operations: []model.Operation{model.OpPlan}})
	release := h.holdRuns(model.CallerService, model.CallerCloudAgent)
	drift := func(name, scope string) (*sdk.CallToolResult, string) {
		return startDrift(t, svc[name], map[string]any{"scope": scope, "workspace": "payments-dev"})
	}
	base := len(h.dispatcher.Seen())

	// svc-1 holds its one concurrent run; its second is refused.
	if res, id := drift("svc-1", "live/network"); res.IsError || id == "" {
		t.Fatalf("svc-1: %s", toolText(res))
	}
	if res, _ := drift("svc-1", "live/app"); !res.IsError || !strings.Contains(toolText(res), "Concurrent run quota reached") {
		t.Errorf("svc-1 past its concurrency quota: %s", toolText(res))
	}
	// Two more service callers fill the workspace's service pool (3); a fourth,
	// well inside its own quota, is refused.
	for name, scope := range map[string]string{"svc-2": "live/app", "svc-3": "live/api"} {
		if res, _ := drift(name, scope); res.IsError {
			t.Fatalf("%s: %s", name, toolText(res))
		}
	}
	if res, _ := drift("svc-4", "live/new"); !res.IsError || !strings.Contains(toolText(res), "interactive plans are never starved") {
		t.Errorf("svc-4 with the pool full: %s", toolText(res))
	}
	h.waitDispatched(base + 3)

	// A scheduled GitHub Actions job: two plans held, the third over its cap.
	ghTok := is.github("2", mainSub, "")
	type result struct {
		unit string
		r    cliResult
	}
	held := make(chan result, 2)
	for _, unit := range []string{"live/new", "live/network"} {
		go func() { held <- result{unit, h.iac(ghTok, "plan", "--workspace", "payments-dev", unit)} }()
	}
	h.waitDispatched(base + 5)
	over := h.iac(ghTok, "plan", "--workspace", "payments-dev", "live/app")
	if over.code != cli.ExitDenied || !strings.Contains(over.stderr, "Concurrent run limit reached") {
		t.Errorf("cloud agent over its cap: exit %d\n%s", over.code, over.both)
	}

	// With all that held, a developer's plan starts at once and finishes.
	start := time.Now()
	interactive := h.iac(aliceTok, "plan", "live/network")
	if interactive.code != cli.ExitNoChanges {
		t.Fatalf("interactive plan: exit %d\n%s", interactive.code, interactive.both)
	}
	var mine model.Run
	for _, r := range h.runs() {
		if r.Requester.Principal == "entra:dev-alice" && r.Operation == model.RunPlan {
			mine = r
		}
	}
	h.mu.Lock()
	startedAt := h.dispatched[mine.ID]
	h.mu.Unlock()
	if startedAt.IsZero() || startedAt.Sub(start) > 10*time.Second {
		t.Errorf("the interactive plan reached the runner %s after it was requested", startedAt.Sub(start))
	}

	// Everything held finishes.
	release()
	for range 2 {
		res := <-held
		if res.r.code != cli.ExitChanges && res.r.code != cli.ExitNoChanges {
			t.Errorf("held cloud agent plan of %s: exit %d\n%s", res.unit, res.r.code, res.r.both)
		}
	}
	h.dispatcher.Wait()

	// svc-1's hourly quota: its first run and two more; the refused request
	// didn't count. Each run's status is read so the API knows it finished.
	finish := func(name, id string) {
		t.Helper()
		h.dispatcher.Wait()
		if res, v := callTool(t, svc[name], mcp.ToolGetStatus, map[string]any{"run_id": id}); res.IsError {
			t.Fatalf("get_status: %+v", v)
		}
	}
	for _, r := range h.runs() {
		if r.Requester.Principal == "entra:svc-1" {
			finish("svc-1", r.ID)
		}
	}
	for _, scope := range []string{"live/app", "live/api"} {
		res, id := drift("svc-1", scope)
		if res.IsError {
			t.Fatalf("svc-1 within its hourly quota: %s", toolText(res))
		}
		finish("svc-1", id)
	}
	if res, _ := drift("svc-1", "live/new"); !res.IsError || !strings.Contains(toolText(res), "Hourly run quota reached") {
		t.Errorf("svc-1 past its hourly quota: %s", toolText(res))
	}
	if r := h.iac(aliceTok, "plan", "live/network"); r.code != cli.ExitNoChanges {
		t.Errorf("interactive plan after the quota: exit %d", r.code)
	}
	quotaRefusals := 0
	for _, a := range h.audits() {
		if strings.HasPrefix(a.Principal, "entra:svc-") && a.Decision == "quota" {
			quotaRefusals++
		}
	}
	if quotaRefusals < 3 {
		t.Errorf("%d audit records of quota refusals, want 3", quotaRefusals)
	}
	h.checkInvariants(interactive, over)
}

// Scenario 5: through the remote tools, a cloud agent gets the status and result
// of its runs, lists the units of a bundle it uploaded and of the workspace's
// recorded commit, and starts a full drift check of the latest recorded commit
// or one named by revision, whose result names the commit and its uploader. No
// tool takes file content. A caller without drift in the workspace can't use its
// recorded commits, and nobody reads another caller's runs or bundles.
func TestNonHumanRemoteTools(t *testing.T) {
	h, is := newNonHumanHarness(t, 0)
	h.assign(model.Assignment{Principal: "github:1/2", CallerType: model.CallerCloudAgent, Workspace: "payments-dev", Operations: []model.Operation{model.OpPlan, model.OpDrift}})
	h.assign(model.Assignment{Principal: "github:1/5", CallerType: model.CallerCloudAgent, Workspace: "payments-dev", Operations: []model.Operation{model.OpPlan}})
	aliceTok := is.entraUser("dev-alice")
	head := h.withOrigin()
	if r := h.iac(aliceTok, "drift", "live/network"); r.code != cli.ExitNoChanges {
		t.Fatalf("recording the default branch: exit %d\n%s", r.code, r.both)
	}
	agentTok := is.github("2", mainSub, "")
	planOnlyTok := is.github("5", mainSub, "")
	remote := h.remoteMCP(agentTok)

	// The tools, and nothing in any of them that takes content.
	tools, err := remote.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	allowed := []string{"run_id", "include_plan_text", "bundle_digest", "revision", "workspace", "scope"}
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		var schema struct {
			Properties map[string]any `json:"properties"`
		}
		data, _ := json.Marshal(tool.InputSchema)
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		for p := range schema.Properties {
			if !slices.Contains(allowed, p) {
				t.Errorf("tool %s takes %q", tool.Name, p)
			}
		}
	}
	slices.Sort(names)
	if want := []string{"get_result", "get_status", "list_units", "start_full_drift"}; !slices.Equal(names, want) {
		t.Errorf("remote tools %v, want %v", names, want)
	}
	seen := len(h.dispatcher.Seen())
	for _, args := range []map[string]any{
		{"scope": "live/network", "workspace": "payments-dev", "files": map[string]string{"live/network/main.tf": "resource \"x\" \"y\" {}"}},
		{"scope": "live/network", "workspace": "payments-dev", "content": "H4sIAAAAAAAA"},
	} {
		p := &sdk.CallToolParams{Name: mcp.ToolStartFullDrift, Arguments: args}
		if res, err := remote.CallTool(context.Background(), p); err == nil && !res.IsError {
			t.Errorf("start_full_drift accepted file content: %s", toolText(res))
		}
	}
	if n := len(h.dispatcher.Seen()); n != seen {
		t.Errorf("a tool call with file content started %d runs", n-seen)
	}

	// The agent's own plan, uploaded with the CLI, read through the tools.
	h.edit("live/app/main.tf", `default = "orders"`, `default = "orders-v3"`)
	if r := h.iac(agentTok, "plan", "live/app"); r.code != cli.ExitChanges {
		t.Fatalf("agent plan: exit %d\n%s", r.code, r.both)
	}
	var planRun model.Run
	for _, r := range h.runs() {
		if r.Requester.Principal == "github:1/2" {
			planRun = r
		}
	}
	_, v := callTool(t, remote, mcp.ToolGetStatus, map[string]any{"run_id": planRun.ID})
	var st mcp.StatusOutput
	decodeInto(t, v, &st)
	if deref(st.Run.Status) != "succeeded" || st.DataNotice != mcp.DataNotice {
		t.Errorf("get_status: %+v", v)
	}
	_, v = callTool(t, remote, mcp.ToolGetResult, map[string]any{"run_id": planRun.ID})
	var res mcp.ResultOutput
	decodeInto(t, v, &res)
	if res.Result.Units == nil || len(*res.Result.Units) != 1 || (*res.Result.Units)[0].Summary == nil {
		t.Errorf("get_result: %+v", v)
	}
	_, v = callTool(t, remote, mcp.ToolListUnits, map[string]any{"bundle_digest": planRun.BundleDigest})
	var units mcp.UnitsOutput
	decodeInto(t, v, &units)
	if !slices.Contains(units.Units, "live/app") {
		t.Errorf("list_units of its bundle: %+v", v)
	}

	// The workspace's recorded commit: listed, and checked in full, latest and
	// by revision, with the commit and its uploader named.
	_, v = callTool(t, remote, mcp.ToolListUnits, map[string]any{"workspace": "payments-dev"})
	decodeInto(t, v, &units)
	if !slices.Contains(units.Units, "live/network") || slices.Contains(units.Units, "network-prod/core") {
		t.Errorf("list_units of the recorded commit: %+v", v)
	}
	for _, args := range []map[string]any{
		{"scope": "live/network", "workspace": "payments-dev"},
		{"scope": "live/network", "workspace": "payments-dev", "revision": head[:9]},
	} {
		sres, sv := callTool(t, remote, mcp.ToolStartFullDrift, args)
		var out mcp.StartFullDriftOutput
		decodeInto(t, sv, &out)
		if sres.IsError || out.Run.Id == nil || out.DriftCode == nil || deref(out.DriftCode.Revision) != head || deref(out.DriftCode.UploadedBy) != "entra:dev-alice" {
			t.Fatalf("start_full_drift %v: %+v", args, sv)
		}
		h.dispatcher.Wait()
		_, gv := callTool(t, remote, mcp.ToolGetResult, map[string]any{"run_id": *out.Run.Id})
		var gr mcp.ResultOutput
		decodeInto(t, gv, &gr)
		if gr.Result.Run == nil || deref(gr.Result.Run.ExitCode) != model.ExitNoChanges || gr.Result.DriftCode == nil ||
			deref(gr.Result.DriftCode.UploadedBy) != "entra:dev-alice" || deref(gr.Result.DriftCode.Revision) != head {
			t.Errorf("drift result: %+v", gv)
		}
		if run, _ := h.lookupRun(*out.Run.Id); run.Operation != model.RunDriftFull || run.Requester.CallerType != model.CallerCloudAgent {
			t.Errorf("drift run %+v", run)
		}
	}

	// Without drift in the workspace, its recorded commits are out of reach,
	// and the refusal names no commit. Nobody reads another's run or bundle.
	other := h.remoteMCP(planOnlyTok)
	seen = len(h.dispatcher.Seen())
	for name, call := range map[string]struct {
		tool string
		args map[string]any
	}{
		"start_full_drift":           {mcp.ToolStartFullDrift, map[string]any{"scope": "live/network", "workspace": "payments-dev"}},
		"start_full_drift, revision": {mcp.ToolStartFullDrift, map[string]any{"scope": "live/network", "workspace": "payments-dev", "revision": head}},
		"list_units, recorded":       {mcp.ToolListUnits, map[string]any{"workspace": "payments-dev"}},
		"list_units, revision":       {mcp.ToolListUnits, map[string]any{"workspace": "payments-dev", "revision": head}},
		"list_units, another bundle": {mcp.ToolListUnits, map[string]any{"bundle_digest": planRun.BundleDigest}},
		"get_status, another's run":  {mcp.ToolGetStatus, map[string]any{"run_id": planRun.ID}},
		"get_result, another's run":  {mcp.ToolGetResult, map[string]any{"run_id": planRun.ID}},
	} {
		r, _ := callTool(t, other, call.tool, call.args)
		text := toolText(r)
		if !r.IsError || strings.Contains(text, `"units"`) || strings.Contains(text, "terraform_data") {
			t.Errorf("%s: %s", name, text)
		}
		if strings.Contains(text, head[:12]) && call.args["revision"] == nil {
			t.Errorf("%s: the refusal names the recorded commit: %s", name, text)
		}
	}
	if n := len(h.dispatcher.Seen()); n != seen {
		t.Errorf("%d runs started by refused tool calls", n-seen)
	}

	// /mcp authenticates like every route.
	for name, tok := range map[string]string{
		"no token": "",
		"expired": is.github("2", mainSub, "", func(c map[string]any) {
			c["iat"], c["nbf"], c["exp"] = time.Now().Add(-2*time.Hour).Unix(), time.Now().Add(-2*time.Hour).Unix(), time.Now().Add(-time.Hour).Unix()
		}),
	} {
		status, _ := h.apiCall(tok, http.MethodPost, "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		if status != http.StatusUnauthorized {
			t.Errorf("/mcp with %s: %d", name, status)
		}
	}
	h.checkInvariants()
}

// The sample scheduler (examples/drift-scheduler) as a service caller with no
// checkout: refused with the reason while nothing is recorded, then it checks
// the recorded commit and reports it, its uploader, and the drift, with the
// exit codes of `iac`. Past its quota it is refused, not queued.
func TestNonHumanDriftSchedulerExample(t *testing.T) {
	h, is := newNonHumanHarness(t, 0)
	bin := filepath.Join(t.TempDir(), "drift-scheduler")
	build := exec.Command("go", "build", "-o", bin, "../../examples/drift-scheduler") // #nosec G204 -- fixed arguments
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the example: %v\n%s", err, out)
	}
	h.assign(model.Assignment{Principal: serviceCaller, CallerType: model.CallerService, Workspace: "payments-dev",
		Operations: []model.Operation{model.OpDrift}, Quota: &model.Quota{RunsPerHour: 3, MaxConcurrent: 1}})
	svcTok := is.entraUser("svc-nightly")
	scheduler := func(args ...string) (int, string, string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"-api", h.url, "-token-source", "env", "-workspace", "payments-dev", "-poll", "50ms", "-timeout", "3m"}, args...)...) // #nosec G204 -- the test's own build
		cmd.Env = append(os.Environ(), "SPECPLAN_TOKEN="+svcTok)
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if testing.Verbose() || t.Failed() {
			t.Logf("drift-scheduler %v -> %d\n%s%s", args, code, out.String(), errOut.String())
		}
		return code, out.String(), errOut.String()
	}

	if code, _, stderr := scheduler("-scope", "live/network"); code != 1 || !strings.Contains(stderr, "Upload it first") {
		t.Errorf("nothing recorded: exit %d\n%s", code, stderr)
	}
	head := h.withOrigin()
	aliceTok := is.entraUser("dev-alice")
	if r := h.iac(aliceTok, "drift", "live/network"); r.code != cli.ExitNoChanges {
		t.Fatalf("recording the default branch: exit %d\n%s", r.code, r.both)
	}
	code, stdout, _ := scheduler("-scope", "live/network")
	if code != 0 || !strings.Contains(stdout, fmt.Sprintf("drift check of commit %s uploaded by entra:dev-alice", head)) {
		t.Errorf("no drift: exit %d\n%s", code, stdout)
	}
	h.changeState("network", `"value": "10.20.0.0/24"`, `"value": "10.20.9.0/24"`)
	code, stdout, _ = scheduler("-scope", "live/network", "-revision", head[:10])
	if code != 2 || !strings.Contains(stdout, "update terraform_data.subnet") || !strings.Contains(stdout, "(revision)") {
		t.Errorf("drift: exit %d\n%s", code, stdout)
	}
	// Its third run this hour, then a refusal.
	if code, _, _ := scheduler("-scope", "live/app", "-json"); code != 2 && code != 0 {
		t.Errorf("third run: exit %d", code)
	}
	if code, _, stderr := scheduler("-scope", "live/network"); code != 3 || !strings.Contains(stderr, "Hourly run quota reached") {
		t.Errorf("past the quota: exit %d\n%s", code, stderr)
	}
	for _, r := range h.runs() {
		if r.Requester.Principal == serviceCaller && r.Status != model.StatusRejected &&
			(r.Requester.CallerType != model.CallerService || r.BundleDigest == "" || r.Operation != model.RunDriftFull) {
			t.Errorf("scheduler run %+v", r)
		}
	}
	h.checkInvariants()
}

// The example workflow stores and reads no secret, pins every action to a
// commit, asks only for a read token and an OIDC token, and never runs a drift
// check on a pull request, where the platform would refuse it.
func TestNonHumanExampleWorkflowStoresNoSecret(t *testing.T) {
	data, err := os.ReadFile("../../examples/github-cloud-agent/speculative-plans.yml")
	if err != nil {
		t.Fatal(err)
	}
	wf := string(data)
	for _, bad := range []string{"secrets.", "pull_request_target", "GITHUB_TOKEN", "github.token"} {
		if strings.Contains(wf, bad) {
			t.Errorf("the workflow uses %q", bad)
		}
	}
	pinned := regexp.MustCompile(`^\s*(?:-\s*)?uses:\s*[\w.-]+/[\w./-]+@[0-9a-f]{40}\s+#`)
	uses := 0
	for _, line := range strings.Split(wf, "\n") {
		if strings.Contains(line, "uses:") {
			uses++
			if !pinned.MatchString(line) {
				t.Errorf("not pinned to a commit: %s", strings.TrimSpace(line))
			}
		}
	}
	if uses == 0 {
		t.Error("no actions found")
	}
	perms := regexp.MustCompile(`(?m)^permissions:\n((?:  .*\n)+)`).FindStringSubmatch(wf)
	if perms == nil {
		t.Fatal("no top-level permissions")
	}
	var granted []string
	for _, line := range strings.Split(strings.TrimSpace(perms[1]), "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "#") {
			granted = append(granted, l)
		}
	}
	if slices.Sort(granted); !slices.Equal(granted, []string{"contents: read", "id-token: write"}) {
		t.Errorf("permissions %v", granted)
	}
	if strings.Count(wf, "permissions:") != 1 {
		t.Error("a job widens the permissions")
	}
	step := regexp.MustCompile(`(?s)- name: Drift check\n\s+if: ([^\n]+)\n.*?iac drift`).FindStringSubmatch(wf)
	if step == nil || strings.TrimSpace(step[1]) != "github.event_name != 'pull_request'" {
		t.Errorf("the drift step may run on a pull request: %q", step)
	}
}
