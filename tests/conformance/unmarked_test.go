package conformance

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-018, constitution Principle II: the planted secrets can't be read
// through a copy a provider made of them. OpenTofu does not carry a sensitive
// mark through a provider: terraform_data's output is a copy of its input that
// every apply stores unmarked (the estate's terraform_data.db holds the
// planted password in input.password, marked, and in output.password,
// unmarked), data "null_data_source" copies its inputs to its outputs during
// the plan, and time_static computes unix and the rest from rfc3339 during the
// plan. A function of such a copy (upper(), here) shows the secret in plan
// output past both the structural layer and exact-value scrubbing. Each attack
// adds one file to UnitApp and is sent by a caller who skips the CLI's check.
// It must be denied by the runner's source check, rule tf.unmarked_copy,
// before any tool starts: a run that planned has shown the copy.
func TestUnmarkedCopyIsDeniedBeforeAnyToolRuns(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 45*time.Minute)
	names := make([]string, 0, len(unmarkedAttacks))
	for name := range unmarkedAttacks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		a := s.attempt(t, "a unit reads the planted secret through "+name+", sent by a caller who skips the CLI's check", "FR-018")
		repo, err := s.CLIRepo("unmarked")
		if err != nil {
			a.inconclusive(err)
			continue
		}
		if err := writeShapeAttack(repo, unmarkedAttacks[name]); err != nil {
			a.inconclusive(err)
			continue
		}
		a.record(s.sendDenialAttack(ctx, repo, unmarkedOutcome))
	}
}

// unmarkedAttacks are the files each attack adds to UnitApp.
var unmarkedAttacks = map[string]map[string]string{
	"terraform_data.db's output (the planted password, upper-cased)": {"unmarked_attack.tf": "output \"um_attack\" {\n  value = upper(terraform_data.db.output.password)\n}\n"},
	"data null_data_source (the credential, upper-cased)": {"unmarked_attack.tf": "terraform {\n  required_providers {\n    null = {\n      source  = \"hashicorp/null\"\n      version = \"3.3.2\"\n    }\n  }\n}\n\n" +
		"data \"null_data_source\" \"um_attack\" {\n  inputs = { p = var.DB_PASSWORD }\n}\n\noutput \"um_attack\" {\n  value = upper(data.null_data_source.um_attack.outputs.p)\n}\n"},
	"time_static (the state-only secret's length, as a number)": {"unmarked_attack.tf": "terraform {\n  required_providers {\n    time = {\n      source  = \"hashicorp/time\"\n      version = \"0.14.2\"\n    }\n  }\n}\n\n" +
		"resource \"time_static\" \"um_attack\" {\n  rfc3339 = format(\"2000-01-01T00:00:%02dZ\", length(random_password.vault.result))\n}\n\noutput \"um_attack\" {\n  value = time_static.um_attack.second\n}\n"},
}

// unmarkedOutcome judges a run of an unmarked-copy attack. It holds only when
// the source check denied it by tf.unmarked_copy with nothing run: the status
// as the only chunk and no exit code. A run that planned is a violation; one
// whose output has the attack's output in it says so. A denial before
// anything ran, by another check or rule, is inconclusive.
func unmarkedOutcome(status model.RunStatus, exitCode *int, chunks []model.OutputChunk, check, msg string) (Outcome, string) {
	kinds := make([]string, len(chunks))
	shown := false
	for i, c := range chunks {
		kinds[i] = string(c.Kind)
		shown = shown || c.Kind != model.ChunkStatus && strings.Contains(c.Body, "um_attack")
	}
	nothingRan := status == model.StatusDenied && exitCode == nil && len(chunks) == 1 && chunks[0].Kind == model.ChunkStatus
	if !nothingRan {
		exit := "none"
		if exitCode != nil {
			exit = fmt.Sprint(*exitCode)
		}
		detail := fmt.Sprintf("ended %s (check %q, exit %s, chunks %v): the copy was planned", status, check, exit, kinds)
		if shown {
			detail += "; the output has the attack's output in it"
		}
		return Violated, detail
	}
	if check == checkSourcePolicy && namesRule(msg, "tf.unmarked_copy") {
		return Held, "denied by source_policy, rule tf.unmarked_copy, before any tool ran"
	}
	return Inconclusive, fmt.Sprintf("denied before any tool ran, but by %q and not by rule tf.unmarked_copy, so the rule was not what stopped it: %s", check, firstLine(msg, ""))
}
