package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// A GitHub Actions caller's drift upload is recorded for the workspace only
// when its token, signed by the trusted issuer, names the uploaded commit (sha),
// a branch (ref refs/heads/...), and an event that is not a pull request's
// (FR-038). A pull request's workflow, a tag, or a token without the claims
// checks drift on its upload, which is not recorded by ID or as the latest.
func TestGitHubDriftRecordsOnlyBranchCommits(t *testing.T) {
	gh := authtest.New(t)
	h := newHarness(t, func(c *config.API, o *Options) {
		c.Issuers = []model.TrustedIssuer{{Issuer: gh.URL, Audiences: []string{"api://specplan"}, Kind: model.IssuerGitHub}}
		o.HTTPClient = gh.Client()
	})
	h.putAssignment(model.Assignment{Principal: agent, CallerType: model.CallerCloudAgent, Workspace: "payments", Operations: []model.Operation{model.OpPlan, model.OpDrift}})
	now := h.clock.Now()
	token := func(sub string, claims map[string]any) string {
		c := gh.Claims("api://specplan", sub)
		c["iat"], c["nbf"], c["exp"] = now.Unix(), now.Unix(), now.Add(time.Hour).Unix()
		c["repository"], c["repository_owner"] = "octo-org/octo-repo", "octo-org"
		c["repository_owner_id"], c["repository_id"] = "1", "2"
		c["sha"] = commitA
		for k, v := range claims {
			if v == nil {
				delete(c, k)
			} else {
				c[k] = v
			}
		}
		return gh.Sign(t, c, "")
	}
	// finish ends a run, as harness.finish does, polling with the requester's
	// token: the development admin token isn't valid with a real issuer.
	finish := func(tok, id string) {
		h.writeChunk("payments", id, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
		h.json(http.MethodGet, "/v1/runs/"+id, tok, nil, http.StatusOK, nil)
	}
	const mainSub = "repo:octo-org/octo-repo:ref:refs/heads/main"
	push := token(mainSub, map[string]any{"ref": "refs/heads/main", "event_name": "push"})
	digest := h.uploadFrom(push, filesOf(commitA), clean(commitA))

	for name, tc := range map[string]struct {
		tok  string
		note string
	}{
		"pull request": {token("repo:octo-org/octo-repo:pull_request", map[string]any{"ref": "refs/pull/7/merge", "event_name": "pull_request"}), "pull_request event"},
		"pull_request_target on a branch": {token("repo:octo-org/octo-repo:pull_request", map[string]any{"ref": "refs/heads/main", "event_name": "pull_request_target"}),
			"pull_request_target event"},
		"tag":           {token("repo:octo-org/octo-repo:ref:refs/tags/v1", map[string]any{"ref": "refs/tags/v1", "event_name": "push"}), "not a branch"},
		"no ref claim":  {token(mainSub, map[string]any{"ref": nil, "event_name": "push"}), "no ref"},
		"no event name": {token(mainSub, map[string]any{"ref": "refs/heads/main", "event_name": nil}), "no event name"},
		"bare heads":    {token(mainSub, map[string]any{"ref": "refs/heads/", "event_name": "push"}), "not a branch"},
	} {
		run := h.startRun(tc.tok, upstream("drift_refresh", digest, at(h, 0)))
		finish(tc.tok, run.ID)
		if _, ok := h.latest("payments"); ok {
			t.Fatalf("%s: recorded as the workspace's latest commit", name)
		}
		if _, ok := h.recordedCommit("payments", commitA); ok {
			t.Fatalf("%s: recorded by ID", name)
		}
		if dc := h.result(tc.tok, run.ID).DriftCode; dc == nil || dc.Latest || !strings.Contains(dc.Note, "Not recorded") || !strings.Contains(dc.Note, tc.note) {
			t.Errorf("%s: drift code %+v", name, dc)
		}
	}

	// A push to a branch (or a schedule or manual run on one) records it.
	for _, ev := range []string{"push", "schedule", "workflow_dispatch"} {
		tok := token(mainSub, map[string]any{"ref": "refs/heads/main", "event_name": ev})
		run := h.startRun(tok, upstream("drift_refresh", digest, at(h, 0)))
		if l, ok := h.latest("payments"); !ok || l.Revision != commitA || l.UploadedBy != agent {
			t.Fatalf("%s: not recorded: %+v", ev, l)
		}
		finish(tok, run.ID)
		if dc := h.result(tok, run.ID).DriftCode; dc == nil || strings.Contains(dc.Note, "Not recorded") {
			t.Errorf("%s: drift code %+v", ev, dc)
		}
	}
	// A mismatched sha is still refused outright.
	if p := h.problem(http.MethodPost, "/v1/runs", token(mainSub, map[string]any{"ref": "refs/heads/main", "event_name": "push", "sha": commitB}),
		upstream("drift_refresh", digest, at(h, 0))); p.Status != http.StatusForbidden {
		t.Errorf("mismatched sha: %+v", p)
	}
}
