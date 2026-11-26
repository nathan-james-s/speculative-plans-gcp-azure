package api

// Contract test (T016): drives every path and method in the OpenAPI document and
// produces every `check` value, validating each response against the document.
// Run visibility is limited to the requester and admins (FR-020); see also
// TestRunVisibility.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const contractPath = "../../specs/001-speculative-plan-platform/contracts/plan-api.openapi.yaml"

// contractRecorder validates responses against the document and remembers what it
// saw.
type contractRecorder struct {
	t      *testing.T
	doc    *openapi3.T
	router routers.Router

	mu           sync.Mutex
	ops          map[string]bool // "METHOD /template" answered with a documented status
	checks       map[string]bool
	undocumented map[string]bool // "METHOD /template STATUS" not in the document
}

func newContractRecorder(t *testing.T) *contractRecorder {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile(contractPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("the contract itself is invalid: %v", err)
	}
	// Match any host: the document's server is a placeholder.
	doc.Servers = nil
	r, err := gorillamux.NewRouter(doc)
	if err != nil {
		t.Fatal(err)
	}
	return &contractRecorder{t: t, doc: doc, router: r, ops: map[string]bool{}, checks: map[string]bool{}, undocumented: map[string]bool{}}
}

// RoundTrip sends the request and validates the response.
func (c *contractRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var reqBody []byte
	if req.Body != nil {
		reqBody, _ = io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))

	route, params, err := c.router.FindRoute(req)
	if err != nil {
		if req.URL.Path != "/healthz" && resp.StatusCode != http.StatusNotFound {
			c.t.Errorf("%s %s: answered %d but is not in the contract", req.Method, req.URL.Path, resp.StatusCode)
		}
		return resp, nil
	}
	op := req.Method + " " + route.Path
	if resp.Header.Get("Content-Type") == "application/problem+json" {
		c.checkProblem(op, body)
	}
	documented := route.Operation.Responses.Status(resp.StatusCode) != nil
	c.mu.Lock()
	if documented {
		c.ops[op] = true
	} else {
		c.undocumented[fmt.Sprintf("%s %d", op, resp.StatusCode)] = true
	}
	c.mu.Unlock()
	if !documented {
		return resp, nil
	}
	in := &openapi3filter.RequestValidationInput{
		Request: req, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	}
	out := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in, Status: resp.StatusCode, Header: resp.Header,
		Body: io.NopCloser(bytes.NewReader(body)), Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}
	if err := openapi3filter.ValidateResponse(req.Context(), out); err != nil {
		c.t.Errorf("%s answered %d with a body that breaks the contract: %v\n%s", op, resp.StatusCode, err, body)
	}
	return resp, nil
}

// checkProblem validates any problem document against the Problem schema, whatever
// the route, and records its check.
func (c *contractRecorder) checkProblem(op string, body []byte) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		c.t.Errorf("%s: problem is not JSON: %s", op, body)
		return
	}
	if err := c.doc.Components.Schemas["Problem"].Value.VisitJSON(v); err != nil {
		c.t.Errorf("%s: problem breaks the Problem schema: %v\n%s", op, err, body)
	}
	var p struct{ Check string }
	_ = json.Unmarshal(body, &p)
	c.mu.Lock()
	c.checks[p.Check] = true
	c.mu.Unlock()
}

func (c *contractRecorder) see(check string) {
	c.mu.Lock()
	c.checks[check] = true
	c.mu.Unlock()
}

func TestContract(t *testing.T) {
	rec := newContractRecorder(t)
	orig := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: rec}
	t.Cleanup(func() { http.DefaultClient = orig })

	h := newHarness(t)

	// Successes, one per operation.
	digest := h.upload(dev, sampleFiles)
	h.json(http.MethodGet, "/v1/whoami", dev, nil, http.StatusOK, nil)
	h.json(http.MethodPost, "/v1/workspaces:resolve", dev, map[string]any{"locations": []any{
		map[string]string{"backend": "azurerm", "account": "st", "container": "shared", "key": "payments/x"},
		map[string]string{"backend": "gcs", "bucket": "nowhere", "key": "x"},
	}}, http.StatusOK, nil)
	var group runsResponse
	h.json(http.MethodPost, "/v1/runs", dev, map[string]any{"operation": "plan", "bundle_digest": digest, "targets": []map[string]string{
		{"unit": "a", "workspace": "payments"}, {"unit": "b", "workspace": "search"}}}, http.StatusAccepted, &group)
	single := h.startRun(dev, planBody(digest, "payments"))
	h.json(http.MethodGet, "/v1/runs", dev, nil, http.StatusOK, nil)
	h.json(http.MethodGet, "/v1/runs?workspace=payments&group_id="+*group.GroupID, admin, nil, http.StatusOK, nil)
	h.json(http.MethodGet, "/v1/runs/"+single.ID, dev, nil, http.StatusOK, nil)
	sum, _ := json.Marshal(model.StructuredSummary{Counts: model.SummaryCounts{Change: 1}, Resources: []model.ResourceChange{
		{Address: "azurerm_resource_group.rg", Action: "update", ChangedAttributes: []string{"tags"}, Values: map[string]any{"name": "rg"}}}})
	for i, c := range []model.OutputChunk{
		{Kind: model.ChunkProgress, Body: "planning"},
		{Kind: model.ChunkPlanText, Unit: "a", Body: "~ tags"},
		{Kind: model.ChunkSummary, Unit: "a", Body: string(sum)},
		{Kind: model.ChunkGenerated, Unit: "a", Body: "resource \"x\" \"y\" {}"},
		{Kind: model.ChunkPolicy, Unit: "a", Body: `{"result":"pass","messages":[]}`},
		{Kind: model.ChunkProgress, Unit: "a", Body: `{"phase":"done","exit_code":0}`},
		{Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)},
	} {
		c.Index = i
		h.writeChunk("payments", single.ID, c)
	}
	resp := h.do(http.MethodGet, "/v1/runs/"+single.ID+"/events", dev, nil)
	if events := readEvents(t, resp.Body); len(events) != 7 {
		t.Errorf("stream sent %d events", len(events))
	}
	// The summary shows a change (derived code 2); the runner's own code must win.
	var res struct {
		Units []struct {
			Unit     string `json:"unit"`
			ExitCode *int   `json:"exit_code"`
		} `json:"units"`
	}
	h.json(http.MethodGet, "/v1/runs/"+single.ID+"/result", dev, nil, http.StatusOK, &res)
	if len(res.Units) != 1 || res.Units[0].ExitCode == nil || *res.Units[0].ExitCode != 0 {
		t.Errorf("unit exit code not taken from the runner's done chunk: %+v", res.Units)
	}
	h.json(http.MethodGet, "/v1/units?bundle_digest="+digest, dev, nil, http.StatusOK, nil)
	h.do(http.MethodPost, "/mcp", dev, listCall(), "Content-Type", "application/json", "Accept", "application/json, text/event-stream")

	// Every check value.
	expectCheck := func(check, method, path, token string, body any) {
		t.Helper()
		if p := h.problem(method, path, token, body); string(p.Check) != check {
			t.Errorf("%s %s: check %s, want %s", method, path, p.Check, check)
		}
	}
	expectCheck("authentication", http.MethodGet, "/v1/whoami", "", nil)
	expectCheck("authorization", http.MethodPost, "/v1/runs", dev, planBody(digest, "quiet"))
	agentDigest := h.upload(agent, sampleFiles)
	gen := planBody(agentDigest, "payments")
	gen["operation"] = "generate"
	expectCheck("operation_not_allowed", http.MethodPost, "/v1/runs", agent, gen)
	h.startRun(service, h.withCode(service, map[string]any{"operation": "drift_refresh"}))
	expectCheck("quota", http.MethodPost, "/v1/runs", service, h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": "other"}))
	expectCheck("bundle_validation", http.MethodPost, "/v1/bundles", dev, map[string]any{"files": []any{}})
	expectCheck("bundle_validation", http.MethodPut, "/v1/bundles/"+digest+"/content", dev, []byte("not a tar"))
	expectCheck("not_onboarded", http.MethodPost, "/v1/runs", dev, planBody(digest, "ghost"))
	expectCheck("not_found", http.MethodGet, "/v1/runs/"+single.ID, agent, nil)
	running := h.startRun(dev, map[string]any{"operation": "drift_full", "bundle_digest": h.uploadFrom(dev, sampleFiles, clean(commitA)), "targets": []map[string]string{{"unit": "a", "workspace": "payments"}}})
	expectCheck("not_ready", http.MethodGet, "/v1/runs/"+running.ID+"/result", dev, nil)

	// Unit discovery is W1's (locate.FindUnits); a stand-in shows the 200 shape.
	withUnits := newHarness(t, func(_ *config.API, o *Options) {
		o.FindUnits = func(string, string, bool) ([]locate.Unit, error) {
			return []locate.Unit{{Dir: "env/dev", Terragrunt: true}}, nil
		}
	})
	withUnits.json(http.MethodGet, "/v1/units?bundle_digest="+withUnits.upload(dev, sampleFiles), dev, nil, http.StatusOK, nil)

	limited := newHarness(t, func(c *config.API, _ *Options) { c.Limits.RequestsPerMinute = 1 })
	limited.do(http.MethodGet, "/v1/whoami", dev, nil)
	if p := limited.problem(http.MethodGet, "/v1/whoami", dev, nil); p.Check != "rate_limit" {
		t.Errorf("rate limit: %+v", p)
	}

	// An internal error (here the record store failing) is 500 with check internal.
	broken, hr := newHookedHarness(t)
	hr.set(func(hr *hookedRecords) {
		hr.query = func(kind, _ string) error {
			if kind == iface.KindRun {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	if p := broken.problem(http.MethodGet, "/v1/runs", dev, nil); p.Check != "internal" || p.Status != http.StatusInternalServerError {
		t.Errorf("internal error: %+v", p)
	}
	// A malformed request is 400, documented on the routes that take input.
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/v1/runs", []byte("{")},
		{http.MethodPost, "/v1/workspaces:resolve", map[string]any{"locations": []any{}}},
		{http.MethodPost, "/v1/bundles", map[string]any{
			"files":  []map[string]any{{"path": "main.tf", "size": 1, "digest": strings.Repeat("a", 64)}},
			"source": map[string]any{"revision": strings.Repeat("a", 600)},
		}},
		{http.MethodGet, "/v1/units", nil},
	} {
		if p := h.problem(tc.method, tc.path, dev, tc.body); p.Status != http.StatusBadRequest {
			t.Errorf("%s %s: %+v, want 400", tc.method, tc.path, p)
		}
	}

	// The runner's gates surface as the run's denial check.
	for i, check := range []string{"source_policy", "location_rule", "plan_policy"} {
		run := h.startRun(dev, map[string]any{"operation": "plan", "bundle_digest": digest, "scope": check,
			"targets": []map[string]string{{"unit": fmt.Sprint(i), "workspace": "payments"}}})
		h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus,
			Body: outcome(model.StatusDenied, 1, &model.Denial{Check: check, Message: "denied by " + check})})
		var got apiRunJS
		h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, &got)
		if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != check {
			t.Errorf("%s: run %+v", check, got)
			continue
		}
		rec.see(check)
	}

	// Coverage: every operation in the document answered with a documented
	// status, and every check value produced.
	var missingOps []string
	for p, item := range rec.doc.Paths.Map() {
		for method := range item.Operations() {
			if op := method + " " + p; !rec.ops[op] {
				missingOps = append(missingOps, op)
			}
		}
	}
	if len(missingOps) > 0 {
		sort.Strings(missingOps)
		t.Errorf("operations never answered with a documented status: %v", missingOps)
	}
	for _, v := range rec.doc.Components.Schemas["Problem"].Value.Properties["check"].Value.Enum {
		if !rec.checks[v.(string)] {
			t.Errorf("check %q was never produced", v)
		}
	}
	// Every operation can answer 500 (the assignments can't be read) and 400 (a
	// bad caller-type header), both from the middleware, before any handler.
	every := []struct{ method, path string }{
		{http.MethodGet, "/v1/whoami"},
		{http.MethodPost, "/v1/workspaces:resolve"},
		{http.MethodPost, "/v1/bundles"},
		{http.MethodPut, "/v1/bundles/" + digest + "/content"},
		{http.MethodPost, "/v1/runs"},
		{http.MethodGet, "/v1/runs"},
		{http.MethodGet, "/v1/runs/" + single.ID},
		{http.MethodGet, "/v1/runs/" + single.ID + "/events"},
		{http.MethodGet, "/v1/runs/" + single.ID + "/result"},
		{http.MethodGet, "/v1/units"},
		{http.MethodPost, "/mcp"},
	}
	if n := len(every); n != len(rec.doc.Paths.Map())+1 { // /v1/runs has two methods
		t.Fatalf("the 400/500 sweep covers %d operations; update it with the contract", n)
	}
	for _, op := range every {
		if p := h.problem(op.method, op.path, dev, []byte("{}"), auth.CallerTypeHeader, "admin"); p.Status != http.StatusBadRequest {
			t.Errorf("%s %s with a bad caller-type header: %+v", op.method, op.path, p)
		}
	}
	hr.set(func(hr *hookedRecords) {
		hr.query = func(kind, _ string) error {
			if kind == iface.KindAssignment {
				return errors.New("store unavailable")
			}
			return nil
		}
	})
	for _, op := range every {
		if p := broken.problem(op.method, op.path, dev, []byte("{}")); p.Status != http.StatusInternalServerError {
			t.Errorf("%s %s with the store failing: %+v", op.method, op.path, p)
		}
	}

	// The caller-type header every operation reads is a declared parameter of
	// each, except while it is a known gap.
	var undeclared []string
	for p, item := range rec.doc.Paths.Map() {
		for method, op := range item.Operations() {
			if op.Parameters.GetByInAndName(openapi3.ParameterInHeader, auth.CallerTypeHeader) == nil &&
				item.Parameters.GetByInAndName(openapi3.ParameterInHeader, auth.CallerTypeHeader) == nil {
				undeclared = append(undeclared, method+" "+p)
			}
		}
	}
	switch {
	case !callerTypeHeaderUndeclared && len(undeclared) > 0:
		sort.Strings(undeclared)
		t.Errorf("operations that do not declare the %s header: %v", auth.CallerTypeHeader, undeclared)
	case callerTypeHeaderUndeclared && len(undeclared) == 0:
		t.Errorf("every operation declares %s now: set callerTypeHeaderUndeclared to false", auth.CallerTypeHeader)
	}

	// No status the contract lacks, except the known gaps.
	unexpected, stale := contractGaps(rec.undocumented, knownContractGaps)
	for _, k := range unexpected {
		t.Errorf("answered with a status the contract does not list: %s", k)
	}
	for _, k := range stale {
		t.Errorf("%s is documented or no longer answered: remove it from knownContractGaps", k)
	}
}

// knownContractGaps are statuses the API answers that the contract does not
// list. It is empty and should stay empty: an undocumented status is a contract
// break, and the contract is changed through the spec, not by adding here.
var knownContractGaps = map[string]bool{}

// callerTypeHeaderUndeclared was a gap of the same kind; every operation now
// declares the Specplan-Caller-Type header.
const callerTypeHeaderUndeclared = false

// contractGaps compares the undocumented statuses seen with the known gaps: it
// returns those seen that are not known gaps, and known gaps not seen.
func contractGaps(seen, known map[string]bool) (unexpected, stale []string) {
	for k := range seen {
		if !known[k] {
			unexpected = append(unexpected, k)
		}
	}
	for k := range known {
		if !seen[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(unexpected)
	sort.Strings(stale)
	return unexpected, stale
}

// The contract test fails on a status the contract lacks, unless it is a known
// gap, and on a known gap the contract has since documented.
func TestContractGapsFailTheTest(t *testing.T) {
	known := map[string]bool{"GET /v1/whoami 500": true}
	if u, s := contractGaps(map[string]bool{"GET /v1/whoami 500": true}, known); len(u)+len(s) != 0 {
		t.Errorf("a known gap failed the test: %v %v", u, s)
	}
	if u, _ := contractGaps(map[string]bool{"GET /v1/whoami 500": true, "GET /v1/runs 418": true}, known); len(u) != 1 || u[0] != "GET /v1/runs 418" {
		t.Errorf("an undocumented status passed: %v", u)
	}
	if _, s := contractGaps(map[string]bool{}, known); len(s) != 1 {
		t.Errorf("a gap the contract closed was not reported: %v", s)
	}

	// Through the recorder: a handler answering a status its operation does not
	// declare is recorded as undocumented.
	rec := newContractRecorder(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	resp, err := (&http.Client{Transport: rec}).Get(srv.URL + "/v1/whoami")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if u, _ := contractGaps(rec.undocumented, knownContractGaps); len(u) != 1 || u[0] != "GET /v1/whoami 418" {
		t.Errorf("recorded %v", rec.undocumented)
	}
}
