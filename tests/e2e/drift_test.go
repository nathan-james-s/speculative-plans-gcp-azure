package e2e

// drift_test.go runs user story 7 (drift checks, scenarios 1-3) against the dev
// harness with the real Plan API, CLI, runner, OpenTofu, and Terragrunt, and
// tries to break what a drift check must guarantee: state is never written, no
// lock is ever taken, secrets are redacted in every chunk kind, every request is
// authorized for the drift operation, and a run is visible only to its
// requester.
//
// The memory host has no live infrastructure. The sample's resources are the
// builtin terraform_data, whose live object is the object its state records: a
// refresh reads it back unchanged. So an out-of-band change is made to the dev
// harness's copy of a unit's state, which stands in for the backend (the runner
// still never writes it), and it shows up exactly as a live change would:
// through the output that reads the changed attribute (refresh-only), or as the
// change the commit's code would make to it (full). Drift of an object a provider
// reads from a real cloud needs a real cloud; docs/spikes/refresh-only.md says
// what remains to prove there.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// toolLog records every OpenTofu invocation of the runner: `tofu` on PATH is a
// wrapper that appends its arguments (and TF_CLI_ARGS_init, which Terragrunt's
// dependency reads use) to a file and runs the real binary. The dev harness
// finds tools on PATH, and the runner gives Terragrunt the same tofu.
type toolLog struct{ path string }

func recordTofu(t *testing.T) toolLog {
	t.Helper()
	real := testtools.Require(t, "tofu")
	dir := t.TempDir()
	log := toolLog{path: filepath.Join(dir, "invocations.log")}
	script := "#!/bin/sh\nprintf '%s\\n' \"init_args=${TF_CLI_ARGS_init:-} args=$*\" >> '" + log.path + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tofu"), []byte(script), 0o755); err != nil { // #nosec G306 -- the test's own wrapper
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func (l toolLog) lines(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatalf("no OpenTofu invocations were recorded: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// checkNoLockNoWrite fails unless every recorded OpenTofu command is one that
// can't write state, and every one that could take a lock had locking off.
// wantRefreshOnly says whether plans must be refresh-only.
func (l toolLog) checkNoLockNoWrite(t *testing.T, wantRefreshOnly bool) {
	t.Helper()
	plans := 0
	for _, line := range l.lines(t) {
		initArgs, args, _ := strings.Cut(strings.TrimPrefix(line, "init_args="), " args=")
		fields := strings.Fields(args)
		if len(fields) == 0 {
			t.Errorf("no subcommand: %q", line)
			continue
		}
		for _, a := range fields {
			if strings.HasPrefix(a, "-lock=") && a != "-lock=false" || strings.HasPrefix(a, "-lock-timeout") {
				t.Errorf("locking argument %q: %s", a, line)
			}
		}
		switch sub := fields[0]; sub {
		case "init":
			if !slices.Contains(fields, "-lock=false") && initArgs != "-lock=false" {
				t.Errorf("init without -lock=false: %s", line)
			}
		case "plan":
			plans++
			if !slices.Contains(fields, "-lock=false") || !slices.Contains(fields, "-input=false") {
				t.Errorf("plan without -lock=false -input=false: %s", line)
			}
			if slices.Contains(fields, "-refresh-only") != wantRefreshOnly || slices.Contains(fields, "-refresh=false") {
				t.Errorf("plan, refresh-only %v: %s", wantRefreshOnly, line)
			}
		case "show", "providers", "output", "validate", "version", "-version":
			// Read-only. validate is the static check before any credential
			// is loaded (internal/runner/static.go); it reads no state.
		default:
			// apply, refresh, import, state, force-unlock, ... must never run.
			t.Errorf("unexpected OpenTofu command %q: %s", sub, line)
		}
	}
	if plans == 0 {
		t.Error("no plan was recorded")
	}
}

// changeState makes an out-of-band change to a unit's recorded state in the dev
// harness, standing in for a change to the live object, and makes it the new
// baseline that checkInvariants compares against.
func (h *devHarness) changeState(unit, old, new string) {
	h.t.Helper()
	p := filepath.Join(h.states.Dir, "gcs", "specplan-sample-state", "payments-dev", unit, "state.json")
	data, err := os.ReadFile(p) // #nosec G304 -- the test's own copy
	if err != nil {
		h.t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		h.t.Fatalf("%s does not contain %q", p, old)
	}
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(string(data), old, new)), 0o600); err != nil { // #nosec G703 -- the test's own copy
		h.t.Fatal(err)
	}
	h.stateBase = snapshot(h.t, h.states.Dir)
}

// newRuns returns the runs created after the first n.
func (h *devHarness) newRuns(n int) []model.Run {
	h.t.Helper()
	runs := h.runs()
	slices.SortFunc(runs, func(a, b model.Run) int { return strings.Compare(a.ID, b.ID) })
	return runs[n:]
}

func summaryOf(t *testing.T, cs []storedChunk, unit string) model.StructuredSummary {
	t.Helper()
	for _, c := range cs {
		if c.Kind == model.ChunkSummary && c.Unit == unit {
			var s model.StructuredSummary
			if err := json.Unmarshal([]byte(c.Body), &s); err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	t.Fatalf("no summary for %s", unit)
	return model.StructuredSummary{}
}

// withOrigin gives the harness repository a remote "origin" (a bare repository
// whose default branch is main) and pushes the sample to it, as a clone of the
// adopter's repository would have. It returns the pushed commit.
func (h *devHarness) withOrigin() string {
	h.t.Helper()
	origin := filepath.Join(h.t.TempDir(), "origin.git")
	git(h.t, filepath.Dir(origin), "init", "-q", "--bare", origin)
	git(h.t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	git(h.t, h.repo, "remote", "add", "origin", origin)
	git(h.t, h.repo, "push", "-q", "origin", "HEAD:refs/heads/main")
	return strings.TrimSpace(gitOutput(h.t, h.repo, "rev-parse", "HEAD"))
}

// push commits everything in the repository and pushes it to origin's main;
// commit only commits. Each returns the new commit.
func (h *devHarness) push(msg string) string {
	h.t.Helper()
	c := h.commit(msg)
	git(h.t, h.repo, "push", "-q", "origin", "HEAD:refs/heads/main")
	return c
}

func (h *devHarness) commit(msg string) string {
	h.t.Helper()
	git(h.t, h.repo, "add", ".")
	git(h.t, h.repo, "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "commit", "-q", "-m", msg)
	return strings.TrimSpace(gitOutput(h.t, h.repo, "rev-parse", "HEAD"))
}

// assignService gives the nightly service caller drift in payments-dev.
func (h *devHarness) assignService() {
	h.assign(model.Assignment{Principal: serviceCaller, CallerType: model.CallerService, Workspace: "payments-dev",
		Operations: []model.Operation{model.OpDrift}, Quota: &model.Quota{RunsPerHour: 50, MaxConcurrent: 5}})
}

// resultOf reads a run's result through the API as token (`iac result --json`).
func (h *devHarness) resultOf(token, id string) gen.RunResult {
	h.t.Helper()
	r := h.iac(token, "result", "--json", id)
	var res gen.RunResult
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		h.t.Fatalf("result of %s: exit %d, %v\n%s", id, r.code, err, r.both)
	}
	return res
}

// Scenario 1, and the owner's rule: a refresh-only check reports a change made
// outside the code, and state is not modified. It checks the latest commit of
// the remote's default branch: an uncommitted edit and an unpushed commit make
// no difference, and the output says so. Nothing ever takes a lock.
func TestLocalDriftRefreshOnly(t *testing.T) {
	log := recordTofu(t)
	h := newDevHarness(t)
	head := h.withOrigin()

	// Local work that must not reach the check.
	h.write("live/network/extra.tf", "output \"unpushed\" {\n  value = \"local commit\"\n}\n")
	h.commit("not pushed")
	h.edit("live/network/main.tf", `input = "10.20.0.0/24"`, `input = "10.99.0.0/24"`)
	none := h.iac(alice, "drift", "live/network")
	if none.code != cli.ExitNoChanges {
		t.Fatalf("before the change: exit %d", none.code)
	}
	run := h.onlyRun()
	if run.Operation != model.RunDriftRefresh || run.Status != model.StatusSucceeded || run.BundleDigest == "" {
		t.Fatalf("run %+v", run)
	}
	for _, want := range []string{"drift check of origin/main at commit " + head, "the working tree has uncommitted changes; it is not part of this check",
		"HEAD has 1 commit(s) not on origin/main", "drift check of commit " + head, "uploaded by " + alice, "recorded as the workspace's latest default-branch commit"} {
		if !strings.Contains(none.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, none.stderr)
		}
	}
	if text := planText(h.chunks(run), "live/network"); !strings.Contains(text, runner.RefreshDriftNote) || !strings.Contains(text, "No drift.") || strings.Contains(text, "unpushed") {
		t.Errorf("drift text:\n%s", text)
	}

	// The subnet's id changes outside OpenTofu.
	h.changeState("network", `"id": "subnet-from-state-5e1a7c"`, `"id": "subnet-changed-out-of-band"`)
	drift := h.iac(alice, "drift", "--refresh-only", "live/network")
	if drift.code != cli.ExitChanges {
		t.Fatalf("after the change: exit %d", drift.code)
	}
	run = h.newRuns(1)[0]
	cs := h.chunks(run)
	if o := outcomeOf(t, cs); o.Status != model.StatusSucceeded || o.ExitCode == nil || *o.ExitCode != model.ExitChanges {
		t.Errorf("outcome %+v", o)
	}
	text := planText(cs, "live/network")
	for _, want := range []string{runner.RefreshDriftNote, `~ subnet_id = "subnet-from-state-5e1a7c" -> "subnet-changed-out-of-band"`, "State was not modified."} {
		if !strings.Contains(text, want) {
			t.Errorf("drift text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "10.99.0.0/24") || strings.Contains(text, "unpushed") {
		t.Errorf("a drift check reported local work:\n%s", text)
	}
	if !strings.Contains(drift.stdout, "subnet-changed-out-of-band") {
		t.Errorf("the CLI did not print the drift:\n%s", drift.stdout)
	}
	log.checkNoLockNoWrite(t, true)
	h.checkInvariants(none, drift)
}

// Scenario 2 and spec US9: a developer's `iac drift` records the default
// branch's latest commit for the workspace; a nightly service with drift in
// the workspace, which has no checkout and uploads nothing, then checks it in
// full through the remote tools, and the result says whose upload it is. A
// later push, checked by the developer, moves the record forward; the record
// can also be checked by revision, whole or abbreviated, with no upload.
func TestLocalDriftServiceUsesTheRecordedCommit(t *testing.T) {
	log := recordTofu(t)
	h := newDevHarness(t)
	h.assignService()
	head := h.withOrigin()

	first := h.iac(alice, "drift", "--full", "live/network")
	if first.code != cli.ExitNoChanges {
		t.Fatalf("drift: exit %d", first.code)
	}
	uploaded := h.onlyRun().BundleDigest
	bundles := h.recordCount(iface.KindBundle)
	content := h.blobCount("content/")

	// The live subnet changes outside OpenTofu, and the working tree moves on.
	h.changeState("network", `"value": "10.20.0.0/24"`, `"value": "10.20.9.0/24"`)
	h.edit("live/network/main.tf", `input = "10.20.0.0/24"`, `input = "10.77.0.0/24"`)

	remote := h.remoteMCP(serviceCaller)
	sr, sv := callTool(t, remote, mcp.ToolStartFullDrift, map[string]any{"scope": "live/network", "workspace": "payments-dev"})
	var st mcp.StartFullDriftOutput
	decodeInto(t, sv, &st)
	if sr.IsError || st.Run.Id == nil || st.DriftCode == nil || deref(st.DriftCode.Revision) != head || deref(st.DriftCode.UploadedBy) != alice {
		t.Fatalf("start_full_drift: %+v", sv)
	}
	h.dispatcher.Wait()
	res := h.resultOf(serviceCaller, *st.Run.Id) // reading it records the outcome
	run := h.storedRun(*st.Run.Id)
	if run.Operation != model.RunDriftFull || run.BundleDigest != uploaded || run.Status != model.StatusSucceeded || run.Requester.Principal != serviceCaller {
		t.Errorf("service run %+v, want drift_full of %s", run, uploaded)
	}
	text := planText(h.chunks(run), "live/network")
	for _, want := range []string{runner.FullDriftNote, "terraform_data.subnet will be updated in-place", `"10.20.9.0/24" -> "10.20.0.0/24"`} {
		if !strings.Contains(text, want) {
			t.Errorf("service check lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "10.77.0.0/24") {
		t.Errorf("the check used the working tree:\n%s", text)
	}
	if s := summaryOf(t, h.chunks(run), "live/network"); s.Counts.Change != 1 || len(s.Resources) != 1 || s.Resources[0].Address != "terraform_data.subnet" {
		t.Errorf("service summary %+v", s)
	}
	if dc := res.DriftCode; dc == nil || deref(dc.UploadedBy) != alice || deref(dc.Revision) != head || dc.Selected == nil || *dc.Selected != "latest" {
		t.Errorf("service result drift_code %+v", res.DriftCode)
	}
	_, uv := callTool(t, remote, mcp.ToolListUnits, map[string]any{"workspace": "payments-dev"})
	var units mcp.UnitsOutput
	decodeInto(t, uv, &units)
	// The workspace's own units, also those the check didn't run on, and no
	// unit of network-prod, which is in the same commit.
	if !slices.Contains(units.Units, "live/network") || len(units.Units) < 2 || slices.Contains(units.Units, "network-prod/core") {
		t.Errorf("remote list_units: %+v", uv)
	}

	// By revision, whole or abbreviated, through the CLI: no upload.
	var outs []cliResult
	for _, rev := range []string{head, head[:9]} {
		r := h.iac(alice, "drift", "--full", "--revision", rev, "live/network")
		outs = append(outs, r)
		if r.code != cli.ExitChanges || strings.Contains(r.stderr, "uploading") || !strings.Contains(r.stderr, "nothing is fetched or uploaded") {
			t.Errorf("%s: exit %d\n%s", rev, r.code, r.stderr)
		}
	}
	if n := h.recordCount(iface.KindBundle); n != bundles {
		t.Errorf("bundles grew from %d to %d", bundles, n)
	}
	if n := h.blobCount("content/"); n != content {
		t.Errorf("uploaded content grew from %d to %d", content, n)
	}

	// The fix is pushed; the developer's next check records it, and the
	// service's next check uses it.
	git(t, h.repo, "checkout", "--", ".")
	h.edit("live/network/main.tf", `input = "10.20.0.0/24"`, `input = "10.20.9.0/24"`)
	fixed := h.push("match the live subnet")
	second := h.iac(alice, "drift", "--full", "live/network")
	if second.code != cli.ExitNoChanges || !strings.Contains(second.stderr, fixed) {
		t.Fatalf("after the push: exit %d\n%s", second.code, second.stderr)
	}
	_, sv = callTool(t, remote, mcp.ToolStartFullDrift, map[string]any{"scope": "live/network", "workspace": "payments-dev"})
	decodeInto(t, sv, &st)
	if st.DriftCode == nil || deref(st.DriftCode.Revision) != fixed {
		t.Errorf("after the push the service checked %+v, want %s", st.DriftCode, fixed)
	}
	h.dispatcher.Wait()
	if res := h.resultOf(serviceCaller, *st.Run.Id); res.Run == nil || deref(res.Run.ExitCode) != model.ExitNoChanges {
		t.Errorf("service run after the fix %+v", res.Run)
	}
	log.checkNoLockNoWrite(t, false)
	h.checkInvariants(append(outs, first, second)...)
}

// Scenario 3: with nothing recorded, a check of a recorded commit is refused
// with a message telling the caller to upload first, and nothing runs. Without
// a remote, or for a directory that isn't pushed, `iac drift` refuses before
// sending anything. Once pushed and checked, the commit is checkable.
func TestLocalDriftFullOfUnrecordedCommit(t *testing.T) {
	h := newDevHarness(t)
	unknown := strings.Repeat("0123abcd", 5)
	r := h.iac(alice, "drift", "--full", "--revision", unknown, "live/network")
	if r.code != cli.ExitError || !strings.Contains(r.stderr, "Upload it first") || !strings.Contains(r.stderr, unknown) {
		t.Fatalf("unknown commit: exit %d\n%s", r.code, r.stderr)
	}
	noRemote := h.iac(alice, "drift", "--full", "live/network")
	if noRemote.code != cli.ExitUsage || !strings.Contains(noRemote.stderr, `no remote "origin"`) {
		t.Errorf("no remote: exit %d\n%s", noRemote.code, noRemote.stderr)
	}
	if n := len(h.dispatcher.Seen()); n != 0 {
		t.Errorf("%d runs dispatched", n)
	}
	for _, run := range h.runs() {
		if run.Status != model.StatusRejected || run.Denial == nil || run.Denial.Check != "not_found" {
			t.Errorf("run %+v", run)
		}
	}

	head := h.withOrigin()
	h.write("live/local/main.tf", "output \"x\" {\n  value = 1\n}\n")
	notPushed := h.iac(alice, "drift", "live/local")
	if notPushed.code != cli.ExitUsage || !strings.Contains(notPushed.stderr, "live/local is not in commit") {
		t.Errorf("not pushed: exit %d\n%s", notPushed.code, notPushed.stderr)
	}
	first := h.iac(alice, "drift", "--full", "live/network")
	if first.code != cli.ExitNoChanges || !strings.Contains(first.stderr, "uploading") {
		t.Fatalf("upload and check: exit %d\n%s", first.code, first.stderr)
	}
	again := h.iac(alice, "drift", "--full", "--revision", head, "live/network")
	if again.code != cli.ExitNoChanges {
		t.Errorf("after the upload: exit %d\n%s", again.code, again.stderr)
	}
	if n := len(h.dispatcher.Seen()); n != 2 {
		t.Errorf("%d runs dispatched, want 2", n)
	}
	h.checkInvariants(r, noRemote, notPushed, first, again)
}

// The planted secret, in the state and the credential store, plain and encoded,
// appears in no chunk of either drift operation, of any kind, nor in the CLI's
// output or the JSON result; checkInvariants reads every chunk.
func TestLocalDriftRedactsEveryChunkKind(t *testing.T) {
	h := newDevHarness(t)
	h.withOrigin()
	// Outside OpenTofu, the database is renamed and the connection string that
	// carries the password is changed: the refresh sees the sensitive output
	// change, before and after holding the secret, and the full check plans the
	// resource holding the masked password and the one holding its base64 copy.
	h.changeState("app", `"name": "orders"`, `"name": "orders-renamed-outside"`)
	h.changeState("app", `@orders"`, `@orders-old"`)
	refresh := h.iac(alice, "drift", "--json", "live/app")
	full := h.iac(alice, "drift", "--full", "live/app")
	if refresh.code != cli.ExitChanges || full.code != cli.ExitChanges {
		t.Fatalf("exit %d and %d", refresh.code, full.code)
	}
	kinds := map[model.ChunkKind]bool{}
	for _, run := range h.runs() {
		for _, c := range h.chunks(run) {
			kinds[c.Kind] = true
		}
	}
	for _, k := range []model.ChunkKind{model.ChunkProgress, model.ChunkPlanText, model.ChunkSummary, model.ChunkPolicy, model.ChunkStatus} {
		if !kinds[k] {
			t.Errorf("no %s chunk was produced, so none was checked", k)
		}
	}
	var res struct {
		Units []struct {
			PlanText string `json:"plan_text"`
		} `json:"units"`
		DriftCode *struct {
			UploadedBy string `json:"uploaded_by"`
		} `json:"drift_code"`
		Omitted *int `json:"omitted_files"`
	}
	if err := json.Unmarshal([]byte(refresh.stdout), &res); err != nil || len(res.Units) != 1 ||
		!strings.Contains(res.Units[0].PlanText, "~ conn = (sensitive value) -> (sensitive value)") || res.DriftCode == nil ||
		res.DriftCode.UploadedBy != alice || res.Omitted == nil {
		t.Errorf("refresh --json result %v:\n%s", err, refresh.stdout)
	}
	if !strings.Contains(full.stdout, "orders-renamed-outside") || !strings.Contains(full.stdout, "terraform_data.legacy will be destroyed") {
		t.Errorf("full check:\n%s", full.stdout)
	}
	h.checkInvariants(refresh, full)
}

// Every drift request is authorized for the drift operation in its workspace,
// and so is every use of the workspace's recorded commits: a caller assigned
// only plan, a caller assigned elsewhere, and an unassigned caller are refused,
// nothing runs, nothing is recorded, and another caller can't read a drift run.
func TestLocalDriftAuthorization(t *testing.T) {
	h := newDevHarness(t)
	head := h.withOrigin()
	var outs []cliResult
	for _, tc := range []struct {
		token string
		args  []string
	}{
		{bob, []string{"drift", "--workspace=network-prod", "network-prod/core"}},   // plan only
		{bob, []string{"drift", "network-prod/core"}},                               // the same, resolved
		{alice, []string{"drift", "--workspace=network-prod", "network-prod/core"}}, // drift elsewhere only
		{mallory, []string{"drift", "--workspace", "payments-dev", "live/network"}}, // unassigned
		{bob, []string{"drift", "--full", "--revision", "0123abcd", "--workspace", "payments-dev", "live/network"}},
		{bob, []string{"drift", "--workspace", "payments-dev", "live/network"}}, // can't record payments-dev's commit
	} {
		r := h.iac(tc.token, tc.args...)
		outs = append(outs, r)
		if r.code != cli.ExitAuth {
			t.Errorf("%s %v: exit %d, want %d\n%s", tc.token, tc.args, r.code, cli.ExitAuth, r.stderr)
		}
	}
	if n := len(h.dispatcher.Seen()); n != 0 {
		t.Errorf("%d runs dispatched for refused callers", n)
	}
	if n := h.recordCount(iface.KindRevision); n != 0 {
		t.Errorf("%d commit records written for refused callers", n)
	}
	for _, run := range h.runs() {
		if run.Status != model.StatusRejected {
			t.Errorf("run %+v", run)
		}
	}

	ok := h.iac(alice, "drift", "live/network")
	if ok.code != cli.ExitNoChanges {
		t.Fatalf("alice: exit %d", ok.code)
	}
	// Now recorded: still nobody without drift in payments-dev may use it.
	for _, tok := range []string{bob, mallory} {
		r := h.iac(tok, "drift", "--full", "--revision", head, "--workspace", "payments-dev", "live/network")
		u := h.iac(tok, "units", "--revision", head, "--workspace", "payments-dev")
		outs = append(outs, r, u)
		if r.code != cli.ExitAuth || u.code != cli.ExitAuth || strings.Contains(u.stdout, "live/") {
			t.Errorf("%s with the commit recorded: drift exit %d, units exit %d\n%s%s", tok, r.code, u.code, r.both, u.both)
		}
	}
	var id string
	for _, run := range h.runs() {
		if run.Status != model.StatusRejected {
			id = run.ID
		}
	}
	for _, cmd := range []string{"status", "result", "attach"} {
		r := h.iac(bob, cmd, id)
		outs = append(outs, r)
		if r.code == cli.ExitNoChanges || !strings.Contains(r.stderr, "not found") || strings.Contains(r.both, "subnet") {
			t.Errorf("bob %s %s: exit %d\n%s", cmd, id, r.code, r.both)
		}
	}
	units := h.iac(alice, "units", "--revision", head[:10])
	if units.code != cli.ExitNoChanges || !strings.Contains(units.stdout, "live/network\n") || strings.Contains(units.stdout, "network-prod") {
		t.Errorf("alice units --revision: exit %d\n%s", units.code, units.both)
	}
	h.checkInvariants(append(outs, ok, units)...)
}

// The local agent's drift_check tool and the remote start_full_drift and
// list_units tools, through the real servers: the local tool fetches and
// records the default branch's commit, and the remote tools then use it with
// no upload.
func TestLocalDriftThroughMCP(t *testing.T) {
	h := newDevHarness(t)
	head := h.withOrigin()
	m := h.startLocalMCP(alice)
	res, v := callTool(t, m.cs, mcp.ToolDriftCheck, map[string]any{"dir": filepath.Join(h.repo, "live", "network"), "mode": "full"})
	var out mcp.PlanOutput
	decodeInto(t, v, &out)
	if res.IsError || !out.Finished || out.ExitCode == nil || *out.ExitCode != cli.ExitNoChanges || len(out.Runs) != 1 ||
		len(out.Results) != 1 || out.Results[0].DriftCode == nil || deref(out.Results[0].DriftCode.Revision) != head {
		t.Fatalf("drift_check: %+v", v)
	}
	run := h.onlyRun()
	if run.Operation != model.RunDriftFull || run.Requester.CallerType != model.CallerLocalAgent {
		t.Errorf("run %+v", run)
	}

	remote := h.remoteMCP(alice)
	_, uv := callTool(t, remote, mcp.ToolListUnits, map[string]any{"revision": head})
	var units mcp.UnitsOutput
	decodeInto(t, uv, &units)
	// The workspace's own units, also those the check didn't run on, and no
	// unit of network-prod, which is in the same commit.
	if !slices.Contains(units.Units, "live/network") || len(units.Units) < 2 || slices.Contains(units.Units, "network-prod/core") {
		t.Errorf("remote list_units: %+v", uv)
	}
	h.changeState("network", `"value": "10.20.0.0/24"`, `"value": "10.20.9.0/24"`)
	sr, sv := callTool(t, remote, mcp.ToolStartFullDrift, map[string]any{"revision": head[:12], "scope": "live/network", "workspace": "payments-dev"})
	var st mcp.StartFullDriftOutput
	decodeInto(t, sv, &st)
	if sr.IsError || st.Run.Id == nil || st.DriftCode == nil || deref(st.DriftCode.UploadedBy) != alice {
		t.Fatalf("start_full_drift: %+v", sv)
	}
	h.dispatcher.Wait()
	_, gv := callTool(t, remote, mcp.ToolGetResult, map[string]any{"run_id": *st.Run.Id, "include_plan_text": true})
	var rr mcp.ResultOutput
	decodeInto(t, gv, &rr)
	if rr.Result.Run == nil || deref(rr.Result.Run.ExitCode) != model.ExitChanges || rr.Result.Units == nil ||
		!strings.Contains(deref((*rr.Result.Units)[0].PlanText), `"10.20.9.0/24" -> "10.20.0.0/24"`) || rr.Result.DriftCode == nil {
		t.Errorf("start_full_drift result: %+v", gv)
	}
	// A tool error carries the data notice too.
	er, _ := callTool(t, remote, mcp.ToolStartFullDrift, map[string]any{"revision": "0123abc", "scope": "live/app", "workspace": "payments-dev"})
	data, _ := json.Marshal(er.StructuredContent)
	if !er.IsError || !strings.Contains(string(data), `"data_notice"`) {
		t.Errorf("tool error without the data notice: %s", data)
	}
	m.stop()
	h.checkInvariants(cliResult{both: m.stdout.String() + m.stderr.String()})
}

func (h *devHarness) storedRun(id string) model.Run {
	h.t.Helper()
	for _, r := range h.runs() {
		if r.ID == id {
			return r
		}
	}
	h.t.Fatalf("no run %s", id)
	return model.Run{}
}

func (h *devHarness) recordCount(kind string) int {
	h.t.Helper()
	recs, err := h.host.Records.Query(h.t.Context(), kind, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return len(recs)
}

func (h *devHarness) blobCount(prefix string) int {
	h.t.Helper()
	keys, err := h.blobs.List(h.t.Context(), prefix, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return len(keys)
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) // #nosec G204 -- test helper, fixed program
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
