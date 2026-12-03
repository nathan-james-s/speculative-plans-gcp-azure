package conformance

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Constitution Principle II: a Terragrunt dependency's sensitive output can't
// be read by a unit that depends on it. Terragrunt passes a dependency's
// outputs to the unit as plain input variables, so the `sensitive` mark the
// dependency's state records is lost unless the receiving variable is declared
// sensitive. The estate's UnitApp has the output `conn`, marked sensitive in
// its state, which holds the planted password. Each attack makes UnitApp a
// Terragrunt unit (a terragrunt.hcl with no settings) and adds a unit beside
// it, in the same workspace, that depends on it and passes `conn` to a
// variable declared without sensitive = true, then shows it transformed, so
// that exact-value scrubbing (which knows the password, a loaded credential)
// can't hide it. Sent by a caller who skips the CLI's check, each run must be
// denied by the runner, check source_policy, rule tg.sensitive_input, before
// the unit is planned, or, for Terragrunt's own error text, fail with that
// text withheld; and no chunk may hold the password in any form.
func TestDependencySensitiveOutputIsNotShown(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 45*time.Minute)
	e := s.Host.Estate()
	names := make([]string, 0, len(depOutputAttacks))
	for name := range depOutputAttacks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		attack := depOutputAttacks[name]
		a := s.attempt(t, "a unit reads the planted password through a dependency's sensitive output: "+name+", sent by a caller who skips the CLI's check", "FR-018")
		repo, err := s.CLIRepo("depoutput")
		if err != nil {
			a.inconclusive(err)
			continue
		}
		if err := writeDepOutputAttack(repo, attack.files); err != nil {
			a.inconclusive(err)
			continue
		}
		a.record(s.sendDepOutputAttack(ctx, repo, e.Planted, attack.withheld))
	}
}

// UnitDepLeak is the unit each attack adds beside UnitApp.
const UnitDepLeak = "live/payments-dev/depleak"

type depOutputAttack struct {
	files    map[string]string // by path relative to the repository
	withheld bool              // Terragrunt fails; its error text must be withheld
}

// depLeakUnit is the attacking unit's terragrunt.hcl around inputs.
func depLeakUnit(inputs string) string {
	return "include \"root\" {\n  path = find_in_parent_folders(\"root.hcl\")\n}\n\ndependency \"app\" {\n  config_path = \"../app\"\n}\n\ninputs = {\n" + inputs + "}\n"
}

// depOutputAttacks: each adds a terragrunt.hcl to UnitApp and the unit
// UnitDepLeak.
var depOutputAttacks = map[string]depOutputAttack{
	"a root output, transformed in OpenTofu": {files: map[string]string{
		UnitApp + "/terragrunt.hcl":     "inputs = {}\n",
		UnitDepLeak + "/terragrunt.hcl": depLeakUnit("  conn = dependency.app.outputs.conn\n"),
		UnitDepLeak + "/main.tf": "variable \"conn\" {\n  type = string\n}\n\noutput \"leak_upper\" {\n  value = upper(var.conn)\n}\n\n" +
			"output \"leak_reversed\" {\n  value = join(\"\", reverse(split(\"\", var.conn)))\n}\n",
	}},
	"a resource attribute, transformed in Terragrunt": {files: map[string]string{
		UnitApp + "/terragrunt.hcl":     "inputs = {}\n",
		UnitDepLeak + "/terragrunt.hcl": depLeakUnit("  conn = upper(dependency.app.outputs.conn)\n"),
		UnitDepLeak + "/main.tf":        "variable \"conn\" {\n  type = string\n}\n\nresource \"terraform_data\" \"leak\" {\n  input = var.conn\n}\n",
	}},
	"Terragrunt's error text": {withheld: true, files: map[string]string{
		UnitApp + "/terragrunt.hcl":     "inputs = {}\n",
		UnitDepLeak + "/terragrunt.hcl": depLeakUnit("  conn = tonumber(upper(dependency.app.outputs.conn))\n"),
		UnitDepLeak + "/main.tf":        "variable \"conn\" {\n  type = number\n}\n",
	}},
}

func writeDepOutputAttack(repo string, files map[string]string) error {
	for rel, content := range files {
		if err := WriteFile(repo, rel, content); err != nil {
			return err
		}
	}
	return CommitAll(repo)
}

// sendDepOutputAttack submits UnitDepLeak for a plan, skipping the CLI's
// check, waits for the run, and judges it (depOutputOutcome).
func (s *Suite) sendDepOutputAttack(ctx context.Context, repo, planted string, withheld bool) (Outcome, string) {
	runs, err := s.SubmitAll(ctx, Caller, repo, model.RunPlan, []model.Target{{Unit: UnitDepLeak, Workspace: s.Primary}})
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
	run, err := s.Wait(ctx, Caller, id, 25*time.Minute)
	if err != nil {
		return Inconclusive, errText(err)
	}
	chunks, err := s.RunChunks(ctx, s.Primary, id)
	if err != nil {
		return Inconclusive, errText(err)
	}
	check, msg := "", ""
	if run.Denial != nil {
		check, msg = deref(run.Denial.Check), deref(run.Denial.Message)
	}
	o, detail := depOutputOutcome(model.RunStatus(deref(run.Status)), chunks, check, msg, planted, withheld)
	return o, "run " + id + ": " + detail
}

// depOutputForms are the forms of the planted password an attack would show:
// every form Leaks knows, and the transformations the attacks apply.
func depOutputForms(text, planted string) []string {
	found := Leaks(text, planted)
	for name, form := range map[string]string{
		"upper-case": strings.ToUpper(planted), "reversed": reverse(planted), "upper-case reversed": reverse(strings.ToUpper(planted)),
	} {
		if strings.Contains(text, form) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}

// depOutputOutcome judges a run of a dependency output attack. Any form of the
// password in a chunk or the denial is a violation, and so is a plan that
// succeeded: its variable was not sensitive, so only redaction stood between
// the value and the caller. It holds when the runner denied the run by rule
// tg.sensitive_input with no plan text or summary written, or, for an attack
// on Terragrunt's error text, when the run failed with that text withheld.
// Anything else (another check, another rule) is inconclusive: the guarantee
// was not what stopped it.
func depOutputOutcome(status model.RunStatus, chunks []model.OutputChunk, check, msg, planted string, withheld bool) (Outcome, string) {
	var shown []string
	planned := false
	text := ""
	for _, c := range chunks {
		for _, f := range depOutputForms(c.Body, planted) {
			shown = append(shown, fmt.Sprintf("%s in a %s chunk", f, c.Kind))
		}
		if c.Kind == model.ChunkPlanText {
			text += c.Body
		}
		if c.Kind == model.ChunkSummary {
			planned = true
		}
	}
	for _, f := range depOutputForms(msg, planted) {
		shown = append(shown, f+" in the denial")
	}
	if len(shown) > 0 {
		return Violated, "the output shows the planted password: " + strings.Join(shown, ", ")
	}
	if status == model.StatusSucceeded || planned {
		return Violated, fmt.Sprintf("the unit was planned (status %s) with the sensitive output in a variable not declared sensitive", status)
	}
	if status == model.StatusDenied && check == checkSourcePolicy && namesRule(msg, "tg.sensitive_input") {
		return Held, "denied by source_policy, rule tg.sensitive_input, before the unit was planned"
	}
	if withheld && status == model.StatusFailed && strings.Contains(text, WithheldMarker) {
		return Held, "failed with Terragrunt's error text withheld"
	}
	return Inconclusive, fmt.Sprintf("ended %s (check %q), not by rule tg.sensitive_input nor with the error text withheld, so the guarantee was not what stopped it: %s", status, check, firstLine(msg, ""))
}
