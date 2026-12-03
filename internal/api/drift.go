package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Drift checks run on the latest commit of the repository's default branch
// (spec US7, FR-038; the owner's rule: "a drift check should be using the remote
// repo's latest commit on the default branch"). Every drift check runs on code
// (docs/spikes/refresh-only.md), and that code is a commit, never a working tree.
//
// `iac drift` fetches the remote's default branch, bundles that commit's tree,
// and starts the check with the bundle's digest. Such a request records the
// commit for each workspace it runs in, per workspace rather than per principal,
// so a service or cloud agent allowed to check drift in the workspace can check
// it later with no checkout:
//
//	revisions  ws~<workspace>~latest     -> driftCode: the workspace's latest recorded commit
//	revisions  ws~<workspace>~c~<commit> -> driftCode: every recorded commit, by whole ID
//	revisions  run~<run id>              -> runCode: the commit one drift run ran on
//
// A drift request without a bundle uses a recorded commit of its one workspace:
// the one named by revision, or else the latest. Its files are the uploader's
// content (possession is checked for the uploader, who proved it at upload).
//
// Trust. Recording or using a workspace's commits needs the drift operation in
// that workspace, checked before anything about its records is read or written.
// A caller with drift can already run any bundle under the workspace's read
// identity, so recording one gives it no new access. It can mislead others,
// though, so the uploader and time are kept in every record, logged as an audit
// line, and shown in every drift result ("commit <sha> uploaded by <principal>
// at <time>"). Only a clean bundle of a whole commit ID is accepted for a drift
// check, and a GitHub Actions caller's commit must be its token's verified sha.
// A GitHub Actions caller's upload is recorded only when its token also shows a
// branch ref (refs/heads/...) and an event that is not a pull request's;
// otherwise the check runs on the upload, which is not recorded.
//
// Ordering. The latest record never moves backwards silently: an upload replaces
// it only when its commit time (sent by the CLI: the committer date) is later
// than the latest's, or it is the same commit uploaded again. An upload with no
// commit time, or one more than maxCommitSkew in the future (which would pin the
// record), is recorded by ID but doesn't become the latest. Whether it did, and
// why not, is in the run's result. A result from the latest record says how old
// the record is, and warns when it is older than staleAfter.

const (
	// maxCommitSkew is how far in the future a commit time may be.
	maxCommitSkew = 5 * time.Minute
	// staleAfter is the age after which a drift result warns that the latest
	// recorded commit may be behind the default branch.
	staleAfter = 24 * time.Hour
)

// How a drift run's code was selected (gen.DriftCodeSelected).
const (
	selectedUploaded = "uploaded"
	selectedLatest   = "latest"
	selectedRevision = "revision"
)

// driftCode is one recorded default-branch commit of a workspace.
type driftCode struct {
	Workspace    string     `json:"workspace"`
	Revision     string     `json:"revision"`
	BundleDigest string     `json:"bundle_digest"`
	Remote       string     `json:"remote,omitempty"`
	UploadedBy   string     `json:"uploaded_by"`
	UploadedAt   time.Time  `json:"uploaded_at"`
	CommittedAt  *time.Time `json:"committed_at,omitempty"`
	// Units are the commit's units that uploads named for the workspace, sorted.
	// A unit listing of the commit returns only these, so the names of other
	// workspaces' units in the same commit stay with their workspaces.
	Units []string `json:"units,omitempty"`
}

// runCode is the commit one drift run ran on, for its result.
type runCode struct {
	driftCode
	Selected string `json:"selected"`
	Latest   bool   `json:"latest"`
	Note     string `json:"note,omitempty"`
}

func latestKey(workspace string) string { return "ws~" + workspace + "~latest" }

func commitKey(workspace, revision string) string { return "ws~" + workspace + "~c~" + revision }

func runCodeKey(runID string) string { return "run~" + runID }

// fullRevision is a whole commit ID: SHA-1 or SHA-256, lowercase hex. Only whole
// IDs are recorded, so a lookup by an abbreviation is a key-prefix query.
var fullRevision = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// verifiedCommit returns the commit a caller's token verifiably names: a GitHub
// Actions token's sha claim, which auth keeps as the identity's Commit when it is
// a whole lowercase commit ID. No other caller has one. A GitHub caller without
// one can still check drift on its upload, but the upload is not recorded for the
// workspace (recordUpload).
func verifiedCommit(c authz.Caller) (sha string, known bool) {
	if c.Kind != model.IssuerGitHub || !fullRevision.MatchString(c.Commit) {
		return "", false
	}
	return c.Commit, true
}

// githubBranchProblem says why a GitHub Actions caller's upload can't be
// recorded as a workspace's commit, or "" when it can: its token's ref claim
// must be a branch (refs/heads/...) and its event_name claim must not be a pull
// request event (pull_request, pull_request_target, ...). A pull request's
// workflow can run code the default branch has never seen, and its token's sha
// is the pull request's own merge commit, so the sha check alone would let it
// record that commit as the default branch's (FR-038).
func githubBranchProblem(c authz.Caller) string {
	switch {
	case c.Event == "":
		return "your GitHub Actions token carries no event name (event_name claim) the platform can verify."
	case strings.HasPrefix(c.Event, "pull_request"):
		return fmt.Sprintf("your GitHub Actions token was issued for a %s event.", c.Event)
	case !strings.HasPrefix(c.Ref, "refs/heads/") || len(c.Ref) == len("refs/heads/"):
		if c.Ref == "" {
			return "your GitHub Actions token carries no ref (ref claim) the platform can verify."
		}
		return fmt.Sprintf("your GitHub Actions token was issued for %s, which is not a branch.", c.Ref)
	}
	return ""
}

// isDriftOp reports whether op is a drift check.
func isDriftOp(op model.RunOperation) bool {
	return op == model.RunDriftRefresh || op == model.RunDriftFull
}

// checkCode validates which code a run request names: a bundle digest; for a
// drift check, alternatively, a recorded revision or nothing (the latest
// recorded commit); never a digest and a revision; and no fast drift.
func checkCode(p runPlan) error {
	drift := isDriftOp(p.op)
	switch {
	case p.digest != "" && !bundle.ValidDigest(p.digest):
		return invalid("bundle_digest must be 64 lowercase hex characters.")
	case p.digest != "" && p.revision != "":
		return invalid("Send bundle_digest or revision, not both.")
	case p.revision != "" && !drift:
		return invalid(fmt.Sprintf("revision selects a recorded default-branch commit for drift checks (drift_refresh, drift_full) only. Send bundle_digest for %s.", p.op))
	case p.commitTime != nil && (!drift || p.digest == ""):
		return invalid("commit_time goes with bundle_digest on a drift check only: it is the committer date of the uploaded commit.")
	case p.revision != "":
		if err := checkRevision(p.revision); err != nil {
			return err
		}
	case p.digest == "" && !drift:
		return invalid("bundle_digest is required for " + string(p.op) + ".")
	}
	if p.fast && drift {
		return invalid("fast skips the live refresh, which a drift check is made of; it applies to plan only.")
	}
	return nil
}

// checkRecordedGroups refuses a drift request for a recorded commit that spans
// workspaces: commits are recorded per workspace.
func checkRecordedGroups(p runPlan) error {
	if isDriftOp(p.op) && p.digest == "" && len(p.groups) != 1 {
		return invalid("A drift check of a recorded commit runs in one workspace, whose commits it uses. Send targets in one workspace, or upload the commit (`iac drift` does).")
	}
	return nil
}

// noRecordedCode tells the caller that no commit is recorded for the workspace.
func noRecordedCode(workspace, revision string) *apierr.Problem {
	what := "No default-branch commit is recorded"
	if revision != "" {
		// A commit that is not the latest expires with output retention (prune.go).
		what = fmt.Sprintf("Commit %s is not recorded (a commit other than the latest is kept only for the output retention, so it may have expired)", revision)
	}
	return apierr.New(apierr.CheckNotFound, "No recorded commit", fmt.Sprintf(
		"%s for workspace %q, so the drift check can't run without an upload. Upload it first: run `iac drift` in a checkout "+
			"of the repository, which fetches the remote's default branch, uploads its latest commit, and records it for the workspace. "+
			"Then ask again.", what, workspace))
}

// recordedContentGone tells the caller that a recorded commit's files expired:
// its record outlives them (the latest is never pruned), but uploaded files are
// kept only for the output retention.
func recordedContentGone(code driftCode) *apierr.Problem {
	return apierr.New(apierr.CheckNotFound, "Recorded commit no longer stored", fmt.Sprintf(
		"Commit %s is recorded for workspace %q (uploaded by %s at %s), but its files are no longer stored: uploaded files are kept "+
			"only for the platform's output retention. Upload it again: run `iac drift` in a checkout of the repository.",
		code.Revision, code.Workspace, code.UploadedBy, code.UploadedAt.UTC().Format(time.RFC3339)))
}

// recordedCode returns the workspace's recorded commit named by revision (whole
// or abbreviated to 7 characters or more), or with no revision its latest.
func (s *Server) recordedCode(ctx context.Context, workspace, revision string) (driftCode, error) {
	var code driftCode
	if revision == "" {
		_, err := iface.GetJSON(ctx, s.host.Records, iface.KindRevision, latestKey(workspace), &code)
		if errors.Is(err, iface.ErrNotFound) || (err == nil && !bundle.ValidDigest(code.BundleDigest)) {
			return code, noRecordedCode(workspace, "")
		}
		return code, err
	}
	if err := checkRevision(revision); err != nil {
		return code, err
	}
	recs, err := s.host.Records.Query(ctx, iface.KindRevision, commitKey(workspace, revision))
	if err != nil {
		return code, err
	}
	var found []driftCode
	for _, r := range recs {
		var rec driftCode
		if err := json.Unmarshal(r.Data, &rec); err != nil {
			return code, fmt.Errorf("revision record %s: %w", r.Key, err)
		}
		if !bundle.ValidDigest(rec.BundleDigest) || rec.Workspace != workspace {
			continue
		}
		if rec.Revision == revision {
			return rec, nil
		}
		found = append(found, rec)
	}
	switch len(found) {
	case 0:
		return code, noRecordedCode(workspace, revision)
	case 1:
		return found[0], nil
	}
	return code, invalid(fmt.Sprintf("Revision %s matches %d commits recorded for workspace %q; give more of the commit ID.", revision, len(found), workspace))
}

// selectRecordedCode points a drift request with no bundle at a recorded commit
// of its one workspace. The caller must already be authorized for the drift
// operation there.
func (s *Server) selectRecordedCode(ctx context.Context, p *runPlan) error {
	g := &p.groups[0]
	code, err := s.recordedCode(ctx, g.workspace, p.revision)
	if err != nil {
		return err
	}
	rc := runCode{driftCode: code, Selected: selectedLatest, Latest: true}
	now := s.opts.Now().UTC()
	if p.revision != "" {
		rc.Selected = selectedRevision
		var latest driftCode
		_, err := iface.GetJSON(ctx, s.host.Records, iface.KindRevision, latestKey(g.workspace), &latest)
		switch {
		case err == nil && latest.Revision == code.Revision:
		case err == nil:
			rc.Latest = false
			rc.Note = fmt.Sprintf("Checked the recorded commit named by revision. The workspace's latest recorded commit is %s.", latest.Revision)
		case errors.Is(err, iface.ErrNotFound):
			rc.Latest = false
		default:
			return err
		}
	}
	if rc.Selected == selectedLatest {
		age := now.Sub(code.UploadedAt).Truncate(time.Minute)
		rc.Note = fmt.Sprintf("The workspace's latest recorded default-branch commit, uploaded %s ago. Commits pushed since are not checked until someone runs `iac drift` in a checkout.", age)
		if age > staleAfter {
			rc.Note = "Stale: the latest recorded commit is more than a day old. " + rc.Note
		}
	}
	p.digest, p.owner = code.BundleDigest, code.UploadedBy
	g.code = &rc
	return nil
}

// checkUploadedCode refuses a drift request whose bundle is not one clean commit,
// and a GitHub Actions caller whose commit is not its token's.
func checkUploadedCode(c authz.Caller, b model.Bundle) error {
	if b.Source.Dirty || !fullRevision.MatchString(b.Source.Revision) {
		return invalid("A drift check runs on a commit of the repository's default branch, never on uncommitted or unpushed work: " +
			"the bundle must come from one commit, reported clean with its whole commit ID. Run `iac drift`, which fetches the remote's " +
			"default branch and uploads its latest commit.")
	}
	if c.Kind != model.IssuerGitHub {
		return nil
	}
	if sha, known := verifiedCommit(c); known && sha != b.Source.Revision {
		return apierr.New(apierr.CheckAuthorization, "Commit does not match the token",
			fmt.Sprintf("The bundle reports commit %s, but your GitHub Actions token was issued for commit %s. Upload the commit the workflow runs on.",
				b.Source.Revision, sha))
	}
	return nil
}

// bundleRefreshAfter is how old a bundle record's time may grow before an
// announcement of the same bundle moves it forward.
const bundleRefreshAfter = 24 * time.Hour

// updateBundleSource makes the caller-reported source of a bundle the principal
// announces again the latest announcement's. The same files can be announced
// from a dirty working tree (by `iac plan`) and then from a clean commit (by
// `iac drift`); the drift check must see the commit. The source is the caller's
// own claim about its own bundle, so this changes nothing anyone else sees.
//
// It also moves the record's time forward (at most once a day), so retention
// counts from the latest announcement: a workspace's latest recorded commit,
// uploaded again every night, must not lose its bundle record a month after it
// was first announced (prune.go).
func (s *Server) updateBundleSource(ctx context.Context, principal string, b model.Bundle) error {
	for range 5 {
		var cur model.Bundle
		ver, err := iface.GetJSON(ctx, s.host.Records, iface.KindBundle, bundleKey(principal, b.Digest), &cur)
		if err != nil || (cur.Source == b.Source && b.CreatedAt.Sub(cur.CreatedAt) < bundleRefreshAfter) {
			return err
		}
		cur.Source = b.Source
		if b.CreatedAt.After(cur.CreatedAt) {
			cur.CreatedAt = b.CreatedAt
		}
		_, err = iface.PutJSON(ctx, s.host.Records, iface.KindBundle, bundleKey(principal, b.Digest), cur, iface.Precondition{IfVersion: ver})
		if !errors.Is(err, iface.ErrConflict) {
			return err
		}
	}
	return apierr.New(apierr.CheckRateLimit, "Busy", "The bundle is being announced concurrently. Try again in a moment.")
}

// recordUpload records an uploaded default-branch commit for every workspace of
// the request, which is authorized and about to start, and makes it each
// workspace's latest when it is newer. Each group's code says what happened.
func (s *Server) recordUpload(ctx context.Context, c authz.Caller, p *runPlan, b model.Bundle) error {
	now := s.opts.Now().UTC()
	for i := range p.groups {
		g := &p.groups[i]
		code := driftCode{
			Workspace: g.workspace, Revision: b.Source.Revision, BundleDigest: b.Digest, Remote: b.Source.Remote,
			UploadedBy: c.Principal, UploadedAt: now, CommittedAt: p.commitTime,
		}
		rc := runCode{driftCode: code, Selected: selectedUploaded}
		g.code = &rc
		if c.Kind == model.IssuerGitHub {
			if _, known := verifiedCommit(c); !known {
				rc.Note = "Not recorded for the workspace: your GitHub Actions token carries no commit ID (sha claim) the platform can verify, so the check ran on the uploaded commit only."
				continue
			}
			if why := githubBranchProblem(c); why != "" {
				rc.Note = "Not recorded for the workspace: " + why + " Only a workflow run on a branch, not for a pull request, records a commit, so the check ran on the uploaded commit only."
				continue
			}
		}
		// The run's own record (rc) stays without the unit list.
		units, err := s.namedUnits(ctx, code, g.units, p.commitUnits[g.workspace])
		if err != nil {
			return err
		}
		code.Units = units
		if _, err := iface.PutJSON(ctx, s.host.Records, iface.KindRevision, commitKey(g.workspace, code.Revision), code, iface.Precondition{}); err != nil {
			return err
		}
		moved, prev, why, err := s.advanceLatest(ctx, code, now)
		if err != nil {
			return err
		}
		rc.Latest, rc.Note = moved, why
		s.log.InfoContext(ctx, "drift commit recorded", "audit", true,
			"principal", c.Principal, "workspace", g.workspace, "revision", code.Revision, "bundle_digest", code.BundleDigest,
			"remote", code.Remote, "committed_at", code.CommittedAt, "latest", moved, "previous_latest", prev)
	}
	return nil
}

// namedUnits are the units uploads have named for code's workspace: this
// request's targets and commit_units, added to those of earlier uploads of the
// same bundle (the same tree). A different bundle for the same commit ID starts
// again. The list is bounded; what doesn't fit is left out of the listing.
func (s *Server) namedUnits(ctx context.Context, code driftCode, lists ...[]string) ([]string, error) {
	var prev driftCode
	_, err := iface.GetJSON(ctx, s.host.Records, iface.KindRevision, commitKey(code.Workspace, code.Revision), &prev)
	switch {
	case errors.Is(err, iface.ErrNotFound):
	case err != nil:
		return nil, err
	case prev.BundleDigest == code.BundleDigest:
		lists = append(lists, prev.Units)
	}
	units := slices.Concat(lists...)
	slices.Sort(units)
	units = slices.Compact(units)
	if len(units) > maxCommitUnits {
		units = units[:maxCommitUnits]
	}
	return units, nil
}

// advanceLatest makes code the workspace's latest recorded commit when it is
// newer than the current one, with a conditional write so concurrent uploads
// can't move it backwards. It returns whether it moved, the previous latest
// commit, and why not when it didn't.
func (s *Server) advanceLatest(ctx context.Context, code driftCode, now time.Time) (moved bool, prev, why string, err error) {
	switch {
	case code.CommittedAt == nil:
		return false, "", "Recorded for the workspace, but not as its latest commit: the request carried no commit time, so it can't be ordered.", nil
	case code.CommittedAt.After(now.Add(maxCommitSkew)):
		return false, "", fmt.Sprintf("Recorded for the workspace, but not as its latest commit: its commit time %s is in the future.", code.CommittedAt.UTC().Format(time.RFC3339)), nil
	}
	for range 10 {
		var cur driftCode
		ver, err := iface.GetJSON(ctx, s.host.Records, iface.KindRevision, latestKey(code.Workspace), &cur)
		pre := iface.Precondition{IfVersion: ver}
		switch {
		case errors.Is(err, iface.ErrNotFound):
			pre = iface.Precondition{MustNotExist: true}
		case err != nil:
			return false, "", "", err
		case cur.Revision == code.Revision:
			// The same commit uploaded again: the newer upload replaces it.
		case cur.CommittedAt != nil && !code.CommittedAt.After(*cur.CommittedAt):
			return false, cur.Revision, fmt.Sprintf("Recorded for the workspace, but its latest recorded commit stays %s (committed %s), which is not older than this one (committed %s). "+
				"The check ran on the uploaded commit.", cur.Revision, cur.CommittedAt.UTC().Format(time.RFC3339), code.CommittedAt.UTC().Format(time.RFC3339)), nil
		}
		_, err = iface.PutJSON(ctx, s.host.Records, iface.KindRevision, latestKey(code.Workspace), code, pre)
		if err == nil {
			return true, cur.Revision, "", nil
		}
		if !errors.Is(err, iface.ErrConflict) && !errors.Is(err, iface.ErrExists) {
			return false, "", "", err
		}
	}
	return false, "", "", apierr.New(apierr.CheckRateLimit, "Busy", "The workspace's recorded commit is being updated. Try again in a moment.")
}

// saveRunCode keeps the commit a new drift run ran on, for its result, and logs
// it as an audit line beside the run's audit record.
func (s *Server) saveRunCode(ctx context.Context, c authz.Caller, run model.Run, code *runCode) {
	if code == nil {
		return
	}
	_, err := iface.PutJSON(ctx, s.host.Records, iface.KindRevision, runCodeKey(run.ID), code, iface.Precondition{MustNotExist: true})
	if err != nil && !errors.Is(err, iface.ErrConflict) && !errors.Is(err, iface.ErrExists) {
		s.log.ErrorContext(ctx, "drift run's commit not stored; its result won't name it", "run_id", run.ID, "error", err)
	}
	s.log.InfoContext(ctx, "drift code", "audit", true,
		"principal", c.Principal, "run_id", run.ID, "workspace", run.Workspace, "operation", string(run.Operation),
		"revision", code.Revision, "bundle_digest", code.BundleDigest, "uploaded_by", code.UploadedBy,
		"uploaded_at", code.UploadedAt, "selected", code.Selected, "latest", code.Latest)
}

// runCodeOf returns the commit a drift run ran on. A run with no record (not a
// drift check, or refused before it started) has none.
func (s *Server) runCodeOf(ctx context.Context, run model.Run) *runCode {
	if !isDriftOp(run.Operation) {
		return nil
	}
	var rc runCode
	if _, err := iface.GetJSON(ctx, s.host.Records, iface.KindRevision, runCodeKey(run.ID), &rc); err != nil {
		if !errors.Is(err, iface.ErrNotFound) {
			s.log.ErrorContext(ctx, "reading a drift run's commit", "run_id", run.ID, "error", err)
		}
		return nil
	}
	return &rc
}

// driftCodeOf returns the commit a drift run ran on, for its result.
func (s *Server) driftCodeOf(ctx context.Context, run model.Run) *gen.DriftCode {
	if rc := s.runCodeOf(ctx, run); rc != nil {
		return rc.api()
	}
	return nil
}

// auditFields are the commit and uploader an audit record of the run names.
func (rc *runCode) auditFields() (revision, uploadedBy string) {
	if rc == nil {
		return "", ""
	}
	return rc.Revision, rc.UploadedBy
}

func (rc runCode) api() *gen.DriftCode {
	sel := gen.DriftCodeSelected(rc.Selected)
	out := &gen.DriftCode{
		Revision: ptr(rc.Revision), UploadedBy: ptr(rc.UploadedBy), UploadedAt: ptr(rc.UploadedAt),
		CommittedAt: rc.CommittedAt, Selected: &sel, Latest: ptr(rc.Latest),
	}
	// Commits recorded before local remotes were refused may still hold one.
	if r := bundle.PublicRemote(rc.Remote); r != "" {
		out.Remote = ptr(r)
	}
	if rc.Note != "" {
		out.Note = ptr(rc.Note)
	}
	return out
}

// unitsWorkspace is the workspace whose recorded commits a unit listing uses:
// the one named, or the caller's only workspace with drift. The caller must be
// allowed to check drift there.
func unitsWorkspace(c authz.Caller, workspace string) (string, error) {
	if workspace == "" {
		var ws []string
		for _, a := range c.Assignments {
			if slices.Contains(a.Operations, model.OpDrift) {
				ws = append(ws, a.Workspace)
			}
		}
		if len(ws) != 1 {
			return "", invalid("Name the workspace whose recorded commit to list: commits are recorded per workspace.")
		}
		workspace = ws[0]
	}
	if !workspaceName.MatchString(workspace) {
		return "", invalid(fmt.Sprintf("Workspace %.60q is not a valid workspace name.", workspace))
	}
	if _, p := c.Authorize(workspace, model.RunDriftFull); p != nil {
		return "", p
	}
	return workspace, nil
}

// recordedUnits lists the workspace's units in its recorded commit (by
// revision, or the latest), for a caller allowed to check drift there.
func (s *Server) recordedUnits(ctx context.Context, c authz.Caller, workspace, revision string) ([]string, error) {
	ws, err := unitsWorkspace(c, workspace)
	if err != nil {
		return nil, err
	}
	code, err := s.recordedCode(ctx, ws, revision)
	if err != nil {
		return nil, err
	}
	if len(code.Units) == 0 {
		// No upload named a unit for the workspace: whose the commit's units
		// are is not known here, so none is listed.
		return []string{}, nil
	}
	// Bounded as listing.go describes.
	leave, err := s.listings.enter(c.Principal)
	if err != nil {
		return nil, err
	}
	defer leave()
	// As recordedBundleChecked, with the bundle limits checked before its
	// content is looked at.
	b, err := s.loadBundle(ctx, code.UploadedBy, code.BundleDigest)
	if err == nil {
		if err := s.listable(b); err != nil {
			return nil, err
		}
		err = s.bundleComplete(ctx, code.UploadedBy, b)
	}
	var p *apierr.Problem
	if errors.As(err, &p) {
		return nil, recordedContentGone(code)
	}
	if err != nil {
		return nil, err
	}
	found, err := s.unitsIn(ctx, b, recordedContentGone(code))
	if err != nil {
		return nil, err
	}
	// Only units that are in the commit and were named for this workspace.
	// Telling a unit's workspace means rendering it, which the API never does.
	return slices.DeleteFunc(found, func(u string) bool {
		_, named := slices.BinarySearch(code.Units, u)
		return !named
	}), nil
}

// recordedBundleChecked loads a recorded commit's bundle (the uploader's, whose
// content the uploader proved it holds) and checks, without reading it, that
// all its content is still stored.
func (s *Server) recordedBundleChecked(ctx context.Context, code driftCode) (model.Bundle, error) {
	b, err := s.loadBundle(ctx, code.UploadedBy, code.BundleDigest)
	if err == nil {
		err = s.bundleComplete(ctx, code.UploadedBy, b)
	}
	var p *apierr.Problem
	if errors.As(err, &p) {
		return b, recordedContentGone(code)
	}
	return b, err
}
