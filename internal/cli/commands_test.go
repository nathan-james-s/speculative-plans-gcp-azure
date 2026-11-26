package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func TestConfigFileAndEnvOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "# written by iac login\napi_url = \"https://plan.example.com\" # trailing comment\nhost = \"azure\"\n\nclient_id = \"abc\"\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"IAC_CONFIG": path}
	cfg, err := LoadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIURL != "https://plan.example.com" || cfg.Host != "azure" || cfg.ClientID != "abc" {
		t.Errorf("cfg = %+v", cfg)
	}
	env["IAC_API_URL"] = "https://other.example.com"
	cfg, _ = LoadConfig(func(k string) string { return env[k] })
	if cfg.APIURL != "https://other.example.com" {
		t.Errorf("env did not override: %s", cfg.APIURL)
	}
}

func TestConfigRejectsUnknownOrMalformed(t *testing.T) {
	for _, text := range []string{
		"api_ulr = \"https://x\"\n",
		"api_url = https://x\n",
		"api_url = \"https://x\" extra\n",
		"[section]\n",
	} {
		var cfg Config
		if err := parseConfig(text, &cfg); err == nil {
			t.Errorf("parseConfig(%q) succeeded", text)
		}
	}
}

func TestConfigPathDefault(t *testing.T) {
	p, err := ConfigPath(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filepath.ToSlash(p), "/.config/iac/config.toml") {
		t.Errorf("path %s", p)
	}
}

func TestAPIBaseRefusesPlainHTTPOffLoopback(t *testing.T) {
	for u, ok := range map[string]bool{
		"https://plan.example.com/":   true,
		"http://127.0.0.1:8080":       true,
		"http://localhost:8080":       true,
		"http://[::1]:8080":           true,
		"http://plan.example.com":     false,
		"ftp://plan.example.com":      false,
		"https://user:pw@example.com": false,
		"plan.example.com":            false,
		"":                            false,
	} {
		_, err := Config{APIURL: u}.apiBase()
		if (err == nil) != ok {
			t.Errorf("apiBase(%q) err = %v", u, err)
		}
		if err != nil && codeOf(err) != ExitUsage {
			t.Errorf("apiBase(%q) exit %d", u, codeOf(err))
		}
	}
}

func TestWhoami(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.whoami = whoamiWith("team-a", "team-b")
	ta := newTestApp(t, srv.URL)
	if code := ta.run("whoami"); code != 0 {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	for _, s := range []string{"principal:   dev@example.com", "caller type: developer", "team-a: plan", "team-b: plan"} {
		if !strings.Contains(ta.out.String(), s) {
			t.Errorf("output lacks %q:\n%s", s, ta.out.String())
		}
	}
	ta = newTestApp(t, srv.URL)
	if code := ta.run("whoami", "--json"); code != 0 {
		t.Fatal(code)
	}
	var w gen.WhoAmI
	if err := json.Unmarshal([]byte(ta.out.String()), &w); err != nil || deref(w.Principal) != "dev@example.com" {
		t.Errorf("json %v: %s", err, ta.out.String())
	}
}

func TestAuthFailures(t *testing.T) {
	_, srv := newFakeAPI(t)
	ta := newTestApp(t, srv.URL)
	delete(ta.env, "IAC_TOKEN")
	if code := ta.run("whoami"); code != ExitAuth {
		t.Errorf("no token: exit %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(ta.err.String(), "IAC_TOKEN") {
		t.Errorf("message does not say how to sign in:\n%s", ta.err.String())
	}

	ta = newTestApp(t, srv.URL)
	ta.env["IAC_TOKEN"] = "wrong"
	if code := ta.run("whoami"); code != ExitAuth {
		t.Errorf("bad token: exit %d, want %d", code, ExitAuth)
	}
	if !strings.Contains(ta.err.String(), `denied by check "authentication"`) {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
}

func TestUsageErrors(t *testing.T) {
	_, srv := newFakeAPI(t)
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"status"},
		{"status", "a", "b"},
		{"plan", "--nope"},
		{"plan", "/definitely/not/a/dir"},
		{"units", "--revision", "abc"},
		{"login"},
	} {
		ta := newTestApp(t, srv.URL)
		if code := ta.run(args...); code != ExitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, ExitUsage)
		}
	}
	ta := newTestApp(t, "")
	if code := ta.run("whoami"); code != ExitUsage {
		t.Errorf("no API URL: exit %d", code)
	}
	if !strings.Contains(ta.err.String(), "IAC_API_URL") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
}

func TestVersionAndHelp(t *testing.T) {
	ta := newTestApp(t, "")
	if code := ta.run("version"); code != 0 || !strings.HasPrefix(ta.out.String(), "iac test (") {
		t.Errorf("version: %d %q", code, ta.out.String())
	}
	ta = newTestApp(t, "")
	if code := ta.run("help"); code != 0 || !strings.Contains(ta.out.String(), "Exit codes") {
		t.Errorf("help: %d", code)
	}
}

func TestStatusResultAttach(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-9", "team-a", "live/app", model.ExitChanges)}

	ta := newTestApp(t, srv.URL)
	if code := ta.run("status", "run-9"); code != 0 {
		t.Fatalf("status exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.out.String(), "run run-9 (workspace team-a): succeeded, changes present") {
		t.Errorf("status:\n%s", ta.out.String())
	}

	ta = newTestApp(t, srv.URL)
	if code := ta.run("status", "--json", "run-9"); code != 0 {
		t.Fatal(code)
	}
	var run gen.Run
	if err := json.Unmarshal([]byte(ta.out.String()), &run); err != nil || deref(run.Id) != "run-9" {
		t.Errorf("status json: %v %s", err, ta.out.String())
	}

	ta = newTestApp(t, srv.URL)
	if code := ta.run("result", "run-9"); code != ExitChanges {
		t.Fatalf("result exit %d", code)
	}
	if !strings.Contains(ta.out.String(), "=== plan: live/app ===\nPlan: 1 to add") {
		t.Errorf("result:\n%s", ta.out.String())
	}

	ta = newTestApp(t, srv.URL)
	if code := ta.run("result", "run-9", "--json"); code != ExitChanges {
		t.Fatalf("result --json exit %d", code)
	}
	var res gen.RunResult
	if err := json.Unmarshal([]byte(ta.out.String()), &res); err != nil {
		t.Errorf("result json: %v", err)
	}

	ta = newTestApp(t, srv.URL)
	if code := ta.run("attach", "run-9"); code != ExitChanges {
		t.Fatalf("attach exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.out.String(), "will be created") || !strings.Contains(ta.out.String(), "result: pass") {
		t.Errorf("attach:\n%s", ta.out.String())
	}

	ta = newTestApp(t, srv.URL)
	if code := ta.run("status", "missing"); code != ExitError {
		t.Errorf("missing run: exit %d", code)
	}
	if !strings.Contains(ta.err.String(), `denied by check "not_found"`) {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
}

func TestResultNotReady(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-n", "w", "u", 0)}
	f.notReadyCount = 100
	ta := newTestApp(t, srv.URL)
	if code := ta.run("result", "run-n"); code != ExitError {
		t.Errorf("exit %d", code)
	}
}

// An internal error (500, check internal) is a run error: waiting for a result
// retries it at most twice, briefly, never until the result deadline, and exits 1.
// A single internal error is ridden out.
func TestResultWaitInternalError(t *testing.T) {
	for _, tc := range []struct {
		internal, wantCalls, wantCode int
	}{
		{internal: 1000, wantCalls: 1 + maxInternalRetries, wantCode: ExitError},
		{internal: 1, wantCalls: 2, wantCode: ExitNoChanges},
	} {
		f, srv := newFakeAPI(t)
		f.runs = []*fakeRun{planRun("run-i", "w", "u", 0)}
		f.internalCount = tc.internal
		ta := newTestApp(t, srv.URL)
		ta.ResultWait = time.Hour // only the internal-error bound may stop it
		c, err := ta.apiClient()
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = ta.waitResult(context.Background(), c, "run-i")
		code := ExitNoChanges
		if err != nil {
			code = codeOf(err)
		}
		f.mu.Lock()
		calls := f.resultCalls
		f.mu.Unlock()
		if code != tc.wantCode || calls != tc.wantCalls || time.Since(start) > 10*time.Second {
			t.Errorf("internal %d: exit %d after %d calls in %s (err %v), want exit %d after %d", tc.internal, code, calls,
				time.Since(start), err, tc.wantCode, tc.wantCalls)
		}
		var ae *APIError
		if tc.wantCode != ExitNoChanges && (!errors.As(err, &ae) || ae.Check() != checkInternal) {
			t.Errorf("error %v, want the internal problem", err)
		}
	}
	if code, ok := exitForCheck(checkInternal); !ok || code != ExitError {
		t.Errorf("internal maps to exit %d", code)
	}
}

func TestCheckAndUnitsNeedNoNetwork(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	ta := newTestApp(t, "http://127.0.0.1:1") // nothing listens here
	catPath := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catPath, []byte(`{"providers":["registry.opentofu.org/hashicorp/null"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("catalog_file = \""+filepath.ToSlash(catPath)+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ta.env["IAC_CONFIG"] = cfgPath
	if code := ta.run("check", filepath.Join(repo, "live", "app")); code != 0 {
		t.Fatalf("check exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.out.String(), "source check passed: 3 files") {
		t.Errorf("check:\n%s", ta.out.String())
	}
	if got := ta.Checker.(*fakeChecker).catalog.Providers; len(got) != 1 {
		t.Errorf("catalog not passed to the checker: %v", got)
	}

	ta.Checker = &fakeChecker{findings: []apierr.Finding{{File: "root.hcl", Rule: "run_cmd", Message: "run_cmd is not allowed"}}}
	if code := ta.run("check", repo); code != ExitDenied {
		t.Errorf("check with findings: exit %d", code)
	}

	ta = newTestApp(t, "")
	ta.Locator = &fakeLocator{units: []locate.Unit{{Dir: "live/app"}, {Dir: "live/db"}}}
	if code := ta.run("units", filepath.Join(repo, "live")); code != 0 {
		t.Fatalf("units exit %d\n%s", code, ta.err.String())
	}
	if ta.out.String() != "live/app\nlive/db\n" {
		t.Errorf("units:\n%s", ta.out.String())
	}
	if s := ta.Locator.(*fakeLocator).scopes; len(s) != 1 || s[0] != "live" {
		t.Errorf("scopes %v", s)
	}
}

func TestSSEParser(t *testing.T) {
	stream := ": keep-alive\r\n\r\nid: 1\r\nevent: progress\r\ndata: {\"body\":\"a\"}\r\n\r\n" +
		"id: 2\nevent: plan_text\ndata: line1\ndata: line2\n\n" +
		"event: odd\ndata:no-space\n\nid: x\ndata: bad id\n\n"
	var got []sseEvent
	lines := 0
	err := readSSE(strings.NewReader(stream), func() { lines++ }, func(e sseEvent) bool {
		got = append(got, e)
		return false
	})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("got %d events: %+v", len(got), got)
	}
	if *got[0].ID != 1 || got[0].Name != "progress" || got[0].Data != `{"body":"a"}` {
		t.Errorf("event 0 %+v", got[0])
	}
	if got[1].Data != "line1\nline2" {
		t.Errorf("multi-line data %q", got[1].Data)
	}
	if got[2].Data != "no-space" || got[2].ID != nil {
		t.Errorf("event 2 %+v", got[2])
	}
	if got[3].ID != nil {
		t.Errorf("non-numeric id parsed: %+v", got[3])
	}
	ch := parseChunk(got[1])
	if ch.Kind != model.ChunkPlanText || ch.Body != "line1\nline2" || ch.Index != 2 {
		t.Errorf("chunk %+v", ch)
	}
}

func TestSanitizeStripsTerminalControls(t *testing.T) {
	in := "ok\x1b]8;;http://evil\x07link\x1b[2J\tdone\r\n\u202eabc\u009b"
	got := sanitize(in)
	if strings.ContainsAny(got, "\x1b\x07\r\u202e\u009b") {
		t.Errorf("sanitize left controls: %q", got)
	}
	if !strings.Contains(got, "\tdone\n") {
		t.Errorf("sanitize removed tab or newline: %q", got)
	}
}

func TestRendererSanitizesPlanText(t *testing.T) {
	var out, errOut strings.Builder
	r := newRenderer(&out, &errOut, false)
	r.chunk(model.OutputChunk{Kind: model.ChunkPlanText, Unit: "u", Body: "value = \"\x1b[31mred\""})
	r.chunk(model.OutputChunk{Kind: model.ChunkPolicy, Unit: "u", Body: "not json \x1b[0m"})
	r.chunk(model.OutputChunk{Kind: "future_kind", Body: "shown"})
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("escape reached stdout: %q", out.String())
	}
	if !strings.Contains(out.String(), "value = \"[31mred\"\n\n=== policy: u ===\nnot json [0m") {
		t.Errorf("stdout %q", out.String())
	}
	if !strings.Contains(errOut.String(), "shown") {
		t.Errorf("unknown kind dropped: %q", errOut.String())
	}
}
