package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// maxErrorText caps tool error text in output, after redaction.
const maxErrorText = 4 << 10

// maxRequestBytes caps request.json.
const maxRequestBytes = 1 << 20

type pipeline struct {
	cfg    Config
	deps   Deps
	log    *slog.Logger
	gate   *gate
	proc   ProcRunner // gated
	chunks *chunkWriter
	scrub  *redact.Scrubber
	// scanner is Deps.Scanner, with gitleaks wired to run through Deps.Proc
	// as the tool user (scannerFor).
	scanner redact.Scanner
	lock    *lockdown
	root    string // extracted bundle
	scratch string // the runner's own scratch directory, never the bundle
	req     model.RunRequest
	// policy is what step 9 does (checkPolicy).
	policy policyMode
	// checked holds the SHA-256 of every file of the bundle as the source
	// check saw it, by bundle-relative path (generated.go).
	checked map[string][sha256.Size]byte
	// overrides holds the content of every local-backend override the runner
	// wrote (nostate.go).
	overrides map[string]bool
	// allowed holds the dependency working directories (physical paths) whose
	// prepared code passed the generated-code gate, where Terragrunt may start
	// OpenTofu to read outputs (generated.go).
	allowed map[string]bool
	// allowedTemps holds, for each dependency directory (physical path) a
	// temporary output directory of which, as the shim copied it, passed the
	// generated-code gate, the runner's copies of the backend files that
	// passed: the shim starts OpenTofu in such a directory only when its file
	// has the bytes of one of them (generated.go).
	allowedTemps map[string][]string
	// tempChecks numbers the runner's copies of those files.
	tempChecks int
	// localBackends holds, by bundle-relative directory, the state file of
	// each unit and dependency the runner planned on its in-run local backend
	// (nostate.go): what their init must record instead of the approved
	// location (backend.go).
	localBackends map[string]string
	// verified holds, for each dependency working directory (physical path)
	// whose recorded backend matched its approved location, the runner's copy
	// of that record, which the guard compares before starting OpenTofu there
	// (backend.go).
	verified map[string]string
	// recorded holds every dependency target the source check saw.
	recorded targetRecorder
	// targets are the dependency targets of the planned units and of every
	// dependency block in the bundle, by bundle-relative directory.
	targets map[string]*depTarget
	// depInputs are, by unit, the inputs that may set its variables from
	// dependency outputs, as the source check worked them out (sensitive.go).
	depInputs map[string][]rules.DependencyInput
}

// stop ends the pipeline early with an outcome. It is not an error: the outcome is
// reported in the status chunk like any other.
type stop struct {
	outcome model.RunOutcome
	// note, when set, is written as a plan_text chunk before the status so a
	// caller can see why the run failed. It is redacted like everything else.
	note string
}

func denied(check apierr.Check, msg string) *stop {
	return &stop{outcome: model.RunOutcome{Status: model.StatusDenied, Denial: &model.Denial{Check: string(check), Message: msg}}}
}

// badBundle is a step-1 failure: the request or bundle the API stored is not
// usable. It is reported as denied with check bundle_validation. The rejected
// status is not the runner's to use: it means the API refused a request before
// any runner started, and a running run can't move to it.
func badBundle(msg string) *stop {
	return denied(apierr.CheckBundleValidation, msg)
}

func failed(note string) *stop {
	one := model.ExitError
	return &stop{outcome: model.RunOutcome{Status: model.StatusFailed, ExitCode: &one}, note: note}
}

// Run executes one run and writes its output. It returns the outcome it reported
// in the status chunk. An error means no status chunk could be written (or the
// run ID was unusable), so the API will time the run out.
func Run(ctx context.Context, cfg Config, deps Deps) (model.RunOutcome, error) {
	if !ValidRunID(cfg.RunID) {
		// Not even a chunk key can be built from an invalid run ID.
		return model.RunOutcome{}, fmt.Errorf("invalid run ID %q", cfg.RunID)
	}
	if err := validateConfig(cfg, deps); err != nil {
		return model.RunOutcome{}, err
	}
	log := deps.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	log = log.With("workspace", cfg.Workspace, "run_id", cfg.RunID)
	scrub := redact.NewScrubber()
	g := &gate{}
	p := &pipeline{
		cfg: cfg, deps: deps, log: log, gate: g, scrub: scrub,
		proc:   gatedProc{gate: g, inner: deps.Proc},
		chunks: &chunkWriter{blobs: deps.Blobs, workspace: cfg.Workspace, runID: cfg.RunID, scrub: scrub},
	}
	p.scanner = p.scannerFor(deps.Scanner)
	outcome := p.run(ctx)
	if outcome.Denial != nil {
		// A denial message can quote tool errors: it is redacted like output.
		d := *outcome.Denial
		d.Message = p.redactMessage(context.WithoutCancel(ctx), d.Message)
		outcome.Denial = &d
	}
	// The run's end is always reported: the status write has its own
	// deadlines and retries, detached from ctx, and no earlier failed write
	// stands in its way (chunks.go).
	if err := p.chunks.writeStatus(ctx, statusRetries, outcome); err != nil {
		return outcome, fmt.Errorf("writing the status chunk: %w", err)
	}
	exit := -1
	if outcome.ExitCode != nil {
		exit = *outcome.ExitCode
	}
	log.Info("run finished", "status", outcome.Status, "exit_code", exit, "policy", outcome.PolicyResult)
	return outcome, nil
}

func validateConfig(cfg Config, d Deps) error {
	switch {
	case cfg.Workspace == "":
		return errors.New("runner: workspace is not set")
	case cfg.WorkDir == "":
		return errors.New("runner: work directory is not set")
	case d.Blobs == nil || d.Identity == nil || d.Checker == nil || d.Locator == nil || d.Proc == nil || d.Scanner == nil:
		return errors.New("runner: a dependency is missing")
	case d.Secrets == nil && len(cfg.Credentials) > 0:
		// A host without a secret store (the Azure host with no vault) gives the
		// runner none; that is only an error when credentials are mapped.
		return errors.New("runner: third-party credentials are mapped but the host has no secret store")
	case len(cfg.Locations) == 0:
		return errors.New("runner: no state locations are registered for this workspace")
	}
	for _, l := range cfg.Locations {
		if l.Workspace != cfg.Workspace {
			return fmt.Errorf("runner: state location registered to %q in workspace %q's configuration", l.Workspace, cfg.Workspace)
		}
		// Locations match keys as plain string prefixes (model.Covers): a prefix
		// "payments" would also cover "payments-other/...". Only a prefix that
		// ends in "/" is a folder.
		if l.Prefix != "" && !strings.HasSuffix(l.Prefix, "/") {
			return fmt.Errorf("runner: state location prefix %q must be empty or end in \"/\"", l.Prefix)
		}
	}
	return model.ValidateLocations(cfg.Locations)
}

// run passes the gates in order. Each step either continues or stops the run.
// Each gate logs one line as it passes or stops the run: its name, result, and
// duration, and for a denial the check. Nothing else goes in those lines: no
// bundle content, unit names, variable values, credentials, or state.
func (p *pipeline) run(ctx context.Context) model.RunOutcome {
	p.log.Info("run started")
	finish := func(s *stop) model.RunOutcome {
		if s.note != "" {
			p.writeNote(ctx, s.note)
		}
		return s.outcome
	}
	gate := func(name string, step func() *stop) *stop {
		start := time.Now()
		s := step()
		p.logGate(name, start, s)
		return s
	}
	if s := gate("prepare", p.prepare); s != nil {
		return finish(s)
	}
	// Step 9's setting is checked first: a blocking policy that can't be
	// evaluated fails the run before anything is read or started.
	if s := gate("plan_policy", func() *stop { return p.checkPolicy(ctx) }); s != nil {
		return finish(s)
	}
	// Step 1: request, bundle, re-validation.
	if s := gate("request", func() *stop { return p.readRequest(ctx) }); s != nil {
		return finish(s)
	}
	if s := gate("bundle", func() *stop { return p.readBundle(ctx) }); s != nil {
		return finish(s)
	}
	// Step 2: the source check. Nothing from Terragrunt or OpenTofu runs before
	// this passes; the gate enforces it.
	if s := gate("source_check", p.sourceCheck); s != nil {
		return finish(s)
	}
	p.gate.openGate()
	if s := gate("working_copy", p.handOver); s != nil {
		return finish(s)
	}

	toolCtx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()

	// Steps 3 and 4: render, extract each unit's state location, location rule;
	// then the same rule for every dependency target.
	var units []*unitRun
	var rendered *capturingRenderer
	if s := gate("location_rule", func() (s *stop) {
		units, rendered, s = p.locateUnits(toolCtx)
		return s
	}); s != nil {
		return finish(s)
	}
	if s := gate("dependencies", func() *stop { return p.checkDependencies(toolCtx, units, rendered) }); s != nil {
		return finish(s)
	}
	// The static tier: each unit's checks that can't depend on a secret, with
	// their errors shown in full, before any credential is loaded or any
	// state is in reach (static.go).
	if s := gate("static_check", func() *stop { return p.staticCheck(toolCtx, units) }); s != nil {
		return finish(s)
	}
	// Units that failed their static check are not planned; when none is
	// left, nothing secret is loaded at all.
	if anyToPlan(units) {
		// Step 5: credentials.
		var credEnv map[string]string
		if s := gate("credentials", func() (s *stop) {
			credEnv, s = p.loadCredentials(toolCtx, units)
			return s
		}); s != nil {
			return finish(s)
		}
		// Step 6: units with no state, and which dependencies are read from state.
		if s := gate("state", func() *stop { return p.prepareUnits(toolCtx, units, credEnv) }); s != nil {
			return finish(s)
		}
	}
	// Steps 7 to 11.
	switch p.req.Operation {
	case model.RunPlan, model.RunDriftRefresh, model.RunDriftFull:
		// A drift check is a plan with another question (drift.go).
		start := time.Now()
		outcome := p.plan(ctx, toolCtx, units)
		p.logGate(string(p.req.Operation), start, &stop{outcome: outcome})
		return outcome
	case model.RunGenerate:
		start := time.Now()
		outcome := p.generate(ctx, toolCtx, units)
		p.logGate("generate", start, &stop{outcome: outcome})
		return outcome
	}
	return finish(failed("This runner does not support the operation."))
}

// anyToPlan reports whether any unit passed its static check.
func anyToPlan(units []*unitRun) bool {
	for _, u := range units {
		if u.static == nil {
			return true
		}
	}
	return false
}

// logGate writes the one log line for a gate. s is nil when the gate passed.
func (p *pipeline) logGate(name string, start time.Time, s *stop) {
	attrs := []any{"gate", name, "duration_ms", time.Since(start).Milliseconds()}
	switch {
	case s == nil:
		p.log.Info("gate passed", append(attrs, "result", "passed")...)
	case s.outcome.Status == model.StatusSucceeded:
		p.log.Info("gate passed", append(attrs, "result", "passed")...)
	case s.outcome.Denial != nil:
		p.log.Info("gate stopped the run", append(attrs, "result", string(s.outcome.Status), "check", s.outcome.Denial.Check)...)
	default:
		p.log.Warn("gate stopped the run", append(attrs, "result", string(s.outcome.Status))...)
	}
}

// prepare creates the run's directories and the locked-down tool environment.
func (p *pipeline) prepare() *stop {
	p.root = filepath.Join(p.cfg.WorkDir, "bundle")
	p.scratch = filepath.Join(p.cfg.WorkDir, "scratch")
	for _, d := range []string{p.root, p.scratch, filepath.Join(p.cfg.WorkDir, "plans"),
		filepath.Join(p.cfg.WorkDir, "state"), filepath.Join(p.cfg.WorkDir, "creds"), filepath.Join(p.cfg.WorkDir, "bin"),
		filepath.Join(p.cfg.WorkDir, "gen")} {
		if err := os.MkdirAll(d, 0o755); err != nil { // #nosec G301 -- tool user needs to enter these
			p.log.Error("creating run directories", "error", err)
			return failed("The runner could not prepare its working directory.")
		}
	}
	lock, err := newLockdown(filepath.Join(p.cfg.WorkDir, "env"), p.cfg.MirrorDir, p.cfg.Tools, passFromEnviron(p.cfg.Environ))
	if err != nil {
		p.log.Error("preparing the tool environment", "error", err)
		return failed("The runner could not prepare the tool environment.")
	}
	p.lock = lock
	return nil
}

var scopePattern = regexp.MustCompile(`^[^\x00-\x1f\x7f\\:]*$`)

// cleanScope validates a repo-relative directory from the request.
func cleanScope(s string) (string, bool) {
	s = strings.Trim(s, "/")
	if s == "" || s == "." {
		return ".", true
	}
	if !scopePattern.MatchString(s) || path.Clean(s) != s || strings.HasPrefix(s, "../") || s == ".." {
		return "", false
	}
	return s, true
}

func (p *pipeline) readRequest(ctx context.Context) *stop {
	rc, err := p.deps.Blobs.Get(ctx, model.RequestKey(p.cfg.Workspace, p.cfg.RunID))
	if err != nil {
		p.log.Error("reading request.json", "error", err)
		return badBundle("The run's request could not be read.")
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxRequestBytes+1))
	if err != nil || len(data) > maxRequestBytes {
		return badBundle("The run's request could not be read.")
	}
	var req model.RunRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return badBundle("The run's request is not valid.")
	}
	if req.RunID != p.cfg.RunID {
		return badBundle("The run's request is for a different run.")
	}
	if req.Workspace != p.cfg.Workspace {
		// A request naming another workspace is a forged or misrouted claim.
		return denied(apierr.CheckAuthorization, fmt.Sprintf("This runner serves workspace %q only.", p.cfg.Workspace))
	}
	perm, err := req.Operation.Permission()
	if err != nil {
		return badBundle("The run's operation is not known.")
	}
	if !req.CallerType.Allows(perm) {
		return denied(apierr.CheckOperationNotAllowed, fmt.Sprintf("Caller type %q may not run %q.", req.CallerType, req.Operation))
	}
	if s := checkDriftRequest(req); s != nil {
		return s
	}
	if !req.HasBundle {
		return badBundle("A plan needs a bundle.")
	}
	scope, ok := cleanScope(req.Scope)
	if !ok {
		return badBundle("The run's scope is not a clean relative directory.")
	}
	req.Scope = scope
	for i, u := range req.Units {
		c, ok := cleanScope(u)
		if !ok {
			return badBundle("A unit in the request is not a clean relative directory.")
		}
		req.Units[i] = c
	}
	p.req = req
	return nil
}

func (p *pipeline) readBundle(ctx context.Context) *stop {
	rc, err := p.deps.Blobs.Get(ctx, model.BundleKey(p.cfg.Workspace, p.cfg.RunID))
	if err != nil {
		p.log.Error("reading the bundle", "error", err)
		return badBundle("The run's bundle could not be read.")
	}
	defer rc.Close()
	lim := p.cfg.BundleLimits
	if lim == (BundleLimits{}) {
		lim = DefaultBundleLimits
	}
	if err := extractBundle(rc, p.root, lim); err != nil {
		var be *bundleError
		if errors.As(err, &be) {
			return badBundle(be.msg)
		}
		p.log.Error("extracting the bundle", "error", err)
		return badBundle("The bundle could not be extracted.")
	}
	sums, err := hashTree(p.root)
	if err != nil {
		p.log.Error("reading the extracted bundle", "error", err)
		return badBundle("The bundle could not be extracted.")
	}
	p.checked = sums
	return nil
}

func (p *pipeline) sourceCheck() *stop {
	// Whether a dependency is in this workspace is known only after rendering,
	// which can't run yet. The check records every dependency target and leaves
	// the cross-workspace rule to the dependency gate, which applies it before
	// anything reads a dependency's outputs (dependency.go).
	res, err := p.deps.Checker.Check(p.root, p.cfg.Catalog, sourcecheck.Options{
		Workspace:     p.cfg.Workspace,
		SameWorkspace: p.recorded.record,
	})
	if err != nil {
		// Fail closed: a check that could not run is a denial.
		p.log.Error("source check could not run", "error", err)
		return denied(apierr.CheckSourcePolicy, "The source check could not complete, so the bundle is denied.")
	}
	if !res.OK() {
		return denied(apierr.CheckSourcePolicy, findingsMessage(res.Findings))
	}
	// Which variable each Terragrunt input sets from which dependency outputs,
	// for the rule on sensitive outputs (sensitive.go). Read now, while the
	// bundle holds only what was submitted.
	inputs, err := sourcecheck.DependencyInputs(p.root)
	if err != nil {
		p.log.Error("mapping dependency inputs", "error", err)
		return denied(apierr.CheckSourcePolicy, "The source check could not complete, so the bundle is denied.")
	}
	p.depInputs = inputs
	return nil
}

func findingsMessage(fs []apierr.Finding) string {
	const maxListed = 20
	var b strings.Builder
	fmt.Fprintf(&b, "The source check denied the bundle (%d finding", len(fs))
	if len(fs) != 1 {
		b.WriteString("s")
	}
	b.WriteString("):")
	for i, f := range fs {
		if i == maxListed {
			fmt.Fprintf(&b, "\n... and %d more", len(fs)-maxListed)
			break
		}
		loc := f.File
		if f.Line > 0 {
			loc = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		fmt.Fprintf(&b, "\n%s: %s: %s", loc, f.Rule, f.Message)
	}
	return redact.Truncate(b.String(), maxErrorText)
}

// handOver initialises git metadata and gives the working copy to the tool user.
// The .git directory is created after the source check, so the checker only ever
// sees submitted files (it reports a .git directory as a finding), and before
// render, because Terragrunt's get_repo_root() runs git and must resolve to the
// bundle root.
func (p *pipeline) handOver() *stop {
	if err := initGitMetadata(p.root); err != nil {
		p.log.Error("writing git metadata", "error", err)
		return failed("The runner could not prepare the working copy.")
	}
	if p.deps.ChownTree != nil {
		for _, d := range []string{p.root, filepath.Join(p.cfg.WorkDir, "plans"), filepath.Join(p.cfg.WorkDir, "state"),
			filepath.Join(p.cfg.WorkDir, "gen"), p.lock.home, p.lock.tmp} {
			if err := p.deps.ChownTree(d); err != nil {
				p.log.Error("handing the working copy to the tool user", "error", err)
				return failed("The runner could not prepare the working copy.")
			}
		}
	}
	return nil
}

func (p *pipeline) timeout() time.Duration {
	if p.cfg.Timeout > 0 {
		return p.cfg.Timeout
	}
	return model.DefaultRunTimeout
}

// scannerFor wires the gitleaks scanner to the runner's tool process runner:
// the scan runs through Deps.Proc as the tool user (Cmd.Untrusted), with its
// scratch directory handed to that user, exactly like Terragrunt and
// OpenTofu. Unlike them it does not pass the source-check gate: it may run
// before the check, to redact a denial message, because it reads only text
// the runner wrote, never the bundle (contracts/runner.md, "Output rules").
// Any other scanner (tests use fakes) is used as it is.
func (p *pipeline) scannerFor(s redact.Scanner) redact.Scanner {
	g, ok := s.(redact.Gitleaks)
	if !ok || g.Exec != nil {
		return s
	}
	proc := p.deps.Proc
	g.Exec = func(ctx context.Context, c redact.Command) (int, error) {
		res, err := proc.Run(ctx, Cmd{Path: c.Path, Args: c.Args, Dir: c.Dir, Env: c.Env, Untrusted: true})
		return res.ExitCode, err
	}
	if g.HandOver == nil {
		g.HandOver = p.deps.ChownTree
	}
	return g
}
