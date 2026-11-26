package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const aud = "api://specplan"

func newVerifier(t *testing.T, is *authtest.Issuer, kind string, opts auth.Options) *auth.Verifier {
	t.Helper()
	opts.HTTPClient = is.Client()
	v, err := auth.New([]model.TrustedIssuer{{Issuer: is.URL, Audiences: []string{"other", aud}, Kind: kind}}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPrincipalMapping(t *testing.T) {
	is := authtest.New(t)
	ctx := context.Background()
	cases := []struct {
		kind  string
		extra map[string]any
		want  string
		agent bool
		ct    model.CallerType
	}{
		{model.IssuerEntra, map[string]any{"oid": "AAAA-bbbb", "azp": "cli-app"}, "entra:aaaa-bbbb", false, ""},
		{model.IssuerEntra, map[string]any{"oid": "aaaa", "azp": "agent-app"}, "entra:aaaa", true, ""},
		{model.IssuerEntra, map[string]any{"oid": "aaaa", "appid": "agent-app"}, "entra:aaaa", true, ""},
		{model.IssuerEntra, map[string]any{"oid": "aaaa", "azp": "AGENT-APP"}, "entra:aaaa", true, ""},
		{model.IssuerGoogle, map[string]any{"email": "Dev@Example.com", "email_verified": true}, "google:dev@example.com", false, ""},
		{model.IssuerGoogle, map[string]any{"email": "sa@p.iam.gserviceaccount.com", "email_verified": "true"}, "google:sa@p.iam.gserviceaccount.com", false, ""},
		{model.IssuerGitHub, map[string]any{"repository_owner_id": "123", "repository_id": float64(456),
			"repository": "octo/repo", "sub": "repo:octo/repo:ref:refs/heads/main"}, "github:123/456", false, model.CallerCloudAgent},
	}
	for _, tc := range cases {
		v := newVerifier(t, is, tc.kind, auth.Options{AgentClientIDs: []string{"agent-app"}})
		c := is.Claims(aud, "subject")
		for k, val := range tc.extra {
			c[k] = val
		}
		sub, _ := c["sub"].(string)
		id, err := v.Verify(ctx, is.Sign(t, c, ""))
		if err != nil {
			t.Errorf("%s %v: %v", tc.kind, tc.extra, err)
			continue
		}
		if id.Principal != tc.want || id.AgentClient != tc.agent || id.Kind != tc.kind || id.Issuer != is.URL || id.Subject != sub || id.CallerType != tc.ct {
			t.Errorf("%s: got %+v, want principal %s agent %v caller type %q", tc.kind, id, tc.want, tc.agent, tc.ct)
		}
	}
}

// Every way a token can be wrong must be refused.
func TestRejectsBadTokens(t *testing.T) {
	is := authtest.New(t)
	other := authtest.New(t) // a second issuer nobody trusts
	unpublished := is.AddKey(t, "RS256", false)
	ctx := context.Background()
	v := newVerifier(t, is, model.IssuerEntra, auth.Options{})

	good := func() map[string]any {
		c := is.Claims(aud, "s")
		c["oid"] = "abc"
		return c
	}
	with := func(k string, val any) string {
		c := good()
		if val == nil {
			delete(c, k)
		} else {
			c[k] = val
		}
		return is.Sign(t, c, "")
	}
	valid := is.Sign(t, good(), "")
	if _, err := v.Verify(ctx, valid); err != nil {
		t.Fatalf("baseline token rejected: %v", err)
	}
	parts := strings.Split(valid, ".")
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"`+is.URL+`","aud":"`+aud+`","oid":"admin","exp":9999999999}`)) + "." + parts[2]
	noneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	hsHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

	cases := map[string]string{
		"empty":             "",
		"garbage":           "not.a.token",
		"oversized":         strings.Repeat("a", auth.MaxTokenBytes+1),
		"expired":           with("exp", time.Now().Add(-time.Hour).Unix()),
		"no expiry":         with("exp", nil),
		"not yet valid":     with("nbf", time.Now().Add(time.Hour).Unix()),
		"wrong audience":    with("aud", "someone-else"),
		"issuer mismatch":   with("iss", other.URL),
		"missing principal": with("oid", nil),
		"tampered payload":  tampered,
		"alg none":          noneHeader + "." + parts[1] + ".",
		// Only the header is swapped here; a real HMAC keyed with the published
		// key is in TestAlgorithmConfusionWithThePublishedKey.
		"HS256 header on the RS256 signature": hsHeader + "." + parts[1] + "." + parts[2],
		"unknown key":                         is.Sign(t, good(), unpublished),
		"untrusted issuer": func() string {
			c := other.Claims(aud, "s")
			c["oid"] = "abc"
			return other.Sign(t, c, "")
		}(),
	}
	for name, tok := range cases {
		_, err := v.Verify(ctx, tok)
		if !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
		if err != nil && tok != "" && len(tok) > 20 && strings.Contains(err.Error(), tok) {
			t.Errorf("%s: error message contains the token", name)
		}
	}
}

func TestGoogleRequiresVerifiedEmail(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerGoogle, auth.Options{})
	for _, verified := range []any{false, "false", nil} {
		c := is.Claims(aud, "s")
		c["email"] = "dev@example.com"
		if verified != nil {
			c["email_verified"] = verified
		}
		if _, err := v.Verify(context.Background(), is.Sign(t, c, "")); err == nil {
			t.Errorf("email_verified=%v accepted", verified)
		}
	}
}

// With gcloud sign-in turned off, a Google token issued to or for gcloud's shared
// client is refused even when the issuer lists gcloud's client as an audience;
// the deployment's own client and the API's audience still work. With it on
// (the default), gcloud tokens are accepted as before.
func TestGcloudSignInSwitch(t *testing.T) {
	is := authtest.New(t)
	const ownClient = "123-abc.apps.googleusercontent.com"
	newV := func(refuse bool) *auth.Verifier {
		v, err := auth.New([]model.TrustedIssuer{{Issuer: is.URL, Kind: model.IssuerGoogle,
			Audiences: []string{auth.GcloudClientID, ownClient, aud}}},
			auth.Options{HTTPClient: is.Client(), RefuseGcloudSignIn: refuse})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	token := func(audience, azp string) string {
		c := is.Claims(audience, "s")
		c["email"], c["email_verified"] = "dev@example.com", true
		if azp != "" {
			c["azp"] = azp
		}
		return is.Sign(t, c, "")
	}
	gcloud := token(auth.GcloudClientID, auth.GcloudClientID)
	gcloudForAPI := token(aud, auth.GcloudClientID) // gcloud as the authorized party of an API-audience token
	own := token(ownClient, ownClient)
	service := token(aud, "1234567890") // a service identity's token for the API's audience
	ctx := context.Background()

	on, off := newV(false), newV(true)
	for name, tok := range map[string]string{"gcloud": gcloud, "gcloud for API": gcloudForAPI, "own client": own, "service": service} {
		if _, err := on.Verify(ctx, tok); err != nil {
			t.Errorf("gcloud sign-in on: %s token refused: %v", name, err)
		}
	}
	for name, tok := range map[string]string{"gcloud": gcloud, "gcloud for API": gcloudForAPI} {
		if _, err := off.Verify(ctx, tok); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("gcloud sign-in off: %s token: err = %v, want ErrInvalidToken", name, err)
		}
	}
	for name, tok := range map[string]string{"own client": own, "service": service} {
		if _, err := off.Verify(ctx, tok); err != nil {
			t.Errorf("gcloud sign-in off: %s token refused: %v", name, err)
		}
	}
}

// The switch is about Google sign-in only: a token of another kind whose
// audience happens to be gcloud's client ID is judged by the issuer's audiences.
func TestGcloudSwitchIgnoresOtherIssuerKinds(t *testing.T) {
	is := authtest.New(t)
	v, err := auth.New([]model.TrustedIssuer{{Issuer: is.URL, Kind: model.IssuerEntra, Audiences: []string{auth.GcloudClientID}}},
		auth.Options{HTTPClient: is.Client(), RefuseGcloudSignIn: true})
	if err != nil {
		t.Fatal(err)
	}
	c := is.Claims(auth.GcloudClientID, "s")
	c["oid"] = "00000000-0000-0000-0000-000000000001"
	if _, err := v.Verify(context.Background(), is.Sign(t, c, "")); err != nil {
		t.Errorf("entra token refused: %v", err)
	}
}

func TestGitHubRequiresNumericIDs(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerGitHub, auth.Options{})
	for _, ids := range [][2]any{{"abc", "1"}, {"1", nil}, {"0", "1"}, {"-1", "2"}} {
		c := is.Claims(aud, "repo:o/r:ref:refs/heads/main")
		c["repository_owner_id"] = ids[0]
		if ids[1] != nil {
			c["repository_id"] = ids[1]
		}
		if _, err := v.Verify(context.Background(), is.Sign(t, c, "")); err == nil {
			t.Errorf("ids %v accepted", ids)
		}
	}
}

// Keys are cached, and a token signed with a newly rotated key triggers one refresh.
func TestKeyCachingAndRotation(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerEntra, auth.Options{})
	ctx := context.Background()
	sign := func(kid string) string {
		c := is.Claims(aud, "s")
		c["oid"] = "abc"
		return is.Sign(t, c, kid)
	}
	for range 5 {
		if _, err := v.Verify(ctx, sign("")); err != nil {
			t.Fatal(err)
		}
	}
	if hits := is.JWKSHits.Load(); hits != 1 {
		t.Errorf("JWKS fetched %d times for 5 tokens, want 1", hits)
	}
	rotated := is.AddKey(t, "ES256", true)
	if _, err := v.Verify(ctx, sign(rotated)); err != nil {
		t.Fatalf("token with rotated key rejected: %v", err)
	}
	if hits := is.JWKSHits.Load(); hits != 2 {
		t.Errorf("JWKS fetched %d times after rotation, want 2", hits)
	}
}

// An issuer that is down fails closed and is retried after the back-off.
func TestIssuerUnavailable(t *testing.T) {
	is := authtest.New(t)
	is.Down.Store(true)
	now := time.Now()
	v := newVerifier(t, is, model.IssuerEntra, auth.Options{Now: func() time.Time { return now }, RetryAfter: time.Minute})
	c := is.Claims(aud, "s")
	c["oid"] = "abc"
	tok := is.Sign(t, c, "")
	if _, err := v.Verify(context.Background(), tok); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("err = %v while issuer down", err)
	}
	is.Down.Store(false)
	if _, err := v.Verify(context.Background(), tok); err == nil {
		t.Fatal("retried discovery before the back-off")
	}
	now = now.Add(2 * time.Minute)
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("not recovered after back-off: %v", err)
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	if _, err := auth.New([]model.TrustedIssuer{{Issuer: "http://insecure", Audiences: []string{"a"}, Kind: "entra"}}, auth.Options{}); err == nil {
		t.Error("http issuer accepted")
	}
	dup := model.TrustedIssuer{Issuer: "https://x", Audiences: []string{"a"}, Kind: "entra"}
	if _, err := auth.New([]model.TrustedIssuer{dup, dup}, auth.Options{}); err == nil {
		t.Error("duplicate issuer accepted")
	}
}

// unsigned builds an "alg":"none" token carrying claims and no signature.
func unsigned(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + "."
}
