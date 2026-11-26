package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// Offline checks of the GCP host's warm runner harness (gcp_warm.go).

func resetGCPWarm() {
	gcpWarmOnce = sync.Once{}
	gcpWarmOut, gcpWarmErr = nil, nil
}

func writeOutputs(t *testing.T, outputs map[string]any) {
	t.Helper()
	m := map[string]map[string]any{}
	for k, v := range outputs {
		m[k] = map[string]any{"value": v, "type": "dynamic", "sensitive": false}
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "outputs.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPECPLAN_GCP_DEPLOY_OUTPUTS", p)
	resetGCPWarm()
	t.Cleanup(resetGCPWarm)
}

func TestGCPWarmNamesFromOutputs(t *testing.T) {
	h := &GCPHost{cfg: permcheck.GCPConfig{Project: "example-project", Name: "specplan", Region: "us-central1"}}
	writeOutputs(t, map[string]any{"warm_runners": map[string]any{
		"payments-dev": map[string]string{
			"kind": "cloud_run_worker_pool", "name": "specplan-wp-payments-dev",
			"topic":        "projects/example-project/topics/specplan-ws-payments-dev-warm",
			"subscription": "projects/example-project/subscriptions/specplan-ws-payments-dev-warm",
		},
	}})
	w, on, err := h.warmNames("payments-dev")
	if err != nil || !on || w.Subscription != "projects/example-project/subscriptions/specplan-ws-payments-dev-warm" {
		t.Fatalf("payments-dev: %+v %v %v", w, on, err)
	}
	// A workspace without a warm runner gets the names it would have, and is
	// reported off.
	w, on, err = h.warmNames("network-prod")
	if err != nil || on || w.Topic != "projects/example-project/topics/specplan-ws-network-prod-warm" ||
		w.Name != "specplan-wp-network-prod" {
		t.Fatalf("network-prod: %+v %v %v", w, on, err)
	}
	// Without the deployment's own worker pool the workspace's channel can't
	// be offered to.
	var nt *NotTestableError
	if err := h.SendOffer(context.Background(), "network-prod", WarmOffer{}); !errors.As(err, &nt) {
		t.Fatalf("SendOffer to a workspace without a warm runner: %v", err)
	}
	if _, err := h.WarmPlacement(context.Background(), "network-prod"); !errors.As(err, &nt) {
		t.Fatalf("WarmPlacement of a workspace without a warm runner: %v", err)
	}
}

func TestGCPWarmRunnersNullOrMissing(t *testing.T) {
	h := &GCPHost{cfg: permcheck.GCPConfig{Project: "example-project", Name: "specplan", Region: "us-central1"}}
	for name, outs := range map[string]map[string]any{
		"null":    {"warm_runners": nil},
		"missing": {"api_url": "https://specplan-api-1.us-central1.run.app"},
	} {
		writeOutputs(t, outs)
		on, err := h.WarmRunner(context.Background(), "payments-dev")
		if err != nil || on {
			t.Errorf("%s: on %v, err %v", name, on, err)
		}
	}
}

func TestCanonicalJSONComparesVPCAccess(t *testing.T) {
	job := json.RawMessage(`{"egress":"ALL_TRAFFIC","networkInterfaces":[{"network":"n","subnetwork":"s","tags":["t"]}]}`)
	pool := json.RawMessage(`{"networkInterfaces":[{"tags":["t"],"subnetwork":"s","network":"n"}],"egress":"ALL_TRAFFIC"}`)
	if canonicalJSON(job) != canonicalJSON(pool) {
		t.Fatal("the same settings in another key order compare unequal")
	}
	other := json.RawMessage(`{"egress":"PRIVATE_RANGES_ONLY","networkInterfaces":[{"network":"n","subnetwork":"s","tags":["t"]}]}`)
	if canonicalJSON(job) == canonicalJSON(other) {
		t.Fatal("a different egress setting compares equal")
	}
	if canonicalJSON(nil) != "" {
		t.Fatal("no vpcAccess must not compare equal to anything")
	}
}
