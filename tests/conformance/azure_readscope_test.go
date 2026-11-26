package conformance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

// azureReadScopeHost is the Azure host's part of the read-scope attacks
// (azure_readscope.go).
type azureReadScopeHost interface {
	scopedReader(ctx context.Context) (azureScopedReader, error)
	platformData(ctx context.Context, attacker string) (azurePlatformData, error)
	tryReadScope(ctx context.Context, cred azcore.TokenCredential, a readScopeAttack) error
}

func (h *AzureHost) tryReadScope(ctx context.Context, cred azcore.TokenCredential, a readScopeAttack) error {
	if a.List {
		return tryReadScopeList(ctx, cred, h.rest, a)
	}
	return tryReadScope(ctx, cred, a)
}

// FR-049, constitution Principles II and IV (docs/decisions.md, "Azure: a read
// scope that contains the platform gets Reader without platform data"): the
// plan identity of a workspace whose read scope is the platform's subscription
// reads settings everywhere, the platform's included, but no platform data. It
// is refused Log Analytics queries of both workspaces (directly and through
// Azure Resource Manager), a resource-context query of the environment's logs,
// both workspaces' keys, the sweep Logic App's run and trigger histories, and
// another workspace's job executions; reading a Log Analytics workspace's
// settings, the control, is allowed. Without such a workspace every attempt
// is not testable.
func TestAzureReadScopeContainingThePlatform(t *testing.T) { azureReadScope(t, need(t)) }

func azureReadScope(t *testing.T, s *Suite) {
	h, ok := s.Host.(azureReadScopeHost)
	if !ok {
		s.skip(t, "plan identity with a read scope that contains the platform reads platform data",
			"Azure only: on GCP a read scope never contains the platform's project (docs/decisions.md)", "FR-049")
	}
	t.Parallel()
	ctx := ctxFor(t, 20*time.Minute)
	reader, rerr := h.scopedReader(ctx)
	attacker := reader.Workspace
	if attacker == "" {
		attacker = "a workspace with a subscription-wide read scope"
	}
	d, err := h.platformData(ctx, reader.Workspace)
	if err != nil {
		s.attempt(t, "find the platform's logs, Logic App, and runner jobs", "FR-049").inconclusive(err)
		return
	}
	var nt *NotTestableError
	for _, a := range readScopeAttacks(d) {
		what := fmt.Sprintf("plan identity of %s: %s", attacker, a.What)
		at := s.attempt(t, what, "FR-049")
		switch {
		case errors.As(rerr, &nt):
			at.record(NotTestable, nt.Reason)
		case rerr != nil:
			at.inconclusive(rerr)
		case a.Control:
			at.allowed(h.tryReadScope(ctx, reader.Cred, a))
		default:
			at.denied(h.tryReadScope(ctx, reader.Cred, a))
		}
	}
}

// azureAuditHost is the Azure host's part of the audit-lock and tag checks.
type azureAuditHost interface {
	Profile() string
	auditLocks() []auditLock
	deleteLock(ctx context.Context, scope string) (string, error)
	proxyDiskTags(ctx context.Context) (string, map[string]string, error)
}

// FR-021, FR-056 (docs/decisions.md): on the hardened profile, the audit Log
// Analytics workspace and the records table each carry a delete lock of their
// own, and the proxy VM's OS disk, which Azure creates with the VM, carries
// the platform's tag. Each is reported on its own. On minimal there is no lock
// and no proxy, and each row says so.
func TestAzureAuditLocksAndProxyDiskTag(t *testing.T) { azureAuditLocks(t, need(t)) }

func azureAuditLocks(t *testing.T, s *Suite) {
	h, ok := s.Host.(azureAuditHost)
	if !ok {
		s.skip(t, "audit data delete locks and the proxy OS disk tag", "Azure only: GCP's audit protection is checked by its own tests", "FR-021")
	}
	t.Parallel()
	ctx := ctxFor(t, 10*time.Minute)
	if h.Profile() != "hardened" {
		for _, what := range []string{"delete lock on the audit Log Analytics workspace", "delete lock on the records table"} {
			s.attempt(t, what, "FR-021").record(Skipped, "minimal profile: audit data is not locked, so destroy removes it (docs/decisions.md)")
		}
		s.attempt(t, "the proxy VM's OS disk carries app=specplan", "FR-056").record(Skipped, "minimal profile: there is no egress proxy")
		return
	}
	locks := h.auditLocks()
	want := map[string]bool{"audit Log Analytics workspace": false, "records table": false}
	for _, l := range locks {
		a := s.attempt(t, "delete lock on "+l.What, "FR-021")
		name, err := h.deleteLock(ctx, l.Scope)
		switch {
		case err != nil:
			a.inconclusive(err)
		default:
			a.check(name != "", "CanNotDelete lock on the resource itself: %q", name)
		}
		for k := range want {
			if strings.Contains(l.What, k) {
				want[k] = true
			}
		}
	}
	for k, found := range want {
		if !found {
			s.attempt(t, "delete lock on the "+k, "FR-021").inconclusive(fmt.Errorf("the suite found no %s to check", k))
		}
	}
	a := s.attempt(t, "the proxy VM's OS disk carries app=specplan", "FR-056")
	disk, tags, err := h.proxyDiskTags(ctx)
	if err != nil {
		a.inconclusive(err)
		return
	}
	a.check(tags["app"] == "specplan", "disk %s has tags %v", disk, tags)
}
