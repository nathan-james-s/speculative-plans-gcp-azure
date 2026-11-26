package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

func gcpRunnerConfig() config.Runner {
	return config.Runner{
		Common: config.Common{Host: config.HostGCP, Profile: "minimal",
			Stores: map[string]string{"blobs": "specplan-platform-abc", "secrets": "projects/p1-proj"}}, //nolint:gosec // resource names, no secret
		Workspace: "payments-dev",
		Mode:      config.ModeWarm,
		RunClaim:  true,
	}
}

func TestGCPWarmSourceIsRegistered(t *testing.T) {
	if warmSources[config.HostGCP] == nil {
		t.Fatal("the GCP host has no warm offer source")
	}
}

func TestGCPWarmSourceRefusesBadSettings(t *testing.T) {
	noID := func(context.Context) (string, error) { return "", errors.New("no metadata server") }
	for name, c := range map[string]struct {
		sub    string
		stores map[string]string
		want   string
	}{
		"no subscription":      {"", nil, "SPECPLAN_WARM_SUBSCRIPTION is required"},
		"not a subscription":   {"projects/p1-proj/topics/x-warm", nil, "projects/<project>/subscriptions/<name>"},
		"another project":      {"projects/other-proj/subscriptions/x-warm", nil, "not the platform's"},
		"stores without blobs": {"projects/p1-proj/subscriptions/x-warm", map[string]string{"secrets": "projects/p1-proj"}, "bucket name"}, //nolint:gosec // resource names, no secret
	} {
		cfg := gcpRunnerConfig()
		if c.stores != nil {
			cfg.Stores = c.stores
		}
		getenv := func(k string) string {
			if k == "SPECPLAN_WARM_SUBSCRIPTION" {
				return c.sub
			}
			return ""
		}
		_, err := gcpWarmSource(context.Background(), cfg, getenv, noID)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", name, err, c.want)
		}
	}
}

func TestGCPInstanceName(t *testing.T) {
	id := strings.Repeat("0", 40) + "abcdef0123456789abcdef01"
	getenv := func(k string) string {
		if k == "CLOUD_RUN_WORKER_POOL" {
			return "specplan-wp-payments-dev"
		}
		return ""
	}
	got := gcpInstance(context.Background(), getenv, func(context.Context) (string, error) { return id, nil })
	if got != "specplan-wp-payments-dev/abcdef0123456789abcdef01" {
		t.Fatalf("instance %q", got)
	}
	if got := gcpInstance(context.Background(), getenv, func(context.Context) (string, error) { return "", errors.New("x") }); got != "" {
		t.Fatalf("instance without a metadata server %q", got)
	}
}
