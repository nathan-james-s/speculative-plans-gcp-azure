package azure

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// tokenPath is the path of the Azure instance metadata token endpoint, which the
// azurerm provider calls when ARM_USE_MSI is set.
const tokenPath = "/metadata/identity/oauth2/token"

// startTokenEndpoint serves managed-identity tokens on a loopback address in the
// instance metadata (IMDS) protocol, and returns its URL. It stops when ctx ends.
//
// Why: Container Apps has no IMDS endpoint. Its identity endpoint needs an
// X-IDENTITY-HEADER, which the azurerm provider (5.14) can't send, so the
// provider fails to authenticate (spike T042). The OpenTofu azurerm backend
// uses the Azure SDK, which handles Container Apps itself. The endpoint gives
// out tokens for the runner's own identity only; anything in the container
// could already get those from IDENTITY_ENDPOINT, so it adds no access.
func startTokenEndpoint(ctx context.Context, cred azcore.TokenCredential, clientID string) (string, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	srv := &http.Server{
		Handler:           tokenHandler(cred, clientID),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() { _ = srv.Serve(ln) }()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	return "http://" + ln.Addr().String() + tokenPath, nil
}

type imdsToken struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Resource    string `json:"resource"`
	ClientID    string `json:"client_id"`
	ExpiresIn   string `json:"expires_in"`
	ExpiresOn   string `json:"expires_on"`
}

func tokenHandler(cred azcore.TokenCredential, clientID string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The Metadata header is IMDS's guard against forged requests from
		// browsers and redirects; require it like IMDS does.
		if r.Method != http.MethodGet || r.URL.Path != tokenPath || r.Header.Get("Metadata") != "true" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		q := r.URL.Query()
		if id := q.Get("client_id"); id != "" && !strings.EqualFold(id, clientID) {
			http.Error(w, "unknown identity", http.StatusBadRequest)
			return
		}
		resource := q.Get("resource")
		u, err := url.Parse(resource)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			http.Error(w, "resource must be an https URL", http.StatusBadRequest)
			return
		}
		tok, err := cred.GetToken(r.Context(), policy.TokenRequestOptions{
			Scopes: []string{strings.TrimRight(resource, "/") + "/.default"},
		})
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, context.Canceled) {
				status = http.StatusServiceUnavailable
			}
			// The error text can name the identity but carries no secret.
			http.Error(w, "token request failed", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// Returning the token is this endpoint's purpose; it listens on loopback only.
		_ = json.NewEncoder(w).Encode(imdsToken{ //nolint:gosec // G117: see above
			AccessToken: tok.Token,
			TokenType:   "Bearer",
			Resource:    resource,
			ClientID:    clientID,
			ExpiresIn:   strconv.FormatInt(int64(time.Until(tok.ExpiresOn).Seconds()), 10),
			ExpiresOn:   strconv.FormatInt(tok.ExpiresOn.Unix(), 10),
		})
	})
}
