package azure

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const (
	testAudience = "api://00000000-0000-0000-0000-00000000000a/specplan-gcp-state"
	testProvider = "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/specplan-entra/providers/entra"
	testSA       = "specplan-xc-payments@example-project.iam.gserviceaccount.com"
)

func federationEnv(f GCPFederation, extra envMap) func(string) string {
	b, _ := json.Marshal(f)
	m := envMap{EnvGCPFederation: string(b)}
	for k, v := range extra {
		m[k] = v
	}
	return m.Get
}

var testFederation = GCPFederation{Audience: testAudience, Provider: testProvider, ServiceAccount: testSA}

// A workspace without gcs state has no federation settings: PrepareGCP says so
// with ErrCrossCloudNotConfigured, which the runner treats as "no GCP state
// here", and StateExists refuses gcs state instead of trying an ambient login.
func TestPrepareGCPNotConfigured(t *testing.T) {
	r := NewRunnerIdentity(&fakeCred{}, "cid", "tid", "")
	r.getenv = envMap{}.Get
	if _, err := r.PrepareGCP(context.Background(), t.TempDir()); !errors.Is(err, ErrCrossCloudNotConfigured) {
		t.Fatalf("PrepareGCP err = %v, want ErrCrossCloudNotConfigured", err)
	}
	if _, err := r.StateExists(context.Background(), model.StateRef{Backend: model.BackendGCS, Bucket: "b", Key: "p"}); !errors.Is(err, ErrCrossCloudNotConfigured) {
		t.Fatalf("StateExists(gcs) err = %v, want ErrCrossCloudNotConfigured", err)
	}
}

// Settings come from the deployment, but a malformed value must fail loudly
// rather than send a token to an unexpected place.
func TestGCPFederationRejectsMalformedSettings(t *testing.T) {
	bad := map[string]string{
		"not json":         `{`,
		"unknown field":    `{"audience":"` + testAudience + `","provider":"` + testProvider + `","service_account":"` + testSA + `","credential":"x"}`,
		"https audience":   `{"audience":"https://example.com/x","provider":"` + testProvider + `","service_account":"` + testSA + `"}`,
		"audience query":   `{"audience":"api://x?resource=y","provider":"` + testProvider + `","service_account":"` + testSA + `"}`,
		"audience dots":    `{"audience":"api://x/../y","provider":"` + testProvider + `","service_account":"` + testSA + `"}`,
		"provider host":    `{"audience":"` + testAudience + `","provider":"//iam.example.com/projects/1/locations/global/workloadIdentityPools/pool/providers/prov","service_account":"` + testSA + `"}`,
		"provider project": `{"audience":"` + testAudience + `","provider":"//iam.googleapis.com/projects/my-project/locations/global/workloadIdentityPools/pool/providers/prov","service_account":"` + testSA + `"}`,
		"default SA":       `{"audience":"` + testAudience + `","provider":"` + testProvider + `","service_account":"123-compute@developer.gserviceaccount.com"}`,
		"empty SA":         `{"audience":"` + testAudience + `","provider":"` + testProvider + `","service_account":""}`,
	}
	for name, raw := range bad {
		t.Run(name, func(t *testing.T) {
			r := NewRunnerIdentity(&fakeCred{}, "cid", "tid", "")
			r.getenv = envMap{EnvGCPFederation: raw}.Get
			_, err := r.PrepareGCP(context.Background(), t.TempDir())
			if err == nil || errors.Is(err, ErrCrossCloudNotConfigured) {
				t.Fatalf("PrepareGCP err = %v, want a configuration error", err)
			}
		})
	}
}

// PrepareGCP writes a URL-sourced external_account configuration that holds no
// secret, and serves the Entra token for the audience application, and only
// that, on loopback while the run lasts.
func TestPrepareGCPWritesURLSourcedConfig(t *testing.T) {
	cred := &fakeCred{}
	r := NewRunnerIdentity(cred, "cid", "tid", "")
	r.getenv = federationEnv(testFederation, envMap{"IDENTITY_HEADER": "secret-identity-header"})
	ctx, cancel := context.WithCancel(context.Background())
	dir := t.TempDir()
	env, err := r.PrepareGCP(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, gcpCredentialFile)
	if len(env) != 1 || env["GOOGLE_APPLICATION_CREDENTIALS"] != file {
		t.Fatalf("env = %v, want only GOOGLE_APPLICATION_CREDENTIALS=%s", env, file)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("credential configuration mode = %v, want 0600", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(file) // #nosec G304 -- the test's own temporary directory
	for _, s := range []string{"secret-identity-header", "tok-", "private_key", "client_secret"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("credential configuration must hold no secret, found %q", s)
		}
	}
	var c struct {
		Type             string `json:"type"`
		Audience         string `json:"audience"`
		SubjectTokenType string `json:"subject_token_type"`
		TokenURL         string `json:"token_url"`
		Impersonation    string `json:"service_account_impersonation_url"`
		Source           struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Format  struct {
				Type  string `json:"type"`
				Field string `json:"subject_token_field_name"`
			} `json:"format"`
			File string `json:"file"`
		} `json:"credential_source"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{ // #nosec G101 -- expected configuration, no secret
		"type":               "external_account",
		"audience":           testProvider,
		"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
		"token_url":          "https://sts.googleapis.com/v1/token",
		"impersonation":      "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + testSA + ":generateAccessToken",
		"format":             "json/access_token",
	}
	got := map[string]string{
		"type": c.Type, "audience": c.Audience, "subject_token_type": c.SubjectTokenType, "token_url": c.TokenURL,
		"impersonation": c.Impersonation, "format": c.Source.Format.Type + "/" + c.Source.Format.Field,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if c.Source.File != "" {
		t.Errorf("the subject token must come from a URL, not a file")
	}
	u, err := url.Parse(c.Source.URL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		t.Fatalf("subject token URL = %q, want a loopback address", c.Source.URL)
	}

	// The tools' request, with the configured header: the Entra token for the
	// audience application.
	status, body := get(t, c.Source.URL, nil, c.Source.Headers["Metadata"] == "true")
	if status != http.StatusOK {
		t.Fatalf("subject token status = %d (%s)", status, body)
	}
	var tok map[string]string
	if err := json.Unmarshal(body, &tok); err != nil || tok["access_token"] != "tok-"+testAudience+"/.default" {
		t.Fatalf("subject token = %s, want the audience application's token", body)
	}
	// No other scope can be asked for, and a request without the header (a
	// browser, a redirect) is refused.
	if status, _ := get(t, c.Source.URL, url.Values{"resource": {"https://management.azure.com/"}}, true); status != http.StatusOK {
		t.Errorf("a query must not change the endpoint's answer, status %d", status)
	}
	if status, _ := get(t, c.Source.URL, nil, false); status != http.StatusBadRequest {
		t.Errorf("request without the Metadata header: status %d, want 400", status)
	}
	if status, _ := get(t, strings.Replace(c.Source.URL, subjectTokenPath, tokenPath, 1), nil, true); status != http.StatusBadRequest {
		t.Errorf("another path: status %d, want 400", status)
	}
	cred.mu.Lock()
	for _, s := range cred.scopes {
		if s != testAudience+"/.default" {
			t.Errorf("token requested for scope %q; only the audience application is allowed", s)
		}
	}
	cred.mu.Unlock()

	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := http.Get(c.Source.URL); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the subject token endpoint must stop when the run's context ends")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fakeGoogle plays Google's STS, IAM Credentials, and Cloud Storage for one
// workspace, and checks every step of the federation the runner performs.
type fakeGoogle struct {
	t       *testing.T
	mu      sync.Mutex
	objects map[string]bool // bucket/object -> exists
	calls   []string
}

func (g *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	g.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sts":
		_ = r.ParseForm()
		want := map[string]string{ // #nosec G101 -- expected request fields, no secret
			"grant_type":           "urn:ietf:params:oauth:grant-type:token-exchange",
			"audience":             testProvider,
			"subject_token_type":   "urn:ietf:params:oauth:token-type:jwt",
			"subject_token":        "tok-" + testAudience + "/.default",
			"requested_token_type": "urn:ietf:params:oauth:token-type:access_token",
		}
		for k, v := range want {
			if got := r.PostForm.Get(k); got != v {
				g.t.Errorf("STS %s = %q, want %q", k, got, v)
				http.Error(w, "bad exchange", http.StatusBadRequest)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "federated", "issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "token_type": "Bearer", "expires_in": 3600}) // #nosec G101 -- a fake token
	case r.Method == http.MethodPost && r.URL.Path == "/iam/"+testSA+":generateAccessToken":
		if r.Header.Get("Authorization") != "Bearer federated" {
			http.Error(w, "not the federated token", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "sa-token", "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/storage/v1/b/"):
		if r.Header.Get("Authorization") != "Bearer sa-token" {
			http.Error(w, "not the service account's token", http.StatusUnauthorized)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/storage/v1/b/")
		bucket, obj, _ := strings.Cut(rest, "/o/")
		if g.objects[bucket+"/"+obj] {
			_ = json.NewEncoder(w).Encode(map[string]any{"bucket": bucket, "name": obj, "generation": "1"})
			return
		}
		http.Error(w, `{"error":{"code":404,"message":"No such object"}}`, http.StatusNotFound)
	default:
		http.Error(w, "unexpected request", http.StatusNotFound)
	}
}

// StateExists for gcs state on the Azure host goes Entra token -> STS ->
// service account impersonation -> object metadata, with nothing stored.
func TestGCSStateExistsThroughFederation(t *testing.T) {
	g := &fakeGoogle{t: t, objects: map[string]bool{"state-bucket/payments-dev/app/default.tfstate": true}}
	srv := httptest.NewServer(g)
	defer srv.Close()

	cred := &fakeCred{}
	r := NewRunnerIdentity(cred, "cid", "tid", "")
	r.getenv = federationEnv(testFederation, nil)
	r.google = googleEndpoints{sts: srv.URL + "/sts", impersonation: srv.URL + "/iam/", storage: srv.URL + "/storage/v1/"}

	ok, err := r.StateExists(context.Background(), model.StateRef{Backend: model.BackendGCS, Bucket: "state-bucket", Key: "payments-dev/app"})
	if err != nil || !ok {
		t.Fatalf("StateExists(existing) = %v, %v", ok, err)
	}
	ok, err = r.StateExists(context.Background(), model.StateRef{Backend: model.BackendGCS, Bucket: "state-bucket", Key: "payments-dev/fresh"})
	if err != nil || ok {
		t.Fatalf("StateExists(absent) = %v, %v", ok, err)
	}
	for _, bad := range []model.StateRef{
		{Backend: model.BackendGCS, Bucket: "", Key: "k"},
		{Backend: model.BackendGCS, Bucket: "a/b", Key: "k"},
	} {
		if _, err := r.StateExists(context.Background(), bad); err == nil {
			t.Errorf("StateExists(%+v) must fail", bad)
		}
	}
	// The tokens are reused across lookups: one exchange, one impersonation.
	g.mu.Lock()
	defer g.mu.Unlock()
	n := map[string]int{}
	for _, c := range g.calls {
		n[c]++
	}
	if n["POST /sts"] != 1 || n["POST /iam/"+testSA+":generateAccessToken"] != 1 {
		t.Errorf("calls = %v, want one exchange and one impersonation", g.calls)
	}
}
