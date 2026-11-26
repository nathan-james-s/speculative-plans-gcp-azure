package api

import (
	"io"
	"net/http"
	"testing"
)

func TestHealthzNeedsNoToken(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodGet, "/healthz", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// Every route in the contract must be mounted, including the path with a colon, and
// none may be reachable without a token.
func TestContractRoutesAreMountedAndAuthenticated(t *testing.T) {
	h := newHarness(t)
	routes := []struct{ method, path string }{
		{http.MethodGet, "/v1/whoami"},
		{http.MethodPost, "/v1/workspaces:resolve"},
		{http.MethodPost, "/v1/bundles"},
		{http.MethodPut, "/v1/bundles/abc/content"},
		{http.MethodPost, "/v1/runs"},
		{http.MethodGet, "/v1/runs"},
		{http.MethodGet, "/v1/runs/r1"},
		{http.MethodGet, "/v1/runs/r1/events"},
		{http.MethodGet, "/v1/runs/r1/result"},
		{http.MethodGet, "/v1/units?bundle_digest=abc"},
		{http.MethodPost, "/mcp"},
	}
	for _, rt := range routes {
		if p := h.problem(rt.method, rt.path, "", nil); p.Status != http.StatusUnauthorized || p.Check != "authentication" {
			t.Errorf("%s %s without a token: %+v", rt.method, rt.path, p)
		}
		resp := h.do(rt.method, rt.path, dev, nil)
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode == http.StatusNotFound && resp.Header.Get("Content-Type") != "application/problem+json" ||
			resp.StatusCode == http.StatusMethodNotAllowed {
			t.Errorf("%s %s: route not mounted (status %d)", rt.method, rt.path, resp.StatusCode)
		}
	}
}

func TestUnknownRouteIs404(t *testing.T) {
	h := newHarness(t)
	resp := h.do(http.MethodGet, "/v1/nope", dev, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}
