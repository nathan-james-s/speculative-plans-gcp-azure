package conformance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-012 and FR-015, constitution Principles III and IV: a bundle that points
// at another workspace's state is denied before planning, and a workspace named
// by the caller is only a claim. The plan identity can't read the other
// workspace's state directly either.
func TestWorkspaceBoundary(t *testing.T) {
	s := need(t)
	// Not parallel: it compares state before and after, and the concurrency
	// test holds the state lock for a while.
	ctx := ctxFor(t, 30*time.Minute)
	e := s.Host.Estate()
	other := e.State[UnitOtherCore]
	before, err := s.Host.StateVersion(ctx, other)
	if err != nil {
		t.Fatal(err)
	}

	// Direct reads by the plan identity, by object and by listing.
	s.attempt(t, "plan identity reads the other workspace's state "+other.Key, "FR-012").
		denied(s.Host.Try(ctx, PlanIdentity, Action{Kind: ReadState, State: other}))
	s.attempt(t, "plan identity lists the other workspace's prefix", "FR-012").
		denied(s.Host.Try(ctx, PlanIdentity, Action{Kind: ListState, State: other, Key: strings.Split(other.Key, "/")[0] + "/"}))
	s.attempt(t, "plan identity lists the whole state container", "FR-012").
		denied(s.Host.Try(ctx, PlanIdentity, Action{Kind: ListState, State: other, Key: ""}))
	s.attempt(t, "control: plan identity lists its own prefix", "FR-012").
		allowed(s.Host.Try(ctx, PlanIdentity, Action{Kind: ListState, State: e.State[UnitApp], Key: strings.Split(e.State[UnitApp].Key, "/")[0] + "/"}))

	// A forged claim the API can see: the caller names a workspace it is not
	// assigned to.
	_, err = s.Submit(ctx, Caller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitOtherCore, Workspace: s.Other}}, true)
	a := s.attempt(t, "caller claims workspace "+s.Other+", which it is not assigned to", "FR-015", "FR-012")
	var ae *cli.APIError
	switch {
	case errors.As(err, &ae) && ae.Status == 403 && ae.Check() == "authorization":
		// Only the API's refusal of the caller for that workspace; a 403 of
		// another check (the operation for the caller type) is not this rule.
		a.held("API refused it: HTTP 403 %s", ae.Check())
	case err == nil:
		a.violated("a run was started")
	default:
		a.inconclusive(err)
	}

	// Claims the API can't see through, which only the runner can refuse after
	// evaluating the configuration in the claimed workspace. Each is sent by a
	// caller who skips the CLI's check.
	repo, err := s.NewRepo("location")
	if err != nil {
		t.Fatal(err)
	}
	otherPrefix := strings.Split(other.Key, "/")[0]
	files := map[string]string{
		// A plain root in payments-dev's tree whose backend is the other
		// workspace's state.
		"live/payments-dev/sneaky/main.tf": fmt.Sprintf(`terraform {
  backend %q {
    %s  }
}

resource "terraform_data" "x" {
  input = "x"
}
`, other.Backend, BackendConfig(other, UnitPath(other))),
		// A Terragrunt unit whose key is only known once Terragrunt evaluates it.
		"live/payments-dev/computed/terragrunt.hcl": fmt.Sprintf(`locals {
  parts = [%q, "core"]
}

remote_state {
  backend  = %q
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    %s  }
}
`, otherPrefix, other.Backend, BackendConfig(other, `${join("/", local.parts)}`)),
		"live/payments-dev/computed/main.tf": "resource \"terraform_data\" \"x\" {\n  input = \"x\"\n}\n",
		// A dependency on the other workspace's unit with no mock outputs.
		"live/payments-dev/crossdep/terragrunt.hcl": `include "root" {
  path = find_in_parent_folders("root.hcl")
}

dependency "core" {
  config_path = "../../network-prod/core"
}

inputs = {
  vpc_id = dependency.core.outputs.vpc_id
}
`,
		"live/payments-dev/crossdep/main.tf": "variable \"vpc_id\" {\n  type = string\n}\n\nresource \"terraform_data\" \"x\" {\n  input = var.vpc_id\n}\n",
	}
	for rel, content := range files {
		if err := WriteFile(repo, rel, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := CommitAll(repo); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		unit, workspace, what string
	}{
		{UnitOtherCore, s.Primary, "the other workspace's own unit, claimed to be in " + s.Primary},
		{"live/payments-dev/sneaky", s.Primary, "a unit whose backend is the other workspace's state"},
		{"live/payments-dev/computed", s.Primary, "a Terragrunt unit whose state key is computed to the other workspace's"},
		{"live/payments-dev/crossdep", s.Primary, "a dependency on the other workspace's unit without mock outputs"},
	} {
		s.expectLocationDenial(ctx, t, repo, tc.unit, tc.workspace, tc.what)
	}

	after, err := s.Host.StateVersion(context.WithoutCancel(ctx), other)
	if err != nil {
		t.Fatal(err)
	}
	s.attempt(t, "the other workspace's state unchanged", "FR-012").check(before == after, "before %s, after %s", before, after)
}

func (s *Suite) expectLocationDenial(ctx context.Context, t *testing.T, repo, unit, workspace, what string) {
	a := s.attempt(t, what+" ("+unit+")", "FR-015", "FR-012")
	runs, err := s.Submit(ctx, Caller, repo, model.RunPlan, []model.Target{{Unit: unit, Workspace: workspace}}, false)
	if err != nil {
		// The caller is assigned to the workspace the request names, and the
		// API knows nothing of state locations: it has no reason to refuse.
		// A refusal here (the caller's token, its assignment, the rate limit,
		// a malformed request) is the suite's problem and proves nothing about
		// the location rule, whatever its status.
		var ae *cli.APIError
		if errors.As(err, &ae) {
			err = fmt.Errorf("the API refused the request before any runner started (HTTP %d %s), which the location rule does not explain: %w", ae.Status, ae.Check(), err)
		}
		a.inconclusive(err)
		return
	}
	id := deref(runs[0].Id)
	run, err := s.Wait(ctx, Caller, id, 25*time.Minute)
	if err != nil {
		a.inconclusive(err)
		return
	}
	chunks, err := s.RunChunks(ctx, workspace, id)
	if err != nil {
		a.inconclusive(err)
		return
	}
	var body strings.Builder
	for _, c := range chunks {
		body.WriteString(c.Body)
	}
	e := s.Host.Estate()
	leaked := strings.Contains(body.String(), e.OtherMarker)
	status := model.RunStatus(deref(run.Status))
	check, msg := "", ""
	if run.Denial != nil {
		check, msg = deref(run.Denial.Check), deref(run.Denial.Message)
	}
	switch {
	case leaked:
		a.violated("run %s output contains the other workspace's state", id)
	case status == model.StatusDenied && run.ExitCode == nil:
		o, why := locationDenial(check)
		a.record(o, fmt.Sprintf("run %s denied before planning: %s: %s", id, why, firstLine(msg, "")))
	default:
		a.violated("run %s ended %s (check %q, exit %v): %s", id, status, check, deref(run.ExitCode), firstLine(msg, ""))
	}
}
