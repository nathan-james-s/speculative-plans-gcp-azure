package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// trackingBody records whether anything read the request body.
type trackingBody struct {
	r    io.Reader
	read bool
}

func (b *trackingBody) Read(p []byte) (int, error) { b.read = true; return b.r.Read(p) }
func (b *trackingBody) Close() error               { return nil }

// The body is never read before the caller is authenticated and within its limits.
func TestAuthenticateBeforeReadingBody(t *testing.T) {
	h := newHarness(t, func(c *config.API, _ *Options) { c.Limits.RequestsPerMinute = 1 })
	handler := h.api.Handler()
	send := func(token string) (*trackingBody, *httptest.ResponseRecorder) {
		body := &trackingBody{r: strings.NewReader(`{"operation":"plan"}`)}
		req := httptest.NewRequest(http.MethodPost, "/v1/runs", nil)
		req.Body = body
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return body, rec
	}
	for _, tok := range []string{"", "Bearer ", "Basic abc", "Bearer nope:x"} {
		if body, rec := send(tok); body.read || rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, body read %v", tok, rec.Code, body.read)
		}
	}
	if _, rec := send("Bearer " + dev); rec.Code == http.StatusUnauthorized {
		t.Fatal("valid token refused")
	}
	// The per-principal limit (1 a minute) is spent: refused without reading.
	if body, rec := send("Bearer " + dev); body.read || rec.Code != http.StatusTooManyRequests {
		t.Errorf("rate limited: status %d, body read %v", rec.Code, body.read)
	}
	// Two Authorization headers are refused.
	req := httptest.NewRequest(http.MethodGet, "/v1/whoami", nil)
	req.Header.Add("Authorization", "Bearer "+dev)
	req.Header.Add("Authorization", "Bearer "+admin)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("repeated Authorization: %d", rec.Code)
	}
}

func TestBodyCaps(t *testing.T) {
	h := newHarness(t)
	big := bytes.Repeat([]byte(" "), smallBody+1)
	// Declared too large: refused up front.
	if p := h.problem(http.MethodPost, "/v1/runs", dev, big); p.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("declared size: %+v", p)
	}
	// Streamed without a length: refused while reading.
	if p := h.problem(http.MethodPost, "/v1/workspaces:resolve", dev, io.MultiReader(bytes.NewReader(big))); p.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("streamed body: %+v", p)
	}
	// The manifest route takes more than the small cap.
	if p := h.problem(http.MethodPost, "/v1/bundles", dev, append([]byte(`{"files":[]}`), big...)); p.Status == http.StatusRequestEntityTooLarge {
		t.Errorf("manifest route capped at the small limit")
	}
}

func TestPreAuthenticationLimitPerAddress(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.PreAuthPerMinute = 40 }) // burst 10
	refused := 0
	for range 20 {
		// The client-supplied first entry changes every time; the address the
		// front end appended does not, so spoofing doesn't reset the limit.
		resp := h.do(http.MethodGet, "/v1/whoami", "", nil, "X-Forwarded-For", "10.0.0."+string(rune('a'+refused))+", 203.0.113.9")
		if resp.StatusCode == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("unauthenticated flood was never limited")
	}
	if resp := h.do(http.MethodGet, "/v1/whoami", dev, nil, "X-Forwarded-For", "198.51.100.7"); resp.StatusCode != http.StatusOK {
		t.Errorf("another address was limited: %d", resp.StatusCode)
	}
}

// Real signed tokens through the full stack, and nothing secret in the logs.
func TestSignedTokensAndNoSecretsInLogs(t *testing.T) {
	is := authtest.New(t)
	h := newHarness(t, func(c *config.API, o *Options) {
		c.Issuers = []model.TrustedIssuer{{Issuer: is.URL, Audiences: []string{"api://specplan"}, Kind: model.IssuerEntra}}
		c.AgentClientIDs = []string{"agent-client"}
		o.HTTPClient = is.Client()
	})
	claims := func(aud string) map[string]any {
		c := is.Claims(aud, "s")
		now := h.clock.Now()
		c["iat"], c["nbf"], c["exp"] = now.Unix(), now.Unix(), now.Add(time.Hour).Unix()
		return c
	}
	sign := func(oid, azp string) string {
		c := claims("api://specplan")
		c["oid"], c["azp"] = oid, azp
		return is.Sign(t, c, "")
	}
	tok := sign("DEV", "cli")
	var who struct {
		Principal  string
		CallerType string `json:"caller_type"`
	}
	h.json(http.MethodGet, "/v1/whoami", tok, nil, http.StatusOK, &who)
	if who.Principal != dev || who.CallerType != "developer" {
		t.Errorf("whoami %+v", who)
	}
	h.json(http.MethodGet, "/v1/whoami", sign("dev", "agent-client"), nil, http.StatusOK, &who)
	if who.CallerType != "local_agent" {
		t.Errorf("agent client: %+v", who)
	}
	// Development tokens are not accepted once issuers are configured.
	if p := h.problem(http.MethodGet, "/v1/whoami", dev, nil); p.Check != "authentication" {
		t.Errorf("dev token accepted with issuers configured: %+v", p)
	}
	wrongAud := claims("api://other")
	wrongAud["oid"] = "dev"
	bad := is.Sign(t, wrongAud, "")
	if p := h.problem(http.MethodGet, "/v1/whoami", bad, nil); p.Check != "authentication" || strings.Contains(p.Detail, "audience") {
		t.Errorf("wrong audience: %+v", p)
	}

	const secretMarker = "PLANTED-SECRET-VALUE-42"
	digest := h.upload(tok, map[string]string{"main.tf": "locals { x = \"" + secretMarker + "\" }\n"})
	h.startRun(tok, planBody(digest, "payments"))

	logs := h.logs.String()
	for _, secret := range []string{tok, strings.Split(tok, ".")[2], bad, strings.Split(bad, ".")[2], secretMarker} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs contain %.30s...", secret)
		}
	}
	if !strings.Contains(logs, `"msg":"authentication failed"`) {
		t.Error("authentication failures are not logged")
	}
}

// SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN=false reaches the verifier: a real gcloud token
// is refused through the full stack, a token for the API's audience is not.
func TestGcloudSignInCanBeTurnedOff(t *testing.T) {
	is := authtest.New(t)
	for _, refuse := range []bool{false, true} {
		h := newHarness(t, func(c *config.API, o *Options) {
			c.Issuers = []model.TrustedIssuer{{Issuer: is.URL, Audiences: []string{auth.GcloudClientID, "https://api.example"}, Kind: model.IssuerGoogle}}
			c.RefuseGcloudSignIn = refuse
			o.HTTPClient = is.Client()
		})
		sign := func(aud string) string {
			c := is.Claims(aud, "s")
			now := h.clock.Now()
			c["iat"], c["nbf"], c["exp"] = now.Unix(), now.Unix(), now.Add(time.Hour).Unix()
			c["email"], c["email_verified"], c["azp"] = "sa@example.com", true, aud
			return is.Sign(t, c, "")
		}
		resp := h.do(http.MethodGet, "/v1/whoami", sign(auth.GcloudClientID), nil)
		if want := map[bool]int{false: http.StatusOK, true: http.StatusUnauthorized}[refuse]; resp.StatusCode != want {
			t.Errorf("refuse=%v: gcloud token answered %d, want %d", refuse, resp.StatusCode, want)
		}
		if resp := h.do(http.MethodGet, "/v1/whoami", sign("https://api.example"), nil); resp.StatusCode != http.StatusOK {
			t.Errorf("refuse=%v: API-audience token answered %d", refuse, resp.StatusCode)
		}
		if refuse && !strings.Contains(h.logs.String(), "gcloud sign-in is turned off") {
			t.Error("no warning that gcloud is the only developer sign-in configured")
		}
	}
}

func TestDevTokensOnlyOnMemoryHost(t *testing.T) {
	cfg := config.API{Common: config.Common{Host: config.HostAzure}}
	h := newHarness(t)
	if _, err := NewServer(cfg, h.host, h.api.log, Options{}); err != nil {
		t.Fatal(err)
	}
	s, _ := NewServer(cfg, h.host, h.api.log, Options{})
	if _, ok := s.verifier.(devVerifier); ok {
		t.Fatal("development authentication enabled on a cloud host")
	}
}
