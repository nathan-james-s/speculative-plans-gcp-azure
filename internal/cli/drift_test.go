package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// commitAll commits every file in repo and returns the commit ID.
func commitAll(t *testing.T, repo string) string {
	t.Helper()
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "x")
	return gitOut(t, repo, "rev-parse", "HEAD")
}

func gitOut(t *testing.T, repo string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).Output() // #nosec G204 -- test helper
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// sent reports whether the fake API received a request whose "METHOD path"
// starts with prefix.
func sent(f *fakeAPI, prefix string) bool {
	for _, r := range f.requestLog() {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

// withOrigin commits repo's files, creates a bare remote "origin" whose
// default branch is main, pushes, and returns the remote's path and the
// pushed commit. The clone's origin/HEAD is not set, so the default branch is
// found by asking the remote.
func withOrigin(t *testing.T, repo string) (origin, head string) {
	t.Helper()
	head = commitAll(t, repo)
	origin = filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, filepath.Dir(origin), "init", "-q", "--bare", origin)
	gitRun(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	gitRun(t, repo, "remote", "add", "origin", origin)
	gitRun(t, repo, "push", "-q", "origin", "HEAD:refs/heads/main")
	return origin, head
}

// pushFrom commits files to origin's main from another clone, as a teammate
// would, and returns the new commit.
func pushFrom(t *testing.T, origin string, files map[string]string) string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	gitRun(t, filepath.Dir(clone), "clone", "-q", origin, clone)
	writeFiles(t, clone, files)
	head := commitAll(t, clone)
	gitRun(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
	return head
}

func commitTime(t *testing.T, repo, commit string) time.Time {
	t.Helper()
	ct, err := time.Parse(time.RFC3339, gitOut(t, repo, "show", "-s", "--format=%cI", commit))
	if err != nil {
		t.Fatal(err)
	}
	return ct
}

// uploadedFile returns the content the fake API received for a path.
func uploadedFile(t *testing.T, f *fakeAPI, path string) (string, bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, fl := range f.manifest.Files {
		if fl.Path == path {
			data, ok := f.uploaded[fl.Digest]
			return string(data), ok
		}
	}
	return "", false
}

// The owner's rule: a drift check uses the latest commit of the remote's
// default branch. Uncommitted edits, local commits not pushed, and files the
// developer hasn't fetched yet make no difference: what is uploaded is the
// fetched commit's tree, the request carries its commit time, the manifest
// names it as a clean commit, and the output says that local work is left out.
func TestDriftChecksTheRemoteDefaultBranch(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	origin, _ := withOrigin(t, repo)
	// A teammate pushes; this clone hasn't fetched it.
	pushed := pushFrom(t, origin, map[string]string{"live/app/main.tf": "resource \"null_resource\" \"pushed\" {}\n"})
	// Local work that must not reach the check: an unpushed commit, then an
	// uncommitted edit.
	writeFiles(t, repo, map[string]string{"live/app/extra.tf": "locals { unpushed = true }\n"})
	commitAll(t, repo)
	writeFiles(t, repo, map[string]string{"live/app/main.tf": "resource \"null_resource\" \"uncommitted\" {}\n"})

	for _, mode := range []struct {
		flag string
		op   model.RunOperation
	}{{"--refresh-only", model.RunDriftRefresh}, {"--full", model.RunDriftFull}} {
		f, srv := newFakeAPI(t)
		f.runs = []*fakeRun{planRun("run-1", "w", "live/app", model.ExitChanges)}
		ta := newTestApp(t, srv.URL)
		code := ta.run("drift", mode.flag, "--workspace", "w", filepath.Join(repo, "live", "app"))
		if code != ExitChanges {
			t.Fatalf("%s: exit %d\n%s", mode.flag, code, ta.err.String())
		}
		r := f.runReq
		if r == nil || string(r.Operation) != string(mode.op) || deref(r.BundleDigest) == "" || r.Revision != nil ||
			r.CommitTime == nil || !r.CommitTime.Equal(commitTime(t, repo, pushed)) || deref(r.Scope) != "live/app" {
			t.Fatalf("%s: run request %+v", mode.flag, r)
		}
		src := f.manifest.Source
		// origin is a path on this machine: it is never sent (bundle.PublicRemote).
		if src == nil || deref(src.Revision) != pushed || src.Dirty == nil || *src.Dirty || src.Remote != nil {
			t.Errorf("%s: announced source %+v, want clean %s and no remote (the local path %s stays here)", mode.flag, src, pushed, origin)
		}
		if main, ok := uploadedFile(t, f, "live/app/main.tf"); !ok || !strings.Contains(main, "pushed") {
			t.Errorf("%s: uploaded main.tf %q, want the pushed commit's", mode.flag, main)
		}
		if _, ok := uploadedFile(t, f, "live/app/extra.tf"); ok {
			t.Errorf("%s: the unpushed commit's file was uploaded", mode.flag)
		}
		stderr := ta.err.String()
		for _, want := range []string{"drift check of origin/main at commit " + pushed, "uncommitted and unpushed changes are never part of a drift check",
			"the working tree has uncommitted changes; it is not part of this check", "HEAD has 1 commit(s) not on origin/main", "are not in the bundle"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("%s: stderr lacks %q:\n%s", mode.flag, want, stderr)
			}
		}
		if got := gitOut(t, repo, "rev-parse", "refs/remotes/origin/main"); got != pushed {
			t.Errorf("origin/main is %s after the fetch, want %s", got, pushed)
		}
	}
}

// How the remote and its default branch are chosen: the remote's HEAD as
// cloned, git config, and the flags, in that order of precedence.
func TestDriftResolvesTheDefaultBranch(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	origin, _ := withOrigin(t, repo)
	gitRun(t, origin, "branch", "release", "main")
	pushFrom(t, origin, map[string]string{"live/app/x.tf": "locals { main = 1 }\n"}) // main moves on
	release := gitOut(t, origin, "rev-parse", "release")
	mainHead := gitOut(t, origin, "rev-parse", "main")
	gitRun(t, repo, "remote", "add", "upstream", origin)
	gitRun(t, repo, "fetch", "-q", "origin")

	check := func(name string, args []string, want string) {
		t.Helper()
		f, srv := newFakeAPI(t)
		f.runs = []*fakeRun{planRun("run-1", "w", "live/app", model.ExitNoChanges)}
		ta := newTestApp(t, srv.URL)
		if code := ta.run(append(append([]string{"drift"}, args...), "--workspace", "w", filepath.Join(repo, "live", "app"))...); code != ExitNoChanges {
			t.Fatalf("%s: exit %d\n%s", name, code, ta.err.String())
		}
		if src := f.manifest.Source; src == nil || deref(src.Revision) != want {
			t.Errorf("%s: checked %+v, want %s", name, src, want)
		}
	}
	check("remote's HEAD by ls-remote", nil, mainHead)
	gitRun(t, repo, "remote", "set-head", "origin", "release")
	check("origin/HEAD", nil, release)
	gitRun(t, repo, "config", gitConfigBranch, "main")
	check("git config branch", nil, mainHead)
	check("--branch", []string{"--branch", "release"}, release)
	gitRun(t, repo, "config", gitConfigRemote, "upstream")
	check("git config remote", []string{"--branch", "release"}, release)
	check("--remote", []string{"--remote", "origin"}, mainHead)
}

// Every way the default branch's commit can't be had fails before anything is
// sent, and says why.
func TestDriftFailsClearlyWithoutTheRemoteCommit(t *testing.T) {
	notGit := t.TempDir()
	writeFiles(t, notGit, map[string]string{"main.tf": "locals {}\n"})
	noRemote := makeRepo(t, sampleRepo)
	commitAll(t, noRemote)
	gone := makeRepo(t, sampleRepo)
	origin, _ := withOrigin(t, gone)
	gitRun(t, gone, "remote", "set-url", "origin", origin+"-moved")
	local := makeRepo(t, sampleRepo)
	withOrigin(t, local)
	writeFiles(t, local, map[string]string{"live/new/main.tf": "locals {}\n"})
	commitAll(t, local) // committed, never pushed
	noHead := makeRepo(t, sampleRepo)
	o2, _ := withOrigin(t, noHead)
	gitRun(t, o2, "symbolic-ref", "HEAD", "refs/heads/nothing")

	for _, tc := range []struct {
		name, dir string
		args      []string
		code      int
		want      string
	}{
		{"not a repository", notGit, nil, ExitUsage, "is not in a git repository"},
		{"no remote", filepath.Join(noRemote, "live", "app"), nil, ExitUsage, `no remote "origin"`},
		{"unknown remote flag", filepath.Join(noRemote, "live", "app"), []string{"--remote", "nope"}, ExitUsage, `no remote "nope"`},
		{"option as remote", filepath.Join(noRemote, "live", "app"), []string{"--remote", "--upload-pack=x"}, ExitUsage, "not a git remote name"},
		{"fetch fails", filepath.Join(gone, "live", "app"), []string{"--branch", "main"}, ExitError, "fetching the default branch main from remote origin failed"},
		{"not pushed", filepath.Join(local, "live", "new"), nil, ExitUsage, "live/new is not in commit"},
		{"no default branch", filepath.Join(noHead, "live", "app"), nil, ExitUsage, "could not tell which branch"},
		{"bad branch", filepath.Join(noHead, "live", "app"), []string{"--branch", "-x"}, ExitUsage, "is not a branch name"},
		{"missing branch", filepath.Join(noHead, "live", "app"), []string{"--branch", "nope"}, ExitError, "fetching the default branch nope"},
		{"revision and remote", filepath.Join(noHead, "live", "app"), []string{"--revision", "0123abc", "--remote", "origin"}, ExitUsage, "--revision checks a commit already recorded"},
	} {
		f, srv := newFakeAPI(t)
		ta := newTestApp(t, srv.URL)
		code := ta.run(append(append([]string{"drift"}, tc.args...), "--workspace", "w", tc.dir)...)
		if code != tc.code || !strings.Contains(ta.err.String(), tc.want) {
			t.Errorf("%s: exit %d, want %d with %q:\n%s", tc.name, code, tc.code, tc.want, ta.err.String())
		}
		if len(f.requestLog()) != 0 {
			t.Errorf("%s: sent %v", tc.name, f.requestLog())
		}
	}
}

// The commit's tree is bundled by the same rules as a working tree: an
// executable or a symbolic link committed to the branch is refused and named.
func TestDriftCommitIsBundledByTheSameRules(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	writeFiles(t, repo, map[string]string{"live/app/run.tf": "locals {}\n"})
	if err := os.Chmod(filepath.Join(repo, "live", "app", "run.tf"), 0o700); err != nil { // #nosec G302 -- the test commits an executable on purpose
		t.Fatal(err)
	}
	withOrigin(t, repo)
	if mode := gitOut(t, repo, "ls-tree", "HEAD", "live/app/run.tf"); !strings.HasPrefix(mode, "100755") {
		t.Fatalf("committed %s", mode)
	}
	f, srv := newFakeAPI(t)
	ta := newTestApp(t, srv.URL)
	if code := ta.run("drift", "--workspace", "w", filepath.Join(repo, "live", "app")); code != ExitUsage ||
		!strings.Contains(ta.err.String(), "live/app/run.tf: executable files are not accepted") {
		t.Errorf("exit %d\n%s", code, ta.err.String())
	}
	if len(f.requestLog()) != 0 {
		t.Errorf("sent %v", f.requestLog())
	}

	// A committed symbolic link is refused too, and never followed.
	repo = makeRepo(t, sampleRepo)
	if err := os.Symlink("../../../../etc/passwd", filepath.Join(repo, "live", "app", "link.tf")); err != nil {
		t.Fatal(err)
	}
	withOrigin(t, repo)
	f, srv = newFakeAPI(t)
	ta = newTestApp(t, srv.URL)
	if code := ta.run("drift", "--workspace", "w", filepath.Join(repo, "live", "app")); code != ExitUsage ||
		!strings.Contains(ta.err.String(), "live/app/link.tf: symbolic links are not accepted") {
		t.Errorf("symlink: exit %d\n%s", code, ta.err.String())
	}
	if len(f.requestLog()) != 0 {
		t.Errorf("symlink: sent %v", f.requestLog())
	}
}

// With --revision nothing is fetched or uploaded: the run names a commit
// recorded for the workspace, and units and workspaces come from the working
// tree.
func TestDriftWithRevisionUploadsNothing(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	for mode, op := range map[string]model.RunOperation{"--full": model.RunDriftFull, "--refresh-only": model.RunDriftRefresh} {
		f, srv := newFakeAPI(t)
		f.resolve = okResolve("team-a")
		f.runs = []*fakeRun{planRun("run-3", "team-a", "live/app", model.ExitChanges)}
		ta := newTestApp(t, srv.URL)
		ta.Locator = &fakeLocator{units: []locate.Unit{{Dir: "live/app"}}, refs: map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "s", Key: "live/app"}}}
		code := ta.run("drift", mode, "--revision", "0123abc", filepath.Join(repo, "live", "app"))
		if code != ExitChanges {
			t.Fatalf("%s: exit %d\n%s", mode, code, ta.err.String())
		}
		if sent(f, "POST /v1/bundles") || sent(f, "PUT /v1/bundles") {
			t.Errorf("%s: uploaded: %v", mode, f.requestLog())
		}
		r := f.runReq
		if r == nil || string(r.Operation) != string(op) || deref(r.Revision) != "0123abc" || r.BundleDigest != nil || r.CommitTime != nil ||
			r.Targets == nil || len(*r.Targets) != 1 || (*r.Targets)[0].Workspace != "team-a" {
			t.Fatalf("%s: run request %+v", mode, r)
		}
		if !strings.Contains(ta.err.String(), "nothing is fetched or uploaded") {
			t.Errorf("%s: stderr %s", mode, ta.err.String())
		}
	}
}

// The commit a drift check ran on, who uploaded it, and when are printed from
// the result, and are in --json.
func TestDriftPrintsTheCheckedCommit(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("team-a")
	run := planRun("run-6", "team-a", "live/app", model.ExitNoChanges)
	sel := gen.DriftCodeSelected("latest")
	at := time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC)
	run.result.DriftCode = &gen.DriftCode{Revision: ptr(strings.Repeat("ab", 20)), UploadedBy: ptr("entra:dev-alice"), UploadedAt: &at,
		Selected: &sel, Latest: ptr(true), Note: ptr("uploaded 1h ago\x1b[31m")}
	f.runs = []*fakeRun{run}
	ta := newTestApp(t, srv.URL)
	ta.Locator = &fakeLocator{units: []locate.Unit{{Dir: "live/app"}}, refs: map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "s", Key: "live/app"}}}
	if code := ta.run("drift", "--json", "--revision", "abababa", filepath.Join(repo, "live", "app")); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	want := "drift check of commit " + strings.Repeat("ab", 20) + " uploaded by entra:dev-alice at 2026-11-19T08:00:00Z; the workspace's latest recorded default-branch commit"
	if !strings.Contains(ta.err.String(), want) || strings.Contains(ta.err.String(), "\x1b") {
		t.Errorf("stderr lacks %q:\n%q", want, ta.err.String())
	}
	var res gen.RunResult
	if err := json.Unmarshal([]byte(ta.out.String()), &res); err != nil || res.DriftCode == nil || deref(res.DriftCode.UploadedBy) != "entra:dev-alice" {
		t.Errorf("--json %v: %s", err, ta.out.String())
	}
}

// Spec US7 scenario 3 through the CLI: the API's answer for a commit that isn't
// recorded reaches the user, who is told to upload it first; exit 1.
func TestDriftOfUnknownRevisionTellsTheUserToUpload(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.runError = &gen.Problem{Status: 404, Check: "not_found", Title: "No recorded commit",
		Detail: ptr("Commit 0123abc is not recorded for workspace \"w\". Upload it first: run `iac drift` ...")}
	ta := newTestApp(t, srv.URL)
	if code := ta.run("drift", "--full", "--revision", "0123abc", "--workspace", "w", filepath.Join(repo, "live", "app")); code != ExitError {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "Upload it first") {
		t.Errorf("stderr %s", ta.err.String())
	}
}

func TestDriftUsageErrors(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	for _, args := range [][]string{
		{"drift", "--refresh-only", "--full"},
		{"drift", "--full", "--revision", "HEAD"},
		{"drift", "--full", "--revision", "0123ABC"},
		{"drift", "--fast"},
		{"drift", "a", "b"},
	} {
		f, srv := newFakeAPI(t)
		ta := newTestApp(t, srv.URL)
		if code := ta.run(append(args, "--workspace", "w", repo)...); code != ExitUsage {
			t.Errorf("%v: exit %d\n%s", args, code, ta.err.String())
		}
		if len(f.requestLog()) != 0 {
			t.Errorf("%v: sent %v", args, f.requestLog())
		}
	}
}

// Without --workspace and with no resolvable location, the caller's only
// workspace that allows drift is used; a caller who may only plan is refused as
// an authorization failure that names drift.
func TestDriftWorkspaceFallbackUsesTheDriftAssignment(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	withOrigin(t, repo)
	unit := filepath.Join(repo, "live", "app")

	f, srv := newFakeAPI(t)
	f.whoami = whoamiWith("plan-ws")
	*f.whoami.Assignments = append(*f.whoami.Assignments, (*whoamiOps("drift-ws", "drift").Assignments)[0])
	f.runs = []*fakeRun{planRun("run-4", "drift-ws", "live/app", model.ExitNoChanges)}
	ta := newTestApp(t, srv.URL)
	ta.Locator = &fakeLocator{units: []locate.Unit{{Dir: "live/app"}}, refErr: locate.ErrNoBackend}
	if code := ta.run("drift", unit); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if r := f.runReq; r == nil || (*r.Targets)[0].Workspace != "drift-ws" {
		t.Errorf("run request %+v", r)
	}

	f, srv = newFakeAPI(t)
	f.whoami = whoamiWith("plan-ws")
	ta = newTestApp(t, srv.URL)
	ta.Locator = &fakeLocator{units: []locate.Unit{{Dir: "live/app"}}, refErr: locate.ErrNoBackend}
	if code := ta.run("drift", unit); code != ExitAuth {
		t.Fatalf("plan only: exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "includes drift") || sent(f, "POST /v1/bundles") {
		t.Errorf("plan only: %s %v", ta.err.String(), f.requestLog())
	}
}

// `iac units --revision` lists a recorded commit's units through the API,
// which the CLI used to refuse.
func TestUnitsOfARecordedCommit(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.units = []string{"live/app", "live/network"}
	ta := newTestApp(t, srv.URL)
	if code := ta.run("units", "--revision", "0123abc", "--workspace", "payments-dev"); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if ta.out.String() != "live/app\nlive/network\n" || f.unitsQuery.Get("revision") != "0123abc" || f.unitsQuery.Get("workspace") != "payments-dev" ||
		f.unitsQuery.Has("bundle_digest") {
		t.Errorf("out %q, query %v", ta.out.String(), f.unitsQuery)
	}
	f.units = []string{"x"}
	ta = newTestApp(t, srv.URL)
	if code := ta.run("units", "--revision", "0123abc"); code != ExitNoChanges || f.unitsQuery.Has("workspace") {
		t.Errorf("no workspace: exit %d, query %v", code, f.unitsQuery)
	}
	for _, args := range [][]string{{"units", "--revision", "HEAD"}, {"units", "--revision", "0123abc", "dir"}, {"units", "--workspace", "w"}} {
		before := len(f.requestLog())
		ta := newTestApp(t, srv.URL)
		if code := ta.run(args...); code != ExitUsage || len(f.requestLog()) != before {
			t.Errorf("%v: exit %d, %v", args, code, f.requestLog()[before:])
		}
	}
}

// The local drift_check tool is `iac drift` as the local agent: it declares the
// caller type, checks the remote default branch's commit (or a recorded one by
// revision), and returns the run's result like plan.
func TestMCPDriftCheck(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	_, head := withOrigin(t, repo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("team-a")
	f.runs = []*fakeRun{planRun("run-5", "team-a", "live/app", model.ExitChanges)}
	ta := newTestApp(t, srv.URL)
	ta.Locator = &fakeLocator{units: []locate.Unit{{Dir: "live/app"}}, refs: map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "s", Key: "live/app"}}}
	h := startMCP(t, ta, nil)

	res := h.call(mcp.ToolDriftCheck, map[string]any{"dir": filepath.Join(repo, "live", "app"), "mode": "full"})
	out := decodeOut[mcp.PlanOutput](t, res)
	if res.IsError || !out.Finished || out.ExitCode == nil || *out.ExitCode != ExitChanges || len(out.Results) != 1 || len(out.Runs) != 1 ||
		out.DataNotice != mcp.DataNotice || out.OmittedFiles == nil || *out.OmittedFiles != 2 {
		t.Fatalf("drift_check: %s", resultText(res))
	}
	if r := f.runReq; r == nil || string(r.Operation) != string(model.RunDriftFull) || r.Revision != nil || deref(r.BundleDigest) == "" ||
		deref(f.manifest.Source.Revision) != head {
		t.Errorf("run request %+v", r)
	}

	before := len(f.requestLog())
	res = h.call(mcp.ToolDriftCheck, map[string]any{"dir": filepath.Join(repo, "live", "app"), "mode": "refresh_only", "revision": "0123abc"})
	if res.IsError {
		t.Fatalf("by revision: %s", resultText(res))
	}
	if r := f.runReq; r == nil || string(r.Operation) != string(model.RunDriftRefresh) || deref(r.Revision) != "0123abc" || r.BundleDigest != nil {
		t.Errorf("run request %+v", r)
	}
	if slices.ContainsFunc(f.requestLog()[before:], func(s string) bool { return strings.HasPrefix(s, "POST /v1/bundles") }) {
		t.Errorf("uploaded with a revision: %v", f.requestLog())
	}
	for _, ct := range f.callerTypes {
		if len(ct) != 1 || ct[0] != string(model.CallerLocalAgent) {
			t.Errorf("caller types %v", f.callerTypes)
			break
		}
	}

	// An unknown mode never reaches the API.
	before = len(f.requestLog())
	if res := h.call(mcp.ToolDriftCheck, map[string]any{"dir": repo, "mode": "apply"}); !res.IsError {
		t.Errorf("mode apply accepted: %s", resultText(res))
	}
	if len(f.requestLog()) != before {
		t.Errorf("a refused call reached the API: %v", f.requestLog()[before:])
	}
}

// Files left out of a bundle are counted, on stderr and in --json.
func TestPlanSaysHowManyFilesWereLeftOut(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-7", "w", "live/app", model.ExitNoChanges)}
	ta := newTestApp(t, srv.URL)
	if code := ta.run("plan", "--json", "--workspace", "w", filepath.Join(repo, "live", "app")); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "2 file(s) in the repository are not infrastructure files (or are in tool caches) and are not in the bundle; 3 file(s) are") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
	var out struct {
		Omitted *int     `json:"omitted_files"`
		Run     *gen.Run `json:"run"`
	}
	if err := json.Unmarshal([]byte(ta.out.String()), &out); err != nil || out.Omitted == nil || *out.Omitted != 2 || out.Run == nil {
		t.Errorf("--json %v: %s", err, ta.out.String())
	}
	if n := len(f.manifest.Files); n != 3 {
		t.Errorf("%d files bundled", n)
	}
}

// treeLocator finds one unit at a scope and every unit with all, like locate.
type treeLocator struct {
	fakeLocator
}

func (l *treeLocator) FindUnits(_, scope string, all bool) ([]locate.Unit, error) {
	if all {
		return l.units, l.unitsErr
	}
	return []locate.Unit{{Dir: scope}}, nil
}

// `iac drift` sends, as commit_units, the commit's other units that keep their
// state in the workspace it checks, so the recorded commit's unit listing shows
// that workspace's units. Units of other workspaces, units it can't resolve,
// and the checked unit itself are not sent; --no-unit-list sends none; and a
// check by --revision, which uploads nothing, sends none.
func TestDriftSendsTheCommitsUnitsOfItsWorkspace(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	withOrigin(t, repo)
	unit := filepath.Join(repo, "live", "app")
	ref := func(key string) model.StateRef {
		return model.StateRef{Backend: model.BackendGCS, Bucket: "s", Key: key}
	}
	newApp := func() (*fakeAPI, *testApp) {
		f, srv := newFakeAPI(t)
		f.resolve = func(locs []gen.StateLocationRef) []ResolveResult {
			out := make([]ResolveResult, len(locs))
			for i, l := range locs {
				switch {
				case strings.HasPrefix(deref(l.Key), "pay/"):
					out[i] = ResolveResult{Workspace: ptr("payments"), Reason: "ok"}
				case strings.HasPrefix(deref(l.Key), "mine-too/"):
					out[i] = ResolveResult{Workspace: ptr("other-of-mine"), Reason: "ok"}
				default:
					out[i] = ResolveResult{Reason: "not_assigned"}
				}
			}
			return out
		}
		f.runs = []*fakeRun{planRun("run-9", "payments", "live/app", model.ExitNoChanges)}
		ta := newTestApp(t, srv.URL)
		ta.Locator = &treeLocator{fakeLocator{
			units: []locate.Unit{{Dir: "live/app"}, {Dir: "live/db"}, {Dir: "live/network"}, {Dir: "live/elsewhere"}, {Dir: "live/broken"}},
			refs: map[string]model.StateRef{
				"live/app": ref("pay/app"), "live/db": ref("pay/db"), "live/network": ref("search/network"), "live/elsewhere": ref("mine-too/x"),
			},
		}}
		return f, ta
	}

	f, ta := newApp()
	if code := ta.run("drift", unit); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	r := f.runReq
	if r == nil || len(*r.Targets) != 1 || (*r.Targets)[0].Unit != "live/app" || (*r.Targets)[0].Workspace != "payments" {
		t.Fatalf("run request %+v", r)
	}
	if r.CommitUnits == nil || len(*r.CommitUnits) != 1 || (*r.CommitUnits)[0].Unit != "live/db" || (*r.CommitUnits)[0].Workspace != "payments" {
		t.Errorf("commit_units %+v, want only live/db in payments", r.CommitUnits)
	}
	if e := ta.err.String(); !strings.Contains(e, "1 unit(s) in the commit could not be resolved") || !strings.Contains(e, "--no-unit-list") {
		t.Errorf("stderr doesn't say what was left out or how to skip:\n%s", e)
	}

	f, ta = newApp()
	if code := ta.run("drift", "--no-unit-list", unit); code != ExitNoChanges || f.runReq == nil || f.runReq.CommitUnits != nil {
		t.Errorf("--no-unit-list: exit %d, commit_units %+v\n%s", code, f.runReq, ta.err.String())
	}

	f, ta = newApp()
	if code := ta.run("drift", "--revision", "0123abc", unit); code != ExitNoChanges || f.runReq == nil || f.runReq.CommitUnits != nil {
		t.Errorf("--revision: exit %d, request %+v\n%s", code, f.runReq, ta.err.String())
	}

	// A plan never sends it.
	f, ta = newApp()
	if code := ta.run("plan", unit); code != ExitNoChanges || f.runReq == nil || f.runReq.CommitUnits != nil {
		t.Errorf("plan: exit %d, request %+v\n%s", code, f.runReq, ta.err.String())
	}

	// Failing to resolve the rest never fails the check.
	f, ta = newApp()
	ta.Locator.(*treeLocator).unitsErr = errUnitsUnavailable
	if code := ta.run("drift", unit); code != ExitNoChanges || f.runReq == nil || f.runReq.CommitUnits != nil {
		t.Errorf("unlistable commit: exit %d, request %+v\n%s", code, f.runReq, ta.err.String())
	}
}
