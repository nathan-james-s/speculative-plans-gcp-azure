package auth_test

import (
	"context"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"hash"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// goodClaims is a claim set the verifier accepts for an issuer of this kind.
func goodClaims(is *authtest.Issuer, kind string) map[string]any {
	switch kind {
	case model.IssuerGoogle:
		c := is.Claims(aud, "1234567890")
		c["email"], c["email_verified"] = "dev@example.com", true
		return c
	case model.IssuerGitHub:
		return githubClaims(is, "repo:octo-org/octo-repo:ref:refs/heads/main")
	default:
		c := is.Claims(aud, "s")
		c["oid"] = "abc"
		return c
	}
}

// publishedRSAKey is the issuer's published RSA key, read from its JWKS as any
// attacker can.
func publishedRSAKey(t *testing.T, is *authtest.Issuer) (*rsa.PublicKey, string) {
	t.Helper()
	resp, err := is.Client().Get(is.URL + "/jwks")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var set jose.JSONWebKeySet
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		t.Fatal(err)
	}
	for _, k := range set.Keys {
		if pub, ok := k.Key.(*rsa.PublicKey); ok {
			return pub, k.KeyID
		}
	}
	t.Fatal("the issuer publishes no RSA key")
	return nil, ""
}

// publicKeyForms are the byte forms of a published RSA key an
// algorithm-confusion attack uses as an HMAC secret: a verifier that picks the
// algorithm from the token's header and hands the issuer's key to it would
// check the HMAC with one of these.
func publicKeyForms(t *testing.T, pub *rsa.PublicKey) map[string][]byte {
	t.Helper()
	pkix, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pkcs1 := x509.MarshalPKCS1PublicKey(pub)
	pkixPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pkix})
	return map[string][]byte{
		"PKIX DER":                     pkix,
		"PKIX PEM":                     pkixPEM,
		"PKIX PEM, no final newline":   []byte(strings.TrimRight(string(pkixPEM), "\n")),
		"PKCS#1 DER":                   pkcs1,
		"PKCS#1 PEM":                   pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: pkcs1}),
		"modulus":                      pub.N.Bytes(),
		"base64url modulus, as in JWK": []byte(base64.RawURLEncoding.EncodeToString(pub.N.Bytes())),
	}
}

var hmacAlgs = map[string]func() hash.Hash{"HS256": sha256.New, "HS384": sha512.New384, "HS512": sha512.New}

// hmacToken is a JWT carrying claims, HMAC-signed with secret. kid is left out
// of the header when empty.
func hmacToken(t *testing.T, alg string, secret []byte, kid string, claims map[string]any) string {
	t.Helper()
	header := map[string]any{"alg": alg, "typ": "JWT"}
	if kid != "" {
		header["kid"] = kid
	}
	h, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(hmacAlgs[alg], secret)
	mac.Write([]byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Algorithm confusion: a token whose header says HS256 (or HS384, HS512) and
// whose signature is a real HMAC keyed with the issuer's published RSA public
// key. A verifier that lets the token choose the algorithm verifies that HMAC
// with the "key" it trusts and accepts the forgery. Each forged token here is
// first shown to be a correctly signed HMAC token under that secret, so the
// only thing refusing it is that HMAC is never an accepted algorithm; then
// every issuer kind must refuse it, as a disallowed algorithm.
func TestAlgorithmConfusionWithThePublishedKey(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{model.IssuerEntra, model.IssuerGoogle, model.IssuerGitHub} {
		t.Run(kind, func(t *testing.T) {
			is := authtest.New(t)
			v := newVerifier(t, is, kind, auth.Options{})
			claims := goodClaims(is, kind)
			if _, err := v.Verify(ctx, is.Sign(t, claims, "")); err != nil {
				t.Fatalf("the same claims, properly signed, are refused: %v", err)
			}
			pub, kid := publishedRSAKey(t, is)
			for form, secret := range publicKeyForms(t, pub) {
				for alg := range hmacAlgs {
					for _, k := range []string{kid, ""} {
						tok := hmacToken(t, alg, secret, k, claims)

						// The forgery is a valid HMAC token: a verifier that
						// accepted HMAC with this secret would accept it.
						sig, err := jose.ParseSignedCompact(tok, []jose.SignatureAlgorithm{jose.SignatureAlgorithm(alg)})
						if err != nil {
							t.Fatalf("%s %s: the forged token does not parse as %s: %v", form, alg, alg, err)
						}
						if _, err := sig.Verify(secret); err != nil {
							t.Fatalf("%s %s: the forged token's HMAC does not verify, so the test proves nothing: %v", form, alg, err)
						}

						id, err := v.Verify(ctx, tok)
						if !errors.Is(err, auth.ErrInvalidToken) {
							t.Errorf("%s %s (kid %q): accepted as %+v (err %v)", form, alg, k, id, err)
							continue
						}
						if r := auth.Reason(err); r != auth.ReasonMalformed {
							t.Errorf("%s %s (kid %q): refused as %s, want %s", form, alg, k, r, auth.ReasonMalformed)
						}
					}
				}
			}
		})
	}
}

// HMAC and "none" are not accepted algorithms, whatever else changes: the
// confusion test above depends on it.
func TestOnlyAsymmetricAlgorithmsAreAccepted(t *testing.T) {
	if len(auth.Algorithms) == 0 {
		t.Fatal("no algorithm is accepted")
	}
	for _, a := range auth.Algorithms {
		if strings.HasPrefix(a, "HS") || strings.EqualFold(a, "none") {
			t.Errorf("algorithm %s is accepted", a)
		}
	}
}

// Every way a token can be wrong is refused for every issuer kind, each with
// its own claims and its own verifier, and classified without quoting the
// token.
func TestRejectsBadTokensOfEveryKind(t *testing.T) {
	ctx := context.Background()
	reasons := []string{
		auth.ReasonMissingOrOversized, auth.ReasonMalformed, auth.ReasonUnreadableClaims, auth.ReasonUntrustedIssuer,
		auth.ReasonIssuerUnavailable, auth.ReasonExpired, auth.ReasonVerification, auth.ReasonAudience,
		auth.ReasonPrincipalClaims, auth.ReasonGcloudSignInOff,
	}
	for _, kind := range []string{model.IssuerEntra, model.IssuerGoogle, model.IssuerGitHub} {
		t.Run(kind, func(t *testing.T) {
			is := authtest.New(t)
			other := authtest.New(t) // an issuer nobody trusts; its first key ID is also "k0"
			unpublished := is.AddKey(t, "RS256", false)
			v := newVerifier(t, is, kind, auth.Options{})

			with := func(k string, val any) map[string]any {
				c := goodClaims(is, kind)
				if val == nil {
					delete(c, k)
				} else {
					c[k] = val
				}
				return c
			}
			valid := is.Sign(t, goodClaims(is, kind), "")
			if _, err := v.Verify(ctx, valid); err != nil {
				t.Fatalf("baseline token refused: %v", err)
			}
			parts := strings.Split(valid, ".")
			forged := goodClaims(is, kind)
			forged["sub"] = "someone-else"
			forgedPayload, _ := json.Marshal(forged)
			foreign := goodClaims(other, kind)

			cases := []struct {
				name, token, reason string
			}{
				{"expired", is.Sign(t, with("exp", time.Now().Add(-time.Hour).Unix()), ""), auth.ReasonExpired},
				{"no expiry", is.Sign(t, with("exp", nil), ""), ""},
				{"not yet valid", is.Sign(t, with("nbf", time.Now().Add(time.Hour).Unix()), ""), auth.ReasonVerification},
				{"wrong audience", is.Sign(t, with("aud", "someone-else"), ""), auth.ReasonAudience},
				{"no audience", is.Sign(t, with("aud", nil), ""), auth.ReasonAudience},
				{"issuer claim of an untrusted issuer", is.Sign(t, with("iss", other.URL), ""), auth.ReasonUntrustedIssuer},
				{"no issuer claim", is.Sign(t, with("iss", nil), ""), auth.ReasonUntrustedIssuer},
				{"signed by an untrusted issuer", other.Sign(t, foreign, ""), auth.ReasonUntrustedIssuer},
				{"trusted issuer claim, another issuer's key", other.Sign(t, goodClaims(is, kind), ""), auth.ReasonVerification},
				{"unpublished key", is.Sign(t, goodClaims(is, kind), unpublished), auth.ReasonVerification},
				{"tampered payload", parts[0] + "." + base64.RawURLEncoding.EncodeToString(forgedPayload) + "." + parts[2], auth.ReasonVerification},
				{"signature removed", parts[0] + "." + parts[1] + ".", ""},
				{"alg none", unsigned(t, goodClaims(is, kind)), auth.ReasonMalformed},
				{"alg none, valid token's signature kept", strings.Split(unsigned(t, goodClaims(is, kind)), ".")[0] + "." + parts[1] + "." + parts[2], auth.ReasonMalformed},
				{"HS256 keyed with the token's own header", hmacToken(t, "HS256", []byte(parts[0]), "", goodClaims(is, kind)), auth.ReasonMalformed},
				{"empty", "", auth.ReasonMissingOrOversized},
				{"oversized", strings.Repeat("a", auth.MaxTokenBytes+1), auth.ReasonMissingOrOversized},
				{"garbage", "not.a.token", auth.ReasonMalformed},
			}
			for _, tc := range cases {
				id, err := v.Verify(ctx, tc.token)
				if !errors.Is(err, auth.ErrInvalidToken) {
					t.Errorf("%s: accepted as %+v (err %v)", tc.name, id, err)
					continue
				}
				got := auth.Reason(err)
				if !slices.Contains(reasons, got) {
					t.Errorf("%s: reason %q is not one of the fixed reasons", tc.name, got)
				}
				if tc.reason != "" && got != tc.reason {
					t.Errorf("%s: reason %s, want %s (%v)", tc.name, got, tc.reason, err)
				}
				if len(tc.token) > 20 && strings.Contains(err.Error(), tc.token) {
					t.Errorf("%s: the error message contains the token", tc.name)
				}
			}
		})
	}
}

// An error Verify did not produce has no reason to report.
func TestReasonOfAnotherError(t *testing.T) {
	if r := auth.Reason(errors.New("oid 1234 is unknown")); r != auth.ReasonUnclassified {
		t.Errorf("reason %q", r)
	}
	if r := auth.Reason(auth.ErrInvalidToken); r != auth.ReasonUnclassified {
		t.Errorf("reason %q", r)
	}
}
