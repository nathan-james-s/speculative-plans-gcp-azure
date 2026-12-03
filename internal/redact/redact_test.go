package redact

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// planted is the secret every test tries to leak.
const planted = "Pl4nted-S3cret/Value+91c2&x=1"

func assertNoLeak(t *testing.T, where, text, secret string) {
	t.Helper()
	for _, v := range []string{
		secret,
		base64.StdEncoding.EncodeToString([]byte(secret)),
		base64.RawURLEncoding.EncodeToString([]byte(secret)),
		hex.EncodeToString([]byte(secret)),
		url.QueryEscape(secret),
	} {
		if strings.Contains(text, v) {
			t.Errorf("%s leaks %q:\n%s", where, v, text)
		}
	}
}

func TestScrubPlantedSecretInEveryEncoding(t *testing.T) {
	s := NewScrubber()
	s.AddSecret(planted)
	jsonEscaped, _ := json.Marshal(planted + `"quoted"`)
	s.AddSecret(planted + `"quoted"`)

	cases := map[string]string{
		"plain":           "password = " + planted,
		"base64 std":      "blob " + base64.StdEncoding.EncodeToString([]byte(planted)),
		"base64 url":      "blob " + base64.URLEncoding.EncodeToString([]byte(planted)),
		"base64 raw std":  "blob " + base64.RawStdEncoding.EncodeToString([]byte(planted)),
		"base64 raw url":  "blob " + base64.RawURLEncoding.EncodeToString([]byte(planted)),
		"hex lower":       "hex " + hex.EncodeToString([]byte(planted)),
		"hex upper":       "hex " + strings.ToUpper(hex.EncodeToString([]byte(planted))),
		"url query":       "https://x.example/?k=" + url.QueryEscape(planted),
		"url path":        "https://x.example/" + url.PathEscape(planted),
		"json escaped":    `{"v":` + string(jsonEscaped) + `}`,
		"repeated inline": planted + planted + " and " + planted,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			out := s.String(in)
			assertNoLeak(t, name, out, planted)
			if !strings.Contains(out, Placeholder) {
				t.Errorf("no placeholder in %q", out)
			}
		})
	}
}

// A secret embedded at any byte offset inside a larger encoded value must still be
// found, for example a password inside a base64 connection string or kubeconfig.
func TestScrubSecretEmbeddedInLargerBase64(t *testing.T) {
	s := NewScrubber()
	s.AddSecret(planted)
	for _, prefix := range []string{"", "a", "ab", "abc", "user=admin;password=", "x:"} {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
			blob := enc.EncodeToString([]byte(prefix + planted + ";suffix=1"))
			out := s.String("kubeconfig: " + blob)
			if out == "kubeconfig: "+blob {
				t.Errorf("prefix %q: embedded base64 not scrubbed: %s", prefix, blob)
			}
			// The decodable remainder must not reveal the secret either.
			if strings.Contains(out, enc.EncodeToString([]byte(planted))) {
				t.Errorf("prefix %q: full encoding survived", prefix)
			}
		}
	}
}

func TestScrubMultilineSecretLines(t *testing.T) {
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\nBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj\n-----END PRIVATE KEY-----\n"
	s := NewScrubber()
	s.AddSecret(pem)
	out := s.String("key line: MIIEvQIBADANBgkqhkiG9w0BAQEFAASC rewrapped")
	if strings.Contains(out, "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC") {
		t.Errorf("a line of a multi-line secret survived: %s", out)
	}
	// JSON rendering of the whole key uses \n escapes.
	j, _ := json.Marshal(pem)
	if out := s.String(string(j)); strings.Contains(out, "MIIEvQ") {
		t.Errorf("JSON-escaped multi-line secret survived: %s", out)
	}
}

func TestScrubMaskedValuesFromPlanData(t *testing.T) {
	s := NewScrubber()
	s.AddMasked("postgres://app:" + planted + "@db1")
	s.AddMasked("true") // too short to scrub everywhere
	out := s.String(`conn = "postgres://app:` + planted + `@db1", enabled = true`)
	if strings.Contains(out, planted) {
		t.Errorf("masked value survived: %s", out)
	}
	if !strings.Contains(out, "enabled = true") {
		t.Errorf("a short masked value erased ordinary text: %s", out)
	}
}

func TestScrubValueWalksKeysAndNumbers(t *testing.T) {
	s := NewScrubber()
	s.AddSecret(planted)
	s.AddSecret("123456789")
	in := map[string]any{
		planted: "key is secret",
		"list":  []any{"a " + planted, json.Number("123456789")},
		"n":     map[string]any{"deep": url.QueryEscape(planted)},
	}
	b, _ := json.Marshal(s.Value(in))
	assertNoLeak(t, "Value", string(b), planted)
	if strings.Contains(string(b), "123456789") {
		t.Errorf("numeric secret survived: %s", b)
	}
}

func TestShortSecretsIgnored(t *testing.T) {
	s := NewScrubber()
	s.AddSecret("ab")
	if s.Len() != 0 {
		t.Fatalf("a two-character secret was added")
	}
}

func TestTruncate(t *testing.T) {
	if got := Truncate("short", 100); got != "short" {
		t.Fatalf("got %q", got)
	}
	got := Truncate(strings.Repeat("é", 100), 40)
	if len(got) > 40 || !strings.HasSuffix(got, "(truncated)") {
		t.Fatalf("got %q (%d bytes)", got, len(got))
	}
	if !strings.HasPrefix(got, "é") {
		t.Fatalf("cut inside a rune: %q", got)
	}
}

type fakeScanner struct {
	found []string
	err   error
	saw   []string
}

func (f *fakeScanner) Scan(_ context.Context, docs []string) ([]string, error) {
	f.saw = append([]string(nil), docs...)
	return f.found, f.err
}

func TestRedactorScrubsBeforeScanningAndAddsFindings(t *testing.T) {
	s := NewScrubber()
	s.AddSecret(planted)
	sc := &fakeScanner{found: []string{"gh-found-token-123"}}
	out, err := Redactor{Scrub: s, Scanner: sc}.Texts(context.Background(), []string{
		"a " + planted, "b gh-found-token-123 and " + base64.StdEncoding.EncodeToString([]byte("gh-found-token-123")),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range sc.saw {
		if strings.Contains(d, planted) {
			t.Errorf("scanner received unscrubbed text: %q", d)
		}
	}
	for _, o := range out {
		assertNoLeak(t, "output", o, planted)
		assertNoLeak(t, "output", o, "gh-found-token-123")
	}
}

func TestRedactorFailsClosed(t *testing.T) {
	s := NewScrubber()
	out, err := Redactor{Scrub: s, Scanner: &fakeScanner{err: errors.New("boom")}}.Texts(context.Background(), []string{"x"})
	if err == nil || out != nil {
		t.Fatalf("want error and no output, got %v, %v", out, err)
	}
	if _, err := (Redactor{Scrub: s}).Texts(context.Background(), []string{"x"}); err == nil {
		t.Fatal("a redactor without a scanner must refuse")
	}
}

// genericSecret is a value gitleaks' default rules do not catch on their own.
const genericSecret = "q8Zr3xVt9LmPw2Ks7Hd4Yb" // #nosec G101 -- a fake secret the tests plant on purpose

func TestGitleaksFindsGenericClientSecret(t *testing.T) {
	bin := testtools.Require(t, "gitleaks")
	g := Gitleaks{Binary: bin, TempDir: t.TempDir()}
	found, err := g.Scan(context.Background(), []string{
		"+ client_secret = \"" + genericSecret + "\"",
		"+ name = \"(sensitive value)\"",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(found, genericSecret) {
		t.Fatalf("gitleaks with the platform config missed a generic client_secret; found %q", found)
	}
}

func TestGitleaksIgnoresPlaceholderAndMaskedText(t *testing.T) {
	bin := testtools.Require(t, "gitleaks")
	g := Gitleaks{Binary: bin, TempDir: t.TempDir()}
	found, err := g.Scan(context.Background(), []string{
		"+ password = (sensitive value)\n+ token = (known after apply)\n+ client_secret = \"" + Placeholder + "\"\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("false positives: %q", found)
	}
}

// Generated configuration replaces a sensitive attribute with a bare reference to
// a variable; the platform rule must not take the variable's name for a secret
// (it did, and the reference became the placeholder). The exception is narrow: a
// quoted "var.…" value, a longer traversal, and a secret further along the same
// line are still found.
func TestGitleaksIgnoresGeneratedVariableReferences(t *testing.T) {
	bin := testtools.Require(t, "gitleaks")
	g := Gitleaks{Binary: bin, TempDir: t.TempDir()}
	refs := []string{
		"  admin_password = var.example_vm_vm_admin_password\n",
		"    password = var.tfcoremock_secret_imported_login_password\n",
		"  client_secret = var.azuread_application_password_imported_client_secret\n",
		"  api_token = var.x_y_api_token\n",
		"  private_key_pem_wo = var.tls_cert_request_imported_private_key_pem_wo\n",
	}
	found, err := g.Scan(context.Background(), []string{strings.Join(refs, "")})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("variable references reported as secrets: %q", found)
	}

	quoted := "var.Qz8xVt9LmPw2Ks7Hd4Yb"
	traversal := "var.secrets_holder.Qz8xVt9LmPw2"
	found, err = g.Scan(context.Background(), []string{
		"+ password = \"" + quoted + "\"\n" +
			"  client_secret = " + traversal + "\n" +
			"  token = var.x_y_api_token, client_secret = \"" + genericSecret + "\"\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{quoted, traversal, genericSecret} {
		if !contains(found, want) {
			t.Errorf("gitleaks with the platform config missed %q; found %q", want, found)
		}
	}
}

// hostileConfig allowlists everything. Gitleaks honours it when it is in the scanned
// directory or named by GITLEAKS_CONFIG; the platform scanner must not.
const hostileConfig = `
title = "bundle-supplied"
[extend]
useDefault = true
[[allowlists]]
description = "allow everything"
paths = ['''.*''']
regexes = ['''.*''']
`

func writeHostileBundle(t *testing.T) string {
	t.Helper()
	bundle := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bundle, ".gitleaks.toml"), []byte(hostileConfig), 0o600))
	var ignore strings.Builder
	for i := range 5 {
		for _, rule := range []string{"specplan-generic-secret-assignment", "generic-api-key"} {
			for line := 1; line <= 3; line++ {
				ignore.WriteString(filepath.Join("target", "doc-0000"+string(rune('0'+i))+".txt") + ":" + rule + ":" + string(rune('0'+line)) + "\n")
				ignore.WriteString("doc-0000" + string(rune('0'+i)) + ".txt:" + rule + ":" + string(rune('0'+line)) + "\n")
			}
		}
	}
	must(t, os.WriteFile(filepath.Join(bundle, ".gitleaksignore"), []byte(ignore.String()), 0o600))
	must(t, os.WriteFile(filepath.Join(bundle, "main.tf"), []byte("client_secret = \""+genericSecret+"\"\n"), 0o600))
	return bundle
}

// Control: prove the hostile files really do suppress gitleaks when it is run
// naively, so the next test is meaningful.
func TestHostileGitleaksConfigSuppressesNaiveScan(t *testing.T) {
	bin := testtools.Require(t, "gitleaks")
	bundle := writeHostileBundle(t)
	cmd := exec.Command(bin, "dir", bundle, "--no-banner", "--exit-code", "3", "--log-level", "error") // #nosec G204 -- test
	cmd.Dir = bundle
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 3 {
		t.Fatalf("control failed: gitleaks reported leaks despite the hostile config, so the hostile config test proves nothing")
	} else if err != nil {
		t.Fatalf("naive gitleaks run: %v", err)
	}
}

// A bundle-supplied .gitleaks.toml, .gitleaksignore, gitleaks:allow comment, or
// GITLEAKS_CONFIG environment must have no effect on the platform scan (R7).
func TestBundleSuppliedGitleaksConfigHasNoEffect(t *testing.T) {
	bin := testtools.Require(t, "gitleaks")
	bundle := writeHostileBundle(t)
	t.Chdir(bundle)
	t.Setenv("GITLEAKS_CONFIG", filepath.Join(bundle, ".gitleaks.toml"))
	t.Setenv("GITLEAKS_CONFIG_TOML", hostileConfig)

	g := Gitleaks{Binary: bin, TempDir: t.TempDir()}
	found, err := g.Scan(context.Background(), []string{
		"client_secret = \"" + genericSecret + "\" # gitleaks:allow\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(found, genericSecret) {
		t.Fatalf("a bundle-supplied gitleaks setting suppressed the platform scan; found %q", found)
	}
}

func TestGitleaksMissingBinaryFails(t *testing.T) {
	g := Gitleaks{Binary: filepath.Join(t.TempDir(), "no-such-gitleaks"), TempDir: t.TempDir()}
	if _, err := g.Scan(context.Background(), []string{"x"}); err == nil {
		t.Fatal("want error for a missing binary")
	}
	if _, err := (Gitleaks{}).Scan(context.Background(), nil); err == nil {
		t.Fatal("want error for an unset binary")
	}
}

// A scan is bounded by its own timeout even when the caller's context never
// ends (the runner redacts under a context the run's time limit doesn't cancel),
// and a scan that runs out of time fails, so nothing unscanned is returned.
func TestGitleaksScanIsBoundedByItsTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the scanner")
	}
	bin := filepath.Join(t.TempDir(), "gitleaks")
	must(t, os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700)) // #nosec G306 -- test script
	start := time.Now()
	_, err := (Gitleaks{Binary: bin, TempDir: t.TempDir(), Timeout: 300 * time.Millisecond}).Scan(context.Background(), []string{"x"})
	if err == nil {
		t.Fatal("a scan that never finished returned no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the scan was not stopped at its timeout: returned after %s", d)
	}
}

func TestGitleaksRemovesScratchDirectory(t *testing.T) {
	bin := testtools.Require(t, "gitleaks")
	tmp := t.TempDir()
	if _, err := (Gitleaks{Binary: bin, TempDir: tmp}).Scan(context.Background(), []string{"x " + planted}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(tmp)
	if len(entries) != 0 {
		t.Fatalf("scratch directory left behind: %v", entries)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if strings.Contains(x, want) {
			return true
		}
	}
	return false
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
