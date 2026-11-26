package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// countDecisions returns the audit records after index from, by principal and
// decision.
func countDecisions(recs []model.AuditRecord, principal, decision string) int {
	n := 0
	for _, a := range recs {
		if a.Principal == principal && a.Decision == decision && a.Status == model.StatusRejected {
			n++
		}
	}
	return n
}

// A signed-in caller refused by its rate limit is audited every time, well past
// the untrusted-request budget: one with an assignment by a record each, one
// without by a record each up to its cap and a summary that counts the rest.
func TestRateLimitRefusalsAreAudited(t *testing.T) {
	h := newHarness(t, func(c *config.API, o *Options) {
		c.Limits.RequestsPerMinute = 4 // burst 1
		o.UntrustedAuditPerMinute = 10 // a source may store 2
	})
	const refusals = 40
	for _, who := range []string{dev, stranger} {
		if resp := h.do(http.MethodGet, "/v1/whoami", who, nil); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: first request answered %d", who, resp.StatusCode)
		}
		for range refusals {
			if resp := h.do(http.MethodGet, "/v1/whoami", who, nil); resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("%s: answered %d, want 429", who, resp.StatusCode)
			}
		}
	}
	recs := h.auditRecords()
	if n := countDecisions(recs, dev, "rate_limit"); n != refusals {
		t.Errorf("assigned caller: %d of %d rate-limit refusals audited", n, refusals)
	}
	for _, a := range recs {
		if a.Principal == dev && a.Decision == "rate_limit" && (a.CallerType != model.CallerDeveloper || a.Issuer == "") {
			t.Errorf("refusal audited without who the caller was: %+v", a)
			break
		}
	}
	if n := countDecisions(recs, stranger, "rate_limit"); n != DefaultUnassignedRefusalsPerHour {
		t.Errorf("unassigned signed-in caller: %d of %d refusals stored, want the cap (%d)", n, refusals, DefaultUnassignedRefusalsPerHour)
	}
	h.clock.Add(time.Hour)
	h.api.Sweep(context.Background())
	sums := h.refusalSummaries()
	if len(sums) != 1 || sums[0].Principal != stranger || sums[0].Decision != "rate_limit" ||
		sums[0].Suppressed != refusals-DefaultUnassignedRefusalsPerHour {
		t.Errorf("summaries %+v, want one for %s counting %d", sums, stranger, refusals-DefaultUnassignedRefusalsPerHour)
	}
	// The plain reads that were allowed are not audited.
	for _, a := range recs {
		if a.Decision == decisionAllowed {
			t.Errorf("a plain read was audited: %+v", a)
		}
	}
}

// The per-address limit, before authentication, is audited within the budget
// and records nothing from the request.
func TestPreAuthRefusalsAreAuditedWithinTheBudget(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) {
		o.PreAuthPerMinute = 40 // burst 10
		o.UntrustedAuditPerMinute = 10
	})
	refused := 0
	for range 60 {
		if h.do(http.MethodGet, "/v1/whoami", dev, nil).StatusCode == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("the per-address limit never refused")
	}
	stored := 0
	for _, a := range h.auditRecords() {
		if a.Decision == "rate_limit" {
			stored++
			if a.Principal != "" || a.Issuer != "" {
				t.Errorf("an unauthenticated refusal recorded caller details: %+v", a)
			}
		}
	}
	if stored == 0 || stored > 2 {
		t.Errorf("%d of %d refusals stored, want 1-2 (one source's budget share)", stored, refused)
	}
	// Every unauthenticated refusal is countable in aggregate from the logs.
	for range 3 {
		h.do(http.MethodGet, "/v1/whoami", "", nil, "X-Forwarded-For", "203.0.113.9")
	}
	if n := strings.Count(h.logs.String(), `"refused_unauthenticated":true`); n != refused+3 {
		t.Errorf("%d refusals counted in the logs, want %d", n, refused+3)
	}
}

// A bad caller-type declaration is refused with 400 and audited, for every
// signed-in caller.
func TestBadCallerTypeHeaderIsAudited(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.UntrustedAuditPerMinute = 10 })
	for range 5 {
		for _, who := range []string{dev, stranger} {
			if resp := h.do(http.MethodGet, "/v1/whoami", who, nil, "Specplan-Caller-Type", "admin"); resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s: %d", who, resp.StatusCode)
			}
		}
	}
	recs := h.auditRecords()
	if n := countDecisions(recs, dev, "bundle_validation"); n != 5 {
		t.Errorf("assigned caller: %d of 5 refusals audited", n)
	}
	if n := countDecisions(recs, stranger, "bundle_validation"); n != 5 {
		t.Errorf("unassigned caller: %d of 5 refusals audited", n)
	}
}

// A run request naming only workspaces the caller is not assigned to still has
// a record, even with the untrusted budget spent; the extra workspaces beyond the
// first stay within the budget.
func TestRequestOfOnlyUnassignedWorkspacesHasARecord(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.UntrustedAuditPerMinute = 5 }) // 1 per principal
	digest := h.upload(dev, sampleFiles)
	body := map[string]any{"operation": "plan", "bundle_digest": digest, "targets": []map[string]string{
		{"unit": "a", "workspace": "not-mine-1"}, {"unit": "b", "workspace": "not-mine-2"}, {"unit": "c", "workspace": "not-mine-3"}}}
	const requests = 6
	for range requests {
		if p := h.problem(http.MethodPost, "/v1/runs", dev, body); p.Check != "authorization" {
			t.Fatalf("problem %+v", p)
		}
	}
	n := countDecisions(h.auditRecords(), dev, "authorization")
	if n < requests || n > requests+1 {
		t.Errorf("%d records for %d requests, want one per request plus at most the budget share of 1", n, requests)
	}
}

// Accepted bundle announcements and uploads change what is stored and are
// audited; a refused announcement is audited as a refusal.
func TestBundleChangesAreAudited(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles) // announce, then upload the missing content
	n := 0
	for _, a := range h.allAuditRecords() {
		if a.Principal == dev && a.BundleDigest == digest && a.Decision == decisionAllowed && a.Source.Revision == "abc123" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d audit records for an announcement and an upload, want 2", n)
	}
	if p := h.problem(http.MethodPost, "/v1/bundles", dev, map[string]any{"files": []any{}}); p.Status != http.StatusUnprocessableEntity {
		t.Fatalf("problem %+v", p)
	}
	if countDecisions(h.auditRecords(), dev, "bundle_validation") != 1 {
		t.Error("the refused announcement was not audited")
	}
	// Plain reads stay unaudited.
	before := len(h.allAuditRecords())
	h.json(http.MethodGet, "/v1/whoami", dev, nil, http.StatusOK, nil)
	h.json(http.MethodGet, "/v1/runs", dev, nil, http.StatusOK, nil)
	h.json(http.MethodPost, "/v1/workspaces:resolve", dev, map[string]any{"locations": []any{
		map[string]string{"backend": "gcs", "bucket": "nowhere", "key": "x"}}}, http.StatusOK, nil)
	if after := len(h.allAuditRecords()); after != before {
		t.Errorf("plain reads wrote %d audit records", after-before)
	}
}

// Oversized bodies are audited whether the length is declared up front or found
// while the handler reads, and a refusal the handler audits itself is not audited
// twice.
func TestOversizedRequestsAreAuditedOnce(t *testing.T) {
	h := newHarness(t)
	before := len(h.auditRecords())

	big := bytes.Repeat([]byte("x"), smallBody+1)
	if resp := h.do(http.MethodPost, "/v1/workspaces:resolve", dev, big); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared length: %d", resp.StatusCode)
	}
	// No Content-Length: the body is cut off while the handler reads it.
	streamed := io.MultiReader(strings.NewReader(`{"locations":"` + strings.Repeat("y", smallBody) + `"}`))
	if resp := h.do(http.MethodPost, "/v1/workspaces:resolve", dev, streamed); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("streamed body: %d", resp.StatusCode)
	}
	// POST /v1/runs audits its own body failure.
	runBody := io.MultiReader(strings.NewReader(`{"operation":"plan","scope":"` + strings.Repeat("a", smallBody) + `"}`))
	if resp := h.do(http.MethodPost, "/v1/runs", dev, runBody); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("run request: %d", resp.StatusCode)
	}
	recs := h.auditRecords()[before:]
	if n := countDecisions(recs, dev, "bundle_validation"); n != 3 || len(recs) != 3 {
		t.Errorf("%d bundle_validation refusals in %d records, want 3 and 3: %+v", n, len(recs), recs)
	}
}

// A quota refusal (429) is audited by the run handler, once.
func TestQuotaRefusalIsAuditedOnce(t *testing.T) {
	h := newHarness(t)
	h.startRun(service, h.withCode(service, map[string]any{"operation": "drift_refresh"}))
	before := len(h.auditRecords())
	if p := h.problem(http.MethodPost, "/v1/runs", service, h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": "other"})); p.Check != "quota" {
		t.Fatalf("problem %+v", p)
	}
	recs := h.auditRecords()[before:]
	if len(recs) != 1 || recs[0].Decision != "quota" {
		t.Errorf("quota refusal audited as %+v", recs)
	}
}
