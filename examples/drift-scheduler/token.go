package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Tokens come from the workload identity of the cloud the job runs in, never
// from a stored secret:
//
//	azure  a managed identity: the endpoint Container Apps, App Service, and
//	       Functions provide (IDENTITY_ENDPOINT, IDENTITY_HEADER), else the
//	       instance metadata service of a virtual machine
//	gcp    the metadata server's ID token for the job's service account (Cloud
//	       Run, Compute Engine, GKE with Workload Identity)
//	env    SPECPLAN_TOKEN, a token obtained by something else; for local tests
//
// A token is fetched again after refreshAfter, well inside the lifetime of the
// tokens both clouds issue, so a long wait never sends an expired one.
const refreshAfter = 5 * time.Minute

type tokenSource interface {
	token(ctx context.Context) (string, error)
}

func newTokenSource(o options, getenv func(string) string) (tokenSource, error) {
	aud := o.audience
	if aud == "" {
		aud = o.api
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	var fetch func(context.Context) (string, error)
	switch o.tokenSource {
	case "azure":
		fetch = azureToken(hc, aud, o.clientID, getenv("IDENTITY_ENDPOINT"), getenv("IDENTITY_HEADER"))
	case "gcp":
		fetch = gcpToken(hc, aud)
	case "env":
		fetch = func(context.Context) (string, error) {
			if t := strings.TrimSpace(getenv("SPECPLAN_TOKEN")); t != "" {
				return t, nil
			}
			return "", errors.New("SPECPLAN_TOKEN is empty")
		}
	default:
		return nil, fmt.Errorf("-token-source must be azure, gcp, or env, not %q", o.tokenSource)
	}
	return &cachedToken{fetch: fetch}, nil
}

type cachedToken struct {
	fetch func(context.Context) (string, error)

	mu  sync.Mutex
	tok string
	at  time.Time
}

func (c *cachedToken) token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tok != "" && time.Since(c.at) < refreshAfter {
		return c.tok, nil
	}
	tok, err := c.fetch(ctx)
	if err != nil {
		return "", err
	}
	c.tok, c.at = tok, time.Now()
	return tok, nil
}

// azureToken asks the managed identity endpoint for a token for resource.
func azureToken(hc *http.Client, resource, clientID, endpoint, header string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		q := url.Values{"resource": {resource}}
		if clientID != "" {
			q.Set("client_id", clientID)
		}
		var u string
		hdr := http.Header{}
		if endpoint != "" && header != "" {
			q.Set("api-version", "2019-08-01")
			u = endpoint + "?" + q.Encode()
			hdr.Set("X-IDENTITY-HEADER", header)
		} else {
			q.Set("api-version", "2018-02-01")
			u = "http://169.254.169.254/metadata/identity/oauth2/token?" + q.Encode()
			hdr.Set("Metadata", "true")
		}
		body, err := get(ctx, hc, u, hdr)
		if err != nil {
			return "", fmt.Errorf("managed identity: %w", err)
		}
		var out struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
			return "", errors.New("managed identity: no access_token in the response")
		}
		return out.AccessToken, nil
	}
}

// gcpToken asks the metadata server for an ID token with the given audience.
func gcpToken(hc *http.Client, audience string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		u := "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?" +
			url.Values{"audience": {audience}, "format": {"full"}}.Encode()
		body, err := get(ctx, hc, u, http.Header{"Metadata-Flavor": {"Google"}})
		if err != nil {
			return "", fmt.Errorf("metadata server: %w", err)
		}
		tok := strings.TrimSpace(string(body))
		if tok == "" {
			return "", errors.New("metadata server: empty token")
		}
		return tok, nil
	}
}

func get(ctx context.Context, hc *http.Client, u string, hdr http.Header) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header = hdr
	resp, err := hc.Do(req) // #nosec G704 -- a fixed metadata endpoint, or the one the platform sets
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		// The body may echo the request; it holds no token, but keep it out of
		// logs anyway.
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}
