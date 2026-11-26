package runner

import (
	"fmt"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/summary"
)

// Drift checks (contracts/runner.md "Operations"; spec US7). Both operations are
// the plan operation with a different question, so they pass every gate a plan
// passes, in the same order, run each unit with the same init and plan
// invocations (-lock=false -input=false, never apply, never write state), and
// build their output from plan data and redact it exactly as a plan's:
//
//   - drift_refresh runs `plan -refresh-only` over the code of a bundle. Only the
//     refresh is reported: what changed outside OpenTofu since the last apply,
//     from resource_drift, and the output values that change with it. The code
//     supplies what a refresh needs and can't be guessed (provider
//     configuration, aliases, modules, the state location), not the comparison:
//     a refresh-only plan proposes no change to any resource.
//   - drift_full is an ordinary plan of a default-branch commit's bundle: the
//     code at that commit compared with live infrastructure.
//
// Spike 8 (docs/spikes/refresh-only.md) decided that drift_refresh requires a
// bundle rather than a platform-generated root with no code: such a root misses
// real drift, reports every output as removed, can't configure providers that
// need configuration, aliased providers, or module providers, and the request
// has no way to name a state object without code.

// isDrift reports whether op is a drift check.
func isDrift(op model.RunOperation) bool {
	return op == model.RunDriftRefresh || op == model.RunDriftFull
}

// checkDriftRequest refuses a drift request the runner can't run. It returns nil
// for every other operation.
func checkDriftRequest(req model.RunRequest) *stop {
	if !isDrift(req.Operation) {
		return nil
	}
	if !req.HasBundle {
		return badBundle(fmt.Sprintf("A %s drift check needs a bundle: the code supplies the provider configuration and the state location.", req.Operation))
	}
	if req.Fast {
		return badBundle("A drift check always refreshes, so it can't be a fast plan.")
	}
	return nil
}

// operationPlanFlags are the plan flags the operation adds to planArgs.
func (p *pipeline) operationPlanFlags() []string {
	if p.req.Operation == model.RunDriftRefresh {
		return []string{"-refresh-only"}
	}
	return nil
}

// Notes that start a drift check's text.
const (
	// FullDriftNote starts the text of every unit of a full drift check.
	FullDriftNote = "Full drift check: the code of a commit of the default branch (the result names it), compared with live infrastructure. The changes below are what applying that code now would do. Nothing was applied and state was not modified."
	// RefreshDriftNote starts the text of every unit of a refresh-only drift check.
	RefreshDriftNote = "Refresh-only drift check: the recorded state compared with live infrastructure. Nothing was applied and state was not modified."
	// NoStateDriftNote is added for a unit that has no state object.
	NoStateDriftNote = "This unit has no state yet, so nothing has been applied that could drift."
)

// describeDrift replaces a unit's plan text and summary with the drift check's.
// It changes nothing for other operations. Everything it uses is plan data, and
// the result is redacted like a plan's (redactOutputs).
func (p *pipeline) describeDrift(u *unitRun, plan *summary.Plan, schemas *summary.Schemas, text *string, sum *model.StructuredSummary) {
	note := ""
	switch p.req.Operation {
	case model.RunDriftRefresh:
		note = RefreshDriftNote
		*text = summary.DriftText(plan, schemas)
		*sum = summary.DriftStructured(plan, schemas)
	case model.RunDriftFull:
		note = FullDriftNote
		// The plan text says what the code would change. What a refresh found
		// changed outside OpenTofu explains part of it, so it comes first.
		if section := summary.DriftSection(plan, schemas); section != "" {
			*text = section + "\n" + *text
		}
	default:
		return
	}
	if u.noState {
		note += "\n" + NoStateDriftNote
	}
	*text = note + "\n\n" + *text
}
