package conformance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

type staticCred struct{}

func (staticCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "t"}, nil
}

// A credential the run added is gone once an offboarding apply deleted its
// identity: removing it then is done, not a failure. Any other refusal still
// fails the cleanup.
func TestDeleteIfPresent(t *testing.T) {
	for _, c := range []struct {
		status  int
		body    string
		wantErr bool
	}{
		{http.StatusOK, "", false},
		{http.StatusNoContent, "", false},
		{http.StatusNotFound, `{"error":{"code":"ParentResourceNotFound","message":"parent gone"}}`, false},
		{http.StatusForbidden, `{"error":{"code":"AuthorizationFailed","message":"no"}}`, true},
		{http.StatusConflict, `{"error":{"code":"Conflict","message":"busy"}}`, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete {
				t.Errorf("method %s", r.Method)
			}
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		rest := &permcheck.AzureREST{Cred: staticCred{}, HTTP: srv.Client()}
		err := deleteIfPresent(context.Background(), rest, srv.URL+"/x/federatedIdentityCredentials/conformance-run")
		if (err != nil) != c.wantErr {
			t.Errorf("HTTP %d: err %v, want error %v", c.status, err, c.wantErr)
		}
		srv.Close()
	}
}
