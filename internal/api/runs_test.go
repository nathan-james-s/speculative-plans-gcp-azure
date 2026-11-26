package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/runid"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func planBody(digest, ws string) map[string]any {
	return map[string]any{"operation": "plan", "bundle_digest": digest, "scope": "env/dev",
		"targets": []map[string]string{{"unit": "env/dev", "workspace": ws}}}
}

// A run writes its record, its index entry, its audit record, the runner's request
// and its own bundle copy under its workspace prefix, and is dispatched once.
func TestStartRunWritesEverythingTheRunnerNeeds(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	if !runid.Valid(run.ID) || run.Status != model.StatusQueued || run.Workspace != "payments" || run.Extra != nil {
		t.Fatalf("run %+v", run)
	}

	stored := h.storedRun(run.ID)
	if stored.Requester.Principal != dev || stored.Requester.CallerType != model.CallerDeveloper ||
		stored.DedupeKey != stored.ComputeDedupeKey() || stored.Scope != "env/dev" || !slices.Equal(stored.Units, []string{"env/dev"}) {
		t.Errorf("stored run %+v", stored)
	}

	var req model.RunRequest
	if err := json.Unmarshal(h.blob(model.RequestKey("payments", run.ID)), &req); err != nil {
		t.Fatal(err)
	}
	if req.RunID != run.ID || req.Workspace != "payments" || req.Operation != model.RunPlan || !req.HasBundle || req.CallerType != model.CallerDeveloper {
		t.Errorf("request.json %+v", req)
	}
	m, err := bundle.Extract(bytes.NewReader(h.blob(model.BundleKey("payments", run.ID))), t.TempDir(), bundle.DefaultLimits())
	if err != nil || bundle.Digest(m) != digest {
		t.Errorf("run bundle copy: digest %s, err %v", bundle.Digest(m), err)
	}

	if seen := h.disp.Seen(); len(seen) != 1 || seen[0] != (memory.Dispatch{Workspace: "payments", RunID: run.ID}) {
		t.Errorf("dispatches %+v", seen)
	}
	audits := h.auditRecords()
	if len(audits) != 1 || audits[0].RunID != run.ID || audits[0].Decision != "allowed" || audits[0].Issuer != "dev" ||
		audits[0].Source.Revision != "abc123" || !audits[0].Source.Dirty || audits[0].BundleDigest != digest {
		t.Errorf("audit %+v", audits)
	}
	if !strings.Contains(h.logs.String(), `"msg":"audit"`) || !strings.Contains(h.logs.String(), run.ID) {
		t.Error("audit record was not also logged")
	}
}

// Identical requests while a run is active attach to it, including concurrent
// ones; a finished run doesn't capture later requests.
func TestDedupe(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	const n = 8
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { ids[i] = h.startRun(dev, planBody(digest, "payments")).ID })
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("concurrent identical requests created several runs: %v", ids)
		}
	}
	if len(h.disp.Seen()) != 1 {
		t.Fatalf("dispatched %d times", len(h.disp.Seen()))
	}
	// Different scope, operation, or requester are different runs.
	other := planBody(digest, "payments")
	other["fast"] = true
	if h.startRun(dev, other).ID == ids[0] {
		t.Error("a different request attached to the run")
	}
	if h.startRun(devAgent, planBody(digest, "payments")).ID == ids[0] {
		t.Error("the developer's agent attached to the developer's run")
	}

	h.writeChunk("payments", ids[0], model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	again := h.startRun(dev, planBody(digest, "payments"))
	if again.ID == ids[0] || again.Status != model.StatusQueued {
		t.Errorf("request after the run finished attached to it: %+v", again)
	}
}

// A request spanning workspaces becomes one run per workspace under one group, and
// is refused everywhere if any workspace is refused.
func TestGroupSplitAndAllOrNothing(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	body := map[string]any{"operation": "plan", "bundle_digest": digest, "all": true, "targets": []map[string]string{
		{"unit": "a", "workspace": "search"}, {"unit": "b", "workspace": "payments"}, {"unit": "c", "workspace": "payments"}, {"unit": "b", "workspace": "payments"},
	}}
	var out runsResponse
	h.json(http.MethodPost, "/v1/runs", dev, body, http.StatusAccepted, &out)
	if out.GroupID == nil || len(out.Runs) != 2 {
		t.Fatalf("response %+v", out)
	}
	for _, r := range out.Runs {
		if r.GroupID == nil || *r.GroupID != *out.GroupID {
			t.Errorf("run %s not in the group", r.ID)
		}
	}
	if pay := h.storedRun(out.Runs[0].ID); pay.Workspace != "payments" || !slices.Equal(pay.Units, []string{"b", "c"}) {
		t.Errorf("payments run %+v", pay)
	}
	var listed struct{ Runs []apiRunJS }
	h.json(http.MethodGet, "/v1/runs?group_id="+*out.GroupID, dev, nil, http.StatusOK, &listed)
	if len(listed.Runs) != 2 {
		t.Errorf("group listing has %d runs", len(listed.Runs))
	}

	before := len(h.disp.Seen())
	body["targets"] = []map[string]string{{"unit": "a", "workspace": "payments"}, {"unit": "b", "workspace": "quiet"}}
	if p := h.problem(http.MethodPost, "/v1/runs", dev, body); p.Check != "authorization" {
		t.Fatalf("problem %+v", p)
	}
	if len(h.disp.Seen()) != before {
		t.Error("a partly refused request was dispatched")
	}
}

// Rejected requests are recorded as rejected runs and audited with the check.
func TestRejectedRequestsAreRecordedAndAudited(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(agent, sampleFiles)
	body := planBody(digest, "payments")
	body["operation"] = "generate"
	p := h.problem(http.MethodPost, "/v1/runs", agent, body)
	if p.Check != "operation_not_allowed" || p.Status != http.StatusForbidden {
		t.Fatalf("problem %+v", p)
	}
	var list struct{ Runs []apiRunJS }
	h.json(http.MethodGet, "/v1/runs", agent, nil, http.StatusOK, &list)
	if len(list.Runs) != 1 || list.Runs[0].Status != model.StatusRejected || list.Runs[0].Denial == nil || list.Runs[0].Denial.Check != "operation_not_allowed" {
		t.Fatalf("rejected run %+v", list.Runs)
	}
	audits := h.auditRecords()
	if len(audits) != 1 || audits[0].Decision != "operation_not_allowed" || audits[0].Status != model.StatusRejected || audits[0].RunID != list.Runs[0].ID {
		t.Errorf("audit %+v", audits)
	}
	// A malformed request with no workspace is audited without a run.
	h.problem(http.MethodPost, "/v1/runs", agent, []byte(`{"operation":"apply"}`))
	if a := h.auditRecords(); len(a) != 2 || a[1].Decision != "bundle_validation" || a[1].RunID != "" {
		t.Errorf("audit of malformed request %+v", a)
	}
	if len(h.disp.Seen()) != 0 {
		t.Error("a rejected run was dispatched")
	}
}

func TestRunRequestValidation(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	other := h.upload(agent, map[string]string{"x.tf": "x\n"})
	cases := map[string]struct {
		body  any
		check string
	}{
		"not json":             {[]byte("{"), "bundle_validation"},
		"trailing data":        {[]byte(`{"operation":"plan"} {}`), "bundle_validation"},
		"unknown op":           {map[string]any{"operation": "apply"}, "bundle_validation"},
		"missing digest":       {map[string]any{"operation": "plan", "targets": []map[string]string{{"unit": "a", "workspace": "payments"}}}, "bundle_validation"},
		"bad digest":           {planBody("ABC", "payments"), "bundle_validation"},
		"unknown bundle":       {planBody(strings.Repeat("a", 64), "payments"), "bundle_validation"},
		"someone else's":       {planBody(other, "payments"), "bundle_validation"},
		"escaping scope":       {map[string]any{"operation": "plan", "bundle_digest": digest, "scope": "../x", "targets": []map[string]string{{"unit": "a", "workspace": "payments"}}}, "bundle_validation"},
		"escaping unit":        {map[string]any{"operation": "plan", "bundle_digest": digest, "targets": []map[string]string{{"unit": "/etc", "workspace": "payments"}}}, "bundle_validation"},
		"bad workspace name":   {planBody(digest, "Pay/../x"), "bundle_validation"},
		"no target ambiguous":  {map[string]any{"operation": "plan", "bundle_digest": digest}, "bundle_validation"},
		"short revision":       {map[string]any{"operation": "drift_full", "revision": "abc"}, "bundle_validation"},
		"unknown revision":     {map[string]any{"operation": "drift_full", "revision": "0123abc"}, "not_found"},
		"revision for plan":    {map[string]any{"operation": "plan", "revision": "0123abc"}, "bundle_validation"},
		"digest and revision":  {map[string]any{"operation": "drift_full", "bundle_digest": digest, "revision": "0123abc"}, "bundle_validation"},
		"drift, none recorded": {map[string]any{"operation": "drift_refresh"}, "not_found"},
		"fast drift":           {map[string]any{"operation": "drift_refresh", "bundle_digest": digest, "fast": true}, "bundle_validation"},
		"unregistered ws":      {planBody(digest, "ghost"), "not_onboarded"},
		"unassigned ws":        {planBody(digest, "quiet"), "authorization"},
	}
	for name, tc := range cases {
		if p := h.problem(http.MethodPost, "/v1/runs", dev, tc.body); string(p.Check) != tc.check {
			t.Errorf("%s: check %s (%s), want %s", name, p.Check, p.Detail, tc.check)
		}
	}
	// With one workspace a drift check needs no targets.
	run := h.startRun(service, h.withCode(service, map[string]any{"operation": "drift_refresh"}))
	var req model.RunRequest
	_ = json.Unmarshal(h.blob(model.RequestKey("payments", run.ID)), &req)
	if !req.HasBundle || req.CallerType != model.CallerService || req.Operation != model.RunDriftRefresh {
		t.Errorf("request %+v", req)
	}
	if ok, _ := h.host.Blobs.Exists(context.Background(), model.BundleKey("payments", run.ID)); !ok {
		t.Error("no bundle copy written for a drift check")
	}
}

func TestIncompleteBundleIsRefused(t *testing.T) {
	h := newHarness(t)
	data := []byte("never uploaded\n")
	m := []model.ManifestEntry{{Path: "main.tf", Size: int64(len(data)), Digest: bundle.ContentDigest(data)}}
	var ann struct {
		BundleDigest string   `json:"bundle_digest"`
		Missing      []string `json:"missing"`
	}
	h.json(http.MethodPost, "/v1/bundles", dev, map[string]any{"files": m}, http.StatusOK, &ann)
	if len(ann.Missing) != 1 {
		t.Fatalf("missing %v", ann.Missing)
	}
	if p := h.problem(http.MethodPost, "/v1/runs", dev, planBody(ann.BundleDigest, "payments")); p.Check != "bundle_validation" || !strings.Contains(p.Detail, "not uploaded") {
		t.Errorf("problem %+v", p)
	}
}

func TestQuotaAndCallerTypes(t *testing.T) {
	h := newHarness(t)
	drift := h.withCode(service, map[string]any{"operation": "drift_refresh", "targets": []map[string]string{{"unit": "a", "workspace": "payments"}}})
	first := h.startRun(service, drift)
	// One concurrent run: a different second request is refused...
	drift2 := h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": "b", "targets": []map[string]string{{"unit": "b", "workspace": "payments"}}})
	if p := h.problem(http.MethodPost, "/v1/runs", service, drift2); p.Check != "quota" || p.Status != http.StatusTooManyRequests {
		t.Fatalf("problem %+v", p)
	}
	// ...but an identical one attaches instead of counting against the quota.
	if again := h.startRun(service, drift); again.ID != first.ID {
		t.Error("identical request was not attached")
	}
	h.writeChunk("payments", first.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	second := h.startRun(service, drift2) // second run this hour
	h.writeChunk("payments", second.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	drift3 := h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": "c", "targets": []map[string]string{{"unit": "c", "workspace": "payments"}}})
	if p := h.problem(http.MethodPost, "/v1/runs", service, drift3); p.Check != "quota" || !strings.Contains(p.Detail, "last hour") {
		t.Fatalf("hourly quota: %+v", p)
	}
	h.clock.Add(61 * time.Minute)
	h.startRun(service, drift3)

	// A developer's agent client is recorded as local_agent and may generate.
	digest := h.upload(dev, sampleFiles)
	gen := planBody(digest, "payments")
	gen["operation"] = "generate"
	r := h.startRun(devAgent, gen)
	if st := h.storedRun(r.ID); st.Requester.CallerType != model.CallerLocalAgent {
		t.Errorf("caller type %s", st.Requester.CallerType)
	}
}

// A dispatch the host refused (it started nothing) rejects the run at once.
func TestDispatchFailureRejectsRun(t *testing.T) {
	h := newHarness(t)
	h.api.host.Dispatcher = failingDispatcher{}
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	if run.Status != model.StatusRejected || run.Denial == nil || run.Denial.Check != "not_ready" {
		t.Fatalf("run %+v", run)
	}
}

// Only the dispatcher's own word that nothing started rejects a run: an error
// that merely reads like a refusal, or a host error the dispatcher did not
// mark, leaves the run queued for its runner or the sweep.
func TestOnlyErrNotStartedRejectsRun(t *testing.T) {
	for name, err := range map[string]error{
		"refusal text":          errors.New("dispatch refused: " + iface.ErrNotStarted.Error()),
		"unmarked host refusal": errors.New("rpc error: code = PermissionDenied desc = denied"),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.api.host.Dispatcher = errDispatcher{err}
			run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
			if run.Status != model.StatusQueued || run.Denial != nil {
				t.Fatalf("run %+v, want queued", run)
			}
		})
	}
}

type errDispatcher struct{ err error }

func (d errDispatcher) Dispatch(context.Context, string, string) error { return d.err }

// errDispatchRefused stands for a host's refusal that started nothing.
var errDispatchRefused = fmt.Errorf("dispatch refused by the host: %w", iface.ErrNotStarted)

// failingDispatcher refuses every dispatch.
type failingDispatcher struct{}

func (failingDispatcher) Dispatch(context.Context, string, string) error { return errDispatchRefused }

// Runs are visible only to their requester and admins; anyone else sees 404.
func TestRunVisibility(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	for _, path := range []string{"/v1/runs/" + run.ID, "/v1/runs/" + run.ID + "/events", "/v1/runs/" + run.ID + "/result"} {
		// An assigned caller who did not request the run gets not found; an
		// unassigned one is refused before the run is looked up.
		if p := h.problem(http.MethodGet, path, agent, nil); p.Check != "not_found" {
			t.Errorf("%s as another assigned caller: %+v", path, p)
		}
		if p := h.problem(http.MethodGet, path, stranger, nil); p.Status != http.StatusForbidden || p.Check != "authorization" {
			t.Errorf("%s as an unassigned caller: %+v", path, p)
		}
		if resp := h.do(http.MethodGet, path, admin, nil); resp.StatusCode != http.StatusOK {
			t.Errorf("%s as admin: %d", path, resp.StatusCode)
		}
		if resp := h.do(http.MethodGet, path, dev, nil); resp.StatusCode != http.StatusOK {
			t.Errorf("%s as requester: %d", path, resp.StatusCode)
		}
	}
	var list struct{ Runs []apiRunJS }
	h.json(http.MethodGet, "/v1/runs", agent, nil, http.StatusOK, &list)
	if len(list.Runs) != 0 {
		t.Error("another caller listed someone else's runs")
	}
	h.json(http.MethodGet, "/v1/runs?workspace=payments", agent, nil, http.StatusOK, &list)
	if len(list.Runs) != 0 {
		t.Error("a non-admin used the workspace filter to list others' runs")
	}
	h.json(http.MethodGet, "/v1/runs?workspace=payments", admin, nil, http.StatusOK, &list)
	if len(list.Runs) != 1 || list.Runs[0].ID != run.ID {
		t.Errorf("admin listing %+v", list.Runs)
	}
	if p := h.problem(http.MethodGet, "/v1/runs/not-a-run-id", dev, nil); p.Status != http.StatusNotFound {
		t.Errorf("malformed id: %+v", p)
	}
}

func TestStatusReconciliation(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	get := func() apiRunJS {
		var r apiRunJS
		h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, &r)
		return r
	}
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: "init"})
	if r := get(); r.Status != model.StatusRunning {
		t.Fatalf("after first chunk: %s", r.Status)
	}
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus,
		Body: outcome(model.StatusDenied, 1, &model.Denial{Check: "source_policy", Message: "provisioner not allowed"})})
	r := get()
	if r.Status != model.StatusDenied || r.Denial == nil || r.Denial.Check != "source_policy" || r.ExitCode == nil || *r.ExitCode != 1 || r.FinishedAt == nil {
		t.Fatalf("after status chunk: %+v", r)
	}
	if st := h.storedRun(run.ID); st.OutputChunks != 2 || st.PolicyResult != "pass" {
		t.Errorf("stored %+v", st)
	}
	if a := h.auditRecords(); a[len(a)-1].Status != model.StatusDenied || a[len(a)-1].RunID != run.ID {
		t.Errorf("no final audit record: %+v", a[len(a)-1])
	}

	// A terminal run never changes again.
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 2, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	if r := get(); r.Status != model.StatusDenied {
		t.Errorf("terminal run changed to %s", r.Status)
	}

	// An invalid outcome marks the run failed.
	bad := h.startRun(dev, map[string]any{"operation": "plan", "bundle_digest": digest, "scope": "x", "targets": []map[string]string{{"unit": "x", "workspace": "payments"}}})
	h.writeChunk("payments", bad.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: `{"status":"rejected"}`})
	var b apiRunJS
	h.json(http.MethodGet, "/v1/runs/"+bad.ID, dev, nil, http.StatusOK, &b)
	if b.Status != model.StatusFailed {
		t.Errorf("invalid outcome gave %s", b.Status)
	}
}

func TestTimeout(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	run := h.startRun(dev, planBody(digest, "payments"))
	h.clock.Add(model.DefaultRunTimeout + time.Minute)
	var r apiRunJS
	h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, &r)
	if r.Status != model.StatusQueued {
		t.Fatalf("timed out inside the grace period: %s", r.Status)
	}
	h.clock.Add(5 * time.Minute)
	h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, &r)
	if r.Status != model.StatusTimedOut || r.FinishedAt == nil {
		t.Fatalf("status %s", r.Status)
	}
	// A late status chunk can't revive it.
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, &r)
	if r.Status != model.StatusTimedOut {
		t.Errorf("status %s after late chunk", r.Status)
	}
}
