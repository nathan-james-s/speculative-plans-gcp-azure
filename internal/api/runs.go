package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/runid"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const (
	maxTargets = 500
	// maxCommitUnits bounds commit_units, and so a recorded commit's unit list.
	maxCommitUnits = 1000
	maxDirLen      = 512
	listLimit      = 200
	inFlightAge    = 30 * time.Second
)

var workspaceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$`)

// runPlan is a validated run request: one entry per workspace.
type runPlan struct {
	op     model.RunOperation
	scope  string
	all    bool
	fast   bool
	digest string
	// revision, for a drift check with no digest, selects a recorded commit of
	// the workspace; with neither, the latest is used (drift.go).
	revision string
	// commitTime is the uploaded commit's time, for a drift check with digest.
	commitTime *time.Time
	// commitUnits are the commit's units the request names per workspace beyond
	// its targets, for the recorded commit's unit listing (drift.go).
	commitUnits map[string][]string
	// owner is the principal whose bundle and content the run uses: the caller,
	// or for a recorded commit its uploader.
	owner  string
	source model.BundleSource
	groups []runGroup
	// principal is the requester, whose quota reservations the groups hold.
	principal string
}

type runGroup struct {
	workspace string
	units     []string
	decision  authz.Decision
	existing  *model.Run // an identical active run to attach to
	// runID is chosen before the run is created, so its quota reservation and
	// service-pool slot name it; slot and quota report that it holds them.
	runID string
	slot  bool
	quota bool
	// code is the commit a drift run runs on (drift.go).
	code *runCode
}

// PostV1Runs starts a run (T024). Every request is audited and, once its workspaces
// are known, recorded as a run, including requests that are rejected. Identical
// concurrent requests attach to the existing run. A request spanning workspaces
// becomes one run per workspace under one group.
//
// Checks run cheapest and least revealing first, and every workspace is checked
// before anything is created, so a request is started everywhere or nowhere:
// operation by caller type, then authorization and onboarding per workspace, then
// the bundle's content, then dedupe, quotas, and the service pool.
func (s *Server) PostV1Runs(w http.ResponseWriter, r *http.Request, _ gen.PostV1RunsParams) {
	ctx := r.Context()
	c := callerFrom(r)
	// A caller with no assignment can't start anything. It is refused before the
	// body is read and without a run record, and its refusals are audited within
	// the cap on stored refusals of callers with no assignment (refusals.go), so
	// valid but unassigned tokens can't grow the record store without bound.
	if !s.requireAssignment(w, r, c) {
		return
	}
	var req gen.RunRequest
	if err := decodeJSON(r, &req); err != nil {
		s.auditRejected(ctx, c, runPlan{}, err)
		s.problem(w, r, err)
		return
	}
	plan, err := s.planRun(ctx, c, req)
	if err != nil {
		s.rejectAll(ctx, c, plan, err)
		s.problem(w, r, err)
		return
	}
	resp, err := s.start(ctx, c, plan)
	if err != nil {
		var p *apierr.Problem
		if !errors.As(err, &p) && !failureAudited(ctx) {
			// An internal failure is a request to start a run that did not
			// start: it is on record as such, with what the request asked for.
			s.auditRejected(ctx, c, plan, err)
		}
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, resp)
}

// startedRuns is the body of a 202 answer to POST /v1/runs.
type startedRuns struct {
	GroupID *string   `json:"group_id"`
	Runs    []gen.Run `json:"runs"`
}

// start authorizes and starts a validated run request, for POST /v1/runs and the
// remote start_full_drift tool. A refusal is recorded and audited here and
// returned as a problem; any other error is internal.
func (s *Server) start(ctx context.Context, c authz.Caller, plan runPlan) (startedRuns, error) {
	plan.principal = c.Principal
	reject := func(err error) (startedRuns, error) {
		s.releaseSlots(ctx, plan)
		s.rejectAll(ctx, c, plan, err)
		return startedRuns{}, err
	}

	plan.owner = c.Principal
	// The bundle record (metadata only) is read first so that a refusal is audited
	// with the caller-reported source; its content is read only once the caller is
	// authorized.
	var b model.Bundle
	var bundleErr error
	if plan.digest != "" {
		b, bundleErr = s.loadBundle(ctx, c.Principal, plan.digest)
		var p *apierr.Problem
		if bundleErr != nil && !errors.As(bundleErr, &p) {
			return startedRuns{}, bundleErr
		}
		plan.source = b.Source
	}
	// A caller type that may never run the operation is refused before anything
	// else about the request (FR-027).
	if p := c.CheckOperation(plan.op); p != nil {
		return reject(p)
	}
	byName, _, err := s.workspaces.get(ctx)
	if err != nil {
		return startedRuns{}, err
	}
	for i := range plan.groups {
		g := &plan.groups[i]
		d, p := c.Authorize(g.workspace, plan.op)
		if p == nil {
			if _, ok := byName[g.workspace]; !ok {
				p = apierr.New(apierr.CheckNotOnboarded, "Workspace not onboarded",
					fmt.Sprintf("Workspace %q is not registered on this platform. Ask a platform admin to onboard it.", g.workspace))
			}
		}
		if p != nil {
			return reject(p)
		}
		g.decision = d
	}

	// A drift check runs on a commit of the default branch (drift.go): one the
	// caller uploads, or one recorded for the workspace, which the caller may
	// only see now that it is authorized for drift there.
	//
	// Here the code is only checked to be complete. Its content is read into
	// memory below, once the caller's quotas are reserved, so a caller over its
	// caps can't make the API hold bundles.
	var recorded *driftCode // the recorded commit the runs use, if any
	haveCode := false       // b's files go to the runs
	if isDriftOp(plan.op) && plan.digest == "" {
		err := s.selectRecordedCode(ctx, &plan)
		if err == nil {
			recorded = &plan.groups[0].code.driftCode
			b, err = s.recordedBundleChecked(ctx, *recorded)
			plan.source = b.Source
		}
		var p *apierr.Problem
		if err != nil && !errors.As(err, &p) {
			return startedRuns{}, err
		}
		if err != nil {
			return reject(err)
		}
		haveCode = true
	} else if isDriftOp(plan.op) && bundleErr == nil {
		if err := checkUploadedCode(c, b); err != nil {
			return reject(err)
		}
	}

	if plan.digest != "" && !haveCode {
		err := bundleErr
		if err == nil {
			err = s.bundleComplete(ctx, plan.owner, b)
		}
		if err != nil {
			var p *apierr.Problem
			switch {
			case errors.As(err, &p):
				// An unknown or incomplete bundle is a validation failure of
				// this request.
				err = apierr.New(apierr.CheckBundleValidation, "Bundle not usable", p.Detail)
			}
			return reject(err)
		}
		haveCode = true
	}

	for i := range plan.groups {
		g := &plan.groups[i]
		run := s.newRun(c, plan, *g)
		existing, err := s.activeDuplicate(ctx, run.ComputeDedupeKey())
		if err != nil {
			s.releaseSlots(ctx, plan)
			return startedRuns{}, err
		}
		g.existing = existing
		if existing != nil {
			continue
		}
		// The run's ID is chosen now: quotas and the service pool reserve it.
		g.runID = runid.New(s.opts.Now())
		if p := s.quotas.Reserve(ctx, c.Principal, g.workspace, g.runID, g.decision.CallerType, g.decision.Quota, s.runStatus); p != nil {
			return reject(p)
		}
		g.quota = true
		if g.decision.CallerType == model.CallerService {
			if p := s.pool.Acquire(ctx, g.workspace, g.runID, s.runStatus); p != nil {
				return reject(p)
			}
			g.slot = true
		}
	}

	// The quotas are held: only now is the code read, and only when a run will
	// be created (not when every workspace attached to an identical run).
	var tarball []byte
	if haveCode && slices.ContainsFunc(plan.groups, func(g runGroup) bool { return g.existing == nil }) {
		files, err := s.readBundleFiles(ctx, b)
		if errors.Is(err, iface.ErrNotFound) {
			// Removed since it was checked above (retention).
			if recorded != nil {
				return reject(recordedContentGone(*recorded))
			}
			return reject(apierr.New(apierr.CheckBundleValidation, "Bundle not usable",
				fmt.Sprintf("Files of bundle %s are no longer stored. Upload them again with PUT /v1/bundles/%s/content.", b.Digest, b.Digest)))
		}
		var buf bytes.Buffer
		if err == nil {
			err = bundle.WriteTar(&buf, files)
		}
		if err != nil {
			s.releaseSlots(ctx, plan)
			return startedRuns{}, err
		}
		tarball = buf.Bytes()
	}

	// Everything is checked: an uploaded default-branch commit is recorded for
	// the workspaces it runs in (drift.go).
	if isDriftOp(plan.op) && plan.groups[0].code == nil {
		if err := s.recordUpload(ctx, c, &plan, b); err != nil {
			s.releaseSlots(ctx, plan)
			return startedRuns{}, err
		}
	}
	groupID := ""
	if len(plan.groups) > 1 {
		groupID = runid.New(s.opts.Now())
	}
	out := make([]gen.Run, 0, len(plan.groups))
	for i := range plan.groups {
		g := &plan.groups[i]
		if g.existing != nil {
			s.audit(ctx, auditFor(c, plan, *g.existing, decisionAllowed))
			out = append(out, toAPIRun(*g.existing))
			continue
		}
		run := s.newRun(c, plan, *g)
		run.ID, run.GroupID = g.runID, groupID
		run, err := s.startRun(ctx, c, plan, run, tarball)
		if err != nil {
			s.releaseSlots(ctx, plan)
			return startedRuns{}, err
		}
		if run.ID == g.runID {
			// Not for an identical run this request attached to at the last
			// moment: that run has its own commit record, written by its request.
			s.saveRunCode(ctx, c, run, g.code)
		}
		if g.slot && run.ID == g.runID {
			// The run exists now and holds its slot until it finishes.
			g.slot = false
		}
		if g.quota && run.ID == g.runID && run.Status != model.StatusRejected {
			// The run started and counts toward the caller's quotas. One that
			// attached to an identical run or was never dispatched gives its
			// reservation back below.
			g.quota = false
		}
		out = append(out, toAPIRun(run))
	}
	s.releaseSlots(ctx, plan) // claims for runs that attached to an identical run or were not dispatched
	resp := startedRuns{Runs: out}
	if groupID != "" {
		resp.GroupID = &groupID
	}
	return resp, nil
}

// planRun validates a request and splits it by workspace. On error the returned
// plan holds whatever was understood, for the audit record.
func (s *Server) planRun(ctx context.Context, c authz.Caller, req gen.RunRequest) (runPlan, error) {
	p := runPlan{op: model.RunOperation(req.Operation)}
	if _, err := p.op.Permission(); err != nil {
		return p, invalid("operation must be plan, drift_refresh, drift_full, or generate.")
	}
	scope := "."
	if req.Scope != nil && *req.Scope != "" {
		scope = *req.Scope
	}
	if err := checkDir(scope); err != nil {
		return p, invalid("scope: " + err.Error())
	}
	p.scope = scope
	p.all = req.All != nil && *req.All
	p.fast = req.Fast != nil && *req.Fast
	if req.BundleDigest != nil {
		p.digest = *req.BundleDigest
	}
	if req.Revision != nil {
		p.revision = *req.Revision
	}
	p.commitTime = req.CommitTime
	if err := checkCode(p); err != nil {
		return p, err
	}

	groups := map[string][]string{}
	if req.Targets != nil {
		if len(*req.Targets) > maxTargets {
			return p, invalid(fmt.Sprintf("At most %d targets are accepted.", maxTargets))
		}
		for _, t := range *req.Targets {
			if !workspaceName.MatchString(t.Workspace) {
				return p, invalid(fmt.Sprintf("Target workspace %.60q is not a valid workspace name.", t.Workspace))
			}
			if err := checkDir(t.Unit); err != nil {
				return p, invalid("target unit: " + err.Error())
			}
			if !slices.Contains(groups[t.Workspace], t.Unit) {
				groups[t.Workspace] = append(groups[t.Workspace], t.Unit)
			}
		}
	}
	if len(groups) == 0 {
		// No targets: use the caller's only workspace that allows the operation.
		perm, _ := p.op.Permission()
		var candidates []string
		for _, a := range c.Assignments {
			if slices.Contains(a.Operations, perm) {
				candidates = append(candidates, a.Workspace)
			}
		}
		if len(candidates) == 0 {
			// Say why when it is the caller type that rules the operation out.
			if prob := c.CheckOperation(p.op); prob != nil {
				return p, prob
			}
		}
		if len(candidates) != 1 {
			return p, invalid("Name the workspace: send targets with one entry per unit and its workspace (the CLI's --workspace does this).")
		}
		groups[candidates[0]] = nil
	}
	if req.CommitUnits != nil {
		if !isDriftOp(p.op) || p.digest == "" {
			return p, invalid("commit_units goes with bundle_digest on a drift check only: it names the uploaded commit's units per workspace.")
		}
		if len(*req.CommitUnits) > maxCommitUnits {
			return p, invalid(fmt.Sprintf("At most %d commit_units are accepted.", maxCommitUnits))
		}
		p.commitUnits = map[string][]string{}
		for _, u := range *req.CommitUnits {
			if !workspaceName.MatchString(u.Workspace) {
				return p, invalid(fmt.Sprintf("commit_units workspace %.60q is not a valid workspace name.", u.Workspace))
			}
			if err := checkDir(u.Unit); err != nil {
				return p, invalid("commit_units unit: " + err.Error())
			}
			// Only the request's own workspaces, which are authorized below.
			if _, ok := groups[u.Workspace]; ok {
				p.commitUnits[u.Workspace] = append(p.commitUnits[u.Workspace], u.Unit)
			}
		}
	}
	for ws, units := range groups {
		slices.Sort(units)
		p.groups = append(p.groups, runGroup{workspace: ws, units: units})
	}
	slices.SortFunc(p.groups, func(a, b runGroup) int { return strings.Compare(a.workspace, b.workspace) })
	return p, checkRecordedGroups(p)
}

// checkDir validates a repo-relative directory.
func checkDir(d string) error {
	switch {
	case d == "" || len(d) > maxDirLen || !utf8.ValidString(d):
		return fmt.Errorf("must be 1-%d bytes of UTF-8", maxDirLen)
	case strings.ContainsAny(d, "\\\x00") || strings.ContainsFunc(d, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return errors.New("must not contain a backslash or control character")
	case strings.HasPrefix(d, "/") || path.Clean(d) != d || d == ".." || strings.HasPrefix(d, "../"):
		return errors.New("must be a clean path inside the repository")
	}
	return nil
}

func (s *Server) newRun(c authz.Caller, p runPlan, g runGroup) model.Run {
	ct := g.decision.CallerType
	if ct == "" {
		ct = c.CallerType(g.workspace)
	}
	run := model.Run{
		Workspace: g.workspace, Operation: p.op, Scope: p.scope, Units: g.units, All: p.all, Fast: p.fast,
		BundleDigest: p.digest, Requester: model.Requester{Principal: c.Principal, CallerType: ct},
	}
	run.DedupeKey = run.ComputeDedupeKey()
	return run
}

// auditFor is the run_start record of one workspace's part of a run request.
// For a drift check whose code is known by now, it names the commit and its
// uploader.
func auditFor(c authz.Caller, p runPlan, run model.Run, decision string) model.AuditRecord {
	rec := model.AuditRecord{
		Action:    model.AuditRunStart,
		Principal: c.Principal, CallerType: run.Requester.CallerType, Issuer: c.Issuer, Workspace: run.Workspace,
		Operation: p.op, Scope: p.scope, BundleDigest: p.digest, Source: p.source, Decision: decision,
		RunID: run.ID, Status: run.Status, ExitCode: run.ExitCode, PolicyResult: run.PolicyResult,
	}
	for _, g := range p.groups {
		if g.workspace == run.Workspace {
			rec.CodeRevision, rec.CodeUploadedBy = g.code.auditFields()
		}
	}
	return rec
}

// decisionFor is the audit decision for an error: the check that made it.
func decisionFor(err error) string {
	var p *apierr.Problem
	if errors.As(err, &p) && p.Check != "" {
		return string(p.Check)
	}
	return string(apierr.CheckInternal)
}

// auditRejected audits a request that was refused before any workspace was known.
func (s *Server) auditRejected(ctx context.Context, c authz.Caller, p runPlan, err error) {
	s.audit(ctx, model.AuditRecord{
		Action:    model.AuditRunStart,
		Principal: c.Principal, CallerType: c.CallerType(""), Issuer: c.Issuer, Operation: p.op, Scope: p.scope,
		BundleDigest: p.digest, Source: p.source, Decision: decisionFor(err), Status: model.StatusRejected,
	})
}

// rejectAll records a rejected run for every workspace in the request, and audits
// each; with no workspace it audits the request alone.
//
// A workspace the caller is not assigned to is untrusted input: a request may name
// up to maxTargets of them, so beyond the request's first record their rejected
// runs and audit records are stored only within the untrusted-request budget
// (audit.go). Every such refusal is still logged, and the request always has at
// least one record. Workspaces the caller is assigned to are few, and their
// refusals are always stored.
func (s *Server) rejectAll(ctx context.Context, c authz.Caller, p runPlan, err error) {
	if len(p.groups) == 0 {
		s.auditRejected(ctx, c, p, err)
		return
	}
	var prob *apierr.Problem
	msg := "The request was rejected."
	if errors.As(err, &prob) && prob.Detail != "" {
		msg = prob.Detail
	}
	now := s.opts.Now().UTC()
	// With no assigned workspace in the request, its first refusal is stored
	// whatever the budget says, so the request has a record.
	mustStore := !slices.ContainsFunc(p.groups, func(g runGroup) bool { _, ok := c.Assignment(g.workspace); return ok })
	for _, g := range p.groups {
		if _, assigned := c.Assignment(g.workspace); !assigned && !mustStore {
			stored := s.untrustedBudget(ctx, "principal:"+c.Principal)
			s.log.WarnContext(ctx, "run refused for a workspace the caller is not assigned to",
				"principal", c.Principal, "workspace", g.workspace, "operation", string(p.op),
				"decision", decisionFor(err), "audit_stored", stored)
			if !stored {
				continue
			}
		}
		run := s.newRun(c, p, g)
		run.ID = runid.New(now)
		run.Status = model.StatusRejected
		run.Denial = &model.Denial{Check: decisionFor(err), Message: msg}
		run.CreatedAt, run.FinishedAt = now, &now
		if _, perr := iface.PutJSON(ctx, s.host.Records, iface.KindRun, run.ID, run, iface.Precondition{MustNotExist: true}); perr != nil {
			s.log.ErrorContext(ctx, "storing rejected run", "error", perr)
		} else if perr := authz.Index(ctx, s.host.Records, c.Principal, authz.IndexEntry{RunID: run.ID, Workspace: run.Workspace, CreatedAt: now, Finished: true, Rejected: true, Issuer: c.Issuer, Source: p.source}); perr != nil {
			s.log.ErrorContext(ctx, "indexing rejected run", "error", perr)
		}
		s.audit(ctx, auditFor(c, p, run, decisionFor(err)))
		mustStore = false
	}
}

// startRun creates, records, prepares, and dispatches one run.
//
// Once its marker is written, a run's start is always audited, whatever fails
// (FR-021): a run that exists has a run_start record. A failure before the
// dispatch call means no runner can have been started, so the run is rejected
// with not_ready ("try again"). A dispatch error is different: the host may
// have accepted the request before the error (a timeout, a dropped
// connection), and a run recorded as rejected would then execute anyway, its
// output never applied. Unless the dispatcher's error says it started nothing
// (iface.ErrNotStarted), the run stays queued: its runner reports through its
// chunks as usual, or, if nothing was started, the sweep times it out after
// the workspace's run timeout and audits its end.
func (s *Server) startRun(ctx context.Context, c authz.Caller, p runPlan, run model.Run, tarball []byte) (model.Run, error) {
	now := s.opts.Now().UTC()
	if run.ID == "" {
		run.ID = runid.New(now)
	}
	run.Status = model.StatusQueued
	run.CreatedAt = now

	existing, err := s.claimDedupe(ctx, run)
	if err != nil {
		return run, err
	}
	if existing != nil {
		s.audit(ctx, auditFor(c, p, *existing, decisionAllowed))
		return *existing, nil
	}
	// The marker goes first, so no run exists that the sweeper can't find
	// (sweep.go).
	if err := s.markActive(ctx, run); err != nil {
		// No run exists: the request fails (500), and the middleware audits it.
		return run, err
	}
	if _, err := iface.PutJSON(ctx, s.host.Records, iface.KindRun, run.ID, run, iface.Precondition{MustNotExist: true}); err != nil {
		// The write may have reached the store all the same (a timeout). The
		// run is rejected if it was stored, and its start is audited either way.
		s.abandon(ctx, c, p, run, err)
		return run, err
	}
	if err := authz.Index(ctx, s.host.Records, c.Principal, authz.IndexEntry{RunID: run.ID, Workspace: run.Workspace, CreatedAt: now, Issuer: c.Issuer, Source: p.source}); err != nil {
		// Rejecting the run writes its index entry again (authz.MarkFinished).
		return s.abandon(ctx, c, p, run, err), nil
	}

	// The runner's only inputs, under its own workspace prefix (research.md R28, R29).
	req := model.RunRequest{
		RunID: run.ID, Workspace: run.Workspace, Operation: run.Operation, Scope: run.Scope, Units: run.Units,
		All: run.All, Fast: run.Fast, HasBundle: tarball != nil, CallerType: run.Requester.CallerType,
	}
	data, _ := jsonMarshal(req)
	err = s.host.Blobs.Put(ctx, model.RequestKey(run.Workspace, run.ID), bytes.NewReader(data), true)
	if err == nil && tarball != nil {
		err = s.host.Blobs.Put(ctx, model.BundleKey(run.Workspace, run.ID), bytes.NewReader(tarball), true)
	}
	if err != nil {
		return s.abandon(ctx, c, p, run, err), nil
	}
	// The dispatch is not abandoned when the caller hangs up: an error caused by
	// that would leave the run's fate unknown for no reason.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchTimeout)
	err = s.host.Dispatcher.Dispatch(dctx, run.Workspace, run.ID)
	cancel()
	if errors.Is(err, iface.ErrNotStarted) {
		return s.abandon(ctx, c, p, run, err), nil
	}
	if err != nil {
		s.log.ErrorContext(ctx, "dispatch outcome unknown; the run stays queued for its runner, or for the sweep to time it out",
			"run_id", run.ID, "workspace", run.Workspace, "error", err)
	}
	s.audit(ctx, auditFor(c, p, run, decisionAllowed))
	return run, nil
}

// dispatchTimeout bounds one dispatch call. The GCP dispatcher retries a quota
// refusal for up to 90 seconds within it.
const dispatchTimeout = 2 * time.Minute

// notStarted is the denial of a run that was created but never dispatched.
func notStarted() *model.Denial {
	return &model.Denial{Check: string(apierr.CheckNotReady), Message: "The run could not be started. Try again."}
}

// abandon ends a run this request created and will not dispatch, because
// something before the dispatch failed or the host refused it: the stored run
// becomes rejected with not_ready, and its start is audited with that outcome.
// The marker is dropped only once the run is terminal and the record is stored;
// otherwise the sweep finishes and audits the run. It returns the run as stored,
// or as it would have been when its record can't be read.
func (s *Server) abandon(ctx context.Context, c authz.Caller, p runPlan, run model.Run, cause error) model.Run {
	s.log.ErrorContext(ctx, "run not dispatched", "run_id", run.ID, "workspace", run.Workspace, "error", cause)
	cur, err := s.markRejected(ctx, run, notStarted())
	if err != nil {
		s.log.ErrorContext(ctx, "recording an undispatched run as rejected; the sweep will finish it",
			"run_id", run.ID, "error", err)
		now := s.opts.Now().UTC()
		cur = run
		cur.Status, cur.Denial, cur.FinishedAt = model.StatusRejected, notStarted(), &now
	}
	decision := string(apierr.CheckNotReady)
	if cur.Status != model.StatusRejected {
		// Not this request's to reject: the run is under way after all.
		decision = decisionAllowed
	}
	if s.auditStored(ctx, auditFor(c, p, cur, decision)) && err == nil && cur.Status.Terminal() {
		s.unmarkActive(ctx, cur.ID)
	}
	return cur
}

// releaseSlots gives back the service-pool slots claimed for runs of the request
// that were not created.
func (s *Server) releaseSlots(ctx context.Context, p runPlan) {
	ctx = context.WithoutCancel(ctx)
	for i := range p.groups {
		g := &p.groups[i]
		if g.quota {
			if err := s.quotas.Release(ctx, p.principal, g.runID); err != nil {
				// An unreleased reservation counts toward the hourly quota for
				// an hour, and toward concurrency only briefly.
				s.log.WarnContext(ctx, "releasing a quota reservation", "workspace", g.workspace, "error", err)
			}
			g.quota = false
		}
		if !g.slot {
			continue
		}
		if err := s.pool.Release(ctx, g.workspace, g.runID); err != nil {
			// The slot frees itself once its claim is older than the grace period.
			s.log.WarnContext(ctx, "releasing a service pool slot", "workspace", g.workspace, "error", err)
		}
		g.slot = false
	}
}

// markRejected moves a queued run that was never dispatched to rejected. It
// returns the run as stored: rejected, or whatever state stopped the change
// (a run that is already under way or finished is left alone). An error means
// the stored run could not be read or changed; a run whose record was never
// stored is reported as iface.ErrNotFound.
func (s *Server) markRejected(ctx context.Context, run model.Run, d *model.Denial) (model.Run, error) {
	ctx = context.WithoutCancel(ctx)
	var err error
	for range 3 {
		cur, ver, lerr := s.loadRun(ctx, run.ID)
		if lerr != nil {
			return run, lerr
		}
		if !model.CanTransition(cur.Status, model.StatusRejected) {
			return cur, nil
		}
		now := s.opts.Now().UTC()
		cur.Status, cur.Denial, cur.FinishedAt = model.StatusRejected, d, &now
		if _, err = iface.PutJSON(ctx, s.host.Records, iface.KindRun, cur.ID, cur, iface.Precondition{IfVersion: ver}); err == nil {
			if _, err := authz.MarkFinished(ctx, s.host.Records, cur.Requester.Principal,
				authz.IndexEntry{RunID: cur.ID, Workspace: cur.Workspace, CreatedAt: cur.CreatedAt}, true); err != nil {
				s.log.ErrorContext(ctx, "marking run finished in index", "run_id", cur.ID, "error", err)
			}
			return cur, nil
		}
	}
	return run, err
}

// dedupeRecord points a dedupe key at the run that holds it.
type dedupeRecord struct {
	RunID     string    `json:"run_id"`
	CreatedAt time.Time `json:"created_at"`
}

// activeDuplicate returns the queued or running run with this dedupe key, if any.
func (s *Server) activeDuplicate(ctx context.Context, key string) (*model.Run, error) {
	var d dedupeRecord
	_, err := iface.GetJSON(ctx, s.host.Records, iface.KindDedupe, key, &d)
	if errors.Is(err, iface.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	run, err := s.currentRun(ctx, d.RunID)
	if errors.Is(err, iface.ErrNotFound) || (err == nil && run.Status.Terminal()) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// claimDedupe atomically makes run the holder of its dedupe key. If an identical
// run is queued or running, it returns that run instead and run must not be
// created. A key held by a finished run is taken over with a conditional write.
func (s *Server) claimDedupe(ctx context.Context, run model.Run) (*model.Run, error) {
	rec := dedupeRecord{RunID: run.ID, CreatedAt: run.CreatedAt}
	for range 20 {
		_, err := iface.PutJSON(ctx, s.host.Records, iface.KindDedupe, run.DedupeKey, rec, iface.Precondition{MustNotExist: true})
		if err == nil {
			return nil, nil
		}
		if !errors.Is(err, iface.ErrConflict) {
			return nil, err
		}
		var cur dedupeRecord
		ver, err := iface.GetJSON(ctx, s.host.Records, iface.KindDedupe, run.DedupeKey, &cur)
		if err != nil {
			return nil, err
		}
		holder, err := s.currentRun(ctx, cur.RunID)
		switch {
		case err == nil && !holder.Status.Terminal():
			return &holder, nil
		case errors.Is(err, iface.ErrNotFound) && s.opts.Now().Sub(cur.CreatedAt) < inFlightAge:
			// The holder claimed the key and is writing its run record now.
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			continue
		case err != nil && !errors.Is(err, iface.ErrNotFound):
			return nil, err
		}
		_, err = iface.PutJSON(ctx, s.host.Records, iface.KindDedupe, run.DedupeKey, rec, iface.Precondition{IfVersion: ver})
		if err == nil {
			return nil, nil
		}
		if !errors.Is(err, iface.ErrConflict) {
			return nil, err
		}
	}
	return nil, apierr.New(apierr.CheckRateLimit, "Busy", "An identical request is being started. Try again in a moment.")
}

// GetV1Runs lists the caller's runs, newest first: those it sees
// (authz.Caller.SeesRun), so none in a workspace it is no longer assigned to.
// Admins may filter every run by workspace or group.
func (s *Server) GetV1Runs(w http.ResponseWriter, r *http.Request, params gen.GetV1RunsParams) {
	ctx := r.Context()
	c := callerFrom(r)
	if !s.requireAssignmentOrAdmin(w, r, c) {
		return
	}
	wsFilter, groupFilter := deref(params.Workspace), deref(params.GroupId)
	var runs []model.Run
	if c.Admin && (wsFilter != "" || groupFilter != "") {
		recs, err := s.host.Records.Query(ctx, iface.KindRun, "")
		if err != nil {
			s.problem(w, r, err)
			return
		}
		for i := len(recs) - 1; i >= 0 && len(runs) < listLimit; i-- {
			if !runid.Valid(recs[i].Key) {
				continue // an index entry or an active-run marker
			}
			var run model.Run
			if jsonUnmarshal(recs[i].Data, &run) == nil && matches(run, wsFilter, groupFilter) {
				runs = append(runs, run)
			}
		}
	} else {
		entries, err := authz.Entries(ctx, s.host.Records, authz.IndexAll(c.Principal))
		if err != nil {
			s.problem(w, r, err)
			return
		}
		slices.SortFunc(entries, func(a, b authz.IndexEntry) int { return strings.Compare(b.RunID, a.RunID) })
		for _, e := range entries {
			if len(runs) >= listLimit {
				break
			}
			if wsFilter != "" && e.Workspace != wsFilter {
				continue
			}
			run, err := s.currentRun(ctx, e.RunID)
			if err != nil || run.Requester.Principal != c.Principal || !c.SeesRun(run) || !matches(run, wsFilter, groupFilter) {
				continue
			}
			runs = append(runs, run)
		}
	}
	out := make([]gen.Run, 0, len(runs))
	for _, run := range runs {
		out = append(out, toAPIRun(run))
	}
	writeJSON(w, http.StatusOK, struct {
		Runs []gen.Run `json:"runs"`
	}{out})
}

func matches(run model.Run, ws, group string) bool {
	return (ws == "" || run.Workspace == ws) && (group == "" || run.GroupID == group)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// GetV1RunsId returns a run's status to a caller that sees it (visibleRun).
func (s *Server) GetV1RunsId(w http.ResponseWriter, r *http.Request, id string, _ gen.GetV1RunsIdParams) {
	c := callerFrom(r)
	if !s.requireAssignmentOrAdmin(w, r, c) {
		return
	}
	run, err := s.visibleRun(r.Context(), c, id)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIRun(run))
}
