package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// unitRun is one unit to plan.
type unitRun struct {
	// index is the unit's position in the run; it names its files.
	index    int
	unit     locate.Unit
	ref      model.StateRef
	dir      string // absolute working directory
	noState  bool
	planFile string // absolute, outside the bundle
	// statePath is where a local backend for the unit keeps its state.
	statePath string
	env       []string
	// depends are the unit's Terragrunt dependency blocks, from its rendered
	// configuration.
	depends []depBlock
	// realOutputs lets Terragrunt read the dependencies' outputs from their real
	// state. The dependency gate sets it only when every dependency target in the
	// bundle is registered to this workspace and has state (dependency.go).
	realOutputs bool
	// outputs are the outputs Terragrunt read for the unit, by dependency
	// target: each output's name, and whether the dependency's state marks it
	// sensitive. readsSensitive is set once one was. seenCaptures are the
	// captures already read (sensitive.go).
	outputs        map[string]map[string]bool
	readsSensitive bool
	seenCaptures   map[string]bool
	// static is the unit's failed static check (static.go): its errors, shown
	// in full; the unit is not planned. Nil when the check passed.
	static *unitResult
}

// unitResult is what planning a unit produced. planJSON and schemaJSON hold
// cleartext secrets; they stay in memory and are discarded with the run.
type unitResult struct {
	exitCode   int
	planJSON   []byte
	schemaJSON []byte
	// errText is unredacted error text from the tools. It is redacted and
	// truncated before it is written anywhere. Only the static tier's (static
	// is set) and the runner's own text about a time limit or a cancellation
	// is ever shown; any other failure shows FailedText instead (failure.go).
	errText string
	// toolText reports that errText is a tool's own error output (stderr),
	// rather than OpenTofu's diagnostics or the runner's own text.
	toolText bool
	// static reports that the result is the unit's static check (static.go),
	// which ran with no credential, no state, and no dependency output in
	// reach, so its errors are shown in full.
	static    bool
	timedOut  bool
	cancelled bool
	// diags are the error diagnostics of a failed plan's event stream, which
	// are shown only when every one is on the allowlist (failure.go).
	diags []diagnostic
	// progress is what the plan's event stream gave, held until the unit's
	// outcome is known (failure.go).
	progress *heldProgress
	// denied, when set, stops the whole run: a gate between the unit's init
	// and its plan denied it (downloaded.go).
	denied *stop
}

// The argument lists of every OpenTofu subcommand the runner starts. Nothing in
// them comes from the bundle. Every subcommand that can take a state lock gets
// -lock=false: a read-only identity can't lock, and on the gcs backend a plan with
// locking on does not fail, it hangs (docs/spikes/gcp-readonly-plan.md). `show` of
// a plan file and `providers schema` have no -lock option and take no lock.

func initArgs() []string {
	return []string{"init", "-input=false", "-lock=false", "-no-color"}
}

// planArgs: never lock, never prompt, and report changes through the exit code
// (contracts/runner.md step 7; constitution Principle I).
func planArgs(planFile string, fast bool) []string {
	args := []string{"plan", "-lock=false", "-input=false", "-detailed-exitcode", "-json", "-out=" + planFile}
	if fast {
		args = append(args, "-refresh=false")
	}
	return args
}

func showArgs(planFile string) []string { return []string{"show", "-json", planFile} }

func schemaArgs() []string { return []string{"providers", "schema", "-json"} }

// tgRunFlags are on every `terragrunt run` of a unit whose dependencies use
// their stand-in outputs, which is every unit unless the dependency gate decided
// otherwise:
//
//   - --no-dependency-outputs: Terragrunt never reads another unit's outputs. A
//     `dependency` with mock outputs would otherwise still be resolved from the
//     dependency's real state whenever that state exists, which for a
//     cross-workspace dependency is a read of another workspace's state. With the
//     flag, mock outputs are all a dependency can supply.
//   - --no-auto-init: Terragrunt's automatic init can't be given -lock=false, so
//     the runner runs init itself, with initArgs.
var tgRunFlags = []string{"--no-dependency-outputs", "--no-auto-init"}

// tgRealOutputFlags are on every `terragrunt run` of a unit whose dependencies
// are read from real state. Terragrunt must initialise each dependency to run
// `output` in it, so automatic init stays on, and realOutputEnv gives every init
// -lock=false. --no-dependency-fetch-output-from-state makes Terragrunt read
// outputs through `tofu output` rather than its own storage client, so OpenTofu,
// with the platform CLI configuration, is the only thing that touches a backend.
var tgRealOutputFlags = []string{"--no-dependency-fetch-output-from-state"}

// realOutputEnv is added to the tool environment of a unit that reads real
// dependency outputs. TF_CLI_ARGS* is never inherited and no credential mapping
// may set it (Forbidden); only the runner sets it, here.
var realOutputEnv = map[string]string{"TF_CLI_ARGS_init": "-lock=false"}

// tool returns the executable and arguments for an OpenTofu subcommand in a unit:
// plain roots call tofu directly; Terragrunt units go through `terragrunt run`,
// which forwards everything after "--".
func (p *pipeline) tool(u *unitRun, args ...string) (string, []string) {
	if u.unit.Terragrunt {
		flags := tgRunFlags
		if u.realOutputs {
			flags = tgRealOutputFlags
		}
		tg := append([]string{"run"}, flags...)
		tg = append(tg, "--working-dir", u.dir, "--")
		return p.cfg.Tools.Terragrunt, append(tg, args...)
	}
	return p.cfg.Tools.Tofu, args
}

// planUnit runs the generated-code gate, init, plan, show -json, and providers
// schema -json for one unit, after its static check passed (static.go).
// Everything here can reach state, credentials, or dependency outputs, so a
// failure shows FailedText (failure.go), and the progress of the plan's event
// stream is held in the result until the unit's outcome is known. Init is the
// first command that touches the unit's backend, so prepareUnits must have
// run: when the state object is missing, init itself fails for a read-only
// identity.
func (p *pipeline) planUnit(ctx context.Context, u *unitRun, fast bool) (result unitResult) {
	defer func() { result = p.afterUnit(u, result) }()
	if r, done := p.checkGenerated(ctx, u); done {
		return r
	}
	path, args := p.tool(u, initArgs()...)
	res, err := p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Untrusted: true})
	if r, done := toolFailure(ctx, "init", res, err); done {
		return r
	}
	// Nothing reads the unit's state before its initialised backend is
	// checked against the approved location (backend.go).
	if s := p.checkInitialised(u); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}
	}
	if s := p.checkDownloads(u); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}
	}

	pr, pw := io.Pipe()
	held := &heldProgress{}
	events := &eventReader{emit: held.add}
	var wg sync.WaitGroup
	wg.Go(func() { events.read(pr) })
	path, args = p.tool(u, append(planArgs(u.planFile, fast), p.operationPlanFlags()...)...)
	res, err = p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Stdout: pw, Untrusted: true})
	_ = pw.Close()
	wg.Wait()
	if ctx.Err() != nil || err != nil {
		r, _ := toolFailure(ctx, "plan", res, err)
		return r
	}
	if events.overlong > 0 {
		return unitResult{exitCode: model.ExitError, errText: overlongError(events.overlong)}
	}
	if res.ExitCode != model.ExitNoChanges && res.ExitCode != model.ExitChanges {
		return planFailure(events, res)
	}
	exit := res.ExitCode

	path, args = p.tool(u, showArgs(u.planFile)...)
	res, err = p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Untrusted: true})
	if r, done := toolFailure(ctx, "show", res, err); done {
		return r
	}
	planJSON := res.Stdout

	path, args = p.tool(u, schemaArgs()...)
	res, err = p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Untrusted: true})
	if r, done := toolFailure(ctx, "providers schema", res, err); done {
		return r
	}
	return unitResult{exitCode: exit, planJSON: planJSON, schemaJSON: res.Stdout, progress: held}
}

// planFailure is the result of a plan that exited with an error: OpenTofu's
// error diagnostics, or the tool's own error text when it reported none.
func planFailure(events *eventReader, res ProcResult) unitResult {
	text := strings.Join(events.errors, "\n\n")
	fromTool := false
	if text == "" {
		text, fromTool = stderrErrors(res.Stderr), true
	}
	r := unitResult{exitCode: model.ExitError, errText: withFallback(text, "plan", res.ExitCode), toolText: fromTool}
	if !fromTool && !events.dropped {
		r.diags = events.diags
	}
	return r
}

// toolFailure turns a failed or non-zero process into a unit result. It reports
// done=false when the process succeeded.
func toolFailure(ctx context.Context, step string, res ProcResult, err error) (unitResult, bool) {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return unitResult{exitCode: model.ExitError, timedOut: true, errText: "The run reached its time limit during " + step + "."}, true
	case ctx.Err() != nil:
		return unitResult{exitCode: model.ExitError, cancelled: true, errText: "The run was cancelled during " + step + "."}, true
	case errors.Is(err, ErrOutputTooLarge):
		return unitResult{exitCode: model.ExitError, errText: "The output of " + step + " was larger than the runner accepts."}, true
	case err != nil:
		return unitResult{exitCode: model.ExitError, errText: "The runner could not start " + step + "."}, true
	case res.ExitCode != 0:
		return unitResult{exitCode: model.ExitError, errText: withFallback(stderrErrors(res.Stderr), step, res.ExitCode), toolText: true}, true
	}
	return unitResult{}, false
}

func withFallback(text, step string, code int) string {
	if strings.TrimSpace(text) != "" {
		return text
	}
	return fmt.Sprintf("%s failed with exit code %d and reported no error details.", step, code)
}

var (
	ansi = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	// tgLine is a Terragrunt log line: "15:04:05.000 LEVEL  message".
	tgLine = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}\.\d{3} +([A-Z]+) +(.*)$`)
)

// stderrErrors keeps only error text from a tool's stderr: Terragrunt lines at
// ERROR level, or, for OpenTofu (which writes only diagnostics to stderr), the
// whole stream. The result is still unredacted.
func stderrErrors(stderr []byte) string {
	s := ansi.ReplaceAllString(string(stderr), "")
	lines := strings.Split(s, "\n")
	var tg, out []string
	sawTG := false
	for _, l := range lines {
		m := tgLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		sawTG = true
		if m[1] == "ERROR" {
			tg = append(tg, strings.TrimPrefix(m[2], "tofu: "))
		}
	}
	if sawTG {
		out = tg
	} else {
		out = lines
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// unitPaths places a unit's plan file and local state outside the bundle.
func unitPaths(workDir string, i int) (planFile, statePath string) {
	return filepath.Join(workDir, "plans", fmt.Sprintf("unit-%04d.tfplan", i)),
		filepath.Join(workDir, "state", fmt.Sprintf("unit-%04d.tfstate", i))
}
