package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// An operation that takes no body answers an oversized one with 400, the status
// the contract lists for it, not 413, which it lists only where a body is
// expected; a small body is ignored as before. Operations that take a body keep
// 413. Either refusal is audited.
func TestBodyOnABodylessOperation(t *testing.T) {
	h := newHarness(t)
	big := bytes.Repeat([]byte(" "), smallBody+1)
	for _, path := range []string{"/v1/whoami", "/v1/runs", "/v1/runs/nope", "/v1/runs/nope/events", "/v1/runs/nope/result", "/v1/units"} {
		p := h.problem(http.MethodGet, path, dev, big)
		if p.Status != http.StatusBadRequest || p.Check != "bundle_validation" || !strings.Contains(p.Detail, "takes no request body") {
			t.Errorf("GET %s with an oversized body: %+v", path, p)
		}
	}
	if n := countDecisions(h.auditRecords(), dev, "bundle_validation"); n != 6 {
		t.Errorf("%d audit records for 6 refused bodies", n)
	}
	h.json(http.MethodGet, "/v1/whoami", dev, []byte("{}"), http.StatusOK, nil)
	// Without a length nothing reads it, so there is nothing to answer.
	h.json(http.MethodGet, "/v1/whoami", dev, io.MultiReader(bytes.NewReader(big)), http.StatusOK, nil)
	if p := h.problem(http.MethodPost, "/v1/runs", dev, big); p.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("POST /v1/runs with an oversized body: %+v", p)
	}
}

// What the MCP transport refuses on its own (a Content-Type that is not JSON,
// an Accept without both media types, an unknown protocol version, a header
// POST does not take, a message that is not JSON-RPC, a method the newest
// protocol answers with a JSON-RPC 404) comes back as a problem document with
// a status the contract lists for /mcp, and is audited as a refusal. The
// transport's own message is kept as the detail.
func TestRemoteMCPTransportErrorsAreProblems(t *testing.T) {
	h := newHarness(t)
	const both = "application/json, text/event-stream"
	cases := []struct {
		name   string
		body   []byte
		hdr    []string
		detail string
	}{
		{"form content type", listCall(), []string{"Content-Type", "application/x-www-form-urlencoded", "Accept", both}, "Content-Type"},
		{"no content type", listCall(), []string{"Accept", both}, "Content-Type"},
		{"accept without the stream type", listCall(), []string{"Content-Type", "application/json", "Accept", "application/json"}, "Accept"},
		{"accept html", listCall(), []string{"Content-Type", "application/json", "Accept", "text/html"}, "Accept"},
		{"no accept", listCall(), []string{"Content-Type", "application/json"}, "Accept"},
		{"unknown protocol version", listCall(), []string{"Content-Type", "application/json", "Accept", both, "Mcp-Protocol-Version", "1999-01-01"}, "protocol version"},
		{"Last-Event-ID", listCall(), []string{"Content-Type", "application/json", "Accept", both, "Last-Event-ID", "1"}, "Last-Event-ID"},
		{"not JSON-RPC", []byte(`{"hello":`), []string{"Content-Type", "application/json", "Accept", both}, ""},
		{"unknown method, newest protocol", []byte(`{"jsonrpc":"2.0","id":7,"method":"no/such","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`),
			[]string{"Content-Type", "application/json", "Accept", both, "Mcp-Protocol-Version", "2026-07-28"}, ""},
	}
	for _, tc := range cases {
		before := countDecisions(h.auditRecords(), dev, "bundle_validation")
		resp := h.do(http.MethodPost, "/mcp", dev, tc.body, tc.hdr...)
		data, _ := io.ReadAll(resp.Body)
		var p struct {
			Title, Detail, Check string
			Status               int
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" || json.Unmarshal(data, &p) != nil {
			t.Errorf("%s: %d %q: %s", tc.name, resp.StatusCode, ct, data)
			continue
		}
		if resp.StatusCode != http.StatusBadRequest || p.Status != http.StatusBadRequest || p.Check != "bundle_validation" {
			t.Errorf("%s: %d %+v", tc.name, resp.StatusCode, p)
		}
		if !strings.Contains(p.Detail, tc.detail) || !strings.HasPrefix(p.Detail, "The MCP endpoint did not accept the request: ") || strings.HasSuffix(p.Detail, ": ") {
			t.Errorf("%s: detail %q does not say what the transport refused (%q)", tc.name, p.Detail, tc.detail)
		}
		if resp.Header.Get("Allow") != "" || resp.Header.Get("X-Content-Type-Options") != "" {
			t.Errorf("%s: the transport's own headers were left on the problem: %v", tc.name, resp.Header)
		}
		if n := countDecisions(h.auditRecords(), dev, "bundle_validation") - before; n != 1 {
			t.Errorf("%s: %d audit records for one refusal", tc.name, n)
		}
	}
	// What the transport answers below 400 is untouched: a notification is
	// accepted with 202 and no body, a call with 200 and JSON.
	resp := h.rawMCP(dev, bytes.NewReader([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)))
	if data, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusAccepted || len(data) != 0 {
		t.Errorf("notification: %d %s", resp.StatusCode, data)
	}
	resp = h.rawMCP(dev, bytes.NewReader(listCall()))
	if data, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"tools"`) ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("tools/list: %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), data)
	}
}

// A long message from the transport is cut, not passed on whole.
func TestMCPTransportProblemBoundsTheDetail(t *testing.T) {
	h := newHarness(t)
	rec := &mcpErrorWriter{ResponseWriter: discardWriter{http.Header{}}}
	rec.WriteHeader(http.StatusConflict)
	_, _ = rec.Write(bytes.Repeat([]byte("x"), 1<<20))
	req, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	p := h.api.mcpTransportProblem(req, rec)
	if p.Status != http.StatusBadRequest || len(p.Detail) > mcpErrorDetail+100 {
		t.Errorf("status %d, detail of %d bytes", p.Status, len(p.Detail))
	}
	for status, want := range map[int]int{
		http.StatusForbidden: http.StatusForbidden, http.StatusRequestEntityTooLarge: http.StatusRequestEntityTooLarge,
		http.StatusInternalServerError: http.StatusInternalServerError, http.StatusBadGateway: http.StatusInternalServerError,
		http.StatusNotFound: http.StatusBadRequest, http.StatusMethodNotAllowed: http.StatusBadRequest,
		http.StatusUnsupportedMediaType: http.StatusBadRequest, http.StatusNotAcceptable: http.StatusBadRequest,
	} {
		w := &mcpErrorWriter{ResponseWriter: discardWriter{http.Header{}}}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("database password is hunter2"))
		p := h.api.mcpTransportProblem(req, w)
		if p.Status != want {
			t.Errorf("transport status %d became %d, want %d", status, p.Status, want)
		}
		if want == http.StatusInternalServerError && (p.Check != "internal" || strings.Contains(p.Detail, "hunter2")) {
			t.Errorf("transport status %d: %+v", status, p)
		}
	}
}

type discardWriter struct{ h http.Header }

func (d discardWriter) Header() http.Header         { return d.h }
func (d discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (d discardWriter) WriteHeader(int)             {}

// A failed authentication is logged with a fixed word for the reason. The
// validation library's own message quotes what it read from the refused token
// (the expiry, the not-before time), and a mapping error could name a claim;
// none of that reaches the log, and neither does the token.
func TestAuthenticationFailureLogsAClassifiedReason(t *testing.T) {
	is := authtest.New(t)
	h := newHarness(t, func(c *config.API, o *Options) {
		c.Issuers = []model.TrustedIssuer{{Issuer: is.URL, Audiences: []string{"api://specplan"}, Kind: model.IssuerEntra}}
		o.HTTPClient = is.Client()
	})
	now := h.clock.Now()
	claims := func() map[string]any {
		c := is.Claims("api://specplan", "s")
		c["iat"], c["nbf"], c["exp"] = now.Unix(), now.Unix(), now.Add(time.Hour).Unix()
		c["oid"] = "dev"
		return c
	}
	// Times a log line would show if the library's message were logged.
	expiry, notBefore := now.Add(-37*time.Hour), now.Add(41*time.Hour)
	expired := claims()
	expired["exp"] = expiry.Unix()
	early := claims()
	early["nbf"] = notBefore.Unix()
	wrongAud := claims()
	wrongAud["aud"] = "api://PLANTED-AUDIENCE"
	noOID := claims()
	delete(noOID, "oid")

	lastReason := func() string {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(h.logs.String()), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			var l struct{ Msg, Reason string }
			if json.Unmarshal([]byte(lines[i]), &l) == nil && l.Msg == "authentication failed" {
				return l.Reason
			}
		}
		t.Fatal("no authentication failure was logged")
		return ""
	}
	for _, tc := range []struct {
		name, want string
		hdr        []string
	}{
		{"expired", auth.ReasonExpired, []string{"Authorization", "Bearer " + is.Sign(t, expired, "")}},
		{"not yet valid", auth.ReasonVerification, []string{"Authorization", "Bearer " + is.Sign(t, early, "")}},
		{"wrong audience", auth.ReasonAudience, []string{"Authorization", "Bearer " + is.Sign(t, wrongAud, "")}},
		{"no principal claim", auth.ReasonPrincipalClaims, []string{"Authorization", "Bearer " + is.Sign(t, noOID, "")}},
		{"development token", auth.ReasonMalformed, []string{"Authorization", "Bearer " + dev}},
		{"no header", "missing_or_repeated_authorization_header", nil},
		{"basic", "not_a_bearer_token", []string{"Authorization", "Basic UExBTlRFRDpQTEFOVEVE"}},
	} {
		if p := h.problem(http.MethodGet, "/v1/whoami", "", nil, tc.hdr...); p.Check != "authentication" || p.Status != http.StatusUnauthorized {
			t.Errorf("%s: %+v", tc.name, p)
		}
		if got := lastReason(); got != tc.want {
			t.Errorf("%s: logged reason %q, want %q", tc.name, got, tc.want)
		}
	}
	logs := h.logs.String()
	for _, leak := range []string{
		"Token Expiry", "oidc:", "PLANTED", "UExBTlRFRDpQTEFOVEVE",
		expiry.UTC().Format("2006-01-02"), expiry.Local().Format("2006-01-02"),
		notBefore.UTC().Format("2006-01-02"), notBefore.Local().Format("2006-01-02"),
	} {
		if strings.Contains(logs, leak) {
			t.Errorf("the log quotes the refused token or the library's message: %q", leak)
		}
	}
}

// The pre-authentication limit is per IPv4 address and per IPv6 /64.
func TestRateKey(t *testing.T) {
	for addr, want := range map[string]string{
		"203.0.113.9":                    "203.0.113.9",
		"::ffff:203.0.113.9":             "203.0.113.9",
		"2001:db8:1:2:3:4:5:6":           "2001:db8:1:2::/64",
		"2001:db8:1:2::1":                "2001:db8:1:2::/64",
		"2001:db8:1:3::1":                "2001:db8:1:3::/64",
		"fe80::1%eth0":                   "fe80::/64",
		"::1":                            "::/64",
		"not-an-address":                 "not-an-address",
		"":                               "",
		"2001:db8:1:2:ffff:ffff:ffff:ff": "2001:db8:1:2::/64",
	} {
		if got := rateKey(addr); got != want {
			t.Errorf("rateKey(%q) = %q, want %q", addr, got, want)
		}
	}
}

// End to end: a client that changes the low 64 bits of its IPv6 address with
// every request still shares one limit, and one share of the audit budget for
// unauthenticated refusals; another /64 and an IPv4 client have their own.
func TestPreAuthLimitCoversAnIPv6Network(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) {
		o.PreAuthPerMinute = 40 // burst 10
		o.UntrustedAuditPerMinute = 30
	})
	refused := 0
	for i := range 30 {
		addr := "2001:db8:aa:bb:" + strings.Repeat(string(rune('a'+i%6)), 4) + "::" + string(rune('1'+i%9))
		if h.do(http.MethodGet, "/v1/whoami", "", nil, "X-Forwarded-For", addr).StatusCode == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused != 20 {
		t.Errorf("%d of 30 requests from one /64 were limited, want 20 (burst 10)", refused)
	}
	// 30 refusals from one network: a fifth of the audit budget (6), not 30.
	if n := len(h.auditRecords()); n != 6 {
		t.Errorf("%d audit records stored for one network's refusals, want its share of 6", n)
	}
	for _, other := range []string{"2001:db8:aa:bc::1", "198.51.100.7"} {
		if resp := h.do(http.MethodGet, "/v1/whoami", dev, nil, "X-Forwarded-For", other); resp.StatusCode != http.StatusOK {
			t.Errorf("%s was limited with its neighbour: %d", other, resp.StatusCode)
		}
	}
}

// The two routes the server mounts outside the contract, and who may use them.
//
// GET /healthz is the host's liveness probe: no token, no body read, nothing
// about the deployment in the answer, and only the per-address limit applies.
// POST /internal/sweep is the host's scheduled trigger: behind the same
// middleware as the contract's routes (token, limits, body cap), and then only
// for admins and the configured sweep principals. Every refusal is a problem
// document. Anything else outside the contract is not mounted.
func TestRoutesOutsideTheContract(t *testing.T) {
	const sweeper = "google:sweeper@example.com"
	h := newHarness(t, func(c *config.API, o *Options) {
		c.SweepPrincipals = []string{sweeper}
		o.PreAuthPerMinute = 600 // burst 150
	})

	resp := h.do(http.MethodGet, "/healthz", "", nil)
	if data, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || strings.TrimSpace(string(data)) != `{"status":"ok"}` {
		t.Errorf("healthz: %d %s", resp.StatusCode, data)
	}
	// A token, good or bad, changes nothing, and nothing is audited or stored.
	for _, tok := range []string{dev, "garbage"} {
		if resp := h.do(http.MethodGet, "/healthz", tok, nil); resp.StatusCode != http.StatusOK {
			t.Errorf("healthz with token %q: %d", tok, resp.StatusCode)
		}
	}
	if resp := h.do(http.MethodPost, "/healthz", "", []byte("{}")); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz: %d", resp.StatusCode)
	}
	if n := len(h.allAuditRecords()); n != 0 {
		t.Errorf("%d audit records after health checks", n)
	}

	for _, tc := range []struct {
		name, token string
		status      int
		check       string
	}{
		{"no token", "", http.StatusUnauthorized, "authentication"},
		{"bad token", "garbage", http.StatusUnauthorized, "authentication"},
		{"assigned developer", dev, http.StatusForbidden, "authorization"},
		{"cloud agent", agent, http.StatusForbidden, "authorization"},
		{"service caller", service, http.StatusForbidden, "authorization"},
		{"unassigned caller", stranger, http.StatusForbidden, "authorization"},
	} {
		if p := h.problem(http.MethodPost, "/internal/sweep", tc.token, nil); p.Status != tc.status || string(p.Check) != tc.check {
			t.Errorf("sweep, %s: %+v", tc.name, p)
		}
	}
	for _, tok := range []string{sweeper, admin} {
		h.json(http.MethodPost, "/internal/sweep", tok, nil, http.StatusOK, nil)
	}
	// The middleware's refusals apply to it as to a contract route.
	if p := h.problem(http.MethodPost, "/internal/sweep", sweeper, bytes.Repeat([]byte(" "), smallBody+1)); p.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("sweep with an oversized body: %+v", p)
	}
	if p := h.problem(http.MethodPost, "/internal/sweep", sweeper, nil, auth.CallerTypeHeader, "admin"); p.Status != http.StatusBadRequest {
		t.Errorf("sweep with a bad caller-type header: %+v", p)
	}
	if p := h.problem(http.MethodGet, "/internal/sweep", "", nil); p.Status != http.StatusUnauthorized {
		t.Errorf("GET /internal/sweep without a token: %+v", p)
	}
	if resp := h.do(http.MethodGet, "/internal/sweep", sweeper, nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /internal/sweep: %d", resp.StatusCode)
	}

	// Nothing else is mounted outside the contract: not without a token (401
	// before the router is reached), and not with one.
	for _, path := range []string{"/", "/internal", "/internal/", "/internal/prune", "/internal/sweep/x", "/healthz/x", "/metrics", "/debug/pprof/", "/v1", "/v2/whoami"} {
		if p := h.problem(http.MethodGet, path, "", nil); p.Status != http.StatusUnauthorized {
			t.Errorf("GET %s without a token: %+v", path, p)
		}
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if resp := h.do(method, path, admin, nil); resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s as an admin: %d, want 404", method, path, resp.StatusCode)
			}
		}
	}

	// The per-address limit covers /healthz too, with a problem document.
	limited := false
	for range 400 {
		resp := h.do(http.MethodGet, "/healthz", "", nil)
		if resp.StatusCode == http.StatusTooManyRequests {
			limited = resp.Header.Get("Content-Type") == "application/problem+json"
			break
		}
	}
	if !limited {
		t.Error("/healthz is outside the per-address limit, or its refusal is not a problem document")
	}
}
