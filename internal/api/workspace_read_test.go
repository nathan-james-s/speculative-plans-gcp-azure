package api

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Reading a run needs the requester to be assigned to the run's workspace now,
// not just somewhere (authz.Caller.SeesRun).

const missingRun = "01JD0000000000000000000000"

func (h *harness) removeAssignment(principal, ws string) {
	h.t.Helper()
	if err := h.host.Records.Delete(context.Background(), iface.KindAssignment, authz.AssignmentKey(principal, ws), iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
}

// runReadPaths are every GET operation of the contract that names one run
// ({id} under /v1/runs), so a route added to the contract is covered here
// without anyone remembering to add it.
func runReadPaths(t *testing.T, id string) []string {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile(contractPath)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for path, item := range doc.Paths.Map() {
		if strings.HasPrefix(path, "/v1/runs/{id}") && item.Get != nil {
			out = append(out, strings.ReplaceAll(path, "{id}", id))
		}
	}
	slices.Sort(out)
	if len(out) < 3 {
		t.Fatalf("the contract names only %v as run reads", out)
	}
	return out
}

// runTools are the remote tools that take a run ID, found from the server's
// own tool list, so a tool added later is covered here too.
func runTools(t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tool := range list.Tools {
		schema, _ := tool.InputSchema.(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["run_id"]; ok {
			out = append(out, tool.Name)
		}
	}
	if !slices.Contains(out, mcp.ToolGetStatus) || !slices.Contains(out, mcp.ToolGetResult) {
		t.Fatalf("run tools found: %v", out)
	}
	return out
}

// sameAsMissing checks that a refused read of run answers exactly as a read of
// a run that does not exist: the contract's 404, with nothing to tell them apart.
func sameAsMissing(t *testing.T, what string, got, missing apierr.Problem, runID string) {
	t.Helper()
	if got.Status != http.StatusNotFound || got.Check != apierr.CheckNotFound || got.Title != missing.Title ||
		got.Status != missing.Status || strings.ReplaceAll(got.Detail, runID, missingRun) != missing.Detail {
		t.Errorf("%s: %+v, unlike a run that does not exist: %+v", what, got, missing)
	}
}

// refusalsOf returns the refused-read audit records of principal written since
// before (a count of auditRecords).
func (h *harness) refusalsSince(before int, principal string) []model.AuditRecord {
	h.t.Helper()
	var out []model.AuditRecord
	for _, a := range h.auditRecords()[before:] {
		if a.Principal == principal && a.Action == model.AuditRefused && a.Decision == string(apierr.CheckNotFound) {
			out = append(out, a)
		}
	}
	return out
}

func listedIDs(h *harness, path, token string) []string {
	h.t.Helper()
	var list struct{ Runs []apiRunJS }
	h.json(http.MethodGet, path, token, nil, http.StatusOK, &list)
	var ids []string
	for _, r := range list.Runs {
		ids = append(ids, r.ID)
	}
	return ids
}

// A caller in two workspaces who loses one no longer reads its own runs there,
// by any route or tool, and the answer is the one for a run that does not
// exist. Its runs in the other workspace stay readable, an admin still reads
// everything, and assigning the caller again restores its reads. Narrowing the
// operations of an assignment changes nothing: the rule is assignment.
func TestRemovedFromAWorkspaceLosesItsRunsThere(t *testing.T) {
	h := newHarness(t)
	gone, _ := h.finishedRun() // dev's run in payments, with plan output
	kept := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "search"))
	h.writeChunk("search", kept.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	paths := runReadPaths(t, gone.ID)
	tools := runTools(t, h.mustMCP(dev))

	readsAll := func(token, why string) {
		t.Helper()
		for _, p := range paths {
			if resp := h.do(http.MethodGet, p, token, nil); resp.StatusCode != http.StatusOK {
				t.Errorf("%s: GET %s: %d", why, p, resp.StatusCode)
			}
		}
		cs := h.mustMCP(token)
		for _, tool := range tools {
			if res := call(t, cs, tool, map[string]any{"run_id": gone.ID}); res.IsError {
				t.Errorf("%s: %s: %s", why, tool, res.Content[0].(*sdk.TextContent).Text)
			}
		}
	}
	readsAll(dev, "assigned")

	h.removeAssignment(dev, "payments")
	for _, p := range paths {
		before := len(h.auditRecords())
		got := h.problem(http.MethodGet, p, dev, nil)
		missing := h.problem(http.MethodGet, strings.ReplaceAll(p, gone.ID, missingRun), dev, nil)
		sameAsMissing(t, "GET "+p, got, missing, gone.ID)
		// Each refusal is audited as any other: one record of a refused read
		// for the refused request, as for the missing run's.
		if n := len(h.refusalsSince(before, dev)); n != 2 {
			t.Errorf("GET %s: %d refusal records for two refused reads", p, n)
		}
	}
	cs := h.mustMCP(dev)
	for _, tool := range tools {
		before := len(h.auditRecords())
		got := toolProblemOf(t, call(t, cs, tool, map[string]any{"run_id": gone.ID}))
		missing := toolProblemOf(t, call(t, cs, tool, map[string]any{"run_id": missingRun}))
		sameAsMissing(t, tool, got, missing, gone.ID)
		if n := len(h.refusalsSince(before, dev)); n != 2 {
			t.Errorf("%s: %d refusal records for two refused reads", tool, n)
		}
	}
	// The listing leaves the run out, filtered or not, and keeps the other.
	if ids := listedIDs(h, "/v1/runs", dev); !slices.Equal(ids, []string{kept.ID}) {
		t.Errorf("listing after removal: %v, want only %s", ids, kept.ID)
	}
	if ids := listedIDs(h, "/v1/runs?workspace=payments", dev); len(ids) != 0 {
		t.Errorf("listing of the removed workspace: %v", ids)
	}
	// The run in the workspace the caller keeps is still its own to read.
	h.json(http.MethodGet, "/v1/runs/"+kept.ID+"/result", dev, nil, http.StatusOK, nil)

	// An admin still reads every run. It needs some assignment for /mcp, as
	// any caller does, but none in the run's workspace.
	h.putAssignment(model.Assignment{Principal: admin, CallerType: model.CallerDeveloper, Workspace: "quiet", Operations: []model.Operation{model.OpPlan}})
	readsAll(admin, "admin")
	if ids := listedIDs(h, "/v1/runs?workspace=payments", admin); !slices.Contains(ids, gone.ID) {
		t.Errorf("admin listing: %v", ids)
	}

	// Assigned again, with fewer operations than the run needed: it reads again.
	h.putAssignment(model.Assignment{Principal: dev, CallerType: model.CallerDeveloper, Workspace: "payments", Operations: []model.Operation{model.OpDrift}})
	readsAll(dev, "assigned again with drift only")
	if ids := listedIDs(h, "/v1/runs", dev); !slices.Contains(ids, gone.ID) {
		t.Errorf("listing after reassignment: %v", ids)
	}
}

// The same rule holds for every caller type: a cloud agent whose
// trusted-repository entry for the workspace is removed, a service caller whose
// entry is removed, and a developer's local agent once the developer is
// removed, each lose their runs there while still assigned elsewhere.
func TestRemovalHidesRunsForEveryCallerType(t *testing.T) {
	for _, tc := range []struct {
		name, token, principal string
		body                   func(h *harness) map[string]any
		elsewhere              model.Assignment
	}{
		{
			name: "cloud agent", token: agent, principal: agent,
			body:      func(h *harness) map[string]any { return planBody(h.upload(agent, sampleFiles), "payments") },
			elsewhere: model.Assignment{Principal: agent, CallerType: model.CallerCloudAgent, Workspace: "search", Operations: []model.Operation{model.OpPlan}},
		},
		{
			name: "service caller", token: service, principal: service,
			body: func(h *harness) map[string]any {
				return h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": "env/dev",
					"targets": []map[string]string{{"unit": "env/dev", "workspace": "payments"}}})
			},
			elsewhere: model.Assignment{Principal: service, CallerType: model.CallerService, Workspace: "search", Operations: []model.Operation{model.OpDrift},
				Quota: &model.Quota{RunsPerHour: 2, MaxConcurrent: 1}},
		},
		{
			name: "local agent", token: devAgent, principal: dev,
			body: func(h *harness) map[string]any { return planBody(h.upload(devAgent, sampleFiles), "payments") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.elsewhere.Principal != "" {
				h.putAssignment(tc.elsewhere)
			}
			run := h.startRun(tc.token, tc.body(h))
			h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
			paths := runReadPaths(t, run.ID)
			for _, p := range paths {
				if resp := h.do(http.MethodGet, p, tc.token, nil); resp.StatusCode != http.StatusOK {
					t.Fatalf("GET %s while assigned: %d", p, resp.StatusCode)
				}
			}
			h.removeAssignment(tc.principal, "payments")
			for _, p := range paths {
				before := len(h.auditRecords())
				if got := h.problem(http.MethodGet, p, tc.token, nil); got.Status != http.StatusNotFound || got.Check != apierr.CheckNotFound {
					t.Errorf("GET %s after removal: %+v", p, got)
				}
				if n := len(h.refusalsSince(before, tc.principal)); n != 1 {
					t.Errorf("GET %s: %d refusal records", p, n)
				}
			}
			cs := h.mustMCP(tc.token)
			for _, tool := range runTools(t, cs) {
				if p := toolProblemOf(t, call(t, cs, tool, map[string]any{"run_id": run.ID})); p.Check != apierr.CheckNotFound {
					t.Errorf("%s after removal: %+v", tool, p)
				}
			}
			if ids := listedIDs(h, "/v1/runs", tc.token); slices.Contains(ids, run.ID) {
				t.Errorf("listing after removal: %v", ids)
			}
			if resp := h.do(http.MethodGet, "/v1/runs/"+run.ID, admin, nil); resp.StatusCode != http.StatusOK {
				t.Errorf("admin: %d", resp.StatusCode)
			}
		})
	}
}

// An event stream open when its caller is removed from the run's workspace
// stops delivering output within the re-check interval, though the run goes on
// writing and the stream's own time limit is far off. Nothing marks the end:
// the client reconnects and gets the run's 404. The refusal is audited.
func TestOpenStreamStopsWhenTheCallerIsRemoved(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) {
		o.AccessRecheck = 30 * time.Millisecond
		o.MaxStream = time.Minute
	})
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkPlanText, Unit: "env/dev", Body: "before\n"})

	resp := h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil)
	r := bufio.NewReader(resp.Body)
	// The first event arrives while the caller is assigned.
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before its first event: %v", err)
		}
		if line == "\n" {
			break
		}
	}
	// The stream outlives several re-checks while the caller stays assigned.
	time.Sleep(150 * time.Millisecond)
	before := len(h.auditRecords())
	h.removeAssignment(dev, "payments")

	// The run keeps producing output, for far longer than the re-check interval.
	stop := make(chan struct{})
	written := make(chan int)
	go func() {
		i := 1
		defer func() { written <- i }()
		for ; i < 400; i++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			h.writeChunk("payments", run.ID, model.OutputChunk{Index: i, Kind: model.ChunkPlanText, Unit: "env/dev", Body: "after\n"})
		}
	}()
	removed := time.Now()
	ended := make(chan []sseEvent)
	go func() { ended <- readEvents(t, r) }()
	var rest []sseEvent
	select {
	case rest = <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream kept going after its caller was removed")
	}
	took := time.Since(removed)
	close(stop)
	n := <-written
	// It ended while the run was still writing, a few re-check intervals at
	// most after the removal (generous for a loaded test machine).
	if n >= 399 || took > 2*time.Second {
		t.Errorf("the stream ended %v after the removal, after %d chunks were written", took, n-1)
	}
	for _, e := range rest {
		if e.event == "status" {
			t.Errorf("the stream ended with a status event: %+v", e)
		}
	}
	if got := h.refusalsSince(before, dev); len(got) != 1 {
		t.Errorf("refusal records for the ended stream: %+v", got)
	}
	// Reconnecting is refused as for a run that does not exist.
	if p := h.problem(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil, "Last-Event-ID", "0"); p.Status != http.StatusNotFound || p.Check != apierr.CheckNotFound {
		t.Errorf("reconnecting: %+v", p)
	}
}

// An admin's open stream is not ended by the re-check, and neither is the
// stream of a caller whose assignment is narrowed but not removed.
func TestOpenStreamOfAStillVisibleRunContinues(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) {
		o.AccessRecheck = 10 * time.Millisecond
		o.MaxStream = 400 * time.Millisecond
	})
	run := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkProgress, Body: "start"})
	h.putAssignment(model.Assignment{Principal: dev, CallerType: model.CallerDeveloper, Workspace: "payments", Operations: []model.Operation{model.OpDrift}})
	for _, token := range []string{dev, admin} {
		start := time.Now()
		events := readEvents(t, h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", token, nil).Body)
		if time.Since(start) < 350*time.Millisecond || len(events) == 0 {
			t.Errorf("%s: the stream ended after %v with %d events", token, time.Since(start), len(events))
		}
	}
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	if data, _ := io.ReadAll(h.do(http.MethodGet, "/v1/runs/"+run.ID+"/events", dev, nil).Body); !strings.Contains(string(data), "event: status") {
		t.Errorf("stream after the run finished: %s", data)
	}
}
