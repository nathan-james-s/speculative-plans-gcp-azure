package permcheck

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type scopeRecorder struct{ scopes []string }

func (r *scopeRecorder) GetToken(_ context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	r.scopes = append(r.scopes, o.Scopes...)
	return azcore.AccessToken{Token: "t"}, nil
}

type okTransport struct{}

func (okTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
}

// Each endpoint gets a token for its own audience.
func TestAzureRESTPicksTheTokenAudience(t *testing.T) {
	for url, want := range map[string]string{
		ARMEndpoint + "/subscriptions/s":                armScope,
		GraphEndpoint + "/servicePrincipals":            graphScope,
		LogAnalyticsEndpoint + "/workspaces/w/query":    logAnalyticsScope,
		LogAnalyticsEndpoint + "/subscriptions/s/query": logAnalyticsScope,
	} {
		rec := &scopeRecorder{}
		c := &AzureREST{Cred: rec, HTTP: &http.Client{Transport: okTransport{}}}
		if err := c.Do(context.Background(), http.MethodGet, url, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(rec.scopes) != 1 || rec.scopes[0] != want {
			t.Errorf("%s: scopes %v, want %s", url, rec.scopes, want)
		}
	}
}
