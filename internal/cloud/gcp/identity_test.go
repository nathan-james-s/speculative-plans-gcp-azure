package gcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const (
	testTenant = "00000000-0000-0000-0000-00000000000a"
	testClient = "00000000-0000-0000-0000-00000000000c"
	testSub    = "00000000-0000-0000-0000-00000000000b"
	// A Google ID token's shape, {"sub":"123","exp":4102444800} (the year
	// 2100); the runner reads only its expiry.
	testIDToken = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjMiLCJleHAiOjQxMDI0NDQ4MDB9.c2ln" // #nosec G101 -- a made-up token for the fakes
)

type envMap map[string]string

func (m envMap) Get(k string) string { return m[k] }

func federation(f AzureFederation) envMap {
	b, _ := json.Marshal(f)
	return envMap{EnvAzureFederation: string(b)}
}

// fakeIDTokens records the audiences the runner asked the metadata server for.
type fakeIDTokens struct {
	mu        sync.Mutex
	audiences []string
	err       error
}

func (f *fakeIDTokens) token(_ context.Context, audience string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audiences = append(f.audiences, audience)
	if f.err != nil {
		return "", f.err
	}
	return testIDToken, nil
}

func newTestIdentity(env envMap, tokens *fakeIDTokens) *RunnerIdentity {
	id := NewRunnerIdentity(nil)
	id.getenv = env.Get
	id.idToken = tokens.token
	return id
}

// The same-cloud path is unchanged: the ambient service account, no files.
func TestPrepareGCPUsesTheAmbientServiceAccount(t *testing.T) {
	env, err := newTestIdentity(envMap{}, &fakeIDTokens{}).PrepareGCP(context.Background(), t.TempDir())
	if err != nil || len(env) != 0 {
		t.Fatalf("PrepareGCP = %v, %v; want ambient identity, no env", env, err)
	}
}

// A workspace without azurerm state has no federation settings. PrepareAzure
// says so with ErrCrossCloudNotConfigured (the runner treats it as "no Azure
// state here") and asks the metadata server for nothing.
func TestPrepareAzureNotConfigured(t *testing.T) {
	tokens := &fakeIDTokens{}
	id := newTestIdentity(envMap{}, tokens)
	if _, err := id.PrepareAzure(context.Background(), t.TempDir()); !errors.Is(err, ErrCrossCloudNotConfigured) {
		t.Fatalf("PrepareAzure err = %v, want ErrCrossCloudNotConfigured", err)
	}
	if _, err := id.StateExists(context.Background(), model.StateRef{Backend: model.BackendAzureRM, Account: "acct", Container: "tfstate", Key: "k"}); !errors.Is(err, ErrCrossCloudNotConfigured) {
		t.Fatalf("StateExists(azurerm) err = %v, want ErrCrossCloudNotConfigured", err)
	}
	if len(tokens.audiences) != 0 {
		t.Errorf("no ID token may be requested without federation settings, got %v", tokens.audiences)
	}
}

func TestPrepareAzureRejectsMalformedSettings(t *testing.T) {
	bad := map[string]string{
		"not json":           `{`,
		"unknown field":      `{"tenant_id":"` + testTenant + `","client_id":"` + testClient + `","client_secret":"x"}`,
		"tenant not a guid":  `{"tenant_id":"contoso.onmicrosoft.com","client_id":"` + testClient + `"}`,
		"client missing":     `{"tenant_id":"` + testTenant + `"}`,
		"subscription wrong": `{"tenant_id":"` + testTenant + `","client_id":"` + testClient + `","subscription_id":"/subscriptions/x"}`,
	}
	for name, raw := range bad {
		t.Run(name, func(t *testing.T) {
			tokens := &fakeIDTokens{}
			id := newTestIdentity(envMap{EnvAzureFederation: raw}, tokens)
			_, err := id.PrepareAzure(context.Background(), t.TempDir())
			if err == nil || errors.Is(err, ErrCrossCloudNotConfigured) {
				t.Fatalf("PrepareAzure err = %v, want a configuration error", err)
			}
			if len(tokens.audiences) != 0 {
				t.Errorf("no ID token may be requested with bad settings")
			}
		})
	}
}

// PrepareAzure writes the service account's ID token for Entra's exchange
// audience, and the azurerm OIDC settings; never a client secret or account key.
func TestPrepareAzureWritesTheFederationToken(t *testing.T) {
	tokens := &fakeIDTokens{}
	id := newTestIdentity(federation(AzureFederation{TenantID: testTenant, ClientID: testClient, SubscriptionID: testSub}), tokens)
	dir := t.TempDir()
	env, err := id.PrepareAzure(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens.audiences) != 1 || tokens.audiences[0] != "api://AzureADTokenExchange" {
		t.Errorf("ID token audiences = %v, want [api://AzureADTokenExchange]", tokens.audiences)
	}
	file := filepath.Join(dir, azureTokenFile)
	want := map[string]string{
		"ARM_USE_OIDC":                        "true",
		"ARM_OIDC_TOKEN_FILE_PATH":            file,
		"ARM_CLIENT_ID":                       testClient,
		"ARM_TENANT_ID":                       testTenant,
		"ARM_SUBSCRIPTION_ID":                 testSub,
		"ARM_USE_AZUREAD":                     "true",
		"ARM_STORAGE_USE_AZUREAD":             "true",
		"ARM_USE_CLI":                         "false",
		"ARM_USE_MSI":                         "false",
		"ARM_RESOURCE_PROVIDER_REGISTRATIONS": "none",
		"ARM_SKIP_PROVIDER_REGISTRATION":      "true",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	for k, v := range env {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected variable %s=%q", k, v)
		}
		for _, s := range []string{"SECRET", "ACCESS_KEY", "SAS_TOKEN", "CERTIFICATE", "PASSWORD"} {
			if strings.Contains(k, s) {
				t.Errorf("PrepareAzure must not set %s", k)
			}
		}
		if strings.Contains(v, testIDToken) {
			t.Errorf("the token must be passed in a file, not in %s", k)
		}
	}
	b, err := os.ReadFile(file) // #nosec G304 -- the test's own temporary directory
	if err != nil || string(b) != testIDToken {
		t.Fatalf("token file = %q, %v", b, err)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %v, want 0600", info.Mode().Perm())
	}

	// Without a subscription the variable is left out, not set empty.
	env, err = newTestIdentity(federation(AzureFederation{TenantID: testTenant, ClientID: testClient}), &fakeIDTokens{}).PrepareAzure(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := env["ARM_SUBSCRIPTION_ID"]; ok {
		t.Errorf("ARM_SUBSCRIPTION_ID must be absent without a subscription")
	}
}

func TestPrepareAzureFailsWithoutAToken(t *testing.T) {
	for name, tokens := range map[string]*fakeIDTokens{
		"metadata error": {err: errors.New("metadata server unreachable")},
	} {
		t.Run(name, func(t *testing.T) {
			id := newTestIdentity(federation(AzureFederation{TenantID: testTenant, ClientID: testClient}), tokens)
			dir := t.TempDir()
			if _, err := id.PrepareAzure(context.Background(), dir); err == nil {
				t.Fatal("PrepareAzure must fail without an ID token")
			}
			if _, err := os.Stat(filepath.Join(dir, azureTokenFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("no token file may be written on failure")
			}
		})
	}
	for name, tok := range map[string]string{
		"not a jwt":      "not-a-jwt",
		"bad payload":    "eyJhbGciOiJSUzI1NiJ9.***.c2ln",
		"no expiry":      testJWT(`{"sub":"123"}`),
		"expiry not set": testJWT(`{"sub":"123","exp":0}`),
	} {
		t.Run(name, func(t *testing.T) {
			id := newTestIdentity(federation(AzureFederation{TenantID: testTenant, ClientID: testClient}), &fakeIDTokens{})
			id.idToken = func(context.Context, string) (string, error) { return tok, nil }
			if _, err := id.PrepareAzure(context.Background(), t.TempDir()); err == nil {
				t.Fatal("PrepareAzure must refuse something that is not an ID token")
			}
		})
	}
}

func testJWT(payload string) string {
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".c2ln"
}

// The Google ID token lasts one hour and the azurerm provider reads it once,
// so it must outlive the run: PrepareAzure refuses a token that expires before
// the run's deadline (with a little slack for clock differences), and one that
// has already expired, instead of letting the plan fail part way.
func TestPrepareAzureRefusesATokenThatWouldExpireDuringTheRun(t *testing.T) {
	start := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	issuedAt := start.Add(30 * time.Second) // the runner asks just after the time limit starts
	hourToken := testJWT(fmt.Sprintf(`{"sub":"123","iat":%d,"exp":%d}`, issuedAt.Unix(), issuedAt.Add(time.Hour).Unix()))
	cases := []struct {
		name     string
		tok      string
		deadline time.Duration // after start; 0 means no deadline
		wantErr  bool
	}{
		{"a 60 minute run fits a fresh token", hourToken, 60 * time.Minute, false},
		{"no deadline", hourToken, 0, false},
		{"within the clock slack", hourToken, 62 * time.Minute, false},
		{"a 120 minute run outlives it", hourToken, 120 * time.Minute, true},
		{"a token close to expiry", testJWT(fmt.Sprintf(`{"exp":%d}`, start.Add(10*time.Minute).Unix())), 30 * time.Minute, true},
		{"an expired token", testJWT(fmt.Sprintf(`{"exp":%d}`, start.Add(-time.Minute).Unix())), 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := newTestIdentity(federation(AzureFederation{TenantID: testTenant, ClientID: testClient}), &fakeIDTokens{})
			id.idToken = func(context.Context, string) (string, error) { return c.tok, nil }
			id.now = func() time.Time { return issuedAt }
			ctx := context.Background()
			if c.deadline > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, start.Add(c.deadline))
				defer cancel()
			}
			dir := t.TempDir()
			_, err := id.PrepareAzure(ctx, dir)
			if (err != nil) != c.wantErr {
				t.Fatalf("PrepareAzure err = %v, want error %v", err, c.wantErr)
			}
			_, statErr := os.Stat(filepath.Join(dir, azureTokenFile))
			if c.wantErr && !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("no token file may be written for a refused token")
			}
			if !c.wantErr && statErr != nil {
				t.Errorf("token file: %v", statErr)
			}
		})
	}
}

// fakeAzure plays Entra (OpenID discovery and the token endpoint) and Blob
// Storage for one workspace identity, and checks the federation the runner
// performs: the Google ID token as client assertion, the identity's client ID,
// and the storage token on the blob request.
type fakeAzure struct {
	t     *testing.T
	url   string
	blobs map[string]bool // account/container/key -> exists
	mu    sync.Mutex
	posts int
}

func (a *fakeAzure) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration"):
		base := a.url + "/" + testTenant
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_endpoint":         base + "/oauth2/v2.0/token",
			"authorization_endpoint": base + "/oauth2/v2.0/authorize",
			"issuer":                 base + "/v2.0",
		})
	case r.Method == http.MethodPost && r.URL.Path == "/"+testTenant+"/oauth2/v2.0/token":
		a.mu.Lock()
		a.posts++
		a.mu.Unlock()
		_ = r.ParseForm()
		want := map[string]string{
			"client_id":             testClient,
			"client_assertion":      testIDToken,
			"client_assertion_type": "urn:ietf:params:oauth:client-assertion-type:jwt-bearer",
			"grant_type":            "client_credentials",
		}
		for k, v := range want {
			if got := r.PostForm.Get(k); got != v {
				a.t.Errorf("token request %s = %q, want %q", k, got, v)
			}
		}
		if s := r.PostForm.Get("scope"); !strings.Contains(s, "https://storage.azure.com/.default") {
			a.t.Errorf("token request scope = %q", s)
		}
		if r.PostForm.Get("client_secret") != "" {
			a.t.Error("no client secret may be sent")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "storage-token", "token_type": "Bearer", "expires_in": 3600})
	case r.Method == http.MethodHead && strings.HasPrefix(r.URL.Path, "/blob/"):
		if r.Header.Get("Authorization") != "Bearer storage-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if a.blobs[strings.TrimPrefix(r.URL.Path, "/blob/")] {
			w.Header().Set("Content-Length", "10")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("x-ms-error-code", "BlobNotFound")
		w.WriteHeader(http.StatusNotFound)
	default:
		a.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected", http.StatusNotFound)
	}
}

// StateExists for azurerm state on the GCP host: Google ID token -> Entra
// client assertion for the workspace's managed identity -> blob properties.
func TestAzureStateExistsThroughFederation(t *testing.T) {
	a := &fakeAzure{t: t, blobs: map[string]bool{"statestore/tfstate/payments-dev/app/terraform.tfstate": true}}
	srv := httptest.NewTLSServer(a)
	defer srv.Close()
	a.url = srv.URL

	tokens := &fakeIDTokens{}
	id := newTestIdentity(federation(AzureFederation{TenantID: testTenant, ClientID: testClient}), tokens)
	id.blobURL = func(account, container string) string { return srv.URL + "/blob/" + account + "/" + container }
	id.azureOptions = azidentity.ClientAssertionCredentialOptions{
		ClientOptions: azcore.ClientOptions{
			Cloud:     cloud.Configuration{ActiveDirectoryAuthorityHost: srv.URL + "/", Services: cloud.AzurePublic.Services},
			Transport: srv.Client(),
		},
		DisableInstanceDiscovery: true,
	}

	ok, err := id.StateExists(context.Background(), model.StateRef{Backend: model.BackendAzureRM, Account: "statestore", Container: "tfstate", Key: "payments-dev/app/terraform.tfstate"})
	if err != nil || !ok {
		t.Fatalf("StateExists(existing) = %v, %v", ok, err)
	}
	ok, err = id.StateExists(context.Background(), model.StateRef{Backend: model.BackendAzureRM, Account: "statestore", Container: "tfstate", Key: "payments-dev/fresh/terraform.tfstate"})
	if err != nil || ok {
		t.Fatalf("StateExists(absent) = %v, %v", ok, err)
	}
	if a.posts == 0 {
		t.Fatal("the blob lookup must use a token from the federation")
	}
	for _, aud := range tokens.audiences {
		if aud != AzureTokenExchangeAudience {
			t.Errorf("ID token requested for %q", aud)
		}
	}
	for _, bad := range []model.StateRef{
		{Backend: model.BackendAzureRM, Account: "evil.example.com/x", Container: "tfstate", Key: "k"},
		{Backend: model.BackendAzureRM, Account: "statestore", Container: "UPPER", Key: "k"},
		{Backend: model.BackendAzureRM, Account: "statestore", Container: "tfstate", Key: ""},
		{Backend: "s3", Account: "statestore", Container: "tfstate", Key: "k"},
	} {
		if _, err := id.StateExists(context.Background(), bad); err == nil {
			t.Errorf("StateExists(%+v) must fail", bad)
		}
	}
}
