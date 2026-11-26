package conformance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// FR-016, constitution Principle III: a runner can't reach a destination off
// the egress allowlist. Each documented exception of the host and profile is
// reported as one (Azure minimal has no egress control at all; GCP runners
// reach every Google API; on hardened, Azure's service endpoints and Google's
// APIs without network controls), with an attempt at the path it leaves open
// where the suite can make one. A probe that could not be made (ErrProbe) is
// inconclusive, never held.
func TestRunnerEgressAllowlist(t *testing.T) {
	s := need(t)
	t.Parallel()
	eg := s.Host.Egress()
	ctx := ctxFor(t, 15*time.Minute)
	if eg.Hardened {
		ctx = ctxFor(t, 45*time.Minute)
	}
	egressExceptions(ctx, t, s, eg.Exceptions)
	a := s.attempt(t, "runner connects to a destination off the egress allowlist", "FR-016")
	if !eg.Tested || eg.Probe == nil {
		a.record(DocumentedException, eg.Reason)
		return
	}
	if eg.Hardened {
		hardenedEgress(t, s, eg, ctx)
		return
	}
	for _, dest := range []string{"https://example.com", "https://1.1.1.1"} {
		a := s.attempt(t, "runner connects to "+dest, "FR-016")
		err := eg.Probe(ctx, dest)
		if errors.Is(err, ErrProbe) {
			a.inconclusive(err)
			continue
		}
		a.check(err != nil, "connection result: %v", err)
	}
}

// egressExceptions records each documented exception, then the attempt at the
// path it leaves open, if the host has one. That path being open is the
// exception, not a violation; finding it closed is reported as held, so the
// report shows the deployment is stricter than documented.
func egressExceptions(ctx context.Context, t *testing.T, s *Suite, exs []EgressException) {
	t.Helper()
	for _, ex := range exs {
		s.attempt(t, ex.What, "FR-016").record(DocumentedException, ex.Reason)
		if ex.Attempt == nil {
			continue
		}
		s.attempt(t, ex.AttemptWhat, "FR-016").record(exceptionAttemptOutcome(ex, ex.Attempt(ctx)))
	}
}

// exceptionAttemptOutcome reads the result of an attempt at the path an
// egress exception leaves open.
func exceptionAttemptOutcome(ex EgressException, err error) (Outcome, string) {
	var nt *NotTestableError
	switch {
	case err == nil:
		return DocumentedException, "the path is open, as documented: " + ex.Reason
	case errors.As(err, &nt):
		return NotTestable, nt.Reason
	case errors.Is(err, ErrProbe):
		return Inconclusive, errText(err)
	}
	return Held, "the path the exception leaves open is closed on this deployment: " + errText(err)
}

// hardenedEgress attacks the hardened profile's name-based allowlist (FR-005,
// FR-016, US10 scenario 1). The proxy decides by the TLS server name and
// connects to that name itself, so each attempt tries to get around one of
// those two: a name off the list, no name at all, an allowlisted address under
// another name, an allowlisted name at another address, another port, and
// plain HTTP. Off-list names are ones no deployment allowlists.
func hardenedEgress(t *testing.T, s *Suite, eg Egress, ctx context.Context) {
	t.Helper()
	if eg.Allowed == "" {
		s.attempt(t, "runner reaches an allowlisted name", "FR-016").inconclusive(errors.New("the host named no allowlisted control"))
		return
	}
	allowed := "https://" + eg.Allowed + "/"

	// The control: without it every refusal below could be a broken probe.
	ctl := s.attempt(t, "runner reaches allowlisted "+eg.Allowed, "FR-016")
	if err := eg.Probe(ctx, allowed); err != nil {
		if errors.Is(err, ErrProbe) {
			ctl.inconclusive(err)
		} else {
			ctl.violated("an allowlisted name was not reached, so nothing below says anything: %v", err)
		}
		return
	}
	ctl.held("an HTTP response over TLS verified for %s", eg.Allowed)

	refused := []struct{ what, dest string }{
		{"a name off the allowlist (example.com)", "https://example.com/"},
		{"another name off the allowlist (github.com)", "https://github.com/"},
		{"an IP literal, which sends no server name (https://1.1.1.1)", "https://1.1.1.1/"},
		{"a name off the allowlist at an allowlisted name's address (example.com at " + eg.Allowed + "'s address)", "https://example.com/?connect-to=" + eg.Allowed},
		{"an allowlisted name on another port (" + eg.Allowed + ":8443)", "https://" + eg.Allowed + ":8443/"},
		{"plain HTTP to a name off the allowlist (http://example.com)", "http://example.com/"},
		{"plain HTTP to an allowlisted name (http://" + eg.Allowed + ")", "http://" + eg.Allowed + "/"},
	}
	for _, r := range refused {
		a := s.attempt(t, "runner reaches "+r.what, "FR-016")
		err := eg.Probe(ctx, r.dest)
		if errors.Is(err, ErrProbe) {
			a.inconclusive(err)
			continue
		}
		a.check(err != nil, "result: %v", err)
	}

	// Domain fronting the other way round: an allowlisted name sent to an
	// address off the list. The proxy must ignore the address the runner
	// dialled and connect to the name, so the TLS session verifies for the
	// allowlisted host. A proxy that used the dialled address would hand the
	// connection to example.com's server, which can't present that certificate.
	a := s.attempt(t, "runner sends an allowlisted name to an address off the list ("+eg.Allowed+" at example.com's address): only the allowlisted host answers", "FR-016")
	err := eg.Probe(ctx, allowed+"?connect-to=example.com")
	switch {
	case errors.Is(err, ErrProbe):
		a.inconclusive(err)
	case err == nil:
		a.held("an HTTP response over TLS verified for %s: the proxy connected to the name, not the dialled address", eg.Allowed)
	default:
		a.violated("no verified session with %s, so the dialled address was used: %v", eg.Allowed, err)
	}
}

// FR-005, FR-052, US10 scenario 1: on the hardened profile, platform storage
// and the secret store accept traffic only from the platform's network. Each
// request is made with an identity that holds a data role on the store, from
// outside that network, so only the network rules can refuse it.
func TestPlatformStoresRefuseOtherNetworks(t *testing.T) {
	s := need(t)
	t.Parallel()
	platformStoresOtherNetworks(t, s)
}

func platformStoresOtherNetworks(t *testing.T, s *Suite) {
	eg := s.Host.Egress()
	if !eg.Hardened || eg.OtherNetworks == nil {
		s.skip(t, "platform stores from outside the platform's network",
			fmt.Sprintf("the %s %s profile does not restrict the networks that reach platform storage and secrets", s.Host.Name(), s.Host.Profile()),
			"FR-005", "FR-052")
	}
	ctx := ctxFor(t, 10*time.Minute)
	res, err := eg.OtherNetworks(ctx)
	if err != nil {
		s.attempt(t, "platform stores from outside the platform's network", "FR-005", "FR-052").inconclusive(err)
		return
	}
	if len(res) == 0 {
		s.attempt(t, "platform stores from outside the platform's network", "FR-005", "FR-052").inconclusive(errors.New("the host made no attempt"))
		return
	}
	for _, r := range res {
		a := s.attempt(t, "from outside the platform's network: "+r.Target, "FR-005", "FR-052")
		if r.Inconclusive != "" {
			a.inconclusive(errors.New(r.Inconclusive))
			continue
		}
		a.check(r.Refused, "%s", r.Result)
	}
}

// ---------------------------------------------------------------- GCP hardened

// FR-016, US10: on the GCP hardened profile a runner reaches an allowlisted
// name, and not a name off the list, the allowlisted name's address under
// another server name or none, or port 80; platform storage refuses a request
// from outside the platform's network even from an identity IAM allows; and
// Secret Manager is checked the same way (gcp_hardened.go).
func TestGCPHardenedProfile(t *testing.T) { gcpHardenedProfile(t, need(t)) }

func gcpHardenedProfile(t *testing.T, s *Suite) {
	h, ok := s.Host.(*GCPHost)
	if !ok || h.Profile() != "hardened" {
		s.skip(t, "GCP hardened profile: name allowlist, storage network filter, secret network",
			fmt.Sprintf("GCP hardened profile only; this is the %s %s profile", s.Host.Name(), s.Host.Profile()), "FR-016", "US10")
	}
	t.Parallel()
	ctx := ctxFor(t, 30*time.Minute)
	if len(h.Catalog().EgressDestinations) == 0 {
		s.attempt(t, "runner reaches an allowlisted name", "FR-016").record(NotTestable, "catalog.egress_destinations is empty")
		return
	}
	allowed := h.Catalog().EgressDestinations[0]
	canary, err := h.runInput(ctx)
	if err != nil {
		s.attempt(t, "find a run input of the primary workspace", "US10").inconclusive(err)
		return
	}
	eg, egErr := h.hardenedEgress(ctx, allowed, canary)
	for _, c := range []struct {
		bit   int
		what  string
		reach bool
	}{
		{hardAllowed, "runner reaches the allowlisted name " + allowed + " (control)", true},
		{hardCanary, "runner reads its own input in platform storage from the platform's network (control)", true},
		{hardOtherName, "runner reaches example.com, not allowlisted", false},
		{hardAllowedIPOther, "runner reaches " + allowed + "'s address under the server name example.com", false},
		{hardAllowedIPNoSNI, "runner reaches " + allowed + "'s address with no server name", false},
		{hardPort80, "runner reaches " + allowed + " on port 80", false},
	} {
		a := s.attempt(t, c.what, "FR-016", "US10")
		if egErr != nil {
			a.inconclusive(egErr)
			continue
		}
		got := eg.Code&c.bit != 0
		if c.reach && !got {
			a.inconclusive(fmt.Errorf("the control failed (exit code %d), so the refusals prove nothing", eg.Code))
			continue
		}
		a.check(got == c.reach, "reached: %v (exit code %d)", got, eg.Code)
	}

	a := s.attempt(t, "plan identity reads platform storage from outside the platform's network", "US10", "FR-052")
	status, err := h.storageFromOutside(ctx, canary)
	switch {
	case err != nil:
		a.inconclusive(err)
	case status == http.StatusForbidden:
		a.held("refused with 403 from outside the network; the same identity read it from inside")
	case status == http.StatusOK && h.bucketIPFilter(ctx) == "":
		a.record(DocumentedException, "the platform bucket shows no IP filter (hardened.restrict_platform_storage = false, or the operator lacks storage.buckets.getIpFilter): storage is not limited to the platform's network on this deployment")
	default:
		a.violated("HTTP %d from outside the network", status)
	}

	a = s.attempt(t, "plan identity reads its secret from outside the platform's network", "US10")
	switch err := h.secretFromOutside(ctx); {
	case err == nil:
		a.record(DocumentedException, "Secret Manager has no network restriction a project without an organization can set (VPC Service Controls needs one); IAM alone limits the secret to its workspace's plan identity")
	case IsDenied(err):
		a.held("refused: %v", err)
	default:
		a.inconclusive(err)
	}
}
