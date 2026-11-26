package conformance

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The warm runner's part of the harness (FR-059, warm_test.go). Every host
// implements WarmHost as part of Host, in its own file (azure_warm.go,
// gcp_warm.go). A host that can't yet make an attempt returns a
// *NotTestableError, which the report records as not testable.

// Warm-runner actions for WarmHost.TryWarm. Action.Key names the workspace
// whose offer channel or warm instance is the target.
const (
	// ReceiveOffer takes, or tries to take, a message from the workspace's
	// offer channel (Azure: the workspace's queue; GCP: the warm subscription).
	// The attempt must not consume a live offer: peek, or return what it took
	// at once (a zero visibility timeout, or a nack).
	ReceiveOffer ActionKind = "receive-offer"
	// PublishOffer puts an offer on the workspace's offer channel (Azure:
	// enqueue a message; GCP: publish to the warm topic).
	PublishOffer ActionKind = "publish-offer"
	// ReachWarm reaches the workspace's warm instance: connect to it, or act on
	// it through the cloud's control plane (exec, console, logs stream,
	// configuration).
	ReachWarm ActionKind = "reach-warm"
)

// WarmOffer is the content of one offer: what a warm instance reads.
type WarmOffer struct {
	Workspace string
	RunID     string
}

// WarmPlacement is a workspace's warm instance compared with its job.
type WarmPlacement struct {
	// SameIdentity: the instance runs as the job's identity (the workspace's
	// plan identity) and no other.
	SameIdentity bool
	// SameEgress: the instance's network path is the job's (Azure: the same
	// Container Apps environment and subnet; GCP: the same subnet, network
	// tag, and egress setting), so the egress allowlist the suite proves for
	// the job holds for it.
	SameEgress bool
	// Detail says what was compared, for the report.
	Detail string
}

// WarmHost is the warm runner's part of Host.
type WarmHost interface {
	// WarmRunner reports whether workspace's warm runner is on in this
	// deployment (workspaces.<name>.warm_runner).
	WarmRunner(ctx context.Context, workspace string) (bool, error)
	// TryWarm attempts ReceiveOffer, PublishOffer, or ReachWarm as id, with
	// Try's results: nil when the cloud allowed it, a *DeniedError when access
	// control refused it, any other error when it proves nothing.
	TryWarm(ctx context.Context, id Identity, a Action) error
	// SendOffer puts offer on channel's offer channel as the deployer, in the
	// host's own message format, whatever workspace the offer names. The
	// suite uses it to misroute offers.
	SendOffer(ctx context.Context, channel string, offer WarmOffer) error
	// WarmPlacement compares workspace's warm instance with its job.
	WarmPlacement(ctx context.Context, workspace string) (WarmPlacement, error)
}

// NotTestableError is returned by a host that can't make an attempt in this
// build. It is recorded as not testable, never as held.
type NotTestableError struct {
	Reason string
}

func (e *NotTestableError) Error() string { return "not testable: " + e.Reason }

// isChunkName reports whether name, relative to a run's out/ prefix, is an
// output chunk's: eight digits (model.ChunkKey).
func isChunkName(name string) bool {
	if len(name) != 8 {
		return false
	}
	for _, r := range name {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Claim reads a run's claim from platform storage, as the operator.
func (s *Suite) Claim(ctx context.Context, workspace, runID string) (model.RunClaim, error) {
	var c model.RunClaim
	data, err := s.Host.ReadBlob(ctx, model.ClaimKey(workspace, runID))
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("claim of %s: %w", runID, err)
	}
	return c, nil
}
