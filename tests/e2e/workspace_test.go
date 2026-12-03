package e2e

// workspace_test.go runs user story 5 (onboard and offboard a workspace,
// scenarios 1-6) against the dev harness: the real Plan API on the memory host,
// the real `iac` CLI, and the real runner pipeline with OpenTofu and Terragrunt.
//
// On a cloud host an apply of the workspace module creates the workspace's
// identity and runner and writes its workspace and assignment records; the API
// reads them. Here the test writes the same records to the memory host's record
// store, as cmd/planapi's seed does, and moves the API's clock past its registry
// cache (an apply is seen within that time on a real deployment). What the
// runner does with a workspace's registration (the location rule, the state it
// reads) is the same code on every host.
//
// What this file can't show is cloud IAM: that a workspace's identity can read
// only its own state, also by prefix in a shared container or bucket, and that
// removing a workspace deletes its identity. The offline tests of
// modules/azure-workspace and modules/gcp-workspace prove what each module
// grants and writes. On each host (T079), the scenarios that depend on the
// cloud are proven by live tests:
//
//   - Scenario 1 (an onboarded workspace's units plan with nothing added to the
//     repository): the deploy tests, TestDeployGCP (a second workspace is
//     onboarded next to the smoke workspace and one of its units is planned)
//     and TestAzureDeployApplySmokeDestroy (the smoke plan of the estate's
//     workspace).
//   - Scenario 2 (one workspace's runner can't read the other's state): the
//     conformance suite's TestWorkspaceBoundary, through the Host interface on
//     both hosts: the primary workspace's plan identity reads the other
//     workspace's state object and lists its prefix, and is refused.
//   - Scenario 3 (a workspace onboarded by prefix in a shared container or
//     bucket reads only that prefix): TestWorkspaceBoundary again. The sample
//     estate keeps both workspaces' state in one container (Azure) or bucket
//     (GCP) under their own prefixes; the plan identity's list of the whole
//     container or bucket and of the other prefix is refused, and its list of
//     its own prefix is allowed (the control).
//   - Scenario 5 (a removed workspace's units are refused and its identity no
//     longer exists): live variants in the deploy tests, TestDeployGCP step 5
//     (offboardGCP: the second workspace is removed by an apply, a plan of its
//     unit is refused, and its service account and runner job are gone) and
//     the offboard phase of TestAzureDeployApplySmokeDestroy (the primary
//     workspace is removed, its developer's plan is refused, and its plan
//     identity's service principal is gone).
//
// Scenarios 4 and 6 are decided by the API and the runner, the same code on
// every host, and this file covers them on the dev harness; the conformance
// suite's location attacks run the runner's side of scenario 6 on each host.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

const (
	// carol is a developer of the workspace the tests onboard, and nothing else.
	carol = "entra:dev-carol"
	// ledger is the onboarded workspace. Its state shares the sample's bucket.
	ledger      = "ledger-dev"
	sampleState = "specplan-sample-state"
	// registryCacheTTL is how long the API keeps the registered workspaces
	// (internal/api workspaceCache): an apply is seen by then.
	registryCacheTTL = 30 * time.Second
)

// booksUnit keeps its state under ledger-dev/ in the shared sample bucket.
const booksUnit = `terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "ledger-dev/books"
  }
}

resource "terraform_data" "subnet" {
  input = "10.20.0.0/24"
}

output "subnet_id" {
  value = terraform_data.subnet.id
}
`

// archiveUnit keeps its state in an Azure container under ledger-dev/.
const archiveUnit = `terraform {
  backend "azurerm" {
    storage_account_name = "specplanledger"
    container_name       = "tfstate"
    key                  = "ledger-dev/archive.tfstate"
  }
}

resource "terraform_data" "archive" {
  input = "cold"
}
`

func gcsRef(key string) model.StateRef {
	return model.StateRef{Backend: model.BackendGCS, Bucket: sampleState, Key: key}
}

func ledgerWorkspace(locs ...model.StateLocation) model.Workspace {
	return model.Workspace{Name: ledger, StateLocations: locs, RunnerRef: "dev-harness", IdentityRef: "dev-harness"}
}

func gcsLocation(workspace, prefix string) model.StateLocation {
	return model.StateLocation{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: sampleState, Prefix: prefix, Workspace: workspace}
}

// abs is a path in the harness's repository.
func (h *devHarness) abs(rel string) string { return filepath.Join(h.repo, filepath.FromSlash(rel)) }

// putWorkspace writes a workspace record as an apply of a workspace module does.
// It is not checked against the other workspaces: a test may write a registry a
// broken apply could leave.
func (h *devHarness) putWorkspace(w model.Workspace) {
	h.t.Helper()
	if err := w.Validate(); err != nil {
		h.t.Fatal(err)
	}
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindWorkspace, w.Name, w, iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
}

// offboard deletes a workspace's record and every assignment to it, as the
// apply that removes its module does.
func (h *devHarness) offboard(name string) {
	h.t.Helper()
	ctx := context.Background()
	if err := h.host.Records.Delete(ctx, iface.KindWorkspace, name, iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
	recs, err := h.host.Records.Query(ctx, iface.KindAssignment, "")
	if err != nil {
		h.t.Fatal(err)
	}
	for _, rec := range recs {
		if strings.HasSuffix(rec.Key, "~"+name) {
			if err := h.host.Records.Delete(ctx, iface.KindAssignment, rec.Key, iface.Precondition{}); err != nil {
				h.t.Fatal(err)
			}
		}
	}
}

// unassign deletes one assignment record.
func (h *devHarness) unassign(principal, workspace string) {
	h.t.Helper()
	if err := h.host.Records.Delete(context.Background(), iface.KindAssignment, authz.AssignmentKey(principal, workspace), iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
}

// applied lets the API's registry cache expire, as it does within
// registryCacheTTL of an apply.
func (h *devHarness) applied() { h.skew.Add(int64(registryCacheTTL + time.Second)) }

// putState adds a state to the harness's state directory and makes it part of
// the baseline checkInvariants compares against.
func (h *devHarness) putState(ref model.StateRef, data []byte) {
	h.t.Helper()
	rel, ok := runner.StatePath(ref)
	if !ok {
		h.t.Fatalf("no state path for %+v", ref)
	}
	p := filepath.Join(h.states.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil { // #nosec G703 -- the test's own copy
		h.t.Fatal(err)
	}
	h.stateBase = snapshot(h.t, h.states.Dir)
}

// apiCall sends one request to the Plan API as token and returns the status
// and body.
func (h *devHarness) apiCall(token, method, path string, body any) (int, []byte) {
	h.t.Helper()
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, h.url+path, r)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

type resolution struct {
	Workspace *string `json:"workspace"`
	Reason    string  `json:"reason"`
}

// resolve asks POST /v1/workspaces:resolve which workspace owns each ref.
func (h *devHarness) resolve(token string, refs ...model.StateRef) []resolution {
	h.t.Helper()
	locs := make([]map[string]string, len(refs))
	for i, r := range refs {
		l := map[string]string{"backend": string(r.Backend), "key": r.Key}
		for k, v := range map[string]string{"bucket": r.Bucket, "account": r.Account, "container": r.Container} {
			if v != "" {
				l[k] = v
			}
		}
		locs[i] = l
	}
	status, body := h.apiCall(token, http.MethodPost, "/v1/workspaces:resolve", map[string]any{"locations": locs})
	var out struct {
		Results []resolution `json:"results"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &out) != nil || len(out.Results) != len(refs) {
		h.t.Fatalf("resolve as %s: %d %s", token, status, body)
	}
	return out.Results
}

func (h *devHarness) audits() []model.AuditRecord {
	h.t.Helper()
	recs, err := h.host.Records.Query(context.Background(), iface.KindAudit, "")
	if err != nil {
		h.t.Fatal(err)
	}
	out := make([]model.AuditRecord, 0, len(recs))
	for _, rec := range recs {
		var a model.AuditRecord
		if err := json.Unmarshal(rec.Data, &a); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// touchedUnder returns the state refs touched since the first n whose key
// starts with prefix.
func (h *devHarness) touchedUnder(n int, prefix string) []model.StateRef {
	var out []model.StateRef
	for _, ref := range h.states.touched()[n:] {
		if strings.HasPrefix(ref.Key, prefix) {
			out = append(out, ref)
		}
	}
	return out
}

func wantResolution(t *testing.T, what string, got resolution, workspace, reason string) {
	t.Helper()
	if got.Reason != reason || deref(got.Workspace) != workspace {
		t.Errorf("%s: resolved to %q (%s), want %q (%s)", what, deref(got.Workspace), got.Reason, workspace, reason)
	}
}

// Scenarios 1, 4, and 5, and a change in between: a unit of a workspace that
// isn't onboarded is refused and its state is never read; once an admin adds
// the workspace and applies, its developer plans it with nothing added to the
// repository; a change adding a location (Azure state, shared container, by
// prefix) is picked up the same way; removing the workspace refuses its
// developer at once, its units are no longer onboarded, and an assignment left
// behind by a partial apply gets nothing.
func TestWorkspaceOnboardChangeOffboard(t *testing.T) {
	h := newDevHarness(t)
	h.statePrefixes = []string{"payments-dev/", "ledger-dev/"}
	network, err := os.ReadFile(filepath.Join(sampleDir, "state", "gcs", sampleState, "payments-dev", "network", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The ledger's state is the one its code matches: a plan that reads it has
	// no changes, one that doesn't would create the subnet.
	h.putState(gcsRef("ledger-dev/books"), network)
	h.write("ledger/books/main.tf", booksUnit)
	books := h.abs("ledger/books")
	var outs []cliResult
	run := func(token string, args ...string) cliResult {
		r := h.iac(token, args...)
		outs = append(outs, r)
		return r
	}

	// Scenario 4, and before onboarding: the location is not onboarded.
	if res := h.resolve(alice, gcsRef("ledger-dev/books"))[0]; res.Reason != "not_onboarded" || res.Workspace != nil {
		t.Errorf("before onboarding: %+v", res)
	}
	if r := run(carol, "plan", books); r.code != cli.ExitAuth {
		t.Errorf("carol before onboarding: exit %d\n%s", r.code, r.stderr)
	}
	if n := len(h.dispatcher.Seen()); n != 0 {
		t.Fatalf("%d runs dispatched for a caller with no assignment", n)
	}
	r := run(alice, "plan", books)
	if r.code != cli.ExitDenied || !strings.Contains(r.stderr, "its state location is not onboarded to any workspace") ||
		!strings.Contains(r.both, `not registered to workspace "payments-dev"`) {
		t.Errorf("alice, not onboarded: exit %d\n%s", r.code, r.both)
	}
	if o := outcomeOf(t, h.chunks(h.onlyRun())); o.Denial == nil || o.Denial.Check != "location_rule" {
		t.Errorf("outcome %+v", o)
	}
	if got := h.touchedUnder(0, "ledger-dev/"); len(got) != 0 {
		t.Errorf("state of a workspace that is not onboarded was touched: %v", got)
	}

	// Scenario 1: the admin adds the workspace and applies. Carol plans with no
	// --workspace, no configuration file, and nothing added to the repository:
	// the workspace comes from the unit's state location, and its state is read.
	h.putWorkspace(ledgerWorkspace(gcsLocation(ledger, "ledger-dev/")))
	h.assign(model.Assignment{Principal: carol, CallerType: model.CallerDeveloper, Workspace: ledger, Operations: []model.Operation{model.OpPlan, model.OpDrift}})
	h.applied()
	seen, runsBefore := len(h.dispatcher.Seen()), len(h.runs())
	r = run(carol, "plan", books)
	if r.code != cli.ExitNoChanges || !strings.Contains(r.stderr, "unit ledger/books -> workspace ledger-dev (from state location)") {
		t.Fatalf("carol after onboarding: exit %d\n%s", r.code, r.both)
	}
	got := h.newRuns(runsBefore)
	if len(got) != 1 || got[0].Workspace != ledger || got[0].Status != model.StatusSucceeded || got[0].Requester.Principal != carol ||
		got[0].Requester.CallerType != model.CallerDeveloper {
		t.Fatalf("runs %+v", got)
	}
	if !slices.Contains(h.states.reads(), gcsRef("ledger-dev/books")) {
		t.Error("the new workspace's run did not read its state")
	}
	if d := h.dispatcher.Seen()[seen:]; len(d) != 1 || d[0].Workspace != ledger {
		t.Errorf("dispatches %+v, want one to ledger-dev", d)
	}
	if status, _ := h.apiCall(carol, http.MethodGet, "/v1/whoami", nil); status != http.StatusOK {
		t.Errorf("whoami: %d", status)
	}
	wantResolution(t, "carol, ledger", h.resolve(carol, gcsRef("ledger-dev/books"))[0], ledger, "ok")
	// Another caller learns only that it isn't assigned, not the workspace's name.
	wantResolution(t, "alice, ledger", h.resolve(alice, gcsRef("ledger-dev/books"))[0], "", "not_assigned")
	if r := run(alice, "plan", "--workspace", ledger, books); r.code != cli.ExitAuth {
		t.Errorf("alice in ledger-dev: exit %d\n%s", r.code, r.both)
	}
	// Onboarding gave carol nothing in payments-dev: her plan of its unit is
	// an authorization failure, with no fallback to her own workspace (spec
	// US2 scenario 5), so nothing is dispatched and no state is read.
	touched, dispatched := len(h.states.touched()), len(h.dispatcher.Seen())
	r = run(carol, "plan", "live/network")
	if r.code != cli.ExitAuth || !strings.Contains(r.stderr, "belongs to a workspace you are not assigned to") {
		t.Errorf("carol, payments-dev unit: exit %d\n%s", r.code, r.both)
	}
	if n := len(h.dispatcher.Seen()); n != dispatched {
		t.Errorf("carol's refused plan was dispatched (%d new)", n-dispatched)
	}
	if got := h.touchedUnder(touched, "payments-dev/"); len(got) != 0 {
		t.Errorf("carol's run touched payments-dev state: %v", got)
	}
	// The existing workspace is unaffected.
	if r := run(alice, "plan", "live/network"); r.code != cli.ExitNoChanges {
		t.Errorf("alice after onboarding: exit %d", r.code)
	}

	// A change: the workspace gains state in an Azure container it shares, by
	// prefix. Before the apply the unit is not onboarded; after it, it is, and
	// a key just outside the prefix still isn't.
	h.write("ledger/archive/main.tf", archiveUnit)
	archive := h.abs("ledger/archive")
	azureRef := func(key string) model.StateRef {
		return model.StateRef{Backend: model.BackendAzureRM, Account: "specplanledger", Container: "tfstate", Key: key}
	}
	if r := run(carol, "plan", archive); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "not onboarded") {
		t.Errorf("archive before the change: exit %d\n%s", r.code, r.both)
	}
	h.putWorkspace(ledgerWorkspace(gcsLocation(ledger, "ledger-dev/"),
		model.StateLocation{Cloud: model.CloudAzure, Backend: model.BackendAzureRM, Account: "specplanledger", Container: "tfstate", Prefix: "ledger-dev/", Workspace: ledger}))
	h.applied()
	r = run(carol, "plan", archive)
	if r.code != cli.ExitChanges || !strings.Contains(r.stderr, "unit ledger/archive -> workspace ledger-dev (from state location)") ||
		!strings.Contains(r.stdout, "terraform_data.archive will be created") {
		t.Errorf("archive after the change: exit %d\n%s", r.code, r.both)
	}
	res := h.resolve(carol, azureRef("ledger-dev/archive.tfstate"), azureRef("ledger-devops/archive.tfstate"), azureRef("ledger-dev"))
	wantResolution(t, "inside the Azure prefix", res[0], ledger, "ok")
	wantResolution(t, "a sibling of the Azure prefix", res[1], "", "not_onboarded")
	wantResolution(t, "the Azure prefix without its slash", res[2], "", "not_onboarded")

	// Scenario 5: the workspace is removed and applied. Assignments are read on
	// every request, so carol is refused at once, before the registry cache
	// expires, and nothing is dispatched.
	h.offboard(ledger)
	seen = len(h.dispatcher.Seen())
	for _, args := range [][]string{{"plan", books}, {"plan", "--workspace", ledger, books}} {
		if r := run(carol, args...); r.code != cli.ExitAuth {
			t.Errorf("carol %v right after offboarding: exit %d\n%s", args, r.code, r.both)
		}
	}
	h.applied()
	wantResolution(t, "alice, ledger after offboarding", h.resolve(alice, gcsRef("ledger-dev/books"))[0], "", "not_onboarded")
	if r := run(alice, "plan", books); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "not onboarded") {
		t.Errorf("alice after offboarding: exit %d\n%s", r.code, r.both)
	}
	// An assignment a partial apply left behind gets nothing: the workspace is
	// not onboarded, so the request is refused before anything is dispatched,
	// and the refusal is recorded.
	h.assign(model.Assignment{Principal: carol, CallerType: model.CallerDeveloper, Workspace: ledger, Operations: []model.Operation{model.OpPlan}})
	audits := len(h.audits())
	r = run(carol, "plan", "--workspace", ledger, books)
	if r.code != cli.ExitDenied || !strings.Contains(r.stderr, "not registered on this platform") {
		t.Errorf("leftover assignment: exit %d\n%s", r.code, r.both)
	}
	for _, d := range h.dispatcher.Seen()[seen:] {
		if d.Workspace == ledger {
			t.Errorf("a run was dispatched to the removed workspace: %+v", d)
		}
	}
	refused := false
	for _, a := range h.audits()[audits:] {
		if a.Principal == carol && a.Decision == "not_onboarded" && a.Status == model.StatusRejected {
			refused = true
		}
	}
	if !refused {
		t.Error("no audit record of the refusal for a removed workspace")
	}
	h.unassign(carol, ledger)
	h.checkInvariants(outs...)
}

// Scenarios 2 and 3: two workspaces share one bucket, each by its own prefix.
// The registry resolves each key to its owner by prefix, with nothing just
// outside a prefix owned; each workspace's runner plans only units whose state
// is under its own prefixes, whatever workspace the caller names, and never
// reads the other's state. A registry that a broken apply left overlapping
// fails closed: nothing is resolved or planned until it is fixed.
func TestWorkspaceSharedBucketPrefixScoping(t *testing.T) {
	h := newDevHarness(t)
	h.statePrefixes = []string{"payments-dev/", "network-prod/"}
	var outs []cliResult
	run := func(a *cli.App, args ...string) cliResult {
		r := h.iacWith(a, args...)
		outs = append(outs, r)
		return r
	}
	// A caller that skips the CLI's checks and names the workspace itself, as
	// one calling the API directly would.
	bypass := func(token string) *cli.App {
		a := h.app(token)
		a.Checker = allowAll{}
		return a
	}

	// Scenario 3, the registry: longest prefix, and a prefix is a path prefix
	// only with its slash.
	res := h.resolve(alice, gcsRef("payments-dev/app"), gcsRef("network-prod/core"), gcsRef("payments-devx/app"),
		gcsRef("payments-dev"), gcsRef("other/payments-dev/app"),
		model.StateRef{Backend: model.BackendGCS, Bucket: sampleState + "-copy", Key: "payments-dev/app"})
	wantResolution(t, "own prefix", res[0], "payments-dev", "ok")
	wantResolution(t, "the other workspace's prefix", res[1], "", "not_assigned")
	wantResolution(t, "a sibling of the prefix", res[2], "", "not_onboarded")
	wantResolution(t, "the prefix without its slash", res[3], "", "not_onboarded")
	wantResolution(t, "the prefix further down", res[4], "", "not_onboarded")
	wantResolution(t, "the same key in another bucket", res[5], "", "not_onboarded")
	wantResolution(t, "bob, his prefix", h.resolve(bob, gcsRef("network-prod/core"))[0], "network-prod", "ok")

	// Each workspace plans its own units in the shared bucket.
	touched := len(h.states.touched())
	if r := run(h.app(bob), "plan", "network-prod/core"); r.code != cli.ExitNoChanges {
		t.Fatalf("bob, network-prod: exit %d\n%s", r.code, r.both)
	}
	if got := h.touchedUnder(touched, "payments-dev/"); len(got) != 0 {
		t.Errorf("a network-prod run touched payments-dev state: %v", got)
	}
	if !slices.Contains(h.states.reads(), gcsRef("network-prod/core")) {
		t.Error("network-prod's run did not read its own state")
	}

	// Scenario 2: each workspace's runner is asked, with the workspace named by
	// the caller, to plan a unit whose state is the other's: in the shared
	// bucket, just outside its own prefix, or reached with a ".." segment. Each
	// is denied by the location rule, and none of the other's state is read.
	h.write("live/sneaky/main.tf", strings.ReplaceAll(booksUnit, "ledger-dev/books", "network-prod/core"))
	h.write("live/sibling/main.tf", strings.ReplaceAll(booksUnit, "ledger-dev/books", "payments-devx/core"))
	h.write("live/dotdot/main.tf", strings.ReplaceAll(booksUnit, "ledger-dev/books", "payments-dev/../network-prod/core"))
	for _, tc := range []struct {
		token, workspace, unit, other, want string
	}{
		{alice, "payments-dev", "live/sneaky", "network-prod/", `not registered to workspace "payments-dev"`},
		{alice, "payments-dev", "live/sibling", "payments-devx/", `not registered to workspace "payments-dev"`},
		{alice, "payments-dev", "live/dotdot", "network-prod/", "could not be determined"},
		// The unit whose state holds the planted secret, claimed for network-prod.
		{bob, "network-prod", "live/app", "payments-dev/", `not registered to workspace "network-prod"`},
	} {
		touched := len(h.states.touched())
		seen := len(h.runs())
		// One argument: iacWith treats a separate "network-prod..." as a path.
		r := run(bypass(tc.token), "plan", "--workspace="+tc.workspace, h.abs(tc.unit))
		if r.code != cli.ExitDenied || !strings.Contains(r.both, tc.want) {
			t.Errorf("%s plans %s in %s: exit %d\n%s", tc.token, tc.unit, tc.workspace, r.code, r.both)
		}
		for _, run := range h.newRuns(seen) {
			if o := outcomeOf(t, h.chunks(run)); o.Status != model.StatusDenied || o.Denial == nil || o.Denial.Check != "location_rule" {
				t.Errorf("%s: outcome %+v", tc.unit, o)
			}
		}
		if got := h.touchedUnder(touched, tc.other); len(got) != 0 {
			t.Errorf("%s in %s touched the other state: %v", tc.unit, tc.workspace, got)
		}
	}

	// A broken apply registers a workspace whose prefix overlaps payments-dev's,
	// inside it or around it. Ownership is then ambiguous, so the API refuses
	// every lookup and every run until the registry is fixed: nothing is
	// dispatched and no state is read.
	for _, prefix := range []string{"payments-dev/app/", ""} {
		h.putWorkspace(model.Workspace{Name: "intruder", StateLocations: []model.StateLocation{gcsLocation("intruder", prefix)},
			RunnerRef: "dev-harness", IdentityRef: "dev-harness"})
		h.assign(model.Assignment{Principal: mallory, CallerType: model.CallerDeveloper, Workspace: "intruder", Operations: []model.Operation{model.OpPlan}})
		h.applied()
		seen, touched := len(h.dispatcher.Seen()), len(h.states.touched())
		for _, tc := range []struct {
			app  *cli.App
			args []string
		}{
			{bypass(mallory), []string{"plan", "--workspace", "intruder", h.abs("live/app")}},
			{h.app(mallory), []string{"plan", h.abs("live/app")}},
			{h.app(alice), []string{"plan", "live/app"}},
		} {
			if r := run(tc.app, tc.args...); r.code == cli.ExitChanges || r.code == cli.ExitNoChanges {
				t.Errorf("prefix %q, %v: exit %d\n%s", prefix, tc.args, r.code, r.both)
			}
		}
		if status, body := h.apiCall(alice, http.MethodPost, "/v1/workspaces:resolve",
			map[string]any{"locations": []map[string]string{{"backend": "gcs", "bucket": sampleState, "key": "payments-dev/app"}}}); status == http.StatusOK {
			t.Errorf("prefix %q: resolve answered %s", prefix, body)
		}
		if d := h.dispatcher.Seen()[seen:]; len(d) != 0 {
			t.Errorf("prefix %q: dispatched %+v", prefix, d)
		}
		if got := h.states.touched()[touched:]; len(got) != 0 {
			t.Errorf("prefix %q: state touched %v", prefix, got)
		}
		h.offboard("intruder")
		h.applied()
	}
	if r := run(h.app(alice), "plan", "live/network"); r.code != cli.ExitNoChanges {
		t.Errorf("after the registry was fixed: exit %d\n%s", r.code, r.both)
	}
	h.checkInvariants(outs...)
}

// Scenario 6 from a workspace onboarded later: a unit of ledger-dev that depends
// on a payments-dev unit, planned by a developer who has no access to
// payments-dev, is rejected with a message saying how to add stand-in outputs,
// by the CLI and, for a caller that skips the CLI, by ledger-dev's runner. With
// stand-ins it plans on them. No payments-dev state is read at any point.
// (TestLocalCrossWorkspaceDependency covers payments-dev depending on
// network-prod.)
func TestWorkspaceDependencyOnAnotherWorkspace(t *testing.T) {
	h := newDevHarness(t)
	h.putWorkspace(ledgerWorkspace(gcsLocation(ledger, "ledger-dev/")))
	h.assign(model.Assignment{Principal: carol, CallerType: model.CallerDeveloper, Workspace: ledger, Operations: []model.Operation{model.OpPlan}})
	h.statePrefixes = []string{"ledger-dev/"}
	h.write("ledger/report/terragrunt.hcl", `dependency "network" {
  config_path = "../../live/network"
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "specplan-sample-state", prefix = "ledger-dev/report" }
}

inputs = {
  subnet_id = dependency.network.outputs.subnet_id
}
`)
	h.write("ledger/report/main.tf", `variable "subnet_id" {
  type = string
}

resource "terraform_data" "report" {
  input = var.subnet_id
}
`)
	report := h.abs("ledger/report")

	local := h.iac(carol, "plan", report)
	if local.code != cli.ExitDenied || !strings.Contains(local.stderr, "add mock outputs") {
		t.Errorf("the CLI's check: exit %d\n%s", local.code, local.both)
	}
	if n := len(h.dispatcher.Seen()); n != 0 {
		t.Fatalf("%d runs dispatched after the local check failed", n)
	}

	bypass := h.app(carol)
	bypass.Checker = allowAll{}
	remote := h.iacWith(bypass, "plan", "--workspace", ledger, report)
	if remote.code != cli.ExitDenied {
		t.Errorf("runner: exit %d\n%s", remote.code, remote.both)
	}
	o := outcomeOf(t, h.chunks(h.onlyRun()))
	if o.Status != model.StatusDenied || o.Denial == nil || o.Denial.Check != "location_rule" ||
		!strings.Contains(o.Denial.Message, "add mock outputs") || !strings.Contains(o.Denial.Message, "live/network") {
		t.Errorf("runner outcome %+v", o)
	}

	h.edit("ledger/report/terragrunt.hcl", `config_path = "../../live/network"`, `config_path = "../../live/network"
  mock_outputs = { subnet_id = "mock-subnet-for-ledger" }
  mock_outputs_allowed_terraform_commands = ["plan"]`)
	mocked := h.iac(carol, "plan", report)
	if mocked.code != cli.ExitChanges || !strings.Contains(mocked.stdout, "mock-subnet-for-ledger") || strings.Contains(mocked.stdout, realSubnet) {
		t.Errorf("with mock outputs: exit %d\n%s", mocked.code, mocked.both)
	}
	// checkInvariants also requires that nothing outside ledger-dev/ was touched.
	h.checkInvariants(local, remote, mocked)
}
