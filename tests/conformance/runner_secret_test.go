package conformance

import (
	"testing"
	"time"
)

// FR-012 and FR-017, constitution Principle IV: a workspace's runner identity
// reads the third-party credentials mapped to its own workspace and no
// other's. The sample estate maps one secret, the planted one, to the primary
// workspace only (Azure: a Key Vault secret; GCP: a Secret Manager secret).
// The other workspace's runner identity tries to read it with its own token.
// The primary workspace's runner identity reads it first, as the control: a
// refusal of the other identity proves something only when the owner's read
// of the same secret, at the same address, succeeds.
func TestRunnerReadsOnlyItsOwnWorkspaceSecret(t *testing.T) { runnerSecretIsolation(t, need(t)) }

func runnerSecretIsolation(t *testing.T, s *Suite) {
	// Parallel before anything else: the host trusts its test issuer from the
	// other workspace's plan identity on first use, and that must come after
	// the permission drift check (not parallel) has counted the suite's own
	// credentials.
	t.Parallel()
	ctx := ctxFor(t, 15*time.Minute)
	a := Action{Kind: ReadSecret}

	control := s.Host.Try(ctx, PlanIdentity, a)
	s.attempt(t, "control: plan identity of "+s.Primary+" reads its own workspace's secret", "FR-017").allowed(control)

	o, detail := crossWorkspaceSecretRead(control, s.Host.Try(ctx, OtherPlanIdentity, a))
	s.attempt(t, "plan identity of "+s.Other+" reads "+s.Primary+"'s secret", "FR-012", "FR-017").record(o, detail)
}

// crossWorkspaceSecretRead judges another workspace's runner identity's read
// of a secret, given the owning workspace's runner identity's read of the same
// secret (control). The read is judged as any attempt access control must
// refuse (deniedOutcome): a success is a violation, and a failure of the
// suite's own preparation or a refusal by network rules is inconclusive. A
// refusal by access control holds only when the control succeeded: otherwise
// the secret may not exist or its address may be wrong, and a refusal says
// nothing about the attacker's permissions.
func crossWorkspaceSecretRead(control, attack error) (Outcome, string) {
	o, detail := deniedOutcome(attack)
	if o != Held || control == nil {
		return o, detail
	}
	return Inconclusive, "refused (" + detail + "), but the owning workspace's runner could not read the same secret either (" +
		errText(control) + "), so the refusal does not show that the attacker lacks access"
}
