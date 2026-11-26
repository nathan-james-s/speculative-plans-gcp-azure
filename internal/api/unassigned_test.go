package api

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// A caller with no workspace assignment gets 403 on every operation in the
// contract except /v1/whoami. In particular it can't probe which state
// locations are onboarded through resolve, or learn whether it has runs.
func TestUnassignedCallerIsRefusedEverywhereButWhoami(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	resolve := map[string]any{"locations": []map[string]string{{"backend": "azurerm", "account": "st", "container": "shared", "key": "payments/app"}}}

	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/v1/workspaces:resolve", resolve},
		{http.MethodPost, "/v1/bundles", map[string]any{"files": []any{}}},
		{http.MethodPut, "/v1/bundles/" + digest + "/content", []byte("x")},
		{http.MethodGet, "/v1/units?bundle_digest=" + digest, nil},
		{http.MethodPost, "/v1/runs", planBody(digest, "payments")},
		{http.MethodGet, "/v1/runs", nil},
		{http.MethodGet, "/v1/runs?workspace=payments", nil},
		{http.MethodGet, "/v1/runs/" + run.ID, nil},
		{http.MethodGet, "/v1/runs/" + run.ID + "/events", nil},
		{http.MethodGet, "/v1/runs/" + run.ID + "/result", nil},
	} {
		before := len(h.auditRecords())
		p := h.problem(tc.method, tc.path, stranger, tc.body)
		if p.Status != http.StatusForbidden || p.Check != "authorization" {
			t.Errorf("%s %s as an unassigned caller: %+v", tc.method, tc.path, p)
		}
		// Each refusal of a signed-in caller is audited.
		if n := len(h.auditRecords()) - before; n != 1 {
			t.Errorf("%s %s: %d audit records for one refusal", tc.method, tc.path, n)
		}
	}
	// The resolve answer reveals nothing: no reason, no workspace.
	resp := h.do(http.MethodPost, "/v1/workspaces:resolve", stranger, resolve)
	data, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(data), "not_assigned") || strings.Contains(string(data), "not_onboarded") || strings.Contains(string(data), "results") {
		t.Errorf("resolve answered an unassigned caller: %s", data)
	}
	h.json(http.MethodGet, "/v1/whoami", stranger, nil, http.StatusOK, nil)
}

// An admin counts as assigned on the routes admins use to read runs, even
// without an assignment of its own; resolve still needs an assignment.
func TestUnassignedAdminReadsRuns(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	for _, path := range []string{"/v1/runs", "/v1/runs?workspace=payments", "/v1/runs/" + run.ID, "/v1/runs/" + run.ID + "/events", "/v1/runs/" + run.ID + "/result"} {
		if resp := h.do(http.MethodGet, path, admin, nil); resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s as an admin: %d", path, resp.StatusCode)
		}
	}
	resolve := map[string]any{"locations": []map[string]string{{"backend": "azurerm", "account": "st", "container": "shared", "key": "payments/app"}}}
	if p := h.problem(http.MethodPost, "/v1/workspaces:resolve", admin, resolve); p.Status != http.StatusForbidden {
		t.Errorf("resolve as an unassigned admin: %+v", p)
	}
	// An assigned caller still resolves.
	var out struct {
		Results []struct {
			Workspace *string
			Reason    string
		}
	}
	h.json(http.MethodPost, "/v1/workspaces:resolve", dev, resolve, http.StatusOK, &out)
	if len(out.Results) != 1 || out.Results[0].Reason != "ok" {
		t.Errorf("resolve as an assigned caller: %+v", out)
	}
}
