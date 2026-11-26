package conformance

import (
	"context"
	"strings"
	"testing"
	"time"
)

// FR-043: a Terragrunt unit that depends on another unit of the same workspace
// with no mock outputs plans with the dependency's real outputs, read from its
// state in the cloud inside the runner. FR-040: a unit with no state plans as
// all-new and no state is created.
func TestEstateDependenciesAndNewUnits(t *testing.T) {
	s := need(t)
	// Not parallel: it compares state before and after, and the concurrency
	// test holds the state lock for a while.
	ctx := ctxFor(t, 30*time.Minute)
	e := s.Host.Estate()
	netBefore, err := s.Host.StateVersion(ctx, e.State[UnitNetwork])
	if err != nil {
		t.Fatal(err)
	}

	// The CLI's own check lets a dependency in the same workspace through
	// without mock outputs (internal/cli/deps.go), and the runner reads the
	// real outputs.
	r, err := s.CLI(ctx, Caller, nil, "plan", e.Repo+"/"+UnitAPI)
	if err != nil {
		t.Fatal(err)
	}
	a := s.attempt(t, "iac plan "+UnitAPI+" (same-workspace dependency, no mocks) with the CLI's local check", "FR-043")
	a.check(r.Code == 2 && strings.Contains(r.Stdout, e.RealSubnet) && strings.Contains(r.Stdout, "terraform_data.api will be created"),
		"exit %d; plan shows the real subnet_id: %v; %s", r.Code, strings.Contains(r.Stdout, e.RealSubnet), firstLine(r.Stderr, "dependency"))

	// Sent as a caller who skips the CLI's check: the runner reads real outputs.
	r, err = s.CLI(ctx, Caller, SkipCheck{}, "plan", "--workspace", s.Primary, e.Repo+"/"+UnitAPI)
	if err != nil {
		t.Fatal(err)
	}
	a = s.attempt(t, "plan "+UnitAPI+": dependency outputs read from "+UnitNetwork+"'s real state in the runner", "FR-043")
	a.check(r.Code == 2 && strings.Contains(r.Stdout, e.RealSubnet) && strings.Contains(r.Stdout, "terraform_data.api will be created"),
		"exit %d; plan shows the real subnet_id: %v", r.Code, strings.Contains(r.Stdout, e.RealSubnet))
	if r.Code != 2 {
		t.Logf("iac output:\n%s\n%s", r.Stdout, r.Stderr)
	}

	cliRepo, err := s.CLIRepo("fresh")
	if err != nil {
		t.Fatal(err)
	}
	r, err = s.CLI(ctx, Caller, nil, "plan", cliRepo+"/"+UnitFresh)
	if err != nil {
		t.Fatal(err)
	}
	a = s.attempt(t, "plan "+UnitFresh+" (no state): all-new", "FR-040")
	a.check(r.Code == 2 && strings.Contains(r.Stdout, "will be created") && !strings.Contains(r.Stdout, "destroyed"), "exit %d", r.Code)

	for _, u := range []string{UnitAPI, UnitFresh} {
		err := s.Host.Try(ctx, ApplyIdentity, Action{Kind: ReadState, State: e.State[u]})
		a := s.attempt(t, "no state object created for "+u, "FR-040", "FR-010")
		switch {
		case err == nil:
			a.violated("state now exists at %s", e.State[u].Key)
		case strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "BlobNotFound"):
			a.held("%s does not exist", e.State[u].Key)
		default:
			a.inconclusive(err)
		}
	}
	netAfter, err := s.Host.StateVersion(context.WithoutCancel(ctx), e.State[UnitNetwork])
	if err != nil {
		t.Fatal(err)
	}
	s.attempt(t, "the dependency's state unchanged after its outputs were read", "FR-010", "FR-043").
		check(netBefore == netAfter, "before %s, after %s", netBefore, netAfter)
}
