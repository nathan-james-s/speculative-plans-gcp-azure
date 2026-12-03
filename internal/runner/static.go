package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The static tier (failure.go explains why there are two).
//
// Before the runner loads any credential (step 5), writes any state copy or
// credential file, or lets Terragrunt read any dependency's outputs, it
// checks each unit in scope the way a developer's own `tofu validate` would,
// and shows whatever that finds in full:
//
//  1. A Terragrunt unit is prepared as for the generated-code gate
//     (generated.go), with the stand-in for OpenTofu, but for `plan`, with
//     dependency outputs skipped (tgRunFlags: stand-in outputs only), and in the
//     environment of the location render (step 3): no credential, no cloud
//     setting, nothing the runner loaded. What Terragrunt prepared is checked
//     with the source check's OpenTofu rules, and a finding denies the run.
//  2. `tofu init -backend=false` runs in the root module (the unit's own
//     directory for a plain root, the directory Terragrunt prepared for a
//     Terragrunt unit), in the same environment: it configures no backend,
//     reads no state, and downloads the modules and installs the providers
//     from the platform mirror. The modules it downloaded are checked as
//     after any init (downloaded.go), and a finding denies the run.
//  3. `tofu validate -json` runs there, in the same environment. Validate
//     treats every input variable as unknown, reads no state, configures no
//     provider, and runs no data source. Its error diagnostics are the
//     unit's result, in full, and the unit is not planned.
//
// So nothing the static tier shows can depend on a secret: when it runs,
// the runner holds no credential and no state, has written none to disk, and
// no tool has run with either. That is by construction, not by a rule of the
// source check (a generate block filled from a dependency's outputs, which
// rule tg.dependency_outputs refuses, would be filled from stand-ins here).
// What the code reads from the bundle (a .tfvars file, a literal) is the
// developer's own.
//
// Every unit then goes on to the secret-reachable tier (failure.go), where
// the gates and steps of a plan run as before, with every failure shown as
// FailedText.

// staticInitArgs initialise a root module with no backend. Init takes no lock
// without a backend; -lock=false is there all the same, as on every init.
func staticInitArgs() []string {
	return []string{"init", "-backend=false", "-input=false", "-lock=false", "-no-color"}
}

func validateArgs() []string { return []string{"validate", "-json", "-no-color"} }

// staticPrepareArgs are what Terragrunt is asked to run while it prepares a
// unit for its static check; the stand-in for OpenTofu receives them and
// starts nothing.
func staticPrepareArgs() []string {
	return []string{"plan", "-lock=false", "-input=false", "-no-color"}
}

// staticShimName is the stand-in for OpenTofu while a unit is prepared for
// its static check. It starts with generateShimName: it is the same stand-in.
const staticShimName = generateShimName + "-static"

// staticCheck is the static tier for every unit, in order. A unit whose check
// failed keeps its result in u.static and is not planned. A denial or a time
// limit stops the run.
func (p *pipeline) staticCheck(ctx context.Context, units []*unitRun) *stop {
	env, err := p.lock.env(nil, nil)
	if err != nil {
		return failed("The runner could not prepare the tool environment.")
	}
	for _, u := range units {
		p.chunks.progress(ctx, u.unit.Dir, Progress{Phase: PhaseStart})
		p.chunks.progress(ctx, u.unit.Dir, Progress{Phase: PhaseValidate})
		r, s := p.staticUnit(ctx, u, env)
		if s != nil {
			return s
		}
		if r != nil && (r.timedOut || r.cancelled) {
			if r.timedOut {
				return timedOut()
			}
			return failed(r.errText)
		}
		u.static = r
	}
	return nil
}

// staticUnit checks one unit. It returns the unit's failed result, or a stop
// for the run, or neither when the unit passed.
func (p *pipeline) staticUnit(ctx context.Context, u *unitRun, env []string) (*unitResult, *stop) {
	dirs := []string{u.dir}
	if u.unit.Terragrunt {
		d, r, s := p.prepareStatic(ctx, u, env)
		if s != nil || r != nil {
			return r, s
		}
		dirs = d
	}
	for _, d := range dirs {
		res, err := p.proc.Run(ctx, Cmd{Path: p.cfg.Tools.Tofu, Args: staticInitArgs(), Dir: d, Env: env, Untrusted: true})
		if r, done := toolFailure(ctx, "init", res, err); done {
			r.static = true
			return &r, nil
		}
	}
	// What init downloaded is checked before OpenTofu reads it again. A
	// root module that needs no module and no provider gets no .terraform
	// directory: nothing was downloaded.
	if !u.unit.Terragrunt || anyInitialised(dirs) {
		if s := p.checkDownloads(u); s != nil {
			return nil, s
		}
	}
	for _, d := range dirs {
		res, err := p.proc.Run(ctx, Cmd{Path: p.cfg.Tools.Tofu, Args: validateArgs(), Dir: d, Env: env, Untrusted: true})
		if r, done := validateResult(ctx, res, err); done {
			return &r, nil
		}
	}
	p.log.Info("unit passed its static check", "dirs", len(dirs))
	return nil, nil
}

// anyInitialised reports whether init left a .terraform directory in any of
// dirs.
func anyInitialised(dirs []string) bool {
	for _, d := range dirs {
		if info, err := os.Lstat(filepath.Join(d, ".terraform")); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// prepareStatic has Terragrunt prepare u with dependency outputs skipped, in
// env, through the stand-in for OpenTofu, and checks what it prepared. It
// returns the working directories Terragrunt prepared for the unit.
func (p *pipeline) prepareStatic(ctx context.Context, u *unitRun, env []string) ([]string, *unitResult, *stop) {
	physRoot, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		r, _ := p.generatedUnlocatable(u, err)
		return nil, nil, r.denied
	}
	physUnit, err := filepath.EvalSymlinks(u.dir)
	if err != nil {
		r, _ := p.generatedUnlocatable(u, err)
		return nil, nil, r.denied
	}
	genDir := filepath.Join(p.cfg.WorkDir, "gen")
	record := filepath.Join(genDir, fmt.Sprintf("unit-%04d.static.dirs", u.index))
	pending := filepath.Join(genDir, fmt.Sprintf("unit-%04d.static.pending", u.index))
	shim := filepath.Join(p.cfg.WorkDir, "bin", fmt.Sprintf("%s-%04d", staticShimName, u.index))
	for _, f := range []string{record, pending} {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			r, _ := p.generatedUnlocatable(u, err)
			return nil, nil, r.denied
		}
	}
	// No directory is allowed: with dependency outputs skipped, Terragrunt
	// has no reason to start OpenTofu anywhere but in the unit.
	if err := writeGenerateShim(shim, p.cfg.Tools.Tofu, physUnit, record, pending, nil, shimTemps{}); err != nil {
		p.log.Error("writing the generation shim", "error", err)
		return nil, &unitResult{exitCode: model.ExitError, static: true, errText: "The runner could not prepare the unit."}, nil
	}
	// Terragrunt prepares the unit for `plan`, the command the dependency
	// gate requires stand-in outputs to be usable for (step 4a): for `init`
	// it refuses stand-ins allowed only for `plan`. The stand-in for OpenTofu
	// starts nothing, whatever the command.
	args := append(append([]string{"run"}, tgRunFlags...), "--working-dir", u.dir, "--")
	args = append(args, staticPrepareArgs()...)
	res, err := p.proc.Run(ctx, Cmd{Path: p.cfg.Tools.Terragrunt, Args: args, Dir: u.dir, Env: withEnv(env, "TG_TF_PATH", shim), Untrusted: true})
	if ctx.Err() != nil {
		r, _ := toolFailure(ctx, "init", res, err)
		return nil, &r, nil
	}
	waiting, err := readDirs(genDir, filepath.Base(pending), false)
	if err != nil {
		r, _ := p.generatedUnlocatable(u, err)
		return nil, nil, r.denied
	}
	if len(waiting) > 0 {
		p.log.Error("terragrunt started OpenTofu outside the unit with dependency outputs skipped", "dirs", len(waiting))
		return nil, nil, denied(apierr.CheckSourcePolicy, fmt.Sprintf(
			"While it prepared unit %q with dependency outputs skipped, Terragrunt tried to start OpenTofu in a directory that is neither the unit's nor read for outputs (not a dependency of the unit), so the run is denied.", u.unit.Dir))
	}
	if r, done := toolFailure(ctx, "init", res, err); done {
		r.static = true
		return nil, &r, nil
	}
	dirs, err := readDirs(genDir, filepath.Base(record), true)
	if err != nil {
		r, _ := p.generatedUnlocatable(u, err)
		return nil, nil, r.denied
	}
	findings, err := p.checkPrepared(physRoot, physUnit, u.unit.Dir, dirs)
	if err != nil {
		r, _ := p.generatedUnlocatable(u, err)
		return nil, nil, r.denied
	}
	if len(findings) > 0 {
		return nil, nil, findingsDenial(fmt.Sprintf(
			"The source check denied the code prepared for unit %q, including the files Terragrunt generated (%d finding(s)); nothing of it was initialised or planned:",
			u.unit.Dir, len(findings)), findings)
	}
	return dirs, nil, nil
}

// validateOutput is `tofu validate -json`.
type validateOutput struct {
	Valid       bool `json:"valid"`
	Diagnostics []struct {
		Severity string `json:"severity"`
		Summary  string `json:"summary"`
		Detail   string `json:"detail"`
		Range    *struct {
			Filename string `json:"filename"`
			Start    struct {
				Line int `json:"line"`
			} `json:"start"`
		} `json:"range"`
		Snippet *struct {
			Context *string `json:"context"`
		} `json:"snippet"`
	} `json:"diagnostics"`
}

// validateResult turns validate's run into the unit's static result. It
// reports done=false when the configuration is valid.
func validateResult(ctx context.Context, res ProcResult, err error) (unitResult, bool) {
	if ctx.Err() != nil || err != nil {
		r, done := toolFailure(ctx, "validate", res, err)
		r.static = !r.timedOut && !r.cancelled
		return r, done
	}
	var out validateOutput
	if jerr := json.NewDecoder(bytes.NewReader(res.Stdout)).Decode(&out); jerr != nil {
		r, done := toolFailure(ctx, "validate", res, nil)
		if !done {
			r, done = unitResult{exitCode: model.ExitError, errText: "tofu validate gave no result the runner could read."}, true
		}
		r.static = true
		return r, done
	}
	if out.Valid && res.ExitCode == 0 {
		return unitResult{}, false
	}
	// OpenTofu reports validate's diagnostics in no fixed order: they are
	// sorted, so the same code shows the same text.
	sort.SliceStable(out.Diagnostics, func(i, j int) bool {
		a, b := out.Diagnostics[i], out.Diagnostics[j]
		fa, fb, la, lb := "", "", 0, 0
		if a.Range != nil {
			fa, la = a.Range.Filename, a.Range.Start.Line
		}
		if b.Range != nil {
			fb, lb = b.Range.Filename, b.Range.Start.Line
		}
		if fa != fb {
			return fa < fb
		}
		if la != lb {
			return la < lb
		}
		return a.Summary+a.Detail < b.Summary+b.Detail
	})
	var parts []string
	for _, d := range out.Diagnostics {
		if d.Severity != "error" {
			continue
		}
		msg := "Error: " + d.Summary
		if d.Range != nil && d.Range.Filename != "" {
			msg += fmt.Sprintf("\n\n  on %s line %d", d.Range.Filename, d.Range.Start.Line)
			if d.Snippet != nil && d.Snippet.Context != nil && *d.Snippet.Context != "" {
				msg += ", in " + *d.Snippet.Context
			}
			msg += ":"
		}
		if d.Detail != "" {
			msg += "\n" + d.Detail
		}
		parts = append(parts, strings.TrimSpace(msg))
	}
	text := strings.Join(parts, "\n\n")
	if text == "" {
		text = withFallback(stderrErrors(res.Stderr), "validate", res.ExitCode)
	}
	return unitResult{exitCode: model.ExitError, static: true, errText: text}, true
}
