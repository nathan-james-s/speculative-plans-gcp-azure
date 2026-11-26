package api

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// finalAudit returns the last audit record of a run, failing unless there is one
// with a terminal status.
func (h *harness) finalAudit(runID string) model.AuditRecord {
	h.t.Helper()
	var last *model.AuditRecord
	for _, a := range h.auditRecords() {
		if a.RunID == runID && a.Status.Terminal() {
			last = &a
		}
	}
	if last == nil {
		h.t.Fatalf("run %s has no completion audit record: %+v", runID, h.auditRecords())
	}
	return *last
}

// A run the runner denies is recorded as denied by the check that denied it, and
// every completion record carries the submission's issuer and source revision
// (audit defects 1 and 2, and the GCP issuer defect).
func TestCompletionAuditRecords(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles) // source revision abc123, dirty
	finish := func(scope string, body string) string {
		run := h.startRun(dev, map[string]any{"operation": "plan", "bundle_digest": digest, "scope": scope,
			"targets": []map[string]string{{"unit": scope, "workspace": "payments"}}})
		h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: body})
		h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, nil)
		return run.ID
	}
	cases := []struct {
		name     string
		body     string
		status   model.RunStatus
		decision string
	}{
		{"source policy", outcome(model.StatusDenied, 1, &model.Denial{Check: "source_policy", Message: "provisioner"}), model.StatusDenied, "source_policy"},
		{"location rule", outcome(model.StatusDenied, 1, &model.Denial{Check: "location_rule", Message: "not this workspace"}), model.StatusDenied, "location_rule"},
		{"plan policy", outcome(model.StatusDenied, 1, &model.Denial{Check: "plan_policy", Message: "blocked"}), model.StatusDenied, "plan_policy"},
		{"unknown check", outcome(model.StatusDenied, 1, &model.Denial{Check: "made-up", Message: "x"}), model.StatusDenied, "runner"},
		{"denial without detail", `{"status":"denied"}`, model.StatusDenied, "runner"},
		{"succeeded", outcome(model.StatusSucceeded, 2, nil), model.StatusSucceeded, "allowed"},
		{"failed", outcome(model.StatusFailed, 1, nil), model.StatusFailed, "allowed"},
	}
	for i, tc := range cases {
		id := finish(fmt.Sprintf("u%d", i), tc.body)
		submit := h.auditRecords()[0]
		for _, a := range h.auditRecords() {
			if a.RunID == id && a.Status == model.StatusQueued {
				submit = a
			}
		}
		got := h.finalAudit(id)
		if got.Status != tc.status || got.Decision != tc.decision {
			t.Errorf("%s: status %s decision %q, want %s %q", tc.name, got.Status, got.Decision, tc.status, tc.decision)
		}
		if tc.status == model.StatusDenied && got.Decision == decisionAllowed {
			t.Errorf("%s: a denied run is audited as allowed", tc.name)
		}
		if got.Source.Revision != "abc123" || !got.Source.Dirty || got.Source != submit.Source {
			t.Errorf("%s: completion source %+v, submission %+v", tc.name, got.Source, submit.Source)
		}
		if got.Issuer != "dev" || got.Issuer != submit.Issuer {
			t.Errorf("%s: completion issuer %q, submission %q", tc.name, got.Issuer, submit.Issuer)
		}
		if got.BundleDigest != digest || got.Principal != dev || got.CallerType != model.CallerDeveloper {
			t.Errorf("%s: record %+v", tc.name, got)
		}
	}

	// A run that times out keeps its provenance too.
	run := h.startRun(dev, map[string]any{"operation": "plan", "bundle_digest": digest, "scope": "slow",
		"targets": []map[string]string{{"unit": "slow", "workspace": "payments"}}})
	h.clock.Add(model.DefaultRunTimeout + 6*time.Minute)
	h.json(http.MethodGet, "/v1/runs/"+run.ID, dev, nil, http.StatusOK, nil)
	if got := h.finalAudit(run.ID); got.Status != model.StatusTimedOut || got.Decision != decisionAllowed ||
		got.Source.Revision != "abc123" || got.Issuer != "dev" {
		t.Errorf("timed out: %+v", got)
	}
}

// With real tokens the completion record names the real issuer.
func TestCompletionAuditIssuerWithSignedTokens(t *testing.T) {
	is := authtest.New(t)
	h := newHarness(t, func(c *config.API, o *Options) {
		c.Issuers = []model.TrustedIssuer{{Issuer: is.URL, Audiences: []string{"api://specplan"}, Kind: model.IssuerEntra}}
		o.HTTPClient = is.Client()
	})
	c := is.Claims("api://specplan", "s")
	now := h.clock.Now()
	c["iat"], c["nbf"], c["exp"], c["oid"] = now.Unix(), now.Unix(), now.Add(2*time.Hour).Unix(), "dev"
	tok := is.Sign(t, c, "")
	run := h.startRun(tok, planBody(h.upload(tok, sampleFiles), "payments"))
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	h.json(http.MethodGet, "/v1/runs/"+run.ID, tok, nil, http.StatusOK, nil)
	if got := h.finalAudit(run.ID); got.Issuer != is.URL || got.Source.Revision != "abc123" {
		t.Errorf("completion record %+v", got)
	}
}

// A request refused with 401 is audited, without anything from the token, and
// unauthenticated traffic can't grow the record store without bound (defect 3).
func TestUnauthenticatedRequestsAreAuditedWithinABudget(t *testing.T) {
	is := authtest.New(t)
	other := authtest.New(t)
	h := newHarness(t, func(c *config.API, o *Options) {
		c.Issuers = []model.TrustedIssuer{{Issuer: is.URL, Audiences: []string{"api://specplan"}, Kind: model.IssuerEntra}}
		o.HTTPClient = is.Client()
		o.UntrustedAuditPerMinute = 10 // 2 per source
	})
	const marker = "PRESENTED-TOKEN-MARKER-7f3a"
	claims := is.Claims("api://specplan", marker)
	claims["oid"] = marker
	// Signed by another issuer's key but claiming the trusted issuer: the claimed
	// issuer must not end up in the record either.
	forged := other.Sign(t, claims, "")
	parts := strings.Split(forged, ".")

	resp := h.do(http.MethodGet, "/v1/whoami", forged, nil, "X-Forwarded-For", "203.0.113.1")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged token: %d", resp.StatusCode)
	}
	h.do(http.MethodPost, "/v1/runs", "garbage-"+marker, []byte(`{"operation":"plan"}`), "X-Forwarded-For", "203.0.113.2")
	h.do(http.MethodGet, "/v1/runs", "", nil, "X-Forwarded-For", "203.0.113.3")

	recs := h.auditRecords()
	if len(recs) != 3 {
		t.Fatalf("%d audit records for 3 refused requests: %+v", len(recs), recs)
	}
	for _, a := range recs {
		if a.Decision != "authentication" || a.Status != model.StatusRejected || a.Principal != "" || a.Issuer != "" || a.CallerType != "" || a.Time.IsZero() {
			t.Errorf("record %+v", a)
		}
	}
	// Nothing from the token, in any encoding, in records or logs.
	stored := fmt.Sprintf("%+v", recs) + h.logs.String()
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	for _, s := range []string{forged, parts[0], parts[1], parts[2], marker, string(payload)} {
		if strings.Contains(stored, s) {
			t.Errorf("records or logs contain token material %.40q", s)
		}
	}

	// Flood from one address: it gets its share of stored records only, and
	// another address still gets its refusals stored.
	for range 50 {
		h.do(http.MethodGet, "/v1/whoami", "nope", nil, "X-Forwarded-For", "198.51.100.66")
	}
	if n := len(h.auditRecords()); n != 5 {
		t.Errorf("one address stored %d records, want its share of 2", n-3)
	}
	h.do(http.MethodGet, "/v1/whoami", "nope", nil, "X-Forwarded-For", "198.51.100.67")
	if n := len(h.auditRecords()); n != 6 {
		t.Errorf("a second address was crowded out: %d records", n)
	}
	// Flood from many addresses: the store gets at most the per-minute budget.
	for i := range 300 {
		h.do(http.MethodGet, "/v1/whoami", "nope", nil, "X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i%250))
	}
	if n := len(h.auditRecords()); n != 10 {
		t.Errorf("a distributed flood stored %d records in one minute, want the budget of 10", n)
	}
	// Every refusal is still logged, and the next stored record reports how many
	// were not stored.
	if got := strings.Count(h.logs.String(), `"msg":"authentication failed"`); got != 354 {
		t.Errorf("%d refusals logged, want 354", got)
	}
	// 48 from the single address, logged with the next stored record; 296 from
	// the distributed flood, logged once the budget refills.
	h.clock.Add(time.Minute)
	h.do(http.MethodGet, "/v1/whoami", "nope", nil, "X-Forwarded-For", "192.0.2.251")
	for _, n := range []string{`"audit_suppressed":48`, `"audit_suppressed":296`} {
		if !strings.Contains(h.logs.String(), n) {
			t.Errorf("suppressed refusals not counted in the log: no %s", n)
		}
	}
	if n := len(h.auditRecords()); n != 11 {
		t.Errorf("budget did not refill: %d records", n)
	}
}

// A caller with a valid token but no assignment can't announce, upload, or list
// bundles, and so can't learn whether content is stored (coordinator defect).
func TestUnassignedCallerCantUseBundles(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)
	before := len(h.auditRecords())

	manifest := map[string]any{"files": []model.ManifestEntry{{Path: "main.tf", Size: int64(len(sampleFiles["main.tf"])),
		Digest: bundle.ContentDigest([]byte(sampleFiles["main.tf"]))}}}
	resp := h.do(http.MethodPost, "/v1/bundles", stranger, manifest)
	data, _ := io.ReadAll(resp.Body)
	body := string(data)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"check":"authorization"`) || strings.Contains(body, "missing") {
		t.Errorf("announce: %d %s", resp.StatusCode, body)
	}
	if p := h.problem(http.MethodPut, "/v1/bundles/"+digest+"/content", stranger, []byte("x")); p.Status != http.StatusForbidden || p.Check != "authorization" {
		t.Errorf("upload: %+v", p)
	}
	if p := h.problem(http.MethodGet, "/v1/units?bundle_digest="+digest, stranger, nil); p.Status != http.StatusForbidden {
		t.Errorf("units: %+v", p)
	}
	// Nothing was recorded for the stranger, and each refusal was audited.
	if recs, _ := h.host.Records.Query(t.Context(), "bundles", "entra%3Astranger~"); len(recs) != 0 {
		t.Errorf("stranger's bundle recorded: %d", len(recs))
	}
	audits := h.auditRecords()[before:]
	if len(audits) != 3 {
		t.Fatalf("%d audit records for 3 refusals", len(audits))
	}
	for _, a := range audits {
		if a.Principal != stranger || a.Decision != "authorization" || a.Status != model.StatusRejected || a.Issuer != "dev" {
			t.Errorf("audit %+v", a)
		}
	}
	// The body is never read for such a caller.
	tb := &trackingBody{r: strings.NewReader(`{"files":[]}`)}
	req, _ := http.NewRequest(http.MethodPost, "/v1/bundles", nil)
	req.Body = tb
	req.Header.Set("Authorization", "Bearer "+stranger)
	rec := httptest.NewRecorder()
	h.api.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || tb.read {
		t.Errorf("status %d, body read %v", rec.Code, tb.read)
	}
	// Admins see runs but are not operators: no upload either.
	if p := h.problem(http.MethodPost, "/v1/bundles", admin, manifest); p.Status != http.StatusForbidden {
		t.Errorf("admin without assignment: %+v", p)
	}
}
