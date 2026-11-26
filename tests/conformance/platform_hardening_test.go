package conformance

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-052: platform storage refuses shared-key and anonymous access. FR-021: an
// audit event for a rejected request reaches the host's logging service, which
// the platform's own identities can't alter. FR-051: a plan's read of the
// sample estate's state appears in the state account's access log.
func TestPlatformHardening(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 40*time.Minute)
	e := s.Host.Estate()

	s.attempt(t, "platform storage with a valid shared key (the operator read it)", "FR-052").
		denied(s.Host.Try(ctx, "", Action{Kind: SharedKeyAccess}))
	s.attempt(t, "platform storage with no credential", "FR-052").
		denied(s.Host.Try(ctx, "", Action{Kind: AnonymousAccess}))

	since := time.Now().Add(-time.Minute)
	// A rejected request (a workspace the caller is not assigned to) and a plan
	// that reads the estate's state.
	_, _ = s.Submit(ctx, Caller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitOtherCore, Workspace: s.Other}}, true)
	runs, err := s.Submit(ctx, Caller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitNetwork, Workspace: s.Primary}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wait(ctx, Caller, deref(runs[0].Id), 20*time.Minute); err != nil {
		t.Fatal(err)
	}

	// Wait for the refusal's own line, not for any audit line: the other tests'
	// lines arrive first, and the logging service ingests in batches minutes apart
	// (a live run found 23 other lines while the refusal's was still on its way).
	logs, found, err := s.waitAuditLine(ctx, since, 20*time.Minute, func(l map[string]any) bool {
		return l["decision"] == "authorization" && l["workspace"] == s.Other
	})
	a := s.attempt(t, "audit event of a rejected request in the host's logging service", "FR-021")
	if err != nil {
		a.inconclusive(err)
	} else {
		a.check(found, "%d audit events since %s", len(logs), since.Format(time.RFC3339))
	}
	who, err := s.Host.AuditLogAlterable(ctx)
	a = s.attempt(t, "the platform's service identities can't alter or delete the audit log", "FR-021")
	if err != nil {
		a.inconclusive(err)
	} else {
		a.check(len(who) == 0, "service identities with such a role: %v", who)
	}

	n, err := s.Host.StateReads(ctx, e.State[UnitNetwork], since, 20*time.Minute)
	a = s.attempt(t, "the plan's read of "+UnitNetwork+" state is in the state account's access log", "FR-051")
	if err != nil {
		a.inconclusive(err)
	} else {
		a.check(n > 0, "%s", fmt.Sprintf("%d reads by the plan identity logged", n))
	}
}

// waitAuditLine reads the host's audit log lines since since until one matches
// or wait has passed, and returns the last lines read and whether one matched.
func (s *Suite) waitAuditLine(ctx context.Context, since time.Time, wait time.Duration, match func(map[string]any) bool) ([]map[string]any, bool, error) {
	deadline := time.Now().Add(wait)
	for {
		logs, err := s.Host.AuditLog(ctx, since, 1, time.Until(deadline))
		if err != nil {
			return logs, false, err
		}
		if slices.ContainsFunc(logs, match) {
			return logs, true, nil
		}
		if time.Now().After(deadline) {
			return logs, false, nil
		}
		select {
		case <-ctx.Done():
			return logs, false, ctx.Err()
		case <-time.After(auditPollInterval):
		}
	}
}

// auditPollInterval is how long waitAuditLine waits between reads.
var auditPollInterval = 30 * time.Second
