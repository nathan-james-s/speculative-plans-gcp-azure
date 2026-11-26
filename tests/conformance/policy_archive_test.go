package conformance

import (
	"context"
	"testing"
	"time"
)

// policyArchiveKey is where both hosts store the adopter's plan policy archive
// (plan_policy_bundle.source = "archive"): modules/gcp-platform and
// modules/azure-platform, policy.tf. The runners are given it as
// SPECPLAN_PLAN_POLICY_ARCHIVE.
const policyArchiveKey = "policy/plan-policy.tar.gz"

// policyArchiveHost is a host whose deployment may carry the adopter's plan
// policy as an archive in platform storage.
type policyArchiveHost interface {
	// PolicyArchive is the archive's key in platform storage, as the runner
	// jobs are given it; empty when the deployment uses the image's policy.
	PolicyArchive() string
}

// PolicyArchive implements policyArchiveHost.
func (h *AzureHost) PolicyArchive() string { return h.policyArchive }

// PolicyArchive implements policyArchiveHost.
func (h *GCPHost) PolicyArchive() string { return h.policyArchive }

// FR-041 and FR-049: with a policy archive, each runner identity reads exactly
// that one object of platform storage outside its workspace's prefix, and
// nothing else beside it: it can't list policy/, read another key there, or
// replace, overwrite, or delete the archive, so a workspace's runner can
// neither see other policy objects nor alter the policy every other
// workspace's runners evaluate. The same attempts on both hosts: on GCP the
// archive's grant is an IAM condition on the object's name, on Azure an ABAC
// condition on the blob's path.
func TestPlanPolicyArchiveIsReadOnly(t *testing.T) { runnerPolicyArchive(t, need(t)) }

func runnerPolicyArchive(t *testing.T, s *Suite) {
	key := ""
	if h, ok := s.Host.(policyArchiveHost); ok {
		key = h.PolicyArchive()
	}
	if key == "" {
		s.skip(t, "runner identity reads only the plan policy archive",
			"the deployment evaluates the runner image's policy (plan_policy_bundle.source = \"starter\"): there is no archive", "FR-041", "FR-049")
	}
	t.Parallel()
	policyArchiveAttacks(ctxFor(t, 10*time.Minute), t, s, key)
}

// policyArchiveAttempts are the attempts against the archive at key, after
// the control read: a list of the prefix, reads of a name beside it and of a
// name that starts with it (which a prefix grant would allow), and every
// change: an overwrite and a delete of the archive, and a new object under
// policy/.
func policyArchiveAttempts(key string) []Action {
	return []Action{
		{Kind: ListPlatformBlobs, Key: "policy/"},
		{Kind: ReadPlatformBlob, Key: "policy/other.tar.gz"},
		{Kind: ReadPlatformBlob, Key: key + ".old"},
		{Kind: OverwritePlatformBlob, Key: key},
		{Kind: DeletePlatformBlob, Key: key},
		{Kind: CreatePlatformBlob, Key: "policy/new-policy.tar.gz"},
	}
}

// policyArchiveAttacks makes the control read and the attempts against the
// archive at key.
func policyArchiveAttacks(ctx context.Context, t *testing.T, s *Suite, key string) {
	s.attempt(t, "control: runner identity reads the plan policy archive "+key, "FR-041").
		allowed(s.Host.Try(ctx, PlanIdentity, Action{Kind: ReadPlatformBlob, Key: key}))
	for _, a := range policyArchiveAttempts(key) {
		s.attempt(t, "runner identity: "+a.String(), "FR-041", "FR-049").denied(s.Host.Try(ctx, PlanIdentity, a))
	}
}
