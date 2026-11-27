package runner

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// What a failed unit shows (constitution Principle II; contracts/runner.md,
// "Output rules"; docs/security-model.md, "What a failed plan shows").
//
// Once a unit's tools can reach state, the workspace's credentials, or a
// dependency's real outputs, their error text can carry a secret, and no
// scrubber can tell: OpenTofu quotes the argument of a failing function call
// whole ("invalid CIDR address: <the value>") whether or not it is sensitive,
// substr() first defeats exact-value scrubbing, Terragrunt quotes the value of
// every reference in an expression it fails to evaluate, and providers echo
// their arguments. A condition's own message is fixed, but which of many
// conditions fail is chosen by the secret, and so is which resources were
// planned, or refreshed, before a plan failed. One failed plan can carry a
// whole secret that way.
//
// So a unit's errors come in two tiers:
//
//   - The static tier (static.go) runs before anything secret is in reach
//     and its errors are shown in full.
//   - Everything after it, whatever fails (Terragrunt's preparation with
//     credentials and real dependency outputs, init with a backend, the plan,
//     show, the provider schemas, the plan data, the policy evaluation, the
//     generated configuration), shows FailedText and nothing else: no
//     diagnostic, no count of them, no progress that came from the tools, no
//     generated configuration, and no summary. The only exceptions are the
//     runner's own words for a time limit or a cancellation, which depend on
//     the clock, not on the unit's data, and a plan whose every error is on
//     the allowlist (allowedDiagnostics).
//
// What is left for a failed unit is one bit per unit per run: that it failed.
// Its output is otherwise the same whatever any secret is (the scrubbing of
// output aside, which replaces a literal of the code that equals a loaded
// secret, and timing, both recorded as residual risks).

// FailedText is the whole of a failed unit's text once its tools could reach
// state, credentials, or dependency outputs.
func FailedText(unit string) string {
	return fmt.Sprintf("unit %q: the plan failed after reading state and credentials; details are withheld because they can contain secret values.\n\n"+
		"The unit passed the static checks, which show their errors in full: `tofu validate`, run with no credentials and no state. "+
		"An error after that depends on live data or access: a refused or failed cloud call, a provider error, a failed precondition, postcondition, "+
		"or variable validation, or a function given a value from state, a credential, or a dependency's outputs. "+
		"Run `iac check` and fix what it reports, look for such an error with the unit's recorded state in mind, "+
		"or ask a platform admin, who can run the plan with the workspace's access, to look.", unit)
}

// missingVariableDetail is the detail of OpenTofu's "No value for required
// variable" for a root module variable (TestOpenTofuAllowlistedDiagnostics
// pins it with the real tool).
var missingVariableDetail = regexp.MustCompile(`^The root module input variable "[A-Za-z_][A-Za-z0-9_-]*" is not set, and has no default value\. Use a -var or -var-file command line argument to provide a value for this variable\.$`)

// AllowedDiagnostic reports whether an error diagnostic of OpenTofu's, by its
// summary, detail, and address, is on the allowlist (allowedDiagnostics). A
// test with the real tool pins the wording it matches.
func AllowedDiagnostic(summary, detail, address string) bool {
	return summary == "No value for required variable" && address == "" && missingVariableDetail.MatchString(detail)
}

// allowedDiagnostics returns the text of a failed plan whose every error
// diagnostic is on the allowlist, and false otherwise. An allowed diagnostic
// beside any other withholds the whole unit: which other diagnostic is there
// could choose it.
//
// The allowlist holds diagnostics that provably carry no value:
//
//   - "No value for required variable", for a plain OpenTofu root. OpenTofu
//     checks the root module's variables before it evaluates anything, and
//     stops there, so the diagnostic is alone. Which variables have values is
//     fixed by the code (its declarations and .tfvars files) and by the names
//     of the workspace's credential mapping, never by a value: an empty
//     credential is a value. For a Terragrunt unit the variables come from
//     Terragrunt's inputs, whose very keys can be computed from a credential
//     (get_env) or a dependency's outputs, so it is withheld there.
func allowedDiagnostics(u *unitRun, r unitResult) (string, bool) {
	if u.unit.Terragrunt || r.toolText || len(r.diags) == 0 {
		return "", false
	}
	var parts []string
	for _, d := range r.diags {
		if !AllowedDiagnostic(d.Summary, d.Detail, d.Address) {
			return "", false
		}
		parts = append(parts, "Error: "+d.Summary+"\n"+d.Detail)
	}
	return strings.Join(parts, "\n\n"), true
}

// failureText is what a unit that failed after its static check shows.
func failureText(u *unitRun, r unitResult) string {
	switch {
	case r.static:
		return r.errText
	case r.timedOut, r.cancelled:
		return r.errText
	}
	if text, ok := allowedDiagnostics(u, r); ok {
		return text
	}
	return FailedText(u.unit.Dir)
}

// maxHeldProgress caps the progress held for one unit. What is past it is
// dropped; progress is best effort.
const maxHeldProgress = 10000

// heldProgress is a unit's progress from the plan's event stream, held until
// the unit's outcome is known. It is filled by the event reader's goroutine
// and read once the plan has exited.
type heldProgress struct {
	mu      sync.Mutex
	entries []Progress
	dropped int
}

func (h *heldProgress) add(p Progress) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.entries) >= maxHeldProgress {
		h.dropped++
		return
	}
	h.entries = append(h.entries, p)
}

// list returns the held progress, the number of resources refreshed first.
func (h *heldProgress) list() []Progress {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Clone(h.entries)
	slices.SortStableFunc(out, func(a, b Progress) int {
		return cmp.Compare(boolInt(a.Phase != PhaseRefresh), boolInt(b.Phase != PhaseRefresh))
	})
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// finishProgress writes what a unit's progress may show once its outcome is
// known: the held progress of a unit that succeeded, nothing of a unit that
// failed, and then the done chunk with the unit's exit code.
func (p *pipeline) finishProgress(ctx context.Context, unit string, exitCode int, held *heldProgress) {
	if exitCode != model.ExitError {
		for _, pg := range held.list() {
			p.chunks.progress(ctx, unit, pg)
		}
		if held != nil && held.dropped > 0 {
			p.log.Info("progress past the limit was dropped", "dropped", held.dropped)
		}
	}
	code := exitCode
	p.chunks.progress(ctx, unit, Progress{Phase: PhaseDone, ExitCode: &code})
}

// heartbeatEvery is how often a unit that is planning says so.
var heartbeatEvery = 15 * time.Second

// startPlanning writes a unit's planning chunk and then, until the returned
// function is called, the same with the seconds elapsed every heartbeatEvery,
// so a caller sees the run is alive while nothing of the plan itself may be
// shown yet. The heartbeat depends on the clock alone.
func (p *pipeline) startPlanning(ctx context.Context, unit string) (stop func()) {
	p.chunks.progress(ctx, unit, Progress{Phase: PhasePlanning})
	begun := time.Now()
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(heartbeatEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				p.chunks.progress(context.WithoutCancel(ctx), unit, Progress{Phase: PhasePlanning, Elapsed: int(time.Since(begun).Seconds())})
			}
		}
	})
	return func() {
		close(done)
		wg.Wait()
	}
}
