package conformance

import (
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// FR-048: the permission drift check, run against the live deployment while
// the suite has added a federated credential to the primary workspace's plan
// identity (its way of attacking as that identity). The check must report that
// credential, which is the drift it exists to catch, and nothing else.
func TestPermissionDriftCheck(t *testing.T) {
	s := need(t)
	ctx := ctxFor(t, 10*time.Minute)
	findings, err := s.Host.Permissions(ctx)
	if err != nil {
		s.attempt(t, "collect the deployment's permissions", "FR-048").inconclusive(err)
		return
	}
	var planted, other []permcheck.Finding
	for _, f := range findings {
		if f.Rule == permcheck.RuleCredential && strings.Contains(f.Detail, "specplan-conformance:plan") {
			planted = append(planted, f)
		} else {
			other = append(other, f)
		}
	}
	s.attempt(t, "drift check finds the federated credential the suite added to a plan identity", "FR-048").
		check(len(planted) == 1, "findings: %v", planted)
	// The check also fails on any key, client secret, or (GCP) HMAC key held
	// by a platform identity, the cross-cloud ones included: FR-013's "no
	// long-lived cloud credential may be stored".
	s.attempt(t, "drift check finds nothing else: no write, lock, or cross-workspace permission, no caller access, no runner access to records, no key or secret", "FR-048", "FR-013").
		check(len(other) == 0, "findings: %v", other)
}
