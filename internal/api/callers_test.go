package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// generate is refused with operation_not_allowed for cloud agents and service
// callers however the request is shaped, before their bundle is looked at, and is
// recorded and audited as such (T091, FR-027).
func TestGenerateRefusedForNonHumanCallers(t *testing.T) {
	h := newHarness(t)
	// A GitHub principal wrongly assigned as a developer with generate: its token
	// type still makes it a cloud agent.
	const forged = "github:9/9"
	h.putAssignment(model.Assignment{Principal: forged, CallerType: model.CallerDeveloper, Workspace: "payments",
		Operations: []model.Operation{model.OpPlan, model.OpGenerate}})
	agentDigest := h.upload(agent, sampleFiles)
	unknown := strings.Repeat("a", 64)

	cases := []struct {
		name  string
		token string
		body  map[string]any
	}{
		{"cloud agent, no targets", agent, map[string]any{"operation": "generate", "bundle_digest": agentDigest}},
		{"cloud agent, unknown bundle", agent, map[string]any{"operation": "generate", "bundle_digest": unknown,
			"targets": []map[string]string{{"unit": "a", "workspace": "payments"}}}},
		{"cloud agent, unassigned workspace", agent, map[string]any{"operation": "generate", "bundle_digest": agentDigest,
			"targets": []map[string]string{{"unit": "a", "workspace": "quiet"}}}},
		{"service, no targets", service, map[string]any{"operation": "generate", "bundle_digest": unknown}},
		{"github principal assigned as developer", forged, map[string]any{"operation": "generate", "bundle_digest": unknown,
			"targets": []map[string]string{{"unit": "a", "workspace": "payments"}}}},
	}
	for _, tc := range cases {
		before := len(h.auditRecords())
		p := h.problem(http.MethodPost, "/v1/runs", tc.token, tc.body)
		if p.Check != "operation_not_allowed" || p.Status != http.StatusForbidden {
			t.Errorf("%s: %+v", tc.name, p)
			continue
		}
		audits := h.auditRecords()[before:]
		if len(audits) != 1 || audits[0].Decision != "operation_not_allowed" || audits[0].Operation != model.RunGenerate {
			t.Errorf("%s: audits %+v", tc.name, audits)
		}
		if _, hasTargets := tc.body["targets"]; hasTargets && (audits[0].RunID == "" || h.storedRun(audits[0].RunID).Status != model.StatusRejected) {
			t.Errorf("%s: no rejected run recorded", tc.name)
		}
	}
	if len(h.disp.Seen()) != 0 {
		t.Error("a refused generate was dispatched")
	}
	// The same callers may still plan or drift.
	h.startRun(agent, planBody(agentDigest, "payments"))
	h.startRun(service, h.withCode(service, map[string]any{"operation": "drift_refresh"}))
}

// A developer's local agent is recorded as local_agent from a declared caller type
// (GCP host) as well as from the agent client (Azure host), keeps the developer's
// operations, and can't use a declaration to change anyone else's type (T082).
func TestDeclaredLocalAgent(t *testing.T) {
	h := newHarness(t)
	const gdev = "google:dev@example.com"
	h.putAssignment(model.Assignment{Principal: gdev, CallerType: model.CallerDeveloper, Workspace: "payments",
		Operations: []model.Operation{model.OpPlan, model.OpGenerate}})
	declare := func(v string) []string { return []string{auth.CallerTypeHeader, v} }

	var who struct {
		CallerType string `json:"caller_type"`
	}
	whoami := func(token string, hdr ...string) string {
		resp := h.do(http.MethodGet, "/v1/whoami", token, nil, hdr...)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("whoami as %s %v: %d", token, hdr, resp.StatusCode)
		}
		if err := jsonDecode(resp, &who); err != nil {
			t.Fatal(err)
		}
		return who.CallerType
	}
	if got := whoami(gdev); got != "developer" {
		t.Errorf("undeclared: %s", got)
	}
	if got := whoami(gdev, declare("local_agent")...); got != "local_agent" {
		t.Errorf("declared: %s", got)
	}
	if got := whoami(devAgent, declare("developer")...); got != "local_agent" {
		t.Errorf("agent client declaring developer: %s", got)
	}
	if got := whoami(service, declare("local_agent")...); got != "service" {
		t.Errorf("service caller declaring local_agent: %s", got)
	}
	if got := whoami(agent, declare("local_agent")...); got != "cloud_agent" {
		t.Errorf("cloud agent declaring local_agent: %s", got)
	}
	for _, v := range []string{"cloud_agent", "service", "admin", ""} {
		if resp := h.do(http.MethodGet, "/v1/whoami", gdev, nil, declare(v)...); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("declaration %q: %d", v, resp.StatusCode)
		}
	}

	// A declared local agent runs generate with the developer's access, and the
	// run and its audit records say local_agent.
	digest := h.upload(gdev, sampleFiles)
	body := planBody(digest, "payments")
	body["operation"] = "generate"
	var out runsResponse
	resp := h.do(http.MethodPost, "/v1/runs", gdev, body, declare("local_agent")...)
	if resp.StatusCode != http.StatusAccepted || jsonDecode(resp, &out) != nil || len(out.Runs) != 1 {
		t.Fatalf("declared local agent generate: %d", resp.StatusCode)
	}
	if st := h.storedRun(out.Runs[0].ID); st.Requester.CallerType != model.CallerLocalAgent {
		t.Errorf("run requester %+v", st.Requester)
	}
	var req model.RunRequest
	_ = jsonUnmarshal(h.blob(model.RequestKey("payments", out.Runs[0].ID)), &req)
	if req.CallerType != model.CallerLocalAgent {
		t.Errorf("runner told caller type %s", req.CallerType)
	}
	h.writeChunk("payments", out.Runs[0].ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	h.json(http.MethodGet, "/v1/runs/"+out.Runs[0].ID, gdev, nil, http.StatusOK, nil)
	for _, a := range h.auditRecords() {
		if a.RunID == out.Runs[0].ID && a.CallerType != model.CallerLocalAgent {
			t.Errorf("audit record %+v", a)
		}
	}
}

// Service callers share a fixed number of run slots per workspace, so scheduled
// load can't fill the runner; interactive callers are never refused by it (T095).
func TestServicePoolKeepsRoomForInteractiveRuns(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.ServiceRunsPerWorkspace = 2 })
	q := &model.Quota{RunsPerHour: 10, MaxConcurrent: 2}
	svcs := []string{"google:s1@example.com", "google:s2@example.com", "google:s3@example.com"}
	for _, s := range svcs {
		h.putAssignment(model.Assignment{Principal: s, CallerType: model.CallerService, Workspace: "payments", Operations: []model.Operation{model.OpDrift}, Quota: q})
	}
	drift := func(who, scope string) map[string]any {
		return h.withCode(who, map[string]any{"operation": "drift_refresh", "scope": scope, "targets": []map[string]string{{"unit": scope, "workspace": "payments"}}})
	}
	a := h.startRun(svcs[0], drift(svcs[0], "a"))
	b := h.startRun(svcs[1], drift(svcs[1], "b"))
	// The pool is full: a third service caller is refused, and so is a second run
	// of the first even though its own quota allows two.
	for _, who := range []string{svcs[2], svcs[0]} {
		if p := h.problem(http.MethodPost, "/v1/runs", who, drift(who, "c")); p.Check != "quota" || p.Status != http.StatusTooManyRequests || !strings.Contains(p.Detail, "interactive") {
			t.Errorf("%s past the pool: %+v", who, p)
		}
	}
	// An identical request attaches to its run and needs no slot.
	if again := h.startRun(svcs[0], drift(svcs[0], "a")); again.ID != a.ID {
		t.Error("identical service request not attached")
	}
	// Interactive and cloud-agent runs start while the pool is full.
	digest := h.upload(dev, sampleFiles)
	if r := h.startRun(dev, planBody(digest, "payments")); r.Status != model.StatusQueued {
		t.Errorf("developer run %+v", r)
	}
	if r := h.startRun(devAgent, planBody(digest, "payments")); r.Status != model.StatusQueued {
		t.Errorf("local agent run %+v", r)
	}
	if r := h.startRun(agent, planBody(h.upload(agent, sampleFiles), "payments")); r.Status != model.StatusQueued {
		t.Errorf("cloud agent run %+v", r)
	}
	// Another workspace's pool is separate.
	h.putAssignment(model.Assignment{Principal: svcs[2], CallerType: model.CallerService, Workspace: "search", Operations: []model.Operation{model.OpDrift}, Quota: q})
	h.startRun(svcs[2], h.withCode(svcs[2], map[string]any{"operation": "drift_refresh", "targets": []map[string]string{{"unit": "x", "workspace": "search"}}}))
	// A finished service run frees its slot.
	h.writeChunk("payments", b.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	h.json(http.MethodGet, "/v1/runs/"+b.ID, svcs[1], nil, http.StatusOK, nil)
	h.startRun(svcs[2], drift(svcs[2], "c"))
	if p := h.problem(http.MethodPost, "/v1/runs", svcs[1], drift(svcs[1], "d")); p.Check != "quota" {
		t.Errorf("pool not full again: %+v", p)
	}
	// So does one that times out.
	h.clock.Add(model.DefaultRunTimeout + 6*time.Minute)
	h.startRun(svcs[1], drift(svcs[1], "d"))
}

// A slot claimed for one workspace of a request is given back when another
// workspace of the same request is refused.
func TestServicePoolSlotReleasedOnRefusal(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.ServiceRunsPerWorkspace = 1 })
	const s1, s2 = "google:s1@example.com", "google:s2@example.com"
	h.putAssignment(model.Assignment{Principal: s1, CallerType: model.CallerService, Workspace: "payments", Operations: []model.Operation{model.OpDrift}, Quota: &model.Quota{RunsPerHour: 10, MaxConcurrent: 5}})
	h.putAssignment(model.Assignment{Principal: s1, CallerType: model.CallerService, Workspace: "search", Operations: []model.Operation{model.OpDrift}, Quota: &model.Quota{RunsPerHour: 1, MaxConcurrent: 5}})
	h.putAssignment(model.Assignment{Principal: s2, CallerType: model.CallerService, Workspace: "payments", Operations: []model.Operation{model.OpDrift}, Quota: &model.Quota{RunsPerHour: 10, MaxConcurrent: 5}})
	// Use up s1's hourly quota in search.
	first := h.startRun(s1, h.withCode(s1, map[string]any{"operation": "drift_refresh", "targets": []map[string]string{{"unit": "x", "workspace": "search"}}}))
	h.writeChunk("search", first.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	h.json(http.MethodGet, "/v1/runs/"+first.ID, s1, nil, http.StatusOK, nil)
	// payments (claims the only slot) then search (hourly quota): refused as a whole.
	both := h.withCode(s1, map[string]any{"operation": "drift_refresh", "scope": "y", "targets": []map[string]string{{"unit": "y", "workspace": "payments"}, {"unit": "y", "workspace": "search"}}})
	if p := h.problem(http.MethodPost, "/v1/runs", s1, both); p.Check != "quota" {
		t.Fatalf("problem %+v", p)
	}
	// The payments slot is free at once, not after the grace period.
	if r := h.startRun(s2, h.withCode(s2, map[string]any{"operation": "drift_refresh", "targets": []map[string]string{{"unit": "z", "workspace": "payments"}}})); r.Status != model.StatusQueued {
		t.Errorf("slot not released: %+v", r)
	}
}

// Real GitHub and Entra agent-identity tokens through the whole stack: a
// repository with the right name and the wrong ID is not the assigned one, and an
// agent identity is a cloud agent (T094, T100).
func TestSignedCloudAgentTokens(t *testing.T) {
	gh := authtest.New(t)
	entra := authtest.New(t)
	h := newHarness(t, func(c *config.API, o *Options) {
		c.Issuers = []model.TrustedIssuer{
			{Issuer: gh.URL, Audiences: []string{"api://specplan"}, Kind: model.IssuerGitHub},
			{Issuer: entra.URL, Audiences: []string{"api://specplan"}, Kind: model.IssuerEntra},
		}
		// Both test issuers serve TLS from httptest; either client trusts both.
		o.HTTPClient = gh.Client()
		o.HTTPClient.Transport.(*http.Transport).TLSClientConfig.RootCAs.AddCert(entra.Server.Certificate())
	})
	now := h.clock.Now()
	stamp := func(c map[string]any) map[string]any {
		c["iat"], c["nbf"], c["exp"] = now.Unix(), now.Unix(), now.Add(time.Hour).Unix()
		return c
	}
	ghToken := func(repoID, sub string) string {
		c := stamp(gh.Claims("api://specplan", sub))
		c["repository"], c["repository_owner"] = "octo-org/octo-repo", "octo-org"
		c["repository_owner_id"], c["repository_id"] = "1", repoID
		return gh.Sign(t, c, "")
	}
	// The harness assigns github:1/2 (owner 1, repo 2) to payments.
	legacy := ghToken("2", "repo:octo-org/octo-repo:ref:refs/heads/main")
	immutable := ghToken("2", "repo:octo-org@1/octo-repo@2:environment:prod")
	impostor := ghToken("3", "repo:octo-org/octo-repo:ref:refs/heads/main") // same name, re-created repository
	for name, tok := range map[string]string{"legacy": legacy, "immutable": immutable} {
		var who struct {
			Principal  string `json:"principal"`
			CallerType string `json:"caller_type"`
		}
		h.json(http.MethodGet, "/v1/whoami", tok, nil, http.StatusOK, &who)
		if who.Principal != agent || who.CallerType != "cloud_agent" {
			t.Errorf("%s: %+v", name, who)
		}
	}
	digest := h.upload(legacy, sampleFiles)
	h.startRun(immutable, planBody(digest, "payments"))
	if p := h.problem(http.MethodPost, "/v1/bundles", impostor, map[string]any{"files": []any{}}); p.Check != "authorization" {
		t.Errorf("same name, wrong repository ID: %+v", p)
	}
	if p := h.problem(http.MethodPost, "/v1/runs", impostor, planBody(digest, "payments")); p.Status != http.StatusForbidden {
		t.Errorf("same name, wrong repository ID ran: %+v", p)
	}

	// An Entra agent identity assigned as a cloud agent may plan, never generate.
	const app = "11112222-bbbb-3333-cccc-4444dddd5555"
	h.putAssignment(model.Assignment{Principal: "entra:agent:" + app, CallerType: model.CallerCloudAgent, Workspace: "payments", Operations: []model.Operation{model.OpPlan}})
	ac := stamp(entra.Claims("api://specplan", "agent-sp"))
	ac["azp"], ac["oid"], ac["idtyp"], ac["xms_act_fct"], ac["xms_sub_fct"] = app, "agent-sp-oid", "app", "11", "11"
	agentTok := entra.Sign(t, ac, "")
	var who struct {
		CallerType string `json:"caller_type"`
	}
	h.json(http.MethodGet, "/v1/whoami", agentTok, nil, http.StatusOK, &who)
	if who.CallerType != "cloud_agent" {
		t.Errorf("agent identity: %+v", who)
	}
	agentDigest := h.upload(agentTok, sampleFiles)
	h.startRun(agentTok, planBody(agentDigest, "payments"))
	gen := planBody(agentDigest, "payments")
	gen["operation"] = "generate"
	if p := h.problem(http.MethodPost, "/v1/runs", agentTok, gen); p.Check != "operation_not_allowed" {
		t.Errorf("agent identity generate: %+v", p)
	}
	// The same agent acting for the developer is refused at sign-in.
	obo := stamp(entra.Claims("api://specplan", "dev-sub"))
	obo["azp"], obo["oid"], obo["idtyp"], obo["xms_act_fct"], obo["scp"] = app, "dev", "user", "11", "access"
	if p := h.problem(http.MethodGet, "/v1/whoami", entra.Sign(t, obo, ""), nil); p.Check != "authentication" {
		t.Errorf("agent on behalf of a developer: %+v", p)
	}
}

func jsonDecode(resp *http.Response, v any) error {
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}
