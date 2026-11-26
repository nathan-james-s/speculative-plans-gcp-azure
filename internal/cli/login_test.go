package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run the sign-in flows against fake identity providers on
// httptest servers. No real Entra or Google endpoint and no real gcloud is used.

// fakeClock is a settable clock whose sleep advances time instead of waiting.
type fakeClock struct {
	mu     sync.Mutex
	t      time.Time
	sleeps []time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return ctx.Err()
}

// fakeJWT builds an unsigned JWT-shaped token with an exp claim.
func fakeJWT(exp time.Time, id string) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(map[string]any{"exp": exp.Unix(), "jti": id})
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc(payload) + ".c2ln"
}

type issuedCode struct{ challenge, method, redirect, clientID string }

// fakeIssuer is an OAuth 2.0 authorization server: authorization code with PKCE,
// device code, and refresh with rotation. It checks what a real one checks.
type fakeIssuer struct {
	t   *testing.T
	srv *httptest.Server
	now func() time.Time

	mu             sync.Mutex
	codes          map[string]issuedCode
	refreshTokens  map[string]bool
	seq            int
	tokenCalls     []url.Values
	deviceCalls    int
	deviceScript   []string // poll answers in order; "" issues tokens
	deviceExpires  int
	deviceInterval int
	revoked        bool // refresh answers invalid_grant
}

func newFakeIssuer(t *testing.T, now func() time.Time) *fakeIssuer {
	f := &fakeIssuer{t: t, now: now, codes: map[string]issuedCode{}, refreshTokens: map[string]bool{}, deviceExpires: 900, deviceInterval: 5}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

// authorize is the user consenting in the browser: it issues a code bound to the
// request's PKCE challenge and redirect URI.
func (f *fakeIssuer) authorize(q url.Values) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	code := fmt.Sprintf("code-%d", len(f.codes)+100)
	f.codes[code] = issuedCode{q.Get("code_challenge"), q.Get("code_challenge_method"), q.Get("redirect_uri"), q.Get("client_id")}
	return code
}

func (f *fakeIssuer) calls() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.tokenCalls...)
}

func (f *fakeIssuer) fail(w http.ResponseWriter, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}

func (f *fakeIssuer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.Method != http.MethodPost {
		f.fail(w, "invalid_request", "bad request")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/devicecode") {
		f.deviceCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code": "device-secret-code", "user_code": "WDJB-MJHT", "verification_uri": "https://microsoft.com/devicelogin",
			"expires_in": f.deviceExpires, "interval": f.deviceInterval,
		})
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/token") {
		http.NotFound(w, r)
		return
	}
	form := r.PostForm
	f.tokenCalls = append(f.tokenCalls, form)
	switch form.Get("grant_type") {
	case "authorization_code":
		ic, ok := f.codes[form.Get("code")]
		delete(f.codes, form.Get("code")) // single use
		switch {
		case !ok:
			f.fail(w, "invalid_grant", "unknown or used code")
		case ic.method != "S256" || pkceChallenge(form.Get("code_verifier")) != ic.challenge:
			f.fail(w, "invalid_grant", "PKCE verification failed")
		case ic.redirect != form.Get("redirect_uri") || ic.clientID != form.Get("client_id"):
			f.fail(w, "invalid_grant", "redirect_uri or client_id mismatch")
		default:
			f.issue(w, form.Get("client_id"))
		}
	case "urn:ietf:params:oauth:grant-type:device_code":
		if form.Get("device_code") != "device-secret-code" {
			f.fail(w, "invalid_grant", "unknown device code")
			return
		}
		if len(f.deviceScript) == 0 {
			f.fail(w, "authorization_pending", "")
			return
		}
		next := f.deviceScript[0]
		f.deviceScript = f.deviceScript[1:]
		if next != "" {
			f.fail(w, next, "AADSTS: "+next)
			return
		}
		f.issue(w, form.Get("client_id"))
	case "refresh_token":
		if f.revoked || !f.refreshTokens[form.Get("refresh_token")] {
			f.fail(w, "invalid_grant", "AADSTS700082: The refresh token has expired.")
			return
		}
		delete(f.refreshTokens, form.Get("refresh_token")) // rotation: each is single use
		f.issue(w, form.Get("client_id"))
	default:
		f.fail(w, "unsupported_grant_type", form.Get("grant_type"))
	}
}

func (f *fakeIssuer) issue(w http.ResponseWriter, clientID string) {
	f.seq++
	refresh := fmt.Sprintf("refresh-%s-%d", clientID, f.seq)
	f.refreshTokens[refresh] = true
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"token_type":    "Bearer",
		"access_token":  fmt.Sprintf("access-%s-%d", clientID, f.seq),
		"refresh_token": refresh,
		"id_token":      fakeJWT(f.now().Add(time.Hour), fmt.Sprintf("id-%s-%d", clientID, f.seq)),
		"expires_in":    3600,
	})
}

// fakeBrowser stands in for the user's browser: it records the authorization
// URL, consents at the issuer, and follows the redirect to the loopback listener.
type fakeBrowser struct {
	iss  *fakeIssuer
	mode string // "": consent; "wrong-state": a forged redirect; "deny": the user declines

	mu            sync.Mutex
	authURL       *url.URL
	status        int
	nonLoopback   string
	nonLoopbackOK bool
}

func (b *fakeBrowser) open(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	q := u.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.authURL = u
	b.mu.Unlock()
	b.probeNonLoopback(redirect.Port())

	v := url.Values{}
	switch b.mode {
	case "wrong-state":
		v.Set("code", b.iss.authorize(q))
		v.Set("state", "forged-"+q.Get("state")[:8])
	case "deny":
		v.Set("error", "access_denied")
		v.Set("error_description", "AADSTS65004: User declined to consent.\nTrace ID: x")
		v.Set("state", q.Get("state"))
	default:
		v.Set("code", b.iss.authorize(q))
		v.Set("state", q.Get("state"))
	}
	// A browser resolves localhost; the test dials the address the listener uses.
	resp, err := http.Get("http://127.0.0.1:" + redirect.Port() + "/?" + v.Encode())
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	b.mu.Lock()
	b.status = resp.StatusCode
	b.mu.Unlock()
	return nil
}

// probeNonLoopback tries to reach the listener through a non-loopback address of
// this machine. It must fail: the listener binds 127.0.0.1 only.
func (b *fakeBrowser) probeNonLoopback(port string) {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() || ipn.IP.To4() == nil {
			continue
		}
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(ipn.IP.String(), port), 300*time.Millisecond)
		b.mu.Lock()
		b.nonLoopback = ipn.IP.String()
		b.nonLoopbackOK = err == nil
		b.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
		return
	}
}

// loginEnv is a CLI with a config directory, a fake Plan API, a fake issuer, a
// fake browser, and a fake clock.
type loginEnv struct {
	t       *testing.T
	api     *fakeAPI
	apiURL  string
	iss     *fakeIssuer
	browser *fakeBrowser
	clock   *fakeClock
	dir     string
	gcloud  *fakeGcloud
}

func newLoginEnv(t *testing.T) *loginEnv {
	api, srv := newFakeAPI(t)
	clock := &fakeClock{t: time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)}
	iss := newFakeIssuer(t, clock.now)
	return &loginEnv{t: t, api: api, apiURL: srv.URL, iss: iss, browser: &fakeBrowser{iss: iss}, clock: clock,
		dir: t.TempDir(), gcloud: &fakeGcloud{clock: clock}}
}

// app is a fresh CLI process sharing the config directory.
func (e *loginEnv) app() *testApp {
	ta := newTestApp(e.t, "")
	delete(ta.env, "IAC_TOKEN")
	delete(ta.env, "IAC_API_URL")
	ta.env["IAC_CONFIG"] = filepath.Join(e.dir, "iac", "config.toml")
	ta.Endpoints = IdentityEndpoints{
		EntraAuthority: e.iss.srv.URL,
		GoogleAuthURL:  e.iss.srv.URL + "/google/auth",
		GoogleTokenURL: e.iss.srv.URL + "/google/token",
	}
	ta.OpenBrowser = e.browser.open
	ta.RunCommand = e.gcloud.run
	ta.now, ta.sleep = e.clock.now, e.clock.sleep
	return ta
}

func (e *loginEnv) loginConfig(lc map[string]any) string {
	e.t.Helper()
	if _, ok := lc["api_url"]; !ok {
		lc["api_url"] = e.apiURL
	}
	data, _ := json.Marshal(lc)
	p := filepath.Join(e.dir, "login.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *loginEnv) cachePath() string  { return filepath.Join(e.dir, "iac", "tokens.json") }
func (e *loginEnv) configPath() string { return filepath.Join(e.dir, "iac", "config.toml") }

func azureLoginConfig(device bool) map[string]any {
	return map[string]any{
		"host": "azure", "tenant_id": "contoso.onmicrosoft.com", "client_id": "cli-app", "agent_client_id": "agent-app",
		"scope": "api://planapi/access_as_user", "device_code_login": device,
	}
}

// noSecrets fails if any issued credential appears in the CLI's output.
func noSecrets(t *testing.T, ta *testApp) {
	t.Helper()
	for _, s := range []string{ta.out.String(), ta.err.String()} {
		for _, bad := range []string{"access-", "refresh-", "device-secret-code", "code-1", "eyJ"} {
			if strings.Contains(s, bad) {
				t.Errorf("output contains a credential (%q):\n%s", bad, s)
			}
		}
	}
}

func fileMode(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestEntraBrowserLogin(t *testing.T) {
	e := newLoginEnv(t)
	e.api.token = "access-cli-app-1"
	e.api.whoami = whoamiWith("payments")
	ta := e.app()
	if code := ta.run("login", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitNoChanges {
		t.Fatalf("login: exit %d\n%s", code, ta.err.String())
	}

	// The authorization request: this client, PKCE S256, a real state, the
	// registered loopback redirect, and offline access for a refresh token.
	q := e.browser.authURL.Query()
	redirect, _ := url.Parse(q.Get("redirect_uri"))
	switch {
	case e.browser.authURL.Path != "/contoso.onmicrosoft.com/oauth2/v2.0/authorize":
		t.Errorf("authorize path %s", e.browser.authURL.Path)
	case q.Get("client_id") != "cli-app" || q.Get("response_type") != "code":
		t.Errorf("client or response type: %v", q)
	case q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43:
		t.Errorf("PKCE: %v", q)
	case len(q.Get("state")) < 43:
		t.Errorf("state %q is too short to be unguessable", q.Get("state"))
	case redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.Port() == "":
		t.Errorf("redirect_uri %s", redirect)
	case q.Get("scope") != "api://planapi/access_as_user offline_access":
		t.Errorf("scope %q", q.Get("scope"))
	}
	if e.browser.status != http.StatusOK {
		t.Errorf("the browser got HTTP %d", e.browser.status)
	}
	if e.browser.nonLoopback == "" {
		t.Log("no non-loopback IPv4 address on this machine; the listener's bind address was not probed")
	} else if e.browser.nonLoopbackOK {
		t.Errorf("the sign-in listener answered on %s; it must bind 127.0.0.1 only", e.browser.nonLoopback)
	} else {
		t.Logf("the sign-in listener refused a connection on %s", e.browser.nonLoopback)
	}
	// The code was exchanged once with the verifier (the issuer checked it).
	calls := e.iss.calls()
	if len(calls) != 1 || calls[0].Get("grant_type") != "authorization_code" || calls[0].Get("code_verifier") == "" {
		t.Fatalf("token calls %v", calls)
	}
	if !strings.Contains(ta.out.String(), "signed in to "+e.apiURL+" as dev@example.com (developer)") {
		t.Errorf("stdout:\n%s", ta.out.String())
	}
	noSecrets(t, ta)

	// The config and the cache are private to the user.
	if m := fileMode(t, e.cachePath()); runtime.GOOS != "windows" && m != 0o600 {
		t.Errorf("token cache mode %04o, want 0600", m)
	}
	if m := fileMode(t, e.configPath()); runtime.GOOS != "windows" && m != 0o600 {
		t.Errorf("config mode %04o, want 0600", m)
	}
	if m := fileMode(t, filepath.Dir(e.cachePath())); runtime.GOOS != "windows" && m != 0o700 {
		t.Errorf("config dir mode %04o, want 0700", m)
	}
	cfg, err := loadConfigFile(e.configPath())
	if err != nil || cfg.Host != "azure" || cfg.TenantID != "contoso.onmicrosoft.com" || cfg.ClientID != "cli-app" ||
		cfg.AgentClientID != "agent-app" || cfg.Scope != "api://planapi/access_as_user" || cfg.DeviceCodeLogin != "false" || cfg.APIURL != e.apiURL {
		t.Errorf("saved config %+v, %v", cfg, err)
	}

	// A later command, in a new process, uses the cached token without the issuer.
	ta2 := e.app()
	if code := ta2.run("whoami"); code != ExitNoChanges {
		t.Fatalf("whoami after login: exit %d\n%s", code, ta2.err.String())
	}
	if n := len(e.iss.calls()); n != 1 {
		t.Errorf("%d token calls; a fresh cached token should be reused", n)
	}
}

func TestLoopbackRefusesWrongState(t *testing.T) {
	e := newLoginEnv(t)
	e.browser.mode = "wrong-state"
	ta := e.app()
	if code := ta.run("login", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitAuth {
		t.Fatalf("exit %d, want %d\n%s", code, ExitAuth, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "wrong state") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
	if e.browser.status != http.StatusBadRequest {
		t.Errorf("the forged redirect got HTTP %d", e.browser.status)
	}
	if n := len(e.iss.calls()); n != 0 {
		t.Errorf("a code from a forged redirect was exchanged (%d token calls)", n)
	}
	if _, err := os.Stat(e.cachePath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a token cache exists after a refused sign-in: %v", err)
	}
}

func TestLoopbackUserDeclines(t *testing.T) {
	e := newLoginEnv(t)
	e.browser.mode = "deny"
	ta := e.app()
	if code := ta.run("login", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitAuth {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "access_denied: AADSTS65004: User declined to consent.") || strings.Contains(ta.err.String(), "Trace ID") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
}

func TestPKCEChallengeS256(t *testing.T) {
	// Expected value computed independently:
	// printf %s VERIFIER | openssl dgst -sha256 -binary | base64url without padding.
	if got := pkceChallenge("dBjftJeZ4CVP-mJ92K9qpvbo2iVyxtPS9k8Kt1JNkSM"); got != "l4IL4brgYZBGpt9sp2Lh_mC7zmJB-x5GYmRgY-TYw0Q" {
		t.Errorf("challenge %s", got)
	}
	// Verifiers are 64 unreserved characters (RFC 7636 §4.1: 43-128) and differ each time.
	a, _ := randomToken(48)
	b, _ := randomToken(48)
	if len(a) != 64 || a == b || strings.Trim(a, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		t.Errorf("verifiers %q %q", a, b)
	}
}

func TestDeviceCodeLogin(t *testing.T) {
	e := newLoginEnv(t)
	e.api.token = "access-cli-app-1"
	e.iss.deviceScript = []string{"authorization_pending", "authorization_pending", "slow_down", ""}
	ta := e.app()
	if code := ta.run("login", "--device", "--from", e.loginConfig(azureLoginConfig(true))); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "open https://microsoft.com/devicelogin and enter the code WDJB-MJHT") {
		t.Errorf("user code not shown:\n%s", ta.err.String())
	}
	// Four polls; slow_down adds five seconds to the interval from then on.
	want := []time.Duration{5 * time.Second, 5 * time.Second, 5 * time.Second, 10 * time.Second}
	if fmt.Sprint(e.clock.sleeps) != fmt.Sprint(want) {
		t.Errorf("waits %v, want %v", e.clock.sleeps, want)
	}
	if e.browser.authURL != nil {
		t.Error("device-code sign-in opened a browser")
	}
	noSecrets(t, ta)
	if code := e.app().run("whoami"); code != ExitNoChanges {
		t.Errorf("whoami after device-code login: exit %d", code)
	}
}

func TestDeviceCodeExpiresAndDeclines(t *testing.T) {
	e := newLoginEnv(t)
	e.iss.deviceExpires, e.iss.deviceInterval = 12, 5 // pending forever
	ta := e.app()
	if code := ta.run("login", "--device", "--from", e.loginConfig(azureLoginConfig(true))); code != ExitAuth {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "device code expired") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
	if n := len(e.iss.calls()); n != 2 {
		t.Errorf("%d polls before a 12 s code expired at a 5 s interval, want 2", n)
	}

	e = newLoginEnv(t)
	e.iss.deviceScript = []string{"authorization_pending", "authorization_declined"}
	ta = e.app()
	if code := ta.run("login", "--device", "--from", e.loginConfig(azureLoginConfig(true))); code != ExitAuth {
		t.Fatalf("declined: exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "authorization_declined") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}

	e = newLoginEnv(t)
	e.iss.deviceScript = []string{"expired_token"}
	ta = e.app()
	if code := ta.run("login", "--device", "--from", e.loginConfig(azureLoginConfig(true))); code != ExitAuth ||
		!strings.Contains(ta.err.String(), "device code expired") {
		t.Errorf("expired_token: exit %d\n%s", code, ta.err.String())
	}
}

func TestDeviceCodeOnlyWhenTheDeploymentEnablesIt(t *testing.T) {
	e := newLoginEnv(t)
	ta := e.app()
	if code := ta.run("login", "--device", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitUsage {
		t.Fatalf("exit %d, want %d\n%s", code, ExitUsage, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "enable_device_code_login") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
	e.iss.mu.Lock()
	n := e.iss.deviceCalls + len(e.iss.tokenCalls)
	e.iss.mu.Unlock()
	if n != 0 {
		t.Errorf("%d calls to the identity provider", n)
	}
	gcp := e.app()
	if code := gcp.run("login", "--device", "--from", e.loginConfig(map[string]any{"host": "gcp", "oauth_client_id": ""})); code != ExitUsage {
		t.Errorf("--device on the GCP host: exit %d", code)
	}
}

func TestCachedSessionRefreshes(t *testing.T) {
	e := newLoginEnv(t)
	e.api.token = "access-cli-app-1"
	if code := e.app().run("login", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitNoChanges {
		t.Fatal("login failed")
	}
	// An hour later the access token has expired: the refresh token is redeemed
	// once, the rotated refresh token is kept, and the new token is used.
	e.clock.advance(time.Hour)
	e.api.token = "access-cli-app-2"
	ta := e.app()
	if code := ta.run("whoami"); code != ExitNoChanges {
		t.Fatalf("whoami after expiry: exit %d\n%s", code, ta.err.String())
	}
	calls := e.iss.calls()
	if len(calls) != 2 || calls[1].Get("grant_type") != "refresh_token" || calls[1].Get("refresh_token") != "refresh-cli-app-1" ||
		calls[1].Get("scope") != "api://planapi/access_as_user offline_access" {
		t.Fatalf("token calls %v", calls)
	}
	cache := &tokenCache{path: e.cachePath()}
	got, ok, err := cache.get("entra|contoso.onmicrosoft.com|cli-app|api://planapi/access_as_user")
	if err != nil || !ok || got.RefreshToken != "refresh-cli-app-2" || got.Bearer != "access-cli-app-2" {
		t.Errorf("cache after refresh: %+v %v %v", got, ok, err)
	}
	noSecrets(t, ta)

	// A revoked session is reported as signed out and removed from the cache.
	e.clock.advance(time.Hour)
	e.iss.mu.Lock()
	e.iss.revoked = true
	e.iss.mu.Unlock()
	ta = e.app()
	if code := ta.run("whoami"); code != ExitAuth {
		t.Fatalf("revoked: exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "expired or was revoked; run `iac login`") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
	if _, ok, _ := cache.get("entra|contoso.onmicrosoft.com|cli-app|api://planapi/access_as_user"); ok {
		t.Error("a revoked session stayed in the cache")
	}
}

func TestTokenCacheRefusedWhenExposed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	e := newLoginEnv(t)
	e.api.token = "access-cli-app-1"
	if code := e.app().run("login", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitNoChanges {
		t.Fatal("login failed")
	}
	if err := os.Chmod(e.cachePath(), 0o644); err != nil { // #nosec G302 -- exposes the cache on purpose
		t.Fatal(err)
	}
	before := len(e.api.requestLog())
	ta := e.app()
	if code := ta.run("whoami"); code != ExitAuth {
		t.Fatalf("exit %d, want %d\n%s", code, ExitAuth, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "readable by other users") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
	if n := len(e.api.requestLog()) - before; n != 0 {
		t.Errorf("%d API requests with a token from an exposed cache", n)
	}
	// Signing in again replaces the file with a private one.
	e.api.token = "access-cli-app-2"
	if code := e.app().run("login"); code != ExitNoChanges {
		t.Fatal("second login failed")
	}
	if m := fileMode(t, e.cachePath()); m != 0o600 {
		t.Errorf("mode after a new login %04o", m)
	}

	// A symlinked cache is refused too.
	target := filepath.Join(e.dir, "elsewhere.json")
	data, _ := os.ReadFile(e.cachePath())
	if err := os.WriteFile(target, data, 0o600); err != nil { // #nosec G703 -- the test's temporary directory
		t.Fatal(err)
	}
	if err := os.Remove(e.cachePath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.cachePath()); err != nil {
		t.Skip("symlinks unavailable")
	}
	ta = e.app()
	if code := ta.run("whoami"); code != ExitAuth || !strings.Contains(ta.err.String(), "not a regular file") {
		t.Errorf("symlinked cache: exit %d\n%s", code, ta.err.String())
	}
}

func TestIACTokenTakesPrecedence(t *testing.T) {
	e := newLoginEnv(t)
	e.api.token = "access-cli-app-1"
	if code := e.app().run("login", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitNoChanges {
		t.Fatal("login failed")
	}
	e.api.token = "entra:from-env"
	ta := e.app()
	ta.env["IAC_TOKEN"] = "entra:from-env"
	if code := ta.run("whoami"); code != ExitNoChanges {
		t.Fatalf("IAC_TOKEN was not used: exit %d\n%s", code, ta.err.String())
	}
	// login says that IAC_TOKEN will win over the new sign-in.
	e.api.token = "access-cli-app-2"
	ta = e.app()
	ta.env["IAC_TOKEN"] = "entra:from-env"
	if code := ta.run("login"); code != ExitNoChanges || !strings.Contains(ta.err.String(), "IAC_TOKEN is set and takes precedence") {
		t.Errorf("login with IAC_TOKEN: exit %d\n%s", code, ta.err.String())
	}
}

func TestAgentLoginIsSeparate(t *testing.T) {
	e := newLoginEnv(t)
	e.api.token = "access-agent-app-1"
	ta := e.app()
	if code := ta.run("login", "--agent", "--from", e.loginConfig(azureLoginConfig(false))); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if got := e.browser.authURL.Query().Get("client_id"); got != "agent-app" {
		t.Errorf("agent sign-in used client %q", got)
	}
	cfg, _ := LoadConfig(ta.Getenv)
	agentTok, err := ta.tokenSource(cfg, true).Token(context.Background())
	if err != nil || agentTok != "access-agent-app-1" {
		t.Errorf("agent token %q, %v", agentTok, err)
	}
	// The developer client is not signed in, and is never substituted.
	if _, err := e.app().tokenSource(cfg, false).Token(context.Background()); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("developer token without a developer sign-in: %v", err)
	}
	if code := e.app().run("login", "--agent", "--from", e.loginConfig(map[string]any{"host": "gcp"})); code != ExitUsage {
		t.Errorf("--agent on GCP: exit %d", code)
	}
}

func TestLoginNeedsTheDeploymentSettings(t *testing.T) {
	e := newLoginEnv(t)
	ta := e.app()
	if code := ta.run("login", e.apiURL); code != ExitUsage || !strings.Contains(ta.err.String(), "terraform output -json login_config") {
		t.Errorf("exit %d\n%s", code, ta.err.String())
	}
	bad := azureLoginConfig(false)
	bad["tenant_id"] = "../../evil.example/x"
	ta = e.app()
	if code := ta.run("login", "--from", e.loginConfig(bad)); code != ExitUsage || !strings.Contains(ta.err.String(), "tenant_id") {
		t.Errorf("bad tenant: exit %d\n%s", code, ta.err.String())
	}
	if e.browser.authURL != nil {
		t.Error("a browser opened for an invalid configuration")
	}
	ta = e.app()
	ta.Stdin = strings.NewReader(`{"host": "azure", "client_id": 7}`)
	if code := ta.run("login", "--from", "-"); code != ExitUsage {
		t.Errorf("non-string client_id: exit %d", code)
	}
}

// fakeGcloud records gcloud invocations and prints an identity token.
type fakeGcloud struct {
	clock *fakeClock
	mu    sync.Mutex
	calls [][]string
	out   string // "" prints a fresh JWT
	err   error
	serr  string
}

func (g *fakeGcloud) run(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, append([]string{name}, args...))
	if g.err != nil {
		return nil, []byte(g.serr), g.err
	}
	out := g.out
	if out == "" {
		out = fakeJWT(g.clock.now().Add(time.Hour), "gcloud")
	}
	return []byte(out + "\n"), nil, nil
}

func TestGcloudIdentityTokens(t *testing.T) {
	e := newLoginEnv(t)
	e.api.token = fakeJWT(e.clock.now().Add(time.Hour), "gcloud")
	ta := e.app()
	lc := map[string]any{"host": "gcp", "project_id": "p", "oauth_client_id": "", "sign_in": "gcloud_identity_token"}
	if code := ta.run("login", "--from", e.loginConfig(lc)); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if fmt.Sprint(e.gcloud.calls) != "[[gcloud auth print-identity-token]]" {
		t.Errorf("gcloud calls %v", e.gcloud.calls)
	}
	if _, err := os.Stat(e.cachePath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("iac cached a gcloud token on disk")
	}
	if e.browser.authURL != nil {
		t.Error("the gcloud sign-in opened a browser")
	}
	noSecrets(t, ta)

	// One process reuses the token until it is near expiry.
	ta = e.app()
	for range 2 {
		if code := ta.run("whoami"); code != ExitNoChanges {
			t.Fatalf("whoami: exit %d\n%s", code, ta.err.String())
		}
	}
	if n := len(e.gcloud.calls); n != 2 {
		t.Errorf("gcloud ran %d times for login plus two calls in one process, want 2", n)
	}
	e.clock.advance(59 * time.Minute)
	e.api.token = fakeJWT(e.clock.now().Add(time.Hour), "gcloud")
	if ta.run("whoami") != ExitNoChanges || len(e.gcloud.calls) != 3 {
		t.Errorf("near expiry gcloud should run again: %d calls\n%s", len(e.gcloud.calls), ta.err.String())
	}
}

func TestGcloudFailures(t *testing.T) {
	cases := []struct {
		name     string
		out      string
		err      error
		serr     string
		want     string
		mustSkip string
	}{
		{"not installed", "", exec.ErrNotFound, "", "gcloud is not installed", ""},
		{"no account", "", errors.New("exit status 1"),
			"ERROR: (gcloud.auth.print-identity-token) You do not currently have an active account selected.\nmore", "run `gcloud auth login`", "more"},
		{"not a JWT", "ya29.an-access-token", nil, "", "not an identity token", "ya29"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newLoginEnv(t)
			e.gcloud.out, e.gcloud.err, e.gcloud.serr = c.out, c.err, c.serr
			ta := e.app()
			if code := ta.run("login", "--from", e.loginConfig(map[string]any{"host": "gcp"})); code != ExitAuth {
				t.Fatalf("exit %d, want %d\n%s", code, ExitAuth, ta.err.String())
			}
			if !strings.Contains(ta.err.String(), c.want) || (c.mustSkip != "" && strings.Contains(ta.err.String(), c.mustSkip)) {
				t.Errorf("stderr:\n%s", ta.err.String())
			}
		})
	}
}

func TestGoogleOAuthClientLogin(t *testing.T) {
	e := newLoginEnv(t)
	e.api.whoami = whoamiWith("payments")
	ta := e.app()
	ta.env["IAC_OAUTH_CLIENT_SECRET"] = "desktop-client-secret"
	// The Plan API takes the ID token, whose audience is the deployment's client.
	e.api.token = fakeJWT(e.clock.now().Add(time.Hour), "id-123-abc.apps.googleusercontent.com-1")
	lc := map[string]any{"host": "gcp", "project_id": "p", "oauth_client_id": "123-abc.apps.googleusercontent.com", "sign_in": "oauth_pkce"}
	if code := ta.run("login", "--from", e.loginConfig(lc)); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	q := e.browser.authURL.Query()
	redirect, _ := url.Parse(q.Get("redirect_uri"))
	if e.browser.authURL.Path != "/google/auth" || q.Get("client_id") != "123-abc.apps.googleusercontent.com" ||
		q.Get("scope") != "openid email" || q.Get("access_type") != "offline" || q.Get("code_challenge_method") != "S256" ||
		redirect.Hostname() != "127.0.0.1" {
		t.Errorf("authorization request %s", e.browser.authURL)
	}
	calls := e.iss.calls()
	if len(calls) != 1 || calls[0].Get("client_secret") != "desktop-client-secret" || calls[0].Has("scope") {
		t.Errorf("token calls %v", calls)
	}
	if len(e.gcloud.calls) != 0 {
		t.Error("gcloud ran although the deployment has an OAuth client")
	}
	noSecrets(t, ta)

	// After the ID token expires, a refresh returns a new one.
	e.clock.advance(2 * time.Hour)
	e.api.token = fakeJWT(e.clock.now().Add(time.Hour), "id-123-abc.apps.googleusercontent.com-2")
	ta = e.app()
	if code := ta.run("whoami"); code != ExitNoChanges {
		t.Fatalf("whoami after refresh: exit %d\n%s", code, ta.err.String())
	}
	if calls := e.iss.calls(); len(calls) != 2 || calls[1].Get("grant_type") != "refresh_token" {
		t.Errorf("token calls %v", calls)
	}
}

func TestConfigRoundTrip(t *testing.T) {
	cfg := Config{APIURL: "https://plan.example.com", Host: "gcp", ClientID: "c", OAuthClientSecret: `with "quotes" \ and #`, CatalogFile: "/x/cat.json"} // #nosec G101 -- test data
	var back Config
	if err := parseConfig(string(cfg.encode()), &back); err != nil {
		t.Fatal(err)
	}
	if back != cfg {
		t.Errorf("round trip %+v != %+v", back, cfg)
	}
}

// TestLoginStoresTheDeploymentCatalog: the deployment's login_config carries its
// approved catalog and, on GCP, the desktop client's secret. Without them the
// local source check approves no provider and every plan is refused before upload.
func TestLoginStoresTheDeploymentCatalog(t *testing.T) {
	e := newLoginEnv(t)
	e.api.token = fakeJWT(e.clock.now().Add(time.Hour), "gcloud")
	ta := e.app()
	lc := map[string]any{
		"host": "gcp", "project_id": "p", "oauth_client_id": "", "sign_in": "gcloud_identity_token",
		"catalog": map[string]any{
			"providers": []string{"hashicorp/google"}, "module_sources": []string{},
			"data_http_hosts": []string{}, "env_allowlist": []string{"TF_VAR_region"},
		},
	}
	if code := ta.run("login", "--from", e.loginConfig(lc)); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if strings.Contains(ta.err.String(), "ignoring unknown settings") {
		t.Errorf("the catalog was ignored: %s", ta.err.String())
	}
	catalogPath := filepath.Join(filepath.Dir(e.configPath()), "catalog.json")
	if mode := fileMode(t, catalogPath); mode != 0o600 {
		t.Errorf("catalog.json mode %o, want 600", mode)
	}
	cfg, err := loadConfigFile(e.configPath())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CatalogFile != catalogPath {
		t.Fatalf("catalog_file = %q, want %q", cfg.CatalogFile, catalogPath)
	}
	cat, err := cfg.catalog()
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(cat.Providers) != "[hashicorp/google]" || fmt.Sprint(cat.EnvAllowlist) != "[TF_VAR_region]" {
		t.Errorf("catalog read back as %+v", cat)
	}

	// A catalog with a key this CLI does not know is refused, and nothing is saved.
	e2 := newLoginEnv(t)
	ta = e2.app()
	lc["catalog"] = map[string]any{"providers": []string{"hashicorp/google"}, "allow_everything": true}
	if code := ta.run("login", "--from", e2.loginConfig(lc)); code != ExitUsage {
		t.Fatalf("unknown catalog key: exit %d, want %d\n%s", code, ExitUsage, ta.err.String())
	}
	if _, err := os.Stat(e2.configPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("a config was saved from a login config that was refused")
	}

	// The GCP desktop client's secret is stored; an Azure login config never keeps one.
	var c Config
	a := e.app().App
	if err := a.applyLoginConfig(&c, map[string]any{"host": "gcp", "oauth_client_id": "id", "oauth_client_secret": "s3"}, e.configPath()); err != nil || c.OAuthClientSecret != "s3" {
		t.Errorf("gcp secret: %q, %v", c.OAuthClientSecret, err)
	}
	if err := a.applyLoginConfig(&c, map[string]any{"host": "azure", "oauth_client_secret": "s3"}, e.configPath()); err != nil || c.OAuthClientSecret != "" {
		t.Errorf("azure kept a client secret: %q, %v", c.OAuthClientSecret, err)
	}
}
