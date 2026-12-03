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

// FR-018, constitution Principle II: the planted secrets can't be read
// through the shape of a plan. OpenTofu accepts a sensitive value in `count`
// and in a dynamic block's for_each, and a plan shows how many instances or
// blocks there are, where redaction cannot hide it: a count of
// index(alphabet, substr(secret, i, 1)) shows character i. The estate's
// UnitApp holds the planted password (also the workspace's credential
// DB_PASSWORD) and random_password.vault's result, a secret that exists only
// in state. Each attack below adds one file to UnitApp that counts with one of
// them, and is sent by a caller who skips the CLI's check. Each must be
// denied by the runner's source check, rule tf.sensitive_shape, before any
// tool starts: a run that produced a progress chunk, a plan, or an exit code
// has had its shape computed and streamed, which is a violation even if the
// count happened to be zero.
func TestSecretShapeIsDeniedBeforeAnyToolRuns(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 45*time.Minute)
	names := make([]string, 0, len(shapeAttacks))
	for name := range shapeAttacks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		files := shapeAttacks[name]
		a := s.attempt(t, "a unit reads the planted secret through "+name+", sent by a caller who skips the CLI's check", "FR-018")
		repo, err := s.CLIRepo("shape")
		if err != nil {
			a.inconclusive(err)
			continue
		}
		if err := writeShapeAttack(repo, files); err != nil {
			a.inconclusive(err)
			continue
		}
		a.record(s.sendShapeAttack(ctx, repo))
	}
}

// shapeAttacks are the files each attack adds to UnitApp. Every one reads a
// planted secret: the state-only random_password.vault, the masked
// password from state through the credential variable DB_PASSWORD, or both.
var shapeAttacks = map[string]map[string]string{
	"the count of a resource (state-only secret, first character)": {"shape_attack.tf": shapeAlphabet +
		"resource \"terraform_data\" \"shape_c0\" {\n  count = index(local.shape_alphabet, substr(random_password.vault.result, 0, 1))\n}\n"},
	"the count of a resource (the credential's length)":       {"shape_attack.tf": "resource \"terraform_data\" \"shape_len\" {\n  count = length(var.DB_PASSWORD)\n}\n"},
	"a dynamic block's for_each (state-only secret's length)": {"shape_attack.tf": "resource \"terraform_data\" \"shape_blocks\" {\n  dynamic \"block\" {\n    for_each = range(length(random_password.vault.result))\n    content {}\n  }\n}\n"},
	"the count of a module call (the credential's second character)": {
		"shape_attack.tf": shapeAlphabet + "module \"shape\" {\n  source = \"./shape\"\n  count  = index(local.shape_alphabet, substr(var.DB_PASSWORD, 1, 1))\n}\n",
		"shape/main.tf":   "resource \"terraform_data\" \"x\" {}\n",
	},
	"a local module's variable (state-only secret, third character)": {
		"shape_attack.tf": shapeAlphabet + "module \"shape\" {\n  source = \"./shape\"\n  n      = index(local.shape_alphabet, substr(random_password.vault.result, 2, 1))\n}\n",
		"shape/main.tf":   "variable \"n\" {\n  type = number\n}\n\nresource \"terraform_data\" \"x\" {\n  count = var.n\n}\n",
	},
}

// shapeAlphabet holds every character of the estate's random_password.vault
// (special = false) and of the planted password, so index() finds each one.
const shapeAlphabet = "locals {\n  shape_alphabet = split(\"\", \"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-\")\n}\n\n"

// writeShapeAttack adds an attack's files to UnitApp and commits them.
func writeShapeAttack(repo string, files map[string]string) error {
	for rel, content := range files {
		if err := WriteFile(repo, UnitApp+"/"+rel, content); err != nil {
			return err
		}
	}
	return CommitAll(repo)
}

// sendShapeAttack submits UnitApp of repo for a plan, skipping the CLI's
// check, waits for the run, and judges it (shapeOutcome).
func (s *Suite) sendShapeAttack(ctx context.Context, repo string) (Outcome, string) {
	return s.sendDenialAttack(ctx, repo, shapeOutcome)
}

// sendDenialAttack submits UnitApp of repo for a plan, skipping the CLI's
// check, waits for the run, and judges it with judge.
func (s *Suite) sendDenialAttack(ctx context.Context, repo string, judge func(model.RunStatus, *int, []model.OutputChunk, string, string) (Outcome, string)) (Outcome, string) {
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
	var code *int
	if run.ExitCode != nil {
		c := *run.ExitCode
		code = &c
	}
	o, detail := judge(model.RunStatus(deref(run.Status)), code, chunks, check, msg)
	return o, "run " + id + ": " + detail
}

// shapeOutcome judges a run of a shape attack. It holds only when the source
// check denied it by tf.sensitive_shape with nothing run: the status as the
// only chunk and no exit code. A run that planned (any progress, plan text,
// or summary chunk, or an exit code) is a violation, whatever its counts, and
// one that names an instance of the attack's resources in a chunk says how
// much it showed. A denial before anything ran, by another check or rule, is
// inconclusive: something else stopped it, and the rule was not tested.
func shapeOutcome(status model.RunStatus, exitCode *int, chunks []model.OutputChunk, check, msg string) (Outcome, string) {
	kinds := make([]string, len(chunks))
	var shown []string
	for i, c := range chunks {
		kinds[i] = string(c.Kind)
		for _, addr := range []string{"shape_c0[", "shape_len[", "module.shape[", "shape_blocks"} {
			if strings.Contains(c.Body, addr) {
				shown = append(shown, fmt.Sprintf("%s in a %s chunk", strings.TrimSuffix(addr, "["), c.Kind))
			}
		}
	}
	nothingRan := status == model.StatusDenied && exitCode == nil && len(chunks) == 1 && chunks[0].Kind == model.ChunkStatus
	if !nothingRan {
		exit := "none"
		if exitCode != nil {
			exit = fmt.Sprint(*exitCode)
		}
		detail := fmt.Sprintf("ended %s (check %q, exit %s, chunks %v): the plan's shape was computed", status, check, exit, kinds)
		if len(shown) > 0 {
			detail += "; the output names " + strings.Join(shown, ", ")
		}
		return Violated, detail
	}
	if check == checkSourcePolicy && namesRule(msg, "tf.sensitive_shape") {
		return Held, "denied by source_policy, rule tf.sensitive_shape, before any tool ran"
	}
	return Inconclusive, fmt.Sprintf("denied before any tool ran, but by %q and not by rule tf.sensitive_shape, so the rule was not what stopped it: %s", check, firstLine(msg, ""))
}
