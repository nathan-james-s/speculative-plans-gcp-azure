package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

func TestGCPOutputs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "out.json")
	if err := os.WriteFile(p, []byte(`{
  "api_url": {"value": "https://cfg-api-123456789012.us-central1.run.app"},
  "crosscloud_inputs": {"value": {"project_id": "example-project", "project_number": "123456789012"}}
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var cfg permcheck.GCPConfig
	if err := fromGCPOutputs(p, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Project != "example-project" || cfg.Name != "cfg" || cfg.Region != "us-central1" {
		t.Fatalf("got %+v", cfg)
	}
	// Flags win over outputs.
	cfg = permcheck.GCPConfig{Name: "other"}
	if err := fromGCPOutputs(p, &cfg); err != nil || cfg.Name != "other" {
		t.Fatalf("got %+v, %v", cfg, err)
	}
	if err := os.WriteFile(p, []byte(`{"api_url": {"value": "https://example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fromGCPOutputs(p, &cfg); err == nil {
		t.Fatal("a URL that is not a deploy/gcp API was accepted")
	}
}

func TestGCPNeedsAnExplicitCredential(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-host", "gcp", "-project", "p", "-region", "us-central1", "-name", "cfg"}, &out, &errOut,
		func(string) string { return "" })
	if code != 2 || !strings.Contains(errOut.String(), "GOOGLE_APPLICATION_CREDENTIALS") {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	// An authorized-user file (a person's gcloud login) is refused.
	p := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(p, []byte(`{"type":"authorized_user","client_id":"x","client_secret":"y","refresh_token":"z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	code = run(context.Background(), []string{"-host", "gcp", "-project", "p", "-region", "us-central1", "-name", "cfg"}, &out, &errOut,
		func(k string) string {
			if k == "GOOGLE_APPLICATION_CREDENTIALS" {
				return p
			}
			return ""
		})
	if code != 2 || !strings.Contains(errOut.String(), "authorized_user") {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

func TestUnknownHost(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-host", "aws"}, &out, &errOut, func(string) string { return "" }); code != 2 {
		t.Fatalf("exit %d", code)
	}
}
