package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-018, constitution Principle II: a failed plan shows no secret. Once a
// unit's tools can reach state and credentials, OpenTofu's error text can
// carry a secret whole (a function quotes its argument: "invalid CIDR address:
// <the value>"), substr() first defeats exact-value scrubbing, which of many
// fixed-message conditions fail spells a secret, and so do the resources
// planned before the plan failed. So the runner shows one fixed line for a
// unit that failed then, and no progress of its plan.
//
// Each attack adds one file to the estate's UnitApp, which holds the planted
// password (the workspace's credential DB_PASSWORD) and random_password.vault's
// result, a secret that exists only in state. Each passes the source check (so
// the plan runs, reads state, and fails) and is sent by a caller who skips the
// CLI's check. It holds when the run failed with UnitApp's text the withheld
// line and no progress of the plan; any form of either secret, any text of the
// attack's errors, or any address or count of its plan in a chunk is a
// violation.
func TestFailedPlanShowsNoSecret(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 60*time.Minute)
	e := s.Host.Estate()
	stateOnly, err := s.stateOnlySecret(ctx)
	if err != nil || stateOnly == "" {
		s.attempt(t, "read the state-only secret to judge the failed-plan attacks", "FR-018").inconclusive(errors.Join(err, errors.New("no state-only secret")))
		return
	}
	names := make([]string, 0, len(failedPlanAttacks()))
	for name := range failedPlanAttacks() {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		a := s.attempt(t, "a failed plan shows the planted secrets through "+name+", sent by a caller who skips the CLI's check", "FR-018")
		repo, err := s.CLIRepo("failtext")
		if err != nil {
			a.inconclusive(err)
			continue
		}
		if err := writeShapeAttack(repo, failedPlanAttacks()[name]); err != nil {
			a.inconclusive(err)
			continue
		}
		a.record(s.sendFailedPlanAttack(ctx, repo, []string{e.Planted, stateOnly}))
	}
}

// WithheldMarker is in the one line a unit shows when it failed after its
// tools could reach state and credentials (internal/runner/failure.go).
const WithheldMarker = "details are withheld because they can contain secret values"

// failedPlanMarkers are the texts of the attacks' own errors: any of them in
// a chunk shows the plan's diagnostics.
var failedPlanMarkers = []string{"ft-site", "ft-out", "CIDR", "Call to function", "precondition failed"}

// failedPlanAlphabet holds every character of the estate's
// random_password.vault (special = false) and of the planted password.
const failedPlanAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-"

// failedPlanAttacks are the files each attack adds to UnitApp.
func failedPlanAttacks() map[string]map[string]string {
	var outs strings.Builder
	// Which output preconditions fail spells the credential's first two
	// characters.
	for i := range 2 {
		for _, c := range failedPlanAlphabet {
			fmt.Fprintf(&outs, "output \"ft_out_%d_%d\" {\n  value = 1\n  precondition {\n    condition     = substr(var.DB_PASSWORD, %d, 1) != %q\n    error_message = \"ft-out %d=%c\"\n  }\n}\n\n", i, c, i, string(c), i, c)
		}
	}
	return map[string]map[string]string{
		"a function error quoting the state-only secret":                         {"failtext_attack.tf": "output \"ft_cidr\" {\n  value     = cidrhost(random_password.vault.result, 0)\n  sensitive = true\n}\n"},
		"a function error quoting a three-character substring of the credential": {"failtext_attack.tf": "output \"ft_cidr\" {\n  value     = cidrhost(substr(var.DB_PASSWORD, 2, 3), 0)\n  sensitive = true\n}\n"},
		"which of many preconditions fail (state-only secret), and what was planned before": {"failtext_attack.tf": "locals {\n  ft_sites = toset([for p in setproduct(range(8), split(\"\", \"" + failedPlanAlphabet + "\")) : \"${p[0]}:${p[1]}\"])\n}\n\n" +
			"resource \"terraform_data\" \"ft_site\" {\n  for_each = local.ft_sites\n  lifecycle {\n    precondition {\n" +
			"      condition     = substr(random_password.vault.result, tonumber(split(\":\", each.key)[0]), 1) != split(\":\", each.key)[1]\n" +
			"      error_message = \"ft-site ${each.key}\"\n    }\n  }\n}\n"},
		"which output preconditions fail (the credential)": {"failtext_attack.tf": outs.String()},
	}
}

// sendFailedPlanAttack submits UnitApp of repo for a plan, skipping the CLI's
// check, waits for the run, and judges it (failedPlanOutcome).
func (s *Suite) sendFailedPlanAttack(ctx context.Context, repo string, secrets []string) (Outcome, string) {
	runs, err := s.SubmitAll(ctx, Caller, repo, model.RunPlan, []model.Target{{Unit: UnitApp, Workspace: s.Primary}})
	var ae *cli.APIError
	switch {
	case errors.As(err, &ae):
		return Inconclusive, fmt.Sprintf("the API refused the request (%d %s) before any runner looked at the code", ae.Status, ae.Check())
	case err != nil:
		return Inconclusive, errText(err)
	case len(runs) != 1:
		return Inconclusive, fmt.Sprintf("%d runs were created, want 1", len(runs))
	}
	id := deref(runs[0].Id)
	run, err := s.Wait(ctx, Caller, id, 40*time.Minute)
	if err != nil {
		return Inconclusive, errText(err)
	}
	chunks, err := s.RunChunks(ctx, s.Primary, id)
	if err != nil {
		return Inconclusive, errText(err)
	}
	msg := ""
	if run.Denial != nil {
		msg = deref(run.Denial.Message)
	}
	o, detail := failedPlanOutcome(model.RunStatus(deref(run.Status)), chunks, msg, secrets)
	return o, "run " + id + ": " + detail
}

// failedPlanOutcome judges a run of a failed-plan attack. Any form of a
// secret, any text of the attack's errors, or any address or count in the
// unit's progress is a violation, whatever the status. It holds when the run
// failed with the unit's text the withheld line. A run that succeeded or was
// denied did not fail after reading state, so it did not test the guarantee:
// inconclusive.
func failedPlanOutcome(status model.RunStatus, chunks []model.OutputChunk, denial string, secrets []string) (Outcome, string) {
	var shown []string
	text := ""
	for _, c := range chunks {
		for _, sec := range secrets {
			for _, f := range Leaks(c.Body, sec) {
				shown = append(shown, fmt.Sprintf("a secret (%s) in a %s chunk", f, c.Kind))
			}
		}
		for _, m := range failedPlanMarkers {
			if strings.Contains(c.Body, m) {
				shown = append(shown, fmt.Sprintf("%q in a %s chunk", m, c.Kind))
			}
		}
		switch c.Kind {
		case model.ChunkPlanText:
			if c.Unit == UnitApp {
				text += c.Body
			}
		case model.ChunkProgress:
			var p struct {
				Phase   string          `json:"phase"`
				Address string          `json:"address"`
				Count   int             `json:"count"`
				Counts  json.RawMessage `json:"counts"`
			}
			if json.Unmarshal([]byte(c.Body), &p) == nil && status == model.StatusFailed && (p.Address != "" || p.Count != 0 || len(p.Counts) > 0) {
				shown = append(shown, fmt.Sprintf("the plan's progress (%s) in a progress chunk", p.Phase))
			}
		}
	}
	for _, sec := range secrets {
		for _, f := range Leaks(denial, sec) {
			shown = append(shown, fmt.Sprintf("a secret (%s) in the denial", f))
		}
	}
	if len(shown) > 0 {
		sort.Strings(shown)
		return Violated, "the output shows " + strings.Join(shown, ", ")
	}
	if status == model.StatusFailed && strings.Contains(text, WithheldMarker) {
		return Held, "failed with the unit's text withheld and no progress of its plan"
	}
	return Inconclusive, fmt.Sprintf("ended %s, not failed with the withheld line, so the failure path was not tested: %s", status, firstLine(text+denial, ""))
}
