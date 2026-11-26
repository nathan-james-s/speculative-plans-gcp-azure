package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// withCode uploads sampleFiles as token, as one clean default-branch commit,
// and adds the bundle to a run request body: every drift check runs on a
// commit.
func (h *harness) withCode(token string, body map[string]any) map[string]any {
	h.t.Helper()
	body["bundle_digest"] = h.uploadFrom(token, sampleFiles, clean(commitA))
	return body
}

const (
	commitA = "0123abcd0123abcd0123abcd0123abcd0123abcd" // a whole SHA-1 commit ID
	commitB = "0123abce0123abce0123abce0123abce0123abce" // shares commitA's first 7 characters
	commitC = "fedcba98fedcba98fedcba98fedcba98fedcba98"
)

func clean(rev string) map[string]any {
	return map[string]any{"revision": rev, "dirty": false, "remote": "https://example.invalid/repo.git"}
}

// filesOf returns distinct bundle content for a commit, so each commit's bundle
// has its own digest.
func filesOf(rev string) map[string]string {
	return map[string]string{"main.tf": "terraform {}\n# " + rev + "\n", "env/dev/terragrunt.hcl": "include \"root\" {}\n"}
}

// upstream is a drift check of an uploaded commit, as `iac drift` sends it.
func upstream(op, digest string, committed *time.Time, ws ...string) map[string]any {
	if len(ws) == 0 {
		ws = []string{"payments"}
	}
	var targets []map[string]string
	for _, w := range ws {
		targets = append(targets, map[string]string{"unit": "env/dev", "workspace": w})
	}
	b := map[string]any{"operation": op, "bundle_digest": digest, "targets": targets}
	if committed != nil {
		b["commit_time"] = committed.Format(time.RFC3339)
	}
	return b
}

// recorded is a drift check of a recorded commit: by revision, or the latest.
func recorded(op, rev string) map[string]any {
	b := map[string]any{"operation": op, "targets": []map[string]string{{"unit": "env/dev", "workspace": "payments"}}}
	if rev != "" {
		b["revision"] = rev
	}
	return b
}

func at(h *harness, d time.Duration) *time.Time {
	t := h.clock.Now().Add(d).UTC().Truncate(time.Second)
	return &t
}

// latest returns the workspace's latest recorded commit, if any.
func (h *harness) latest(ws string) (driftCode, bool) {
	h.t.Helper()
	var c driftCode
	_, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindRevision, latestKey(ws), &c)
	if err != nil {
		return c, false
	}
	return c, true
}

// finish ends a queued run with a status chunk, so the next identical request
// starts a new run and the run has a result.
func (h *harness) finish(ws, id string) {
	h.t.Helper()
	h.writeChunk(ws, id, model.OutputChunk{Index: 0, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 0, nil)})
	h.json(http.MethodGet, "/v1/runs/"+id, admin, nil, http.StatusOK, nil)
}

type resultJS struct {
	DriftCode *struct {
		Revision   string     `json:"revision"`
		Remote     string     `json:"remote"`
		UploadedBy string     `json:"uploaded_by"`
		UploadedAt time.Time  `json:"uploaded_at"`
		Committed  *time.Time `json:"committed_at"`
		Selected   string     `json:"selected"`
		Latest     bool       `json:"latest"`
		Note       string     `json:"note"`
	} `json:"drift_code"`
}

func (h *harness) result(token, id string) resultJS {
	h.t.Helper()
	var r resultJS
	h.json(http.MethodGet, "/v1/runs/"+id+"/result", token, nil, http.StatusOK, &r)
	return r
}

// The owner's rule: a drift check uses the remote default branch's latest
// commit. A developer's upload of that commit is recorded for the workspace, so
// a service with drift in the workspace, which has no checkout and never
// uploaded anything, checks it with no upload; the result names the commit,
// who uploaded it, and when; the run is audited with the commit as its source.
func TestDriftUploadIsRecordedForTheWorkspace(t *testing.T) {
	h := newHarness(t)
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	committed := at(h, -time.Hour)
	run := h.startRun(dev, upstream("drift_refresh", digest, committed))
	if run.Status != model.StatusQueued {
		t.Fatalf("upload run %+v", run)
	}
	latest, ok := h.latest("payments")
	if !ok || latest.Revision != commitA || latest.BundleDigest != digest || latest.UploadedBy != dev ||
		!latest.UploadedAt.Equal(h.clock.Now()) || latest.CommittedAt == nil || !latest.CommittedAt.Equal(*committed) {
		t.Fatalf("latest %+v", latest)
	}
	h.finish("payments", run.ID)
	if dc := h.result(dev, run.ID).DriftCode; dc == nil || dc.Selected != "uploaded" || !dc.Latest || dc.UploadedBy != dev || dc.Revision != commitA {
		t.Errorf("uploader's result %+v", dc)
	}
	uploads := len(h.contentKeys())

	h.clock.Add(3 * time.Hour)
	for _, op := range []string{"drift_refresh", "drift_full"} {
		run := h.startRun(service, recorded(op, ""))
		st := h.storedRun(run.ID)
		if st.BundleDigest != digest || st.Requester.Principal != service || st.Operation != model.RunOperation(op) {
			t.Errorf("%s: stored run %+v", op, st)
		}
		var req model.RunRequest
		if err := json.Unmarshal(h.blob(model.RequestKey("payments", run.ID)), &req); err != nil {
			t.Fatal(err)
		}
		if !req.HasBundle || req.Operation != model.RunOperation(op) || !slices.Equal(req.Units, []string{"env/dev"}) {
			t.Errorf("%s: runner request %+v", op, req)
		}
		if len(h.blob(model.BundleKey("payments", run.ID))) == 0 {
			t.Errorf("%s: no bundle copy for the runner", op)
		}
		h.finish("payments", run.ID)
		dc := h.result(service, run.ID).DriftCode
		if dc == nil || dc.Revision != commitA || dc.UploadedBy != dev || !dc.UploadedAt.Equal(latest.UploadedAt) || dc.Selected != "latest" ||
			!dc.Latest || dc.Remote != "https://example.invalid/repo.git" || !strings.Contains(dc.Note, "uploaded 3h0m0s ago") || strings.Contains(dc.Note, "Stale") {
			t.Errorf("%s: drift_code %+v", op, dc)
		}
	}
	if n := len(h.contentKeys()); n != uploads {
		t.Errorf("content grew from %d to %d without an upload", uploads, n)
	}
	// Audited with the commit and its uploader (start, end, and first read), and
	// the uploader logged beside the record.
	actions := map[model.AuditAction]int{}
	for _, a := range h.auditRecords() {
		if a.Principal != service || a.Decision != decisionAllowed {
			continue
		}
		actions[a.Action]++
		if a.CodeRevision != commitA || a.CodeUploadedBy != dev || a.BundleDigest != digest {
			t.Errorf("audit %+v", a)
		}
		if a.Action != model.AuditResultRead && (a.Source.Revision != commitA || a.Source.Dirty) {
			t.Errorf("audit source %+v", a)
		}
	}
	if actions[model.AuditRunStart] != 2 || actions[model.AuditRunEnd] != 2 || actions[model.AuditResultRead] != 2 {
		t.Errorf("service's audit actions %v, want 2 starts, 2 ends, 2 reads", actions)
	}
	if logs := h.logs.String(); !strings.Contains(logs, `"msg":"drift code"`) || !strings.Contains(logs, `"uploaded_by":"`+dev+`"`) ||
		!strings.Contains(logs, `"msg":"drift commit recorded"`) {
		t.Errorf("no audit lines naming the uploader:\n%s", logs)
	}

	// A day later the record is called stale.
	h.clock.Add(25 * time.Hour)
	run = h.startRun(service, recorded("drift_refresh", ""))
	h.finish("payments", run.ID)
	if dc := h.result(service, run.ID).DriftCode; dc == nil || !strings.HasPrefix(dc.Note, "Stale") {
		t.Errorf("stale record: %+v", dc)
	}
}

// The latest record never moves backwards: only a later commit time replaces
// it, or the same commit uploaded again. An older commit, one with no commit
// time, and one dated in the future are recorded by ID, the check runs on the
// upload, and the result says why the latest didn't move.
func TestLatestRecordNeverMovesBackwards(t *testing.T) {
	h := newHarness(t)
	h.putAssignment(model.Assignment{Principal: service, CallerType: model.CallerService, Workspace: "payments", Operations: []model.Operation{model.OpDrift},
		Quota: &model.Quota{RunsPerHour: 100, MaxConcurrent: 50}})
	a := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	b := h.uploadFrom(dev, filesOf(commitB), clean(commitB))
	c := h.uploadFrom(dev, filesOf(commitC), clean(commitC))
	tA, tB := at(h, -2*time.Hour), at(h, -time.Hour)

	step := func(name, digest string, committed *time.Time, wantLatest string, wantMoved bool, wantNote string) {
		t.Helper()
		run := h.startRun(dev, upstream("drift_full", digest, committed))
		if st := h.storedRun(run.ID); st.BundleDigest != digest {
			t.Errorf("%s: the check ran on %s, not the upload %s", name, st.BundleDigest, digest)
		}
		h.finish("payments", run.ID)
		if l, _ := h.latest("payments"); l.Revision != wantLatest {
			t.Errorf("%s: latest %s, want %s", name, l.Revision, wantLatest)
		}
		dc := h.result(dev, run.ID).DriftCode
		if dc == nil || dc.Latest != wantMoved || dc.Selected != "uploaded" || !strings.Contains(dc.Note, wantNote) {
			t.Errorf("%s: drift_code %+v", name, dc)
		}
	}
	step("first", a, tA, commitA, true, "")
	step("newer", b, tB, commitB, true, "")
	step("older", a, tA, commitB, false, "stays "+commitB)
	step("same time", c, tB, commitB, false, "stays "+commitB)
	step("no time", c, nil, commitB, false, "no commit time")
	step("future", c, at(h, time.Hour), commitB, false, "in the future")
	// The same commit again (re-uploaded, other content): replaces the record.
	b2 := h.uploadFrom(service, map[string]string{"main.tf": "terraform {}\n# again\n"}, clean(commitB))
	run := h.startRun(service, upstream("drift_refresh", b2, tB))
	h.finish("payments", run.ID)
	if l, _ := h.latest("payments"); l.BundleDigest != b2 || l.UploadedBy != service {
		t.Errorf("re-upload: latest %+v", l)
	}
	// Every upload was recorded by ID, whichever is the latest.
	for rev, digest := range map[string]string{commitA: a, commitC: c} {
		run := h.startRun(service, recorded("drift_full", rev))
		if st := h.storedRun(run.ID); st.BundleDigest != digest {
			t.Errorf("%s: digest %s, want %s", rev, st.BundleDigest, digest)
		}
		h.finish("payments", run.ID)
		if dc := h.result(service, run.ID).DriftCode; dc == nil || dc.Selected != "revision" || dc.Latest || !strings.Contains(dc.Note, commitB) {
			t.Errorf("%s: drift_code %+v", rev, dc)
		}
	}
}

// Concurrent uploads can't move the record backwards: whatever order they land
// in, the latest is the one with the latest commit time.
func TestLatestRecordUnderConcurrentUploads(t *testing.T) {
	h := newHarness(t)
	const n = 8
	digests := make([]string, n)
	revs := make([]string, n)
	for i := range n {
		revs[i] = fmt.Sprintf("%040x", i+1)
		digests[i] = h.uploadFrom(dev, filesOf(revs[i]), clean(revs[i]))
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			h.startRun(dev, upstream("drift_refresh", digests[i], at(h, time.Duration(i-n)*time.Minute)))
		})
	}
	wg.Wait()
	if l, _ := h.latest("payments"); l.Revision != revs[n-1] {
		t.Errorf("latest %s, want %s", l.Revision, revs[n-1])
	}
}

// Uncommitted or unpushed work never reaches a drift check: a dirty bundle, a
// bundle with no or a partial commit ID, or no source at all is refused before
// anything is recorded or dispatched.
func TestDriftRefusesWorkingTrees(t *testing.T) {
	h := newHarness(t)
	for name, src := range map[string]map[string]any{
		"dirty":       {"revision": commitA, "dirty": true},
		"short":       {"revision": "0123abc", "dirty": false},
		"branch name": {"revision": "main", "dirty": false},
		"no source":   nil,
	} {
		digest := h.uploadFrom(dev, map[string]string{"x.tf": name + "\n"}, src)
		for _, op := range []string{"drift_refresh", "drift_full"} {
			p := h.problem(http.MethodPost, "/v1/runs", dev, upstream(op, digest, at(h, 0)))
			if p.Check != apierr.CheckBundleValidation || !strings.Contains(p.Detail, "never on uncommitted or unpushed work") {
				t.Errorf("%s %s: %+v", name, op, p)
			}
		}
	}
	if n := len(h.disp.Seen()); n != 0 {
		t.Errorf("%d dispatches", n)
	}
	if _, ok := h.latest("payments"); ok {
		t.Error("a working tree was recorded")
	}
	// Plan still plans working trees.
	dirty := h.upload(dev, sampleFiles)
	h.startRun(dev, planBody(dirty, "payments"))
	// The same files announced again from a clean commit (iac drift after iac
	// plan of a tree whose infrastructure files match the commit) are that
	// commit; announced dirty again, they are not.
	if again := h.uploadFrom(dev, sampleFiles, clean(commitA)); again != dirty {
		t.Fatalf("digest %s, want %s", again, dirty)
	}
	h.startRun(dev, upstream("drift_refresh", dirty, at(h, 0)))
	h.upload(dev, sampleFiles)
	if p := h.problem(http.MethodPost, "/v1/runs", dev, upstream("drift_full", dirty, at(h, 0))); p.Check != apierr.CheckBundleValidation {
		t.Errorf("re-announced dirty: %+v", p)
	}
}

// Spec US7 scenario 3: with nothing recorded, or an unknown or ambiguous
// revision, the caller is told to upload first; nothing is dispatched and the
// refusal is recorded and audited. A commit recorded for another workspace is
// not this workspace's.
func TestDriftOfUnrecordedCommitSaysUploadFirst(t *testing.T) {
	h := newHarness(t)
	for _, rev := range []string{"", commitA, "0123abc"} {
		p := h.problem(http.MethodPost, "/v1/runs", dev, recorded("drift_full", rev))
		if p.Check != apierr.CheckNotFound || p.Status != http.StatusNotFound || !strings.Contains(p.Detail, "Upload it first") || !strings.Contains(p.Detail, "iac drift") {
			t.Errorf("%q: %+v", rev, p)
		}
	}
	// Recorded in search (by a service with drift there), not in payments.
	h.putAssignment(model.Assignment{Principal: service, CallerType: model.CallerService, Workspace: "search", Operations: []model.Operation{model.OpDrift},
		Quota: &model.Quota{RunsPerHour: 10, MaxConcurrent: 5}})
	digest := h.uploadFrom(service, filesOf(commitC), clean(commitC))
	h.startRun(service, upstream("drift_refresh", digest, at(h, 0), "search"))
	if p := h.problem(http.MethodPost, "/v1/runs", dev, recorded("drift_full", commitC)); p.Check != apierr.CheckNotFound {
		t.Errorf("another workspace's commit: %+v", p)
	}
	if n := len(h.disp.Seen()); n != 1 {
		t.Errorf("%d dispatches, want 1", n)
	}
	rejected := 0
	for _, r := range h.allRuns() {
		if r.Workspace == "payments" {
			if r.Status != model.StatusRejected || r.Denial == nil || r.Denial.Check != string(apierr.CheckNotFound) {
				t.Errorf("run %+v", r)
			}
			rejected++
		}
	}
	if rejected != 4 {
		t.Errorf("%d rejected runs recorded, want 4", rejected)
	}

	// Two recorded commits sharing an abbreviation: ambiguous; whole IDs work.
	a := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	b := h.uploadFrom(dev, filesOf(commitB), clean(commitB))
	h.startRun(dev, upstream("drift_full", a, at(h, -time.Hour)))
	h.startRun(dev, upstream("drift_full", b, at(h, 0)))
	if p := h.problem(http.MethodPost, "/v1/runs", dev, recorded("drift_full", "0123abc")); p.Check != apierr.CheckBundleValidation || !strings.Contains(p.Detail, "2 commits") {
		t.Errorf("ambiguous: %+v", p)
	}
	for rev, digest := range map[string]string{commitA: a, commitB[:8]: b} {
		body := recorded("drift_refresh", rev)
		body["scope"] = rev
		run := h.startRun(dev, body)
		if st := h.storedRun(run.ID); st.BundleDigest != digest {
			t.Errorf("%s: digest %s, want %s", rev, st.BundleDigest, digest)
		}
	}
	// A recorded drift check runs in one workspace.
	two := recorded("drift_full", "")
	two["targets"] = []map[string]string{{"unit": "a", "workspace": "payments"}, {"unit": "a", "workspace": "search"}}
	if p := h.problem(http.MethodPost, "/v1/runs", dev, two); p.Check != apierr.CheckBundleValidation || !strings.Contains(p.Detail, "one workspace") {
		t.Errorf("two workspaces: %+v", p)
	}
}

// Only a caller with the drift operation in a workspace may record its commits
// or use them, and it is refused before anything about them is read: the same
// answer whether or not a commit is recorded. That holds for runs, for the unit
// listing, and for the remote tools.
func TestRecordedCommitsNeedDriftInTheWorkspace(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.FindUnits = sampleUnits })
	// agent may only plan in payments; dev may only plan in search.
	agentDigest := h.uploadFrom(agent, filesOf(commitC), clean(commitC))
	if p := h.problem(http.MethodPost, "/v1/runs", agent, upstream("drift_refresh", agentDigest, at(h, 0))); p.Check != apierr.CheckAuthorization {
		t.Errorf("agent upload: %+v", p)
	}
	devDigest := h.uploadFrom(dev, filesOf(commitC), clean(commitC))
	if p := h.problem(http.MethodPost, "/v1/runs", dev, upstream("drift_refresh", devDigest, at(h, 0), "search")); p.Check != apierr.CheckAuthorization {
		t.Errorf("dev upload to search: %+v", p)
	}
	if _, ok := h.latest("payments"); ok {
		t.Fatal("a caller without drift recorded a commit")
	}
	if _, ok := h.latest("search"); ok {
		t.Fatal("a caller without drift recorded a commit")
	}

	refusals := func(stage string) {
		t.Helper()
		for _, tc := range []struct {
			token, ws string
			want      apierr.Check
		}{
			{agent, "payments", apierr.CheckAuthorization},
			{stranger, "payments", apierr.CheckAuthorization},
			{dev, "search", apierr.CheckAuthorization},
		} {
			for _, rev := range []string{"", commitA} {
				body := recorded("drift_full", rev)
				body["targets"] = []map[string]string{{"unit": "env/dev", "workspace": tc.ws}}
				if p := h.problem(http.MethodPost, "/v1/runs", tc.token, body); p.Check != tc.want {
					t.Errorf("%s: %s run in %s by %q: %+v", stage, tc.token, tc.ws, rev, p)
				}
				q := "/v1/units?workspace=" + tc.ws
				if rev != "" {
					q += "&revision=" + rev
				}
				if p := h.problem(http.MethodGet, q, tc.token, nil); p.Check != tc.want {
					t.Errorf("%s: %s units in %s by %q: %+v", stage, tc.token, tc.ws, rev, p)
				}
			}
		}
		agentCS := h.mustMCP(agent)
		for _, args := range []map[string]any{{"scope": "env", "workspace": "payments"}, {"revision": commitA, "scope": "env", "workspace": "payments"}} {
			if p := toolProblemOf(t, call(t, agentCS, mcp.ToolStartFullDrift, args)); p.Check != apierr.CheckOperationNotAllowed && p.Check != apierr.CheckAuthorization {
				t.Errorf("%s: agent start_full_drift %v: %+v", stage, args, p)
			}
		}
		if p := toolProblemOf(t, call(t, agentCS, mcp.ToolListUnits, map[string]any{"workspace": "payments"})); p.Check != apierr.CheckAuthorization {
			t.Errorf("%s: agent list_units: %+v", stage, p)
		}
	}
	refusals("nothing recorded")
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.startRun(dev, upstream("drift_refresh", digest, at(h, 0)))
	refusals("commit recorded")
	// Only the allowed run was dispatched.
	if n := len(h.disp.Seen()); n != 1 {
		t.Errorf("%d dispatches, want 1", n)
	}
}

// shaVerifier is the development verifier with a GitHub token's sha claim:
// "<principal>|sha=<value>" is the principal with that claim value, which goes
// through auth's own rule for the claim (a whole lowercase commit ID or nothing).
// Such a token is a push to main (ref and event_name claims).
type shaVerifier struct{}

func (shaVerifier) Verify(ctx context.Context, raw string) (auth.Identity, error) {
	principal, sha, _ := strings.Cut(raw, "|sha=")
	id, err := devVerifier{}.Verify(ctx, principal)
	if err == nil && id.Kind == model.IssuerGitHub && fullRevision.MatchString(sha) {
		id.Commit, id.Ref, id.Event = sha, "refs/heads/main", "push"
	}
	return id, err
}

func withSHA(token, sha string) string { return token + "|sha=" + sha }

// GitHub Actions callers (spec FR-038): an upload of the commit the token was
// issued for (its verified sha claim) is recorded for the workspace; an upload
// of any other commit is refused (403) and records nothing; a token with no
// usable sha claim checks drift on its upload, which is not recorded.
func TestGitHubCallerRecordsOnlyItsTokensCommit(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.Verifier = shaVerifier{} })
	h.putAssignment(model.Assignment{Principal: agent, CallerType: model.CallerCloudAgent, Workspace: "payments", Operations: []model.Operation{model.OpPlan, model.OpDrift}})
	digest := h.uploadFrom(agent, filesOf(commitA), clean(commitA))

	// Absent (or unusable) claim: the check runs, nothing is recorded.
	for i, token := range []string{agent, withSHA(agent, strings.ToUpper(commitA)), withSHA(agent, commitA[:12])} {
		run := h.startRun(token, upstream("drift_refresh", digest, at(h, time.Duration(i)*time.Second)))
		h.finish("payments", run.ID)
		if _, ok := h.latest("payments"); ok {
			t.Fatalf("%s: recorded an unverified GitHub commit", token)
		}
		if _, ok := h.recordedCommit("payments", commitA); ok {
			t.Fatalf("%s: recorded an unverified GitHub commit by ID", token)
		}
		if dc := h.result(token, run.ID).DriftCode; dc == nil || dc.Latest || dc.Revision != commitA || !strings.Contains(dc.Note, "no commit ID") {
			t.Errorf("%s: unverified: %+v", token, dc)
		}
	}

	// Mismatch: refused, audited, nothing recorded or dispatched.
	dispatched := len(h.disp.Seen())
	if p := h.problem(http.MethodPost, "/v1/runs", withSHA(agent, commitB), upstream("drift_full", digest, at(h, 0))); p.Status != http.StatusForbidden ||
		p.Check != apierr.CheckAuthorization || !strings.Contains(p.Detail, commitB) {
		t.Errorf("mismatched commit: %+v", p)
	}
	if _, ok := h.latest("payments"); ok {
		t.Error("recorded a mismatched GitHub commit")
	}
	if _, ok := h.recordedCommit("payments", commitA); ok {
		t.Error("recorded a mismatched GitHub commit by ID")
	}
	if n := len(h.disp.Seen()); n != dispatched {
		t.Errorf("a refused upload was dispatched (%d, want %d)", n, dispatched)
	}
	if recs := h.auditRecords(); len(recs) == 0 || recs[len(recs)-1].Decision != string(apierr.CheckAuthorization) || recs[len(recs)-1].Principal != agent {
		t.Errorf("mismatch not audited: %+v", recs[len(recs)-1])
	}

	// Match: recorded, and the latest.
	run := h.startRun(withSHA(agent, commitA), upstream("drift_full", digest, at(h, 0)))
	if l, ok := h.latest("payments"); !ok || l.Revision != commitA || l.UploadedBy != agent {
		t.Errorf("verified: latest %+v", l)
	}
	if c, ok := h.recordedCommit("payments", commitA); !ok || c.UploadedBy != agent {
		t.Errorf("verified: by ID %+v", c)
	}
	h.finish("payments", run.ID)
	if dc := h.result(agent, run.ID).DriftCode; dc == nil || !dc.Latest || dc.Selected != "uploaded" {
		t.Errorf("verified result: %+v", dc)
	}
	// Developers are not GitHub callers: their commit is not compared.
	devDigest := h.uploadFrom(dev, filesOf(commitC), clean(commitC))
	h.startRun(dev, upstream("drift_full", devDigest, at(h, time.Minute)))
	if l, _ := h.latest("payments"); l.Revision != commitC {
		t.Errorf("developer upload: latest %+v", l)
	}
}

// recordedCommit returns a workspace's record of one commit, if any.
func (h *harness) recordedCommit(ws, rev string) (driftCode, bool) {
	h.t.Helper()
	var c driftCode
	_, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindRevision, commitKey(ws, rev), &c)
	return c, err == nil
}

// A recorded commit whose content is gone (expired by retention) says so and
// tells the caller to upload again; nothing is dispatched.
func TestRecordedCommitWithExpiredContent(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.FindUnits = sampleUnits })
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.startRun(dev, upstream("drift_refresh", digest, at(h, 0)))
	// The record now names a bundle whose content the uploader no longer holds
	// (the memory host can't expire content, so the record is pointed at an
	// announced bundle whose content was never sent).
	var ann struct {
		BundleDigest string `json:"bundle_digest"`
	}
	h.json(http.MethodPost, "/v1/bundles", dev, map[string]any{
		"files":  []map[string]any{{"path": "c.tf", "size": 3, "digest": strings.Repeat("c", 64)}},
		"source": clean(commitA),
	}, http.StatusOK, &ann)
	code, _ := h.latest("payments")
	code.BundleDigest = ann.BundleDigest
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindRevision, latestKey("payments"), code, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	if p := h.problem(http.MethodPost, "/v1/runs", service, recorded("drift_full", "")); p.Check != apierr.CheckNotFound || !strings.Contains(p.Detail, "no longer stored") {
		t.Errorf("run: %+v", p)
	}
	if p := h.problem(http.MethodGet, "/v1/units?workspace=payments", service, nil); p.Check != apierr.CheckNotFound || !strings.Contains(p.Detail, "no longer stored") {
		t.Errorf("units: %+v", p)
	}
	if n := len(h.disp.Seen()); n != 1 {
		t.Errorf("%d dispatches, want 1", n)
	}
}

// The remote tools with recorded commits (spec US9 scenario 5): list_units
// lists the latest or a named commit's units, and start_full_drift starts a
// real drift_full run of every unit under scope with the latest (or named)
// commit, returning who uploaded it; an identical call attaches to the run.
func TestRemoteToolsUseRecordedCommits(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.FindUnits = sampleUnits })
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	up := upstream("drift_refresh", digest, at(h, 0))
	up["commit_units"] = []map[string]string{{"unit": ".", "workspace": "payments"}}
	h.finish("payments", h.startRun(dev, up).ID)
	cs := h.mustMCP(service)

	for _, args := range []map[string]any{{"workspace": "payments"}, {"revision": commitA[:10]}, {"revision": commitA, "workspace": "payments"}} {
		var units mcp.UnitsOutput
		structured(t, call(t, cs, mcp.ToolListUnits, args), &units)
		if units.DataNotice != mcp.DataNotice || !slices.Equal(units.Units, []string{".", "env/dev"}) {
			t.Errorf("list_units %v: %+v", args, units)
		}
	}
	var rest struct {
		Units []string `json:"units"`
	}
	h.json(http.MethodGet, "/v1/units?workspace=payments&revision="+commitA[:8], service, nil, http.StatusOK, &rest)
	if !slices.Equal(rest.Units, []string{".", "env/dev"}) {
		t.Errorf("GET /v1/units: %+v", rest)
	}
	for _, q := range []string{"", "?bundle_digest=" + digest + "&workspace=payments"} {
		if p := h.problem(http.MethodGet, "/v1/units"+q, service, nil); p.Check != apierr.CheckBundleValidation {
			t.Errorf("units %q: %+v", q, p)
		}
	}

	args := map[string]any{"scope": "env", "workspace": "payments"}
	var st mcp.StartFullDriftOutput
	structured(t, call(t, cs, mcp.ToolStartFullDrift, args), &st)
	if st.DataNotice != mcp.DataNotice || st.Run.Id == nil || st.Run.Operation == nil || *st.Run.Operation != string(model.RunDriftFull) ||
		st.DriftCode == nil || deref(st.DriftCode.Revision) != commitA || deref(st.DriftCode.UploadedBy) != dev || st.DriftCode.Selected == nil ||
		*st.DriftCode.Selected != "latest" {
		t.Fatalf("start_full_drift: %+v", st)
	}
	id := *st.Run.Id
	run := h.storedRun(id)
	if run.BundleDigest != digest || !run.All || run.Scope != "env" || len(run.Units) != 0 || run.Requester.CallerType != model.CallerService {
		t.Errorf("stored run %+v", run)
	}
	structured(t, call(t, cs, mcp.ToolStartFullDrift, args), &st)
	if *st.Run.Id != id {
		t.Errorf("an identical call started run %s, not %s", *st.Run.Id, id)
	}
	// The run belongs to its requester: the uploader can't read it.
	if p := h.problem(http.MethodGet, "/v1/runs/"+id, dev, nil); p.Check != apierr.CheckNotFound {
		t.Errorf("another caller read the run: %+v", p)
	}
	// get_result carries the commit too.
	h.finish("payments", id)
	var res mcp.ResultOutput
	structured(t, call(t, cs, mcp.ToolGetResult, map[string]any{"run_id": id}), &res)
	if res.Result.DriftCode == nil || deref(res.Result.DriftCode.UploadedBy) != dev {
		t.Errorf("get_result: %+v", res.Result.DriftCode)
	}
	// A commit nobody recorded: a tool error with the data notice.
	r := call(t, cs, mcp.ToolStartFullDrift, map[string]any{"revision": commitC, "scope": "env", "workspace": "payments"})
	if p := toolProblemOf(t, r); p.Check != apierr.CheckNotFound {
		t.Errorf("unknown commit: %+v", p)
	}
	var withNotice struct {
		DataNotice string `json:"data_notice"`
	}
	raw, _ := json.Marshal(r.StructuredContent)
	if err := json.Unmarshal(raw, &withNotice); err != nil || withNotice.DataNotice != mcp.DataNotice {
		t.Errorf("tool error without data_notice: %+v", r.StructuredContent)
	}
}

// sampleUnits stands in for unit discovery over sampleFiles.
func sampleUnits(string, string, bool) ([]locate.Unit, error) {
	return []locate.Unit{{Dir: "env/dev", Terragrunt: true}, {Dir: "."}}, nil
}

// contentKeys lists the deduplicated uploaded content.
func (h *harness) contentKeys() []string {
	h.t.Helper()
	keys, err := h.host.Blobs.List(context.Background(), "content/", "")
	if err != nil {
		h.t.Fatal(err)
	}
	return keys
}

// commitUnits is a request's commit_units.
func commitUnits(pairs ...string) []map[string]string {
	var out []map[string]string
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]string{"unit": pairs[i], "workspace": pairs[i+1]})
	}
	return out
}

// A recorded commit's unit listing returns only the units an upload named for
// the workspace asked for: another workspace's unit names in the same commit
// stay hidden from a caller with drift in one workspace only, whatever a
// request claims. Units that are not in the commit, and units named for a
// workspace the request doesn't run in, are never listed.
func TestRecordedUnitListingIsPerWorkspace(t *testing.T) {
	tree := func(string, string, bool) ([]locate.Unit, error) {
		return []locate.Unit{{Dir: "live/pay/api"}, {Dir: "live/pay/db"}, {Dir: "live/search/index"}, {Dir: "live/unclaimed"}}, nil
	}
	h := newHarness(t, func(_ *config.API, o *Options) { o.FindUnits = tree })
	const searcher = "entra:searcher"
	h.putAssignment(model.Assignment{Principal: searcher, CallerType: model.CallerDeveloper, Workspace: "search", Operations: []model.Operation{model.OpDrift}})
	list := func(token, query string) []string {
		t.Helper()
		var out struct {
			Units []string `json:"units"`
		}
		h.json(http.MethodGet, "/v1/units?"+query, token, nil, http.StatusOK, &out)
		if out.Units == nil {
			t.Errorf("%s %s: units is null, want a list", token, query)
		}
		return out.Units
	}
	drift := func(token, ws, unit string, digest string, cu []map[string]string) {
		t.Helper()
		body := map[string]any{"operation": "drift_refresh", "bundle_digest": digest, "commit_time": at(h, 0).Format(time.RFC3339),
			"targets": []map[string]string{{"unit": unit, "workspace": ws}}}
		if cu != nil {
			body["commit_units"] = cu
		}
		h.finish(ws, h.startRun(token, body).ID)
	}

	// dev checks one unit and names the commit's units, including one of
	// search's (ignored: the request doesn't run there) and one not in the commit.
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	drift(dev, "payments", "live/pay/api", digest, commitUnits("live/pay/db", "payments", "live/search/index", "search", "live/ghost", "payments"))
	if got := list(service, "workspace=payments"); !slices.Equal(got, []string{"live/pay/api", "live/pay/db"}) {
		t.Errorf("payments: %v", got)
	}
	if _, ok := h.latest("search"); ok {
		t.Error("commit_units recorded a commit for a workspace the request doesn't run in")
	}

	// searcher uploads the same commit for search and claims payments' units
	// for search too: it lists what it named, which it holds already, and
	// nothing it didn't name. payments' listing is unchanged.
	sd := h.uploadFrom(searcher, filesOf(commitA), clean(commitA))
	drift(searcher, "search", "live/search/index", sd, nil)
	if got := list(searcher, "workspace=search&revision="+commitA); !slices.Equal(got, []string{"live/search/index"}) {
		t.Errorf("search: %v", got)
	}
	if got := list(service, "workspace=payments&revision="+commitA); !slices.Equal(got, []string{"live/pay/api", "live/pay/db"}) {
		t.Errorf("payments after search's upload: %v", got)
	}
	if p := h.problem(http.MethodGet, "/v1/units?workspace=payments", searcher, nil); p.Check != apierr.CheckAuthorization {
		t.Errorf("searcher listed payments: %+v", p)
	}
	var units mcp.UnitsOutput
	structured(t, call(t, h.mustMCP(searcher), mcp.ToolListUnits, map[string]any{"workspace": "search"}), &units)
	if !slices.Equal(units.Units, []string{"live/search/index"}) {
		t.Errorf("list_units for search: %v", units.Units)
	}

	// A later upload of the same commit adds its units; none is lost.
	drift(dev, "payments", "live/pay/db", digest, nil)
	if got := list(service, "workspace=payments"); !slices.Equal(got, []string{"live/pay/api", "live/pay/db"}) {
		t.Errorf("payments after a second upload: %v", got)
	}
	// A newer commit starts with its own units only.
	h.clock.Add(time.Minute)
	d2 := h.uploadFrom(dev, filesOf(commitC), clean(commitC))
	drift(dev, "payments", "live/pay/db", d2, nil)
	if got := list(service, "workspace=payments"); !slices.Equal(got, []string{"live/pay/db"}) {
		t.Errorf("payments' newer commit: %v", got)
	}
	// The run's own record doesn't carry the list.
	runRecs, err := h.host.Records.Query(context.Background(), iface.KindRevision, "run~")
	if err != nil || len(runRecs) == 0 {
		t.Fatalf("run records: %d, %v", len(runRecs), err)
	}
	for _, r := range runRecs {
		if strings.Contains(string(r.Data), `"units"`) {
			t.Errorf("run record %s carries the unit list", r.Key)
		}
	}
}

// A commit recorded with no unit named for the workspace lists none, rather
// than every unit of the commit.
func TestRecordedUnitListingWithNoNamedUnits(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.FindUnits = sampleUnits })
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.startRun(dev, map[string]any{"operation": "drift_full", "bundle_digest": digest, "all": true, "commit_time": at(h, 0).Format(time.RFC3339)})
	var out struct {
		Units []string `json:"units"`
	}
	h.json(http.MethodGet, "/v1/units?workspace=payments", service, nil, http.StatusOK, &out)
	if out.Units == nil || len(out.Units) != 0 {
		t.Errorf("units %v, want an empty list", out.Units)
	}
}

// commit_units is refused where it means nothing, when malformed, and when
// there are too many; nothing is recorded or dispatched.
func TestCommitUnitsAreValidated(t *testing.T) {
	h := newHarness(t)
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	many := make([]map[string]string, maxCommitUnits+1)
	for i := range many {
		many[i] = map[string]string{"unit": fmt.Sprintf("u/%d", i), "workspace": "payments"}
	}
	for name, body := range map[string]map[string]any{
		"on a plan":       {"operation": "plan", "bundle_digest": digest, "commit_units": commitUnits("a", "payments")},
		"with no bundle":  {"operation": "drift_full", "commit_units": commitUnits("a", "payments"), "targets": commitUnits("env/dev", "payments")},
		"a path outside":  {"operation": "drift_full", "bundle_digest": digest, "commit_units": commitUnits("../x", "payments"), "targets": commitUnits("env/dev", "payments")},
		"a bad workspace": {"operation": "drift_full", "bundle_digest": digest, "commit_units": commitUnits("a", "Not A Name"), "targets": commitUnits("env/dev", "payments")},
		"too many":        {"operation": "drift_full", "bundle_digest": digest, "commit_units": many, "targets": commitUnits("env/dev", "payments")},
	} {
		if p := h.problem(http.MethodPost, "/v1/runs", dev, body); p.Check != apierr.CheckBundleValidation {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if _, ok := h.latest("payments"); ok || len(h.disp.Seen()) != 0 {
		t.Error("a refused request recorded a commit or dispatched a run")
	}
}
