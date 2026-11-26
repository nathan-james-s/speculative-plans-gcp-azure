package azure

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type fakeCred struct {
	mu     sync.Mutex
	scopes []string
}

func (f *fakeCred) GetToken(_ context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scopes = append(f.scopes, o.Scopes...)
	return azcore.AccessToken{Token: "tok-" + o.Scopes[0], ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func get(t *testing.T, endpoint string, q url.Values, metadata bool) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if metadata {
		req.Header.Set("Metadata", "true")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// The response must parse the way the azurerm provider's managed identity
// client (hashicorp/go-azure-sdk, sdk/auth/managed_identity_authorizer.go)
// parses it: access_token, token_type, and expires_in as a string of seconds.
func TestTokenEndpointSpeaksIMDS(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cred := &fakeCred{}
	endpoint, err := startTokenEndpoint(ctx, cred, "cid-1")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(endpoint)
	if h := u.Hostname(); h != "127.0.0.1" {
		t.Fatalf("endpoint must listen on loopback only, got %q", h)
	}

	q := url.Values{"api-version": {"2018-02-01"}, "resource": {"https://management.azure.com/"}, "client_id": {"cid-1"}}
	code, body := get(t, endpoint, q, true)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	var res struct {
		AccessToken string      `json:"access_token"`
		TokenType   string      `json:"token_type"`
		ExpiresIn   interface{} `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	exp, ok := res.ExpiresIn.(string)
	secs, _ := strconv.Atoi(exp)
	if res.AccessToken != "tok-https://management.azure.com/.default" || res.TokenType != "Bearer" || !ok || secs < 3500 || secs > 3600 {
		t.Fatalf("response = %+v", res)
	}

	// Refusals.
	if code, _ := get(t, endpoint, q, false); code != http.StatusBadRequest {
		t.Errorf("without the Metadata header: status %d, want 400", code)
	}
	other := url.Values{"resource": {"https://management.azure.com/"}, "client_id": {"someone-else"}}
	if code, _ := get(t, endpoint, other, true); code != http.StatusBadRequest {
		t.Errorf("another identity's client ID: status %d, want 400", code)
	}
	for _, r := range []string{"", "http://management.azure.com/", "not a url", "file:///etc/passwd"} {
		if code, _ := get(t, endpoint, url.Values{"resource": {r}}, true); code != http.StatusBadRequest {
			t.Errorf("resource %q: status %d, want 400", r, code)
		}
	}
	if len(cred.scopes) != 1 {
		t.Errorf("refused requests must not reach the credential; scopes = %v", cred.scopes)
	}

	// The endpoint stops with its context.
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(endpoint) //nolint:gosec // the loopback endpoint under test
		if err != nil {
			break
		}
		_ = resp.Body.Close()
		if time.Now().After(deadline) {
			t.Fatal("endpoint still serving after its context ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
