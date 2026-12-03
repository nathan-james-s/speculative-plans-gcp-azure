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
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/summary"
)

func timedOut() *stop {
	return &stop{outcome: model.RunOutcome{Status: model.StatusTimedOut}}
}

func deadlinePassed(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// locateUnits finds the units in scope and enforces the location rule (steps 3
// and 4). Render runs with no credentials loaded and with dependency outputs
// skipped. The returned renderer holds each rendered configuration for the
// dependency gate.
func (p *pipeline) locateUnits(ctx context.Context) ([]*unitRun, *capturingRenderer, *stop) {
	env, err := p.lock.env(nil, nil)
	if err != nil {
		return nil, nil, failed("The runner could not prepare the tool environment.")
	}
	renderer := &capturingRenderer{inner: tgRenderer{proc: p.proc, tools: p.cfg.Tools, env: env}}

	// Which units: the units the request names, exactly, whatever `all` says (in
	// a request split across workspaces each runner is sent its own units);
	// otherwise, with all, every unit under the scope; otherwise the unit at the
	// scope.
	var found []locate.Unit
	discovered := false
	seen := map[string]bool{}
	add := func(scope string, all bool) *stop {
		us, err := p.deps.Locator.FindUnits(p.root, scope, all)
		if err != nil {
			return denied(apierr.CheckLocationRule, fmt.Sprintf("No unit could be found at %q: %v", scope, err))
		}
		for _, u := range us {
			if !seen[u.Dir] {
				seen[u.Dir] = true
				found = append(found, u)
			}
		}
		return nil
	}
	switch {
	case len(p.req.Units) > 0:
		for _, u := range p.req.Units {
			if s := add(u, false); s != nil {
				return nil, nil, s
			}
		}
	case p.req.All:
		discovered = true
		if s := add(p.req.Scope, true); s != nil {
			return nil, nil, s
		}
	default:
		if s := add(p.req.Scope, false); s != nil {
			return nil, nil, s
		}
	}
	if len(found) == 0 {
		return nil, nil, denied(apierr.CheckLocationRule, "No unit was found in scope.")
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Dir < found[j].Dir })

	units := make([]*unitRun, 0, len(found))
	elsewhere := 0
	for _, u := range found {
		dir, ok := cleanScope(u.Dir)
		if !ok {
			return nil, nil, denied(apierr.CheckLocationRule, fmt.Sprintf("Unit directory %q is not a clean relative path.", u.Dir))
		}
		ref, err := p.deps.Locator.StateRef(ctx, p.root, u, renderer)
		if deadlinePassed(ctx) {
			return nil, nil, timedOut()
		}
		if err != nil {
			if discovered {
				// Fail closed even for a discovered unit: whose it is can't be
				// told. For the same reason it is not named and the render error
				// is not quoted: the unit may belong to another workspace, and on
				// a recorded commit the requester may never have seen it.
				return nil, nil, denied(apierr.CheckLocationRule, fmt.Sprintf(
					"The state location of a unit found under %q could not be determined, so nothing was planned. Plan the units under it by name to see which one and why.", p.req.Scope))
			}
			// A unit the caller named: the message names it and quotes the
			// error, which is redacted before it is written (Run, writeNote).
			return nil, nil, denied(apierr.CheckLocationRule, fmt.Sprintf("The state location of unit %q could not be determined: %v", u.Dir, err))
		}
		loc, ok := model.Lookup(p.cfg.Locations, ref)
		if !ok || loc.Workspace != p.cfg.Workspace {
			if discovered {
				// Another workspace's unit, found only because the scope
				// covers it. It is not this runner's to plan, and planning the
				// rest is not a reason to fail.
				// It is counted, not named: on a recorded commit the
				// requester may never have seen the repository, and unit
				// names belong to their workspaces.
				elsewhere++
				continue
			}
			return nil, nil, denied(apierr.CheckLocationRule, fmt.Sprintf(
				"Unit %q keeps its state in %s, which is not registered to workspace %q.", u.Dir, describeRef(ref), p.cfg.Workspace))
		}
		planFile, statePath := unitPaths(p.cfg.WorkDir, len(units))
		// Terragrunt copies the unit's local-backend override, if the runner
		// writes one, into its cache: the code checks know it as the runner's.
		p.ownOverrideFor(statePath)
		units = append(units, &unitRun{
			index:     len(units),
			unit:      locate.Unit{Dir: dir, Terragrunt: u.Terragrunt},
			ref:       ref,
			dir:       filepath.Join(p.root, filepath.FromSlash(dir)),
			planFile:  planFile,
			statePath: statePath,
		})
	}
	if len(units) == 0 {
		return nil, nil, denied(apierr.CheckLocationRule, fmt.Sprintf(
			"No unit under %q keeps its state in a location registered to workspace %q.", p.req.Scope, p.cfg.Workspace))
	}
	if elsewhere > 0 {
		p.writeNote(ctx, fmt.Sprintf("Not planned in workspace %s: %d unit(s) under %q keep their state in another workspace.",
			p.cfg.Workspace, elsewhere, p.req.Scope))
	}
	return units, renderer, nil
}

func describeRef(r model.StateRef) string {
	switch r.Backend {
	case model.BackendAzureRM:
		return fmt.Sprintf("azurerm account %q container %q key %q", r.Account, r.Container, r.Key)
	case model.BackendGCS:
		return fmt.Sprintf("gcs bucket %q prefix %q", r.Bucket, r.Key)
	}
	return fmt.Sprintf("backend %q", r.Backend)
}

// secretLikeName reports whether an identity variable holds secret material
// rather than a path, an ID, or a flag. Only those values are scrubbed, so that a
// value such as "true" doesn't erase every "true" in the output.
func secretLikeName(name string) bool {
	n := strings.ToUpper(name)
	for _, suffix := range []string{"_FILE", "_PATH", "_ID", "_URL", "_ENDPOINT", "_DIR"} {
		if strings.HasSuffix(n, suffix) {
			return false
		}
	}
	for _, s := range []string{"SECRET", "TOKEN", "HEADER", "PASSWORD", "KEY", "CREDENTIAL"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// loadCredentials is step 5: this workspace's third-party credentials through the
// platform mapping, and cloud credentials for the tools. Every loaded secret goes
// into the scrub set before any tool sees it.
func (p *pipeline) loadCredentials(ctx context.Context, units []*unitRun) (map[string]string, *stop) {
	env := map[string]string{}
	names := make([]string, 0, len(p.cfg.Credentials))
	for k := range p.cfg.Credentials {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		// Checked for every name before any secret is read. Cloud
		// authentication variables are refused here, not only when the cloud
		// preparation below sets the same name: a stored cloud key mapped as a
		// third-party credential must never reach the tools.
		if ForbiddenCredential(k) {
			return nil, failed(fmt.Sprintf("The credential mapping sets %q, which the platform does not allow: it steers the tools or cloud authentication.", k))
		}
	}
	for _, k := range names {
		v, err := p.deps.Secrets.Get(ctx, p.cfg.Credentials[k])
		if err != nil {
			p.log.Error("loading a third-party credential", "variable", k, "error", err)
			return nil, failed(fmt.Sprintf("The third-party credential for %q could not be loaded.", k))
		}
		p.scrub.AddSecret(string(v))
		env[k] = string(v)
	}

	need := map[model.Backend]bool{}
	for _, u := range units {
		need[u.ref.Backend] = true
	}
	credDir := filepath.Join(p.cfg.WorkDir, "creds")
	type prep struct {
		backend model.Backend
		name    string
		fn      func(context.Context, string) (map[string]string, error)
	}
	for _, c := range []prep{
		{model.BackendAzureRM, "azure", p.deps.Identity.PrepareAzure},
		{model.BackendGCS, "gcp", p.deps.Identity.PrepareGCP},
	} {
		dir := filepath.Join(credDir, c.name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, failed("The runner could not prepare cloud credentials.")
		}
		e, err := c.fn(ctx, dir)
		if err != nil {
			if need[c.backend] {
				p.log.Error("preparing cloud credentials", "cloud", c.name, "error", err)
				return nil, failed(fmt.Sprintf("Credentials for %s could not be prepared.", c.name))
			}
			// The other cloud is optional: a unit may use its provider, but no
			// state is read from it.
			p.log.Info("cloud credentials not available", "cloud", c.name)
			continue
		}
		for k, v := range e {
			if Forbidden(k) {
				return nil, failed(fmt.Sprintf("Cloud credential preparation set %q, which the platform does not allow.", k))
			}
			if _, clash := env[k]; clash {
				return nil, failed(fmt.Sprintf("The credential mapping and cloud credentials both set %q.", k))
			}
			if secretLikeName(k) {
				p.scrub.AddSecret(v)
			}
			env[k] = v
		}
	}
	// Token files written for federation are secrets too.
	if err := p.scrubFiles(credDir); err != nil {
		return nil, failed("The runner could not prepare cloud credentials.")
	}
	if p.deps.ChownTree != nil {
		if err := p.deps.ChownTree(credDir); err != nil {
			return nil, failed("The runner could not prepare cloud credentials.")
		}
	}
	return env, nil
}

// scrubFiles adds the content of every small regular file under dir to the scrub
// set. It reads through an os.Root, so links can't point it elsewhere.
func (p *pipeline) scrubFiles(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil || info.Size() > 64<<10 {
			return err
		}
		b, err := root.ReadFile(path)
		if err != nil {
			return err
		}
		p.scrub.AddSecret(strings.TrimSpace(string(b)))
		return nil
	})
}

// prepareUnits is step 6: check each unit's state object and rewrite units that
// have none to an in-run local backend. It must finish for every unit before the
// first `init`: with a read-only identity, init against a real backend with no
// state object fails with 403 on both clouds, because it tries to write a lock or
// an empty state (docs/spikes/gcp-readonly-plan.md, azure-readonly-plan.md).
//
// It is also the state half of the dependency gate (decideOutputs): which
// dependency targets have state, and so whether Terragrunt may read real
// dependency outputs.
//
// On the memory host (the dev harness) there is no real backend: Deps.StateCopies
// stands in for one, and a unit or dependency whose state exists is planned on
// an in-run local backend holding a copy of that state.
func (p *pipeline) prepareUnits(ctx context.Context, units []*unitRun, credEnv map[string]string) *stop {
	known := map[model.StateRef]bool{}
	stateOf := func(ctx context.Context, ref model.StateRef) (bool, error) {
		if v, ok := known[ref]; ok {
			return v, nil
		}
		v, err := p.deps.Identity.StateExists(ctx, ref)
		if err == nil {
			known[ref] = v
		}
		return v, err
	}
	var localDirs []string // absolute directories rewritten to a local backend
	rewritten := map[string]bool{}
	for i, u := range units {
		exists, err := stateOf(ctx, u.ref)
		if deadlinePassed(ctx) {
			return timedOut()
		}
		if err != nil {
			p.log.Error("checking state existence", "error", err)
			return failed(fmt.Sprintf("Whether unit %q has state could not be checked.", u.unit.Dir))
		}
		_, statePath := unitPaths(p.cfg.WorkDir, i)
		switch {
		case !exists:
			u.noState = true
			if err := p.rewriteToLocalBackend(u.dir, statePath); err != nil {
				return denied(apierr.CheckSourcePolicy, fmt.Sprintf("Unit %q could not be prepared for a plan with no state: %v", u.unit.Dir, err))
			}
		case p.deps.StateCopies != nil:
			if s := p.useStateCopy(ctx, u.ref, u.dir, statePath, u.unit.Dir); s != nil {
				return s
			}
		default:
			continue
		}
		p.noteLocal(u.unit.Dir, statePath)
		rewritten[u.unit.Dir] = true
		localDirs = append(localDirs, u.dir)
	}

	if s := p.decideOutputs(ctx, units, stateOf); s != nil {
		if deadlinePassed(ctx) {
			return timedOut()
		}
		return s
	}
	// In the dev harness, a dependency read from state is read from its copy.
	if p.deps.StateCopies != nil && readDependencies(units) {
		dirs := make([]string, 0, len(p.targets))
		for d := range p.targets {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		for j, d := range dirs {
			if rewritten[d] {
				continue
			}
			abs := filepath.Join(p.root, filepath.FromSlash(d))
			_, statePath := unitPaths(p.cfg.WorkDir, len(units)+j)
			if s := p.useStateCopy(ctx, p.targets[d].ref, abs, statePath, d); s != nil {
				return s
			}
			p.noteLocal(d, statePath)
			rewritten[d] = true
			localDirs = append(localDirs, abs)
		}
	}

	shim := ""
	for _, u := range units {
		overrides := map[string]string{}
		if u.unit.Terragrunt && len(localDirs) > 0 && (rewritten[u.unit.Dir] || u.realOutputs) {
			if shim == "" {
				shim = filepath.Join(p.cfg.WorkDir, "bin", "tofu-no-state")
				if err := writeTofuShim(shim, p.cfg.Tools.Tofu, physical(localDirs)); err != nil {
					return failed("The runner could not prepare a unit with no state.")
				}
			}
			overrides["TG_TF_PATH"] = shim
		}
		if u.realOutputs {
			for k, v := range realOutputEnv {
				overrides[k] = v
			}
		}
		env, err := p.lock.env(credEnv, overrides)
		if err != nil {
			return failed("The runner could not prepare the tool environment.")
		}
		u.env = env
	}
	return nil
}

// useStateCopy plans dir on an in-run local backend holding a copy of the state
// at ref (dev harness only). ref has passed the location rule.
func (p *pipeline) useStateCopy(ctx context.Context, ref model.StateRef, dir, statePath, name string) *stop {
	data, err := p.deps.StateCopies.Read(ctx, ref)
	if err != nil {
		p.log.Error("reading a state copy", "error", err)
		return failed(fmt.Sprintf("The state of %q could not be read.", name))
	}
	if err := os.WriteFile(statePath, data, 0o600); err != nil {
		return failed("The runner could not prepare a unit's state.")
	}
	if p.deps.ChownTree != nil {
		if err := p.deps.ChownTree(filepath.Dir(statePath)); err != nil {
			return failed("The runner could not prepare a unit's state.")
		}
	}
	if err := p.rewriteToLocalBackend(dir, statePath); err != nil {
		return denied(apierr.CheckSourcePolicy, fmt.Sprintf("Unit %q could not be prepared: %v", name, err))
	}
	return nil
}

// physical resolves symbolic links in each directory, as `pwd -P` reports them.
func physical(dirs []string) []string {
	out := make([]string, len(dirs))
	for i, d := range dirs {
		out[i] = d
		if real, err := filepath.EvalSymlinks(d); err == nil {
			out[i] = real
		}
	}
	return out
}

// FastPlanNote starts the plan text of every unit of a fast plan (spec US2
// scenario 7), which runs with -refresh=false.
const FastPlanNote = "Note: live refresh was skipped (fast plan). This plan compares the code with the recorded state only; changes made outside OpenTofu since the last apply are not shown."

// unitOutput is one unit's output before redaction.
type unitOutput struct {
	unit     string
	exitCode int
	text     string // plan text, or error text when exitCode is 1
	summary  *model.StructuredSummary
	policy   *PolicyReport
}

// plan runs steps 7 to 11 for the plan operation.
func (p *pipeline) plan(ctx, toolCtx context.Context, units []*unitRun) model.RunOutcome {
	var outs []unitOutput
	timedOutRun := false
	for _, u := range units {
		if u.static != nil {
			// The unit failed its static check, whose errors are shown.
			out := p.buildUnit(toolCtx, u, *u.static)
			p.finishProgress(ctx, u.unit.Dir, out.exitCode, nil)
			outs = append(outs, out)
			continue
		}
		stopBeat := p.startPlanning(ctx, u.unit.Dir)
		r := p.planUnit(toolCtx, u, p.req.Fast)
		stopBeat()
		if r.denied != nil {
			// Downloaded code failed the source check: nothing of the run is
			// returned but the denial.
			p.logGate("downloaded_code", time.Now(), r.denied)
			return r.denied.outcome
		}
		out := p.buildUnit(toolCtx, u, r)
		if out.exitCode == model.ExitError {
			// Nothing of a failed unit is shown but failureText.
			out.text, out.summary = failureText(u, r), nil
		}
		p.finishProgress(ctx, u.unit.Dir, out.exitCode, r.progress)
		outs = append(outs, out)
		if r.timedOut || deadlinePassed(toolCtx) {
			timedOutRun = true
			break
		}
	}

	redacted, err := p.redactOutputs(ctx, outs)
	if err != nil {
		p.log.Error("redaction failed; no output is returned", "error", err)
		s := failed("The output could not be redacted, so none is returned.")
		p.writeNote(ctx, s.note)
		return s.outcome
	}
	for _, o := range redacted {
		if err := p.chunks.write(ctx, model.ChunkPlanText, o.unit, o.text); err != nil {
			return failed("").outcome
		}
		if o.summary != nil {
			if err := p.chunks.writeJSON(ctx, model.ChunkSummary, o.unit, o.summary); err != nil {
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

// buildUnit is steps 8 and 9 for one unit: plan data, masked values into the
// scrub set, plan policy, plan text, and structured summary. The plan data is
// dropped when it returns.
func (p *pipeline) buildUnit(ctx context.Context, u *unitRun, r unitResult) unitOutput {
	out := unitOutput{unit: u.unit.Dir, exitCode: r.exitCode}
	if p.policy.skipped != "" {
		out.policy = &PolicyReport{Result: PolicyWarn, Messages: []string{p.policy.skipped}}
	}
	if r.exitCode == model.ExitError {
		out.text = r.errText
		return out
	}
	plan, err := summary.ParsePlan(r.planJSON)
	if err != nil {
		out.exitCode, out.text = model.ExitError, "The plan data could not be read."
		return out
	}
	schemas, err := summary.ParseSchemas(r.schemaJSON)
	if err != nil {
		out.exitCode, out.text = model.ExitError, "The provider schemas could not be read."
		return out
	}
	for _, v := range summary.SensitiveValues(plan, schemas) {
		p.scrub.AddMasked(v)
	}
	if p.policy.on {
		rep, err := p.evaluatePolicy(ctx, r.planJSON)
		if err != nil {
			p.log.Error("plan policy", "unit", u.unit.Dir, "error", err)
			out.exitCode, out.text = model.ExitError, "The plan policy could not be evaluated."
			return out
		}
		out.policy = &rep
	}
	out.text = summary.Text(plan, schemas)
	if p.req.Fast {
		out.text = FastPlanNote + "\n\n" + out.text
	}
	s := summary.Structured(plan, schemas)
	p.describeDrift(u, plan, schemas, &out.text, &s)
	out.summary = &s
	return out
}

// redactOutputs is step 10. Every unit's text, summary, and policy report is
// scrubbed with the complete scrub set (all units' masked values and every loaded
// secret) and scanned in one batch. Whatever the scan finds joins the scrub set,
// and every output is scrubbed again from its structured form, so redaction can
// never break the JSON of a summary or report. Only then is anything truncated.
// It fails closed.
func (p *pipeline) redactOutputs(ctx context.Context, outs []unitOutput) ([]unitOutput, error) {
	var docs []string
	sums := make([]any, len(outs))
	for i, o := range outs {
		docs = append(docs, o.text)
		sj, pj := "", ""
		if o.summary != nil {
			sums[i] = toJSONValue(o.summary)
			b, err := json.Marshal(p.scrub.Value(sums[i]))
			if err != nil {
				return nil, err
			}
			sj = string(b)
		}
		if o.policy != nil {
			pj = strings.Join(o.policy.Messages, "\n")
		}
		docs = append(docs, sj, pj)
	}
	red, err := redact.Redactor{Scrub: p.scrub, Scanner: p.scanner}.Texts(ctx, docs)
	if err != nil {
		return nil, err
	}
	textLimit := p.cfg.TextLimit
	if textLimit <= 0 {
		textLimit = summary.DefaultLimits.MaxText
	}
	res := make([]unitOutput, len(outs))
	for i, o := range outs {
		n := unitOutput{unit: o.unit, exitCode: o.exitCode}
		limit := textLimit
		if o.exitCode == model.ExitError {
			limit = maxErrorText
		}
		n.text = redact.Truncate(red[3*i], limit)
		if o.summary != nil {
			b, err := json.Marshal(p.scrub.Value(sums[i]))
			if err != nil {
				return nil, err
			}
			var s model.StructuredSummary
			if err := json.Unmarshal(b, &s); err != nil {
				return nil, errors.New("the redacted summary does not fit the summary schema")
			}
			s = summary.Limit(s, summary.DefaultLimits)
			n.summary = &s
		}
		if o.policy != nil {
			rep := PolicyReport{Result: o.policy.Result, Messages: []string{}}
			for j, m := range o.policy.Messages {
				if j == 100 {
					break
				}
				rep.Messages = append(rep.Messages, redact.Truncate(p.scrub.String(m), 1024))
			}
			n.policy = &rep
		}
		res[i] = n
	}
	return res, nil
}

// toJSONValue converts a struct to its generic JSON form so the scrubber can walk
// every string in it, including map keys.
func toJSONValue(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	return out
}

// withheldText replaces a note or denial message that could not be redacted.
const withheldText = "The detail of this message could not be redacted, so it is withheld."

// redactMessage passes a note or denial message through the full redactor:
// exact-value scrubbing and the secret scan, then truncation (FR-018,
// contracts/runner.md "Error text from tools is redacted like any other
// content"). Such text can quote tool errors, which can quote anything. It fails
// closed: if the scan fails, the message is replaced by withheldText.
func (p *pipeline) redactMessage(ctx context.Context, msg string) string {
	if msg == "" {
		return ""
	}
	out, err := redact.Redactor{Scrub: p.scrub, Scanner: p.scanner}.Texts(ctx, []string{msg})
	if err != nil || len(out) != 1 {
		p.log.Error("redacting a message failed; it is withheld", "error", err)
		return withheldText
	}
	return redact.Truncate(out[0], maxErrorText)
}

// writeNote writes an explanatory plan_text chunk for a run that stopped early.
func (p *pipeline) writeNote(ctx context.Context, note string) {
	_ = p.chunks.write(ctx, model.ChunkPlanText, "", p.redactMessage(ctx, note))
}
