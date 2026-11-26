// Package authtest is a local OIDC issuer for tests: a TLS server that serves a
// discovery document and a JWKS, and signs tokens with its own keys. No real
// identity provider is involved.
package authtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Issuer is a local OIDC issuer.
type Issuer struct {
	Server *httptest.Server
	URL    string

	mu        sync.Mutex
	keys      []jose.JSONWebKey // private keys; their public halves are published
	published int               // how many of keys are in the JWKS
	JWKSHits  atomic.Int64
	Down      atomic.Bool
}

// New starts an issuer with one published RSA key.
func New(t testing.TB) *Issuer {
	t.Helper()
	is := &Issuer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		if is.Down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": is.URL, "jwks_uri": is.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256", "ES256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		is.JWKSHits.Add(1)
		is.mu.Lock()
		set := jose.JSONWebKeySet{}
		for _, k := range is.keys[:is.published] {
			set.Keys = append(set.Keys, k.Public())
		}
		is.mu.Unlock()
		_ = json.NewEncoder(w).Encode(set)
	})
	is.Server = httptest.NewTLSServer(mux)
	is.URL = is.Server.URL
	t.Cleanup(is.Server.Close)
	is.AddKey(t, "RS256", true)
	return is
}

// Client is an HTTP client that trusts the issuer's certificate.
func (is *Issuer) Client() *http.Client { return is.Server.Client() }

// AddKey creates a signing key ("RS256" or "ES256") and returns its key ID. An
// unpublished key signs tokens the verifier has never seen.
func (is *Issuer) AddKey(t testing.TB, alg string, publish bool) string {
	t.Helper()
	var priv any
	var err error
	switch alg {
	case "RS256":
		priv, err = rsa.GenerateKey(rand.Reader, 2048)
	case "ES256":
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		t.Fatalf("unsupported alg %s", alg)
	}
	if err != nil {
		t.Fatal(err)
	}
	is.mu.Lock()
	defer is.mu.Unlock()
	kid := fmt.Sprintf("k%d", len(is.keys))
	is.keys = append(is.keys, jose.JSONWebKey{Key: priv, KeyID: kid, Algorithm: alg, Use: "sig"})
	if publish {
		// Keep published keys at the front.
		last := len(is.keys) - 1
		is.keys[is.published], is.keys[last] = is.keys[last], is.keys[is.published]
		is.published++
	}
	return kid
}

// Publish makes every key public, as a key rotation does.
func (is *Issuer) Publish() {
	is.mu.Lock()
	is.published = len(is.keys)
	is.mu.Unlock()
}

// Claims returns a valid claim set for audience aud, issued now and expiring in an
// hour. Callers add or override claims.
func (is *Issuer) Claims(aud, sub string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": is.URL, "aud": aud, "sub": sub,
		"iat": now.Unix(), "nbf": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Hour).Unix(),
	}
}

// Sign signs claims with the key kid ("" means the first key).
func (is *Issuer) Sign(t testing.TB, claims map[string]any, kid string) string {
	t.Helper()
	is.mu.Lock()
	var key jose.JSONWebKey
	for _, k := range is.keys {
		if kid == "" || k.KeyID == kid {
			key = k
			break
		}
	}
	is.mu.Unlock()
	sig, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.SignatureAlgorithm(key.Algorithm), Key: key},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(sig).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
