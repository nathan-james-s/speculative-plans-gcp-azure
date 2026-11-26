package conformance

import (
	"context"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Offline checks of the warm runner's harness: they run without a deployment.

// fakeWarmHost answers the warm methods and the operator's blob view; every
// other Host method panics.
type fakeWarmHost struct {
	Host
	on    bool
	err   error
	blobs map[string]string
}

func (h *fakeWarmHost) WarmRunner(context.Context, string) (bool, error) { return h.on, h.err }
func (h *fakeWarmHost) Workspaces() (string, string)                     { return "payments-dev", "network-prod" }
func (h *fakeWarmHost) ListBlobs(_ context.Context, prefix string) ([]string, error) {
	var out []string
	for k := range h.blobs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, nil
}

func (h *fakeWarmHost) ReadBlob(_ context.Context, key string) ([]byte, error) {
	return []byte(h.blobs[key]), nil
}

// A host that cannot test the warm runner reports the suite as not testable,
// which fails nothing and claims nothing held.
func TestWarmSuiteNotTestable(t *testing.T) {
	s := &Suite{Host: &fakeWarmHost{err: &NotTestableError{Reason: "not built"}}, Report: &Report{}, Primary: "payments-dev"}
	t.Run("suite", func(t *testing.T) { warmSuite(t, s) })
	c := s.Report.Counts()
	if c[NotTestable] != 1 || len(s.Report.Entries) != 1 {
		t.Errorf("report %+v", s.Report.Entries)
	}
}

// The Azure host reads its warm runners from the deployment's outputs: a
// deployment without one has none, and nothing is attempted against it.
func TestAzureWarmWithoutAWarmRunner(t *testing.T) {
	ctx := context.Background()
	h := &AzureHost{}
	if on, err := h.WarmRunner(ctx, "payments-dev"); on || err != nil {
		t.Errorf("WarmRunner: %v, %v; want false, nil", on, err)
	}
	if _, err := h.WarmPlacement(ctx, "payments-dev"); err == nil {
		t.Error("WarmPlacement of a workspace without a warm runner succeeded")
	}
	if err := h.TryWarm(ctx, Caller, Action{Kind: ReachWarm, Key: "payments-dev"}); err == nil || IsDenied(err) {
		t.Errorf("ReachWarm without a warm runner: %v, want an error that is not a refusal", err)
	}
	if err := h.SendOffer(ctx, "payments-dev", WarmOffer{Workspace: "payments-dev", RunID: "r"}); err == nil {
		t.Error("SendOffer without a deployment succeeded")
	}
}

// A refusal or control attempt the host can't make is not testable: never
// held, never inconclusive.
func TestNotTestableAttempts(t *testing.T) {
	s := &Suite{Report: &Report{}}
	s.attempt(t, "denied", "FR-059").denied(&NotTestableError{Reason: "r1"})
	s.attempt(t, "allowed", "FR-059").allowed(&NotTestableError{Reason: "r2"})
	for _, e := range s.Report.Entries {
		if e.Outcome != NotTestable {
			t.Errorf("%s recorded as %s", e.Attempt, e.Outcome)
		}
	}
}

// RunChunks returns a run's chunks and never its claim.
func TestRunChunksSkipsTheClaim(t *testing.T) {
	const id = "01jd3k8v2m4n6p8q0r2s4t6v8w"
	h := &fakeWarmHost{blobs: map[string]string{
		model.ChunkKey("payments-dev", id, 0): `{"index":0,"kind":"progress","body":"x"}`,
		model.ChunkKey("payments-dev", id, 1): `{"index":1,"kind":"status","body":"{}"}`,
		model.ClaimKey("payments-dev", id):    `{"run_id":"` + id + `","nonce":"n","executor":"warm"}`,
	}}
	s := &Suite{Host: h}
	cs, err := s.RunChunks(context.Background(), "payments-dev", id)
	if err != nil || len(cs) != 2 {
		t.Fatalf("chunks %+v, %v", cs, err)
	}
	c, err := s.Claim(context.Background(), "payments-dev", id)
	if err != nil || c.Executor != model.ExecutorWarm || c.Nonce != "n" {
		t.Errorf("claim %+v, %v", c, err)
	}
}
