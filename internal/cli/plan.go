package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// workTree is a bundled working tree, materialized for local checks.
type workTree struct {
	bundle *Bundle
	scope  string // repo-relative directory, "." for the root
	dir    string // temporary copy of the bundle's files
	// deps records the dependency targets the source check found; their
	// workspaces are checked once the units' workspaces are known.
	deps depRecorder
}

func (w *workTree) cleanup() {
	if w.dir != "" {
		_ = os.RemoveAll(w.dir)
	}
}

// openTree bundles the repository containing dir and writes a private copy of
// exactly the bundled files. Everything local runs on that copy, so what is
// checked is what is uploaded.
func (a *App) openTree(ctx context.Context, dir string) (*workTree, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, usageErrorf("%v", err)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.IsDir() {
		return nil, usageErrorf("%s is not a directory", dir)
	}
	root, _ := findRoot(abs)
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return nil, usageErrorf("%v", err)
	}
	b, err := BuildBundle(ctx, root, a.Limits)
	if err != nil {
		return nil, err
	}
	for _, w := range b.Warnings {
		a.warn("%s", w)
	}
	if len(b.Files) == 0 {
		return nil, usageErrorf("no infrastructure files found under %s", root)
	}
	tmp, err := os.MkdirTemp("", "iac-bundle-")
	if err != nil {
		return nil, err
	}
	t := &workTree{bundle: b, scope: filepath.ToSlash(rel), dir: tmp}
	if err := b.Materialize(tmp); err != nil {
		t.cleanup()
		return nil, err
	}
	return t, nil
}

// reportOmitted says how many of the repository's files the bundle leaves out,
// so nothing is left out silently.
func (a *App) reportOmitted(b *Bundle) {
	if b.Omitted > 0 {
		a.warn("%d file(s) in the repository are not infrastructure files (or are in tool caches) and are not in the bundle; %d file(s) are", b.Omitted, len(b.Files))
	}
}

// checkFailedError is a source check that found problems. The CLI prints the
// findings; the MCP server returns them.
type checkFailedError struct {
	findings []apierr.Finding
}

func (e *checkFailedError) Error() string {
	return fmt.Sprintf("the source check found %d problem(s); nothing was sent", len(e.findings))
}

// runCheck runs the local source check on a materialized tree. Whether a
// Terragrunt dependency is in the same workspace can't be known before
// rendering, so that decision is deferred and the targets are recorded for
// dependencyCheck (dependencies.go).
func (a *App) runCheck(t *workTree, cfg Config, workspace string) (sourcecheck.Result, error) {
	cat, err := cfg.catalog()
	if err != nil {
		return sourcecheck.Result{}, err
	}
	res, err := a.Checker.Check(t.dir, cat, sourcecheck.Options{Workspace: workspace, SameWorkspace: t.deps.record})
	if err != nil {
		return res, fmt.Errorf("the source check could not run, so nothing was sent: %w", err)
	}
	return res, nil
}

// sourceCheck runs the local source check and fails with its findings.
func (a *App) sourceCheck(t *workTree, cfg Config, workspace string) error {
	res, err := a.runCheck(t, cfg, workspace)
	if err != nil {
		return err
	}
	if res.OK() {
		return nil
	}
	return withCode(ExitDenied, &checkFailedError{findings: res.Findings})
}

// printFindings writes a failed check's findings, one per line.
func (a *App) printFindings(err error) {
	var cf *checkFailedError
	if errors.As(err, &cf) {
		for _, f := range cf.findings {
			fmt.Fprintf(a.Stderr, "  %s\n", sanitize(formatFinding(f.File, f.Line, f.Rule, f.Message)))
		}
	}
}

func (a *App) cmdCheck(ctx context.Context, args []string) error {
	fs := newFlags("check")
	pos, err := parseFlags(fs, args, 1)
	if err != nil {
		return err
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	cfg, err := a.config()
	if err != nil {
		return err
	}
	t, err := a.openTree(ctx, dir)
	if err != nil {
		return err
	}
	defer t.cleanup()
	a.reportOmitted(t.bundle)
	if err := a.sourceCheck(t, cfg, ""); err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "source check passed: %d files\n", len(t.bundle.Files))
	return nil
}

type planFlags struct {
	all, fast, json bool
	workspace       string
	// op is the run's operation; empty means plan.
	op model.RunOperation
	// unitList has a drift check of an uploaded commit also send the commit's
	// other units with their workspaces (commitunits.go).
	unitList bool
}

func (a *App) cmdPlan(ctx context.Context, args []string) error {
	var pf planFlags
	fs := newFlags("plan")
	fs.BoolVar(&pf.all, "all", false, "plan every unit under DIR")
	fs.BoolVar(&pf.fast, "fast", false, "skip live refresh")
	fs.StringVar(&pf.workspace, "workspace", "", "workspace to plan in")
	fs.BoolVar(&pf.json, "json", false, "print the RunResult as JSON")
	pos, err := parseFlags(fs, args, 1)
	if err != nil {
		return err
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	cfg, err := a.config()
	if err != nil {
		return err
	}
	// Validate the API settings before doing local work.
	c, err := a.client(cfg)
	if err != nil {
		return err
	}
	created, err := a.startPlan(ctx, c, cfg, dir, pf)
	if err != nil {
		return err
	}
	return a.followRuns(ctx, c, runIDs(created), pf.json, created.Omitted)
}

func runIDs(created CreateRunResult) []string {
	ids := make([]string, len(created.Runs))
	for i, r := range created.Runs {
		ids[i] = deref(r.Id)
	}
	return ids
}

// startPlan bundles the repository containing dir, runs the source check,
// resolves each unit's workspace, uploads what the server lacks, and starts the
// runs. It prints progress and each run ID on stderr as soon as the run exists.
func (a *App) startPlan(ctx context.Context, c *Client, cfg Config, dir string, pf planFlags) (CreateRunResult, error) {
	t, err := a.openTree(ctx, dir)
	if err != nil {
		return CreateRunResult{}, err
	}
	defer t.cleanup()
	a.reportOmitted(t.bundle)
	return a.startTree(ctx, c, cfg, t, pf, nil)
}

// startTree checks, uploads, and starts the runs of a bundled tree. commitTime
// goes with a drift check of a commit (drift.go).
func (a *App) startTree(ctx context.Context, c *Client, cfg Config, t *workTree, pf planFlags, commitTime *time.Time) (CreateRunResult, error) {
	if err := a.sourceCheck(t, cfg, pf.workspace); err != nil {
		return CreateRunResult{}, err
	}

	targets, err := a.resolveTargets(ctx, c, t, pf)
	if err != nil {
		return CreateRunResult{}, err
	}
	if err := a.dependencyCheck(ctx, c, t, cfg, targets); err != nil {
		return CreateRunResult{}, err
	}

	ann, err := c.Announce(ctx, t.bundle.Manifest())
	if err != nil {
		return CreateRunResult{}, err
	}
	if ann.BundleDigest != t.bundle.Digest {
		return CreateRunResult{}, fmt.Errorf("the server computed bundle digest %s for a manifest whose digest is %s; the CLI and the server disagree on the bundle format",
			sanitize(ann.BundleDigest), t.bundle.Digest)
	}
	if len(ann.Missing) > 0 {
		// In parts small enough for every host's front end (uploadPartMaxBytes).
		parts := t.bundle.UploadParts(ann.Missing, uploadPartBytes)
		for i, part := range parts {
			var body bytes.Buffer
			if err := t.bundle.WriteUpload(&body, part); err != nil {
				return CreateRunResult{}, err
			}
			if len(parts) == 1 {
				fmt.Fprintf(a.Stderr, "uploading %d of %d files (%d bytes compressed)\n", len(ann.Missing), len(t.bundle.Files), body.Len())
			} else {
				fmt.Fprintf(a.Stderr, "uploading %d of %d files, part %d of %d: %d files (%d bytes compressed)\n",
					len(ann.Missing), len(t.bundle.Files), i+1, len(parts), len(part), body.Len())
			}
			if err := c.Upload(ctx, ann.BundleDigest, body.Bytes()); err != nil {
				return CreateRunResult{}, err
			}
		}
	} else {
		fmt.Fprintf(a.Stderr, "all %d files already uploaded\n", len(t.bundle.Files))
	}

	// The units are always sent as explicit targets with all=false, also for
	// --all, so each workspace's runner plans exactly the units the CLI resolved
	// to that workspace.
	req := gen.RunRequest{
		Operation:    gen.RunRequestOperation(pf.operation()),
		BundleDigest: ptr(ann.BundleDigest),
		Scope:        ptr(t.scope),
		All:          ptr(false),
		Fast:         ptr(pf.fast),
		CommitTime:   commitTime,
	}
	if commitTime != nil && pf.unitList {
		req.CommitUnits = a.commitUnits(ctx, c, t, targets)
	}
	created, err := a.createRuns(ctx, c, req, targets)
	created.Omitted = ptr(t.bundle.Omitted)
	return created, err
}

// createRuns starts the runs of req, one target per unit, and prints each run ID
// on stderr as soon as the run exists.
func (a *App) createRuns(ctx context.Context, c *Client, req gen.RunRequest, targets []target) (CreateRunResult, error) {
	tg := make([]struct {
		Unit      string `json:"unit"`
		Workspace string `json:"workspace"`
	}, len(targets))
	for i, x := range targets {
		tg[i].Unit, tg[i].Workspace = x.Unit, x.Workspace
	}
	req.Targets = &tg

	created, err := c.CreateRun(ctx, req)
	if err != nil {
		return created, err
	}
	if g := deref(created.GroupID); g != "" {
		fmt.Fprintf(a.Stderr, "group %s: %d runs\n", sanitize(g), len(created.Runs))
	}
	for _, r := range created.Runs {
		id := sanitize(deref(r.Id))
		fmt.Fprintf(a.Stderr, "run %s started in workspace %s (attach with: iac attach %s)\n", id, sanitize(deref(r.Workspace)), id)
	}
	return created, nil
}

// target is one unit and the workspace it is planned in.
type target = model.Target

// resolveTargets applies the contract's workspace resolution order to every unit:
// --workspace; else the unit's state location through workspaces:resolve; else
// the caller's only workspace; else an error asking for --workspace.
func (a *App) resolveTargets(ctx context.Context, c *Client, t *workTree, pf planFlags) ([]target, error) {
	units, err := a.Locator.FindUnits(t.dir, t.scope, pf.all)
	switch {
	case err != nil && !pf.all:
		// Unit discovery isn't needed to plan one directory.
		a.warn("could not list units (%v); planning %s as one unit", err, t.scope)
		units = []locate.Unit{{Dir: t.scope}}
	case err != nil:
		return nil, fmt.Errorf("finding units under %s: %w", t.scope, err)
	case len(units) == 0:
		return nil, usageErrorf("no units found under %s", t.scope)
	}

	out := make([]target, len(units))
	for i, u := range units {
		out[i].Unit = u.Dir
	}
	if pf.workspace != "" {
		for i := range out {
			out[i].Workspace = pf.workspace
		}
		return out, nil
	}

	reasons := map[string]string{} // unit -> why it wasn't resolved
	var locs []gen.StateLocationRef
	var locUnits []int
	for i, u := range units {
		ref, err := a.Locator.StateRef(ctx, t.dir, u)
		if err != nil {
			reasons[u.Dir] = "state location not found: " + err.Error()
			continue
		}
		locs = append(locs, stateRefToAPI(ref))
		locUnits = append(locUnits, i)
	}
	if len(locs) > 0 {
		res, err := c.Resolve(ctx, locs)
		var ae *APIError
		switch {
		case errors.As(err, &ae) && ae.ExitCode() == ExitAuth:
			return nil, err
		case err != nil:
			for _, i := range locUnits {
				reasons[units[i].Dir] = err.Error()
			}
		default:
			var notAssigned []string
			for k, r := range res {
				i := locUnits[k]
				if r.Reason == "ok" && deref(r.Workspace) != "" {
					out[i].Workspace = *r.Workspace
					continue
				}
				if r.Reason == "not_assigned" {
					notAssigned = append(notAssigned, units[i].Dir)
				}
				reasons[units[i].Dir] = describeResolveReason(r.Reason)
			}
			// A unit whose state belongs to a workspace the caller is not
			// assigned to is an authorization failure (spec US2 scenario 5). It
			// never falls back to the caller's own workspace, which would only
			// upload the code and start a run for the runner to deny.
			if len(notAssigned) > 0 {
				sort.Strings(notAssigned)
				var b strings.Builder
				fmt.Fprintf(&b, "you are not assigned to the workspace that owns the state of %d unit(s), so you can't %s them; ask a platform admin to assign you",
					len(notAssigned), pf.permission())
				for _, u := range notAssigned {
					fmt.Fprintf(&b, "\n  %s: %s", u, reasons[u])
				}
				return nil, withCode(ExitAuth, errors.New(b.String()))
			}
		}
	}
	if len(reasons) == 0 {
		a.printTargets(out, "from state location")
		return out, nil
	}

	who, err := c.WhoAmI(ctx)
	if err != nil {
		return nil, err
	}
	perm := pf.permission()
	ws := opWorkspaces(who, perm)
	if len(ws) != 1 {
		var b strings.Builder
		// With no workspace that allows the operation, naming one can't help: it
		// is an authorization failure (4), as the API's answer with --workspace is.
		code := ExitAuth
		switch {
		case len(ws) > 1:
			code = ExitUsage
			fmt.Fprintf(&b, "could not determine the workspace; pass --workspace (yours: %s)", strings.Join(ws, ", "))
		case who.Assignments == nil || len(*who.Assignments) == 0:
			fmt.Fprintf(&b, "you are not assigned to any workspace, so you can't %s; ask a platform admin to assign you", perm)
		default:
			fmt.Fprintf(&b, "none of your workspace assignments includes %s; ask a platform admin to add it", perm)
		}
		for _, u := range sortedKeys(reasons) {
			fmt.Fprintf(&b, "\n  %s: %s", u, reasons[u])
		}
		return nil, withCode(code, errors.New(b.String()))
	}
	for i := range out {
		if out[i].Workspace == "" {
			a.warn("%s: %s; using your only workspace %s", out[i].Unit, reasons[out[i].Unit], ws[0])
			out[i].Workspace = ws[0]
		}
	}
	a.printTargets(out, "")
	return out, nil
}

func (a *App) printTargets(ts []target, how string) {
	for _, t := range ts {
		suffix := ""
		if how != "" {
			suffix = " (" + how + ")"
		}
		fmt.Fprintf(a.Stderr, "unit %s -> workspace %s%s\n", t.Unit, sanitize(t.Workspace), suffix)
	}
}

func describeResolveReason(r string) string {
	switch r {
	case "not_onboarded":
		return "its state location is not onboarded to any workspace"
	case "not_assigned":
		return "its state location belongs to a workspace you are not assigned to"
	}
	return fmt.Sprintf("workspace resolution returned %q", r)
}

// opWorkspaces lists the caller's workspaces that allow perm, sorted.
func opWorkspaces(w gen.WhoAmI, perm model.Operation) []string {
	var out []string
	if w.Assignments == nil {
		return nil
	}
	for _, as := range *w.Assignments {
		if as.Workspace == nil || as.Operations == nil {
			continue
		}
		for _, op := range *as.Operations {
			if string(op) == string(perm) {
				out = append(out, *as.Workspace)
				break
			}
		}
	}
	sort.Strings(out)
	return dedupe(out)
}

func stateRefToAPI(r model.StateRef) gen.StateLocationRef {
	out := gen.StateLocationRef{Backend: gen.StateLocationRefBackend(r.Backend), Key: ptr(r.Key)}
	if r.Account != "" {
		out.Account = ptr(r.Account)
	}
	if r.Container != "" {
		out.Container = ptr(r.Container)
	}
	if r.Bucket != "" {
		out.Bucket = ptr(r.Bucket)
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// followRuns streams each run, then prints the results and returns the combined
// exit code. On interrupt it says how to attach; the runs keep going.
//
// omitted, when known, is how many files the uploaded bundle left out; --json
// adds it to each result as omitted_files.
func (a *App) followRuns(ctx context.Context, c *Client, ids []string, asJSON bool, omitted *int) error {
	results := make([]any, 0, len(ids))
	codes := make([]int, 0, len(ids))
	for _, id := range ids {
		r := newRenderer(a.Stdout, a.Stderr, asJSON)
		if err := follow(ctx, c, id, a.streamOpts(), r.chunk); err != nil {
			return a.interrupted(ctx, ids, err)
		}
		r.endSection()
		res, err := a.waitResult(ctx, c, id)
		if err != nil {
			return a.interrupted(ctx, ids, err)
		}
		results = append(results, withOmitted(res, omitted))
		codes = append(codes, runExitCode(res.Run))
		if res.Run != nil {
			fmt.Fprintln(a.Stderr, describeRun(*res.Run))
		}
		if res.DriftCode != nil {
			fmt.Fprintln(a.Stderr, describeDriftCode(*res.DriftCode))
		}
	}
	if asJSON {
		var err error
		if len(results) == 1 {
			err = writeJSON(a.Stdout, results[0])
		} else {
			err = writeJSON(a.Stdout, results)
		}
		if err != nil {
			return err
		}
	}
	if code := combineExit(codes); code != ExitNoChanges {
		return withCode(code, errSilent)
	}
	return nil
}

func (a *App) interrupted(ctx context.Context, ids []string, err error) error {
	if ctx.Err() == nil {
		return err
	}
	fmt.Fprintf(a.Stderr, "\niac: interrupted; the run continues on the server. Resume with:\n")
	for _, id := range ids {
		fmt.Fprintf(a.Stderr, "  iac attach %s\n", sanitize(id))
	}
	return withCode(ExitInterrupted, errSilent)
}

// maxInternalRetries is how many times waitResult asks again after the server
// answers with an internal error: enough to ride out a brief store hiccup, few
// enough that a persistent failure is reported within a second or two.
const maxInternalRetries = 2

// waitResult fetches the result, retrying while the server still reports
// not_ready (the status event can arrive just before the result is stored) until
// ResultWait, and an internal error at most maxInternalRetries times. Anything
// else, and an internal error that persists, is returned: exit 1.
func (a *App) waitResult(ctx context.Context, c *Client, id string) (gen.RunResult, error) {
	deadline := time.Now().Add(a.ResultWait)
	delay := 200 * time.Millisecond
	internal := 0
	for {
		res, err := c.GetResult(ctx, id)
		var ae *APIError
		if err == nil || !errors.As(err, &ae) || time.Now().After(deadline) {
			return res, err
		}
		switch ae.Check() {
		case checkNotReady:
		case checkInternal:
			if internal >= maxInternalRetries {
				return res, err
			}
			internal++
		default:
			return res, err
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 5*time.Second)
	}
}
