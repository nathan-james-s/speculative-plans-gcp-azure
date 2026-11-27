package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/summary"
)

// The generate operation (contracts/runner.md; spec US8, FR-039): a plan with
// -generate-config-out over the unit's import blocks, through the same gates as
// a plan, with -lock=false and nothing written to state. The generated file is
// processed (generate_config.go), then redacted with the plan text, and returned
// only in `generated` chunks: it is data derived from live resources.
//
// The adopter's plan policy is evaluated on the plan data as for a plan (step
// 9), and a blocking failure denies the run; the generated configuration is
// still returned, like a denied plan's text. A unit that failed returns no
// configuration (failure.go).

// generatedDir holds each unit's generated file, outside the bundle.
const generatedDir = "generated"

// maxGeneratedBytes caps a generated file the runner reads.
const maxGeneratedBytes = 4 << 20

// GenerateNothingNote is the plan text note for a unit with nothing to generate.
const GenerateNothingNote = "No configuration was generated: no import block in this unit imports a resource that has no configuration."

// generateArgs: the plan arguments with the generated file outside the bundle.
// OpenTofu refuses to overwrite an existing file, and each unit gets a new one.
func generateArgs(planFile, configOut string) []string {
	return append(planArgs(planFile, false), "-generate-config-out="+configOut)
}

// generatedOutput is one unit's generated configuration before redaction.
type generatedOutput struct {
	config string
	notes  []string
}

// generate runs steps 7 to 11 for the generate operation.
func (p *pipeline) generate(ctx, toolCtx context.Context, units []*unitRun) model.RunOutcome {
	// Importing reads the live resource, so a refresh is never skipped.
	p.req.Fast = false
	dir := filepath.Join(p.cfg.WorkDir, generatedDir)
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- the tool user writes here
		return failed("The runner could not prepare its working directory.").outcome
	}
	if p.deps.ChownTree != nil {
		if err := p.deps.ChownTree(dir); err != nil {
			return failed("The runner could not prepare its working directory.").outcome
		}
	}

	var outs []unitOutput
	var gens []generatedOutput
	timedOutRun := false
	for i, u := range units {
		if u.static != nil {
			// The unit failed its static check, whose errors are shown.
			out := p.buildUnit(toolCtx, u, *u.static)
			p.finishProgress(ctx, u.unit.Dir, out.exitCode, nil)
			outs = append(outs, out)
			gens = append(gens, generatedOutput{})
			continue
		}
		file := filepath.Join(dir, fmt.Sprintf("unit-%04d.tf", i))
		stopBeat := p.startPlanning(ctx, u.unit.Dir)
		r, raw, readErr := p.generateUnit(toolCtx, u, file)
		stopBeat()
		if r.denied != nil {
			p.logGate("downloaded_code", time.Now(), r.denied)
			return r.denied.outcome
		}
		out := p.buildUnit(toolCtx, u, r)
		gen := p.processUnit(u, r, raw, readErr, &out)
		if out.exitCode == model.ExitError {
			// Nothing of a failed unit is shown but failureText: not its
			// errors, and not what it generated before it failed, since which
			// imports succeeded can be chosen by a secret.
			out.text, out.summary, gen = failureText(u, r), nil, generatedOutput{}
		}
		p.finishProgress(ctx, u.unit.Dir, out.exitCode, r.progress)
		outs = append(outs, out)
		gens = append(gens, gen)
		if r.timedOut || deadlinePassed(toolCtx) {
			timedOutRun = true
			break
		}
	}

	// Generated configuration is redacted first, so that whatever the secret
	// scan finds in it is also scrubbed from the plan text, and the chunk
	// writer scrubs every body once more with the complete set on the way out.
	docs := make([]string, len(gens))
	for i, g := range gens {
		docs[i] = g.config
	}
	redGen, err := redact.Redactor{Scrub: p.scrub, Scanner: p.scanner}.Texts(ctx, docs)
	if err != nil {
		return p.redactionFailed(ctx, err)
	}
	for i := range outs {
		if len(gens[i].notes) > 0 {
			outs[i].text = strings.TrimRight(outs[i].text, "\n") + "\n\n" + strings.Join(gens[i].notes, "\n") + "\n"
		}
	}
	redacted, err := p.redactOutputs(ctx, outs)
	if err != nil {
		return p.redactionFailed(ctx, err)
	}
	textLimit := p.cfg.TextLimit
	if textLimit <= 0 {
		textLimit = summary.DefaultLimits.MaxText
	}
	for i, o := range redacted {
		if err := p.chunks.write(ctx, model.ChunkPlanText, o.unit, o.text); err != nil {
			return failed("").outcome
		}
		if o.summary != nil {
			if err := p.chunks.writeJSON(ctx, model.ChunkSummary, o.unit, o.summary); err != nil {
				return failed("").outcome
			}
		}
		if redGen[i] != "" {
			if err := p.chunks.write(ctx, model.ChunkGenerated, o.unit, redact.Truncate(p.scrub.String(redGen[i]), textLimit)); err != nil {
				return failed("").outcome
			}
		}
		if o.policy != nil {
			if err := p.chunks.writeJSON(ctx, model.ChunkPolicy, o.unit, o.policy); err != nil {
				return failed("").outcome
			}
		}
	}

	if timedOutRun {
		return model.RunOutcome{Status: model.StatusTimedOut}
	}
	exit := model.ExitNoChanges
	policy := ""
	for _, o := range outs {
		switch {
		case o.exitCode == model.ExitError:
			exit = model.ExitError
		case o.exitCode == model.ExitChanges && exit != model.ExitError:
			exit = model.ExitChanges
		}
		if o.policy != nil {
			policy = worstPolicy(policy, o.policy.Result)
		}
	}
	outcome := model.RunOutcome{Status: model.StatusSucceeded, ExitCode: &exit, PolicyResult: policy}
	switch {
	case exit == model.ExitError:
		outcome.Status = model.StatusFailed
	case policy == PolicyFail && p.cfg.PolicyBlocking:
		outcome.Status = model.StatusDenied
		outcome.Denial = &model.Denial{Check: string(apierr.CheckPlanPolicy), Message: "The plan policy failed and is configured to block."}
	}
	return outcome
}

func (p *pipeline) redactionFailed(ctx context.Context, err error) model.RunOutcome {
	p.log.Error("redaction failed; no output is returned", "error", err)
	s := failed("The output could not be redacted, so none is returned.")
	p.writeNote(ctx, s.note)
	return s.outcome
}

// generateUnit runs init, plan with -generate-config-out, show -json, and
// providers schema -json for one unit, and reads the generated file. OpenTofu
// writes the file even when the plan then fails (for example because the
// generated configuration conflicts with itself), so the file and the schemas
// are read whenever init succeeded; but a unit that failed returns neither its
// errors nor the file (failure.go): which imports were generated before the
// plan failed can be chosen by a secret.
func (p *pipeline) generateUnit(ctx context.Context, u *unitRun, file string) (finished unitResult, generated []byte, generatedErr error) {
	defer func() {
		finished = p.afterUnit(u, finished)
		if finished.denied != nil {
			generated, generatedErr = nil, nil
		}
	}()
	if r, done := p.checkGenerated(ctx, u); done {
		return r, nil, nil
	}
	path, args := p.tool(u, initArgs()...)
	res, err := p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Untrusted: true})
	if r, done := toolFailure(ctx, "init", res, err); done {
		return r, nil, nil
	}
	if s := p.checkInitialised(u); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}, nil, nil
	}
	if s := p.checkDownloads(u); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}, nil, nil
	}

	pr, pw := io.Pipe()
	held := &heldProgress{}
	events := &eventReader{emit: held.add}
	var wg sync.WaitGroup
	wg.Go(func() { events.read(pr) })
	path, args = p.tool(u, generateArgs(u.planFile, file)...)
	res, err = p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Stdout: pw, Untrusted: true})
	_ = pw.Close()
	wg.Wait()
	var result unitResult
	planned := false
	switch {
	case ctx.Err() != nil || err != nil:
		result, _ = toolFailure(ctx, "plan", res, err)
		return result, nil, nil
	case events.overlong > 0:
		return unitResult{exitCode: model.ExitError, errText: overlongError(events.overlong)}, nil, nil
	case res.ExitCode != model.ExitNoChanges && res.ExitCode != model.ExitChanges:
		result = planFailure(events, res)
	default:
		planned = true
		result.exitCode = res.ExitCode
		result.progress = held
	}

	raw, readErr := readGenerated(file)

	if planned {
		path, args = p.tool(u, showArgs(u.planFile)...)
		res, err = p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Untrusted: true})
		if r, done := toolFailure(ctx, "show", res, err); done {
			return r, raw, readErr
		}
		result.planJSON = res.Stdout
	}
	path, args = p.tool(u, schemaArgs()...)
	res, err = p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: u.env, Untrusted: true})
	if r, done := toolFailure(ctx, "providers schema", res, err); done {
		if !planned {
			// Keep the plan's error; without schemas the file is not returned.
			return result, raw, readErr
		}
		return r, raw, readErr
	}
	result.schemaJSON = res.Stdout
	return result, raw, readErr
}

// readGenerated reads the generated file. A tool process wrote it, so it is
// opened through an os.Root, must be a regular file, and is size-limited: a
// link planted in its place can't make the runner read anything else. A missing
// file means nothing was generated.
func readGenerated(file string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(file)
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the generated file is not a regular file")
	}
	if fi.Size() > maxGeneratedBytes {
		return nil, errGeneratedTooLarge
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxGeneratedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxGeneratedBytes {
		return nil, errGeneratedTooLarge
	}
	return data, nil
}

var errGeneratedTooLarge = fmt.Errorf("the generated configuration is larger than %d bytes", maxGeneratedBytes)

// processUnit applies the structural layer to a unit's generated file and
// explains the result in notes appended to the unit's plan text. It fails
// closed: when the file can't be read, parsed, or checked against the provider
// schemas, no configuration is returned and the unit fails.
func (p *pipeline) processUnit(u *unitRun, r unitResult, raw []byte, readErr error, out *unitOutput) generatedOutput {
	fail := func(note string) generatedOutput {
		out.exitCode = model.ExitError
		return generatedOutput{notes: []string{note}}
	}
	switch {
	case readErr != nil:
		p.log.Error("reading the generated configuration", "unit", u.unit.Dir, "error", readErr)
		if errors.Is(readErr, errGeneratedTooLarge) {
			return fail(fmt.Sprintf("The generated configuration is larger than %d bytes, so it is not returned. Generate fewer resources at a time.", maxGeneratedBytes))
		}
		return fail("The generated configuration could not be read, so it is not returned.")
	case len(raw) == 0:
		if r.exitCode == model.ExitError {
			return generatedOutput{}
		}
		return generatedOutput{notes: []string{GenerateNothingNote}}
	case r.schemaJSON == nil:
		return fail("The provider schemas could not be read, so the generated configuration can't be checked for sensitive attributes and is not returned.")
	}
	schemas, err := parseGenSchemas(r.schemaJSON)
	if err != nil {
		return fail("The provider schemas could not be read, so the generated configuration can't be checked for sensitive attributes and is not returned.")
	}
	res, err := processGenerated(raw, schemas)
	if err != nil {
		return fail("The generated configuration does not parse, so it is not returned.")
	}
	notes := []string{fmt.Sprintf("Configuration was generated for %d resource(s); it is in the generated output, with comments removed.", res.resources)}
	if r.exitCode == model.ExitError {
		notes = append(notes, "The plan failed after generating it: fix the generated configuration as the errors above describe.")
	}
	if n := len(res.variables); n > 0 {
		names := make([]string, n)
		for i, v := range res.variables {
			names[i] = "var." + v.name
		}
		notes = append(notes, fmt.Sprintf("%d sensitive or write-only attribute(s) are variable references, declared at the end with sensitive = true: %s.", n, strings.Join(names, ", ")))
	}
	if len(res.withheld) > 0 {
		notes = append(notes, "Sensitive elements were left empty in: "+strings.Join(res.withheld, ", ")+".")
	}
	return generatedOutput{config: res.config, notes: notes}
}
