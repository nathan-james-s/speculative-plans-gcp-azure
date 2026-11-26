package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/wire"
)

// These tests run the real CLI against the real Plan API (internal/api) on the
// memory host, built the way cmd/planapi builds it: development tokens, seeded
// workspace and assignment records. Only the runner is a stub: it stands where the
// memory host's dispatch handler is, reads the run's request and bundle the way a
// runner does, and writes output chunks.

const alice = "entra:alice"

// stubRunner records what each dispatched run was given and answers with a plan.
type stubRunner struct {
	t    *testing.T
	host iface.Host // set before the first dispatch
	// gate, when set, holds every run until it is closed, so a test can see what
	// a client knows while the run is still going.
	gate chan struct{}

	mu       sync.Mutex
	requests []model.RunRequest
	bundles  [][]model.ManifestEntry // what bundle.Extract wrote, per run
}

func (r *stubRunner) run(ctx context.Context, workspace, runID string) {
	if r.gate != nil {
		<-r.gate
	}
	read := func(key string) []byte {
		rc, err := r.host.Blobs.Get(ctx, key)
		if err != nil {
			r.t.Errorf("runner: reading %s: %v", key, err)
			return nil
		}
		defer rc.Close()
		data, _ := io.ReadAll(rc)
		return data
	}
	var req model.RunRequest
	if err := json.Unmarshal(read(model.RequestKey(workspace, runID)), &req); err != nil {
		r.t.Errorf("runner: request: %v", err)
	}
	// The run bundle must extract with the runner's own validation.
	m, err := bundle.Extract(bytes.NewReader(read(model.BundleKey(workspace, runID))), r.t.TempDir(), bundle.DefaultLimits())
	if err != nil {
		r.t.Errorf("runner: extracting the run bundle: %v", err)
	}
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.bundles = append(r.bundles, m)
	r.mu.Unlock()

	unit := "."
	if len(req.Units) > 0 {
		unit = req.Units[0]
	}
	exit := model.ExitChanges
	status, _ := json.Marshal(model.RunOutcome{Status: model.StatusSucceeded, ExitCode: &exit, PolicyResult: "pass"})
	chunks := []model.OutputChunk{
		{Kind: model.ChunkProgress, Unit: unit, Body: "init"},
		{Kind: model.ChunkPlanText, Unit: unit, Body: "  # null_resource.a will be created\n"},
		{Kind: model.ChunkPlanText, Unit: unit, Body: "Plan: 1 to add, 0 to change, 0 to destroy.\n"},
		{Kind: model.ChunkSummary, Unit: unit, Body: `{"counts":{"add":1}}`},
		{Kind: model.ChunkPolicy, Unit: unit, Body: `{"result":"pass","messages":["no destroys"]}`},
		{Kind: model.ChunkStatus, Body: string(status)},
	}
	for i, c := range chunks {
		c.Index = i
		data, _ := json.Marshal(c)
		if err := r.host.Blobs.Put(ctx, model.ChunkKey(workspace, runID, i), bytes.NewReader(data), true); err != nil {
			r.t.Errorf("runner: writing chunk %d: %v", i, err)
		}
	}
}

// realAPI is the real Plan API on the memory host.
type realAPI struct {
	t      *testing.T
	url    string
	host   iface.Host
	runner *stubRunner
}

func newRealAPI(t *testing.T) *realAPI {
	t.Helper()
	return newRealAPIBehind(t, nil)
}

// newRealAPIBehind is newRealAPI with front in front of the API's handler, as a
// host's front end (Cloud Run's, say) stands in front of the real one; nil is
// no front end.
func newRealAPIBehind(t *testing.T, front func(http.Handler) http.Handler) *realAPI {
	t.Helper()
	runner := &stubRunner{t: t}
	ready := make(chan struct{})
	cfg := config.API{
		Common: config.Common{Host: config.HostMemory, Profile: "minimal"},
		Limits: config.Limits{RequestsPerMinute: 10000, MaxConcurrentRuns: 50},
	}
	host, err := wire.Host(context.Background(), cfg.Common, func(ctx context.Context, workspace, runID string) {
		<-ready
		runner.run(ctx, workspace, runID)
	})
	if err != nil {
		t.Fatal(err)
	}
	runner.host = host
	close(ready)

	// The seed: one workspace that owns an azurerm state prefix, and alice's
	// assignment to it, validated as cmd/planapi's seed does.
	ws := model.Workspace{Name: "payments", StateLocations: []model.StateLocation{{
		Cloud: model.CloudAzure, Backend: model.BackendAzureRM, Account: "stpayments", Container: "tfstate",
		Prefix: "payments/", Workspace: "payments",
	}}}
	if err := model.ValidateWorkspaces([]model.Workspace{ws}); err != nil {
		t.Fatal(err)
	}
	as := model.Assignment{Principal: alice, CallerType: model.CallerDeveloper, Workspace: "payments", Operations: []model.Operation{model.OpPlan}}
	if err := as.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := iface.PutJSON(ctx, host.Records, iface.KindWorkspace, ws.Name, ws, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := iface.PutJSON(ctx, host.Records, iface.KindAssignment, authz.AssignmentKey(as.Principal, as.Workspace), as, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}

	server, err := api.NewServer(cfg, host, slog.New(slog.NewTextHandler(io.Discard, nil)),
		api.Options{PollInterval: 5 * time.Millisecond, MaxStream: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	if front != nil {
		handler = front(handler)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &realAPI{t: t, url: srv.URL, host: host, runner: runner}
}

// app returns a CLI with its production source check and unit locator, signed in
// as principal with a development token.
func (r *realAPI) app(principal string) *testApp {
	ta := newTestApp(r.t, r.url)
	ta.env["IAC_TOKEN"] = principal
	ta.Checker, ta.Locator = nil, nil // production defaults
	return ta
}

func (r *realAPI) records(kind string, into func(data []byte)) {
	r.t.Helper()
	recs, err := r.host.Records.Query(context.Background(), kind, "")
	if err != nil {
		r.t.Fatal(err)
	}
	for _, rec := range recs {
		into(rec.Data)
	}
}

func (r *realAPI) bundles() []model.Bundle {
	var out []model.Bundle
	r.records(iface.KindBundle, func(data []byte) {
		var b model.Bundle
		if err := json.Unmarshal(data, &b); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, b)
	})
	return out
}

func (r *realAPI) runs() []model.Run {
	var out []model.Run
	r.records(iface.KindRun, func(data []byte) {
		var run model.Run
		if json.Unmarshal(data, &run) == nil && run.ID != "" && run.Workspace != "" {
			out = append(out, run)
		}
	})
	return out
}

var realRepo = map[string]string{ // #nosec G101 -- file names, no credentials
	".gitignore": "*.auto.tfvars\n",
	"live/app/main.tf": `terraform {
  backend "azurerm" {
    storage_account_name = "stpayments"
    container_name       = "tfstate"
    key                  = "payments/app.tfstate"
  }
}

variable "name" {
  type    = string
  default = "app"
}

output "name" {
  value = var.name
}
`,
	"live/app/.terraform.lock.hcl":          "# This file is maintained automatically by \"tofu init\".\n",
	"live/app/prod.tfvars":                  "name = \"prod\"\n",
	"live/app/copy.tfvars":                  "name = \"prod\"\n", // same content as prod.tfvars
	"live/app/secret.auto.tfvars":           "name = \"ignored by git\"\n",
	"live/app/README.md":                    "not infrastructure\n",
	"live/app/.terraform/modules/x.tf":      "cache\n",
	"live/app/.terraform/terraform.tfstate": "{}\n",
}

var realRepoBundled = []string{
	"live/app/.terraform.lock.hcl",
	"live/app/copy.tfvars",
	"live/app/main.tf",
	"live/app/prod.tfvars",
}

// TestPlanAgainstRealAPI runs `iac plan` end to end against the real API: the
// source check and unit discovery run locally, the workspace comes from the real
// workspaces:resolve, the bundle is announced and uploaded in the server's format,
// the run is created and dispatched, and its events and result are read back.
func TestPlanAgainstRealAPI(t *testing.T) {
	r := newRealAPI(t)
	repo := makeRepo(t, realRepo)
	ta := r.app(alice)
	shared := &syncBuffer{}
	ta.Stdout, ta.Stderr = shared, shared

	code := ta.run("plan", filepath.Join(repo, "live", "app"))
	out := shared.String()
	if code != ExitChanges {
		t.Fatalf("exit %d, want %d\n%s", code, ExitChanges, out)
	}

	// The server recorded alice's bundle with exactly the files the CLI selected.
	bundles := r.bundles()
	if len(bundles) != 1 {
		t.Fatalf("server has %d bundle records, want 1", len(bundles))
	}
	b := bundles[0]
	var paths []string
	for _, e := range b.Manifest {
		paths = append(paths, e.Path)
	}
	if !slices.Equal(paths, realRepoBundled) {
		t.Errorf("server manifest %v, want %v", paths, realRepoBundled)
	}
	if b.UploadedBy != alice || b.Digest != bundle.Digest(b.Manifest) || !b.Source.Dirty {
		t.Errorf("bundle record %+v", b)
	}
	// The server stored every file's content under its digest.
	for _, e := range b.Manifest {
		rc, err := r.host.Blobs.Get(context.Background(), model.ContentKey(e.Digest))
		if err != nil {
			t.Errorf("content of %s not stored: %v", e.Path, err)
			continue
		}
		data, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(data) != realRepo[e.Path] {
			t.Errorf("stored content of %s = %q", e.Path, data)
		}
	}
	// Four files, three distinct contents.
	if !strings.Contains(out, "uploading 3 of 4 files") {
		t.Errorf("upload line missing:\n%s", out)
	}

	// The workspace came from the unit's backend block through workspaces:resolve.
	if !strings.Contains(out, "unit live/app -> workspace payments (from state location)") {
		t.Errorf("workspace was not resolved from the state location:\n%s", out)
	}

	// The run exists, belongs to alice, and finished as the runner reported.
	runs := r.runs()
	if len(runs) != 1 {
		t.Fatalf("server has %d runs, want 1", len(runs))
	}
	run := runs[0]
	if run.Workspace != "payments" || run.Operation != model.RunPlan || run.BundleDigest != b.Digest ||
		run.Requester.Principal != alice || run.Scope != "live/app" || !slices.Equal(run.Units, []string{"live/app"}) ||
		run.Status != model.StatusSucceeded || run.ExitCode == nil || *run.ExitCode != model.ExitChanges {
		t.Errorf("run record %+v", run)
	}

	// The runner was handed the same bundle, and it extracts cleanly.
	r.runner.mu.Lock()
	reqs, got := r.runner.requests, r.runner.bundles
	r.runner.mu.Unlock()
	if len(reqs) != 1 || reqs[0].RunID != run.ID || !reqs[0].HasBundle || reqs[0].Scope != "live/app" {
		t.Fatalf("runner requests %+v", reqs)
	}
	if bundle.Digest(got[0]) != b.Digest {
		t.Errorf("the runner's bundle has digest %s, want %s", bundle.Digest(got[0]), b.Digest)
	}

	// The real event stream and result rendered.
	order := []string{"run " + run.ID + " started", "[live/app] init", "=== plan: live/app ===",
		"# null_resource.a will be created", "Plan: 1 to add", "=== policy: live/app ===", "result: pass"}
	pos := -1
	for _, s := range order {
		i := strings.Index(out, s)
		if i < 0 || i < pos {
			t.Fatalf("%q missing or out of order in:\n%s", s, out)
		}
		pos = i
	}
	if strings.Count(out, "will be created") != 1 {
		t.Errorf("duplicated plan text:\n%s", out)
	}

	// A second plan uploads nothing: the server has every content already.
	shared2 := &syncBuffer{}
	ta2 := r.app(alice)
	ta2.Stdout, ta2.Stderr = shared2, shared2
	if code := ta2.run("plan", "--json", "--workspace", "payments", filepath.Join(repo, "live", "app")); code != ExitChanges {
		t.Fatalf("second plan: exit %d\n%s", code, shared2.String())
	}
	if !strings.Contains(shared2.String(), "all 4 files already uploaded") {
		t.Errorf("second plan uploaded again:\n%s", shared2.String())
	}
	if n := len(r.bundles()); n != 1 {
		t.Errorf("%d bundle records after an identical second plan, want 1", n)
	}
	if n := len(r.runs()); n != 2 {
		t.Errorf("%d runs after the second plan, want 2", n)
	}
}

// TestPlanAgainstRealAPIDenials checks that the real server's refusals reach the
// user with the contract's exit codes.
func TestPlanAgainstRealAPIDenials(t *testing.T) {
	r := newRealAPI(t)
	repo := makeRepo(t, realRepo)

	// A caller with no assignment: the bundle is accepted, the run is refused.
	ta := r.app("entra:mallory")
	if code := ta.run("plan", "--workspace", "payments", filepath.Join(repo, "live", "app")); code != ExitAuth {
		t.Errorf("unassigned caller: exit %d, want %d\n%s", code, ExitAuth, ta.err.String())
	}
	if n := len(r.runner.requests); n != 0 {
		t.Errorf("%d runs dispatched for an unassigned caller", n)
	}

	// A token the server does not accept.
	ta = r.app("not-a-dev-token")
	if code := ta.run("plan", "--workspace", "payments", filepath.Join(repo, "live", "app")); code != ExitAuth {
		t.Errorf("bad token: exit %d, want %d\n%s", code, ExitAuth, ta.err.String())
	}
}

// TestLargeBundleIsUploadedInPartsThroughALimitedFrontEnd: a host's front end
// may refuse a request body over a size the API itself accepts (Cloud Run
// answers 413 to an HTTP/1 request over 32 MiB). The CLI sends a bundle's
// missing content in parts of at most uploadPartBytes of file content, so a
// bundle larger than the front end's limit is still uploaded whole, and the
// run gets every file. Scaled down: parts of 1 MiB, a front end refusing
// bodies over 1.5 MiB, a bundle of 5 files of 900 KiB of random text.
func TestLargeBundleIsUploadedInPartsThroughALimitedFrontEnd(t *testing.T) {
	old := uploadPartBytes
	uploadPartBytes = 1 << 20
	t.Cleanup(func() { uploadPartBytes = old })
	const frontLimit = 3 << 19 // 1.5 MiB
	var mu sync.Mutex
	var puts []int64
	r := newRealAPIBehind(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPut {
				mu.Lock()
				puts = append(puts, req.ContentLength)
				mu.Unlock()
			}
			if req.ContentLength > frontLimit {
				http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	files := map[string]string{"live/app/main.tf": realRepo["live/app/main.tf"]}
	for i := range 5 {
		raw := make([]byte, 675<<10) // 900 KiB once base64-encoded
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		files[fmt.Sprintf("live/app/big%d.tf", i)] = "# " + base64.StdEncoding.EncodeToString(raw) + "\n"
	}
	repo := makeRepo(t, files)
	ta := r.app(alice)
	shared := &syncBuffer{}
	ta.Stdout, ta.Stderr = shared, shared
	if code := ta.run("plan", filepath.Join(repo, "live", "app")); code != ExitChanges {
		t.Fatalf("exit %d, want %d\n%s", code, ExitChanges, shared.String())
	}
	mu.Lock()
	defer mu.Unlock()
	var total int64
	for _, n := range puts {
		if n > frontLimit {
			t.Errorf("an upload of %d bytes reached the front end, over its limit of %d", n, frontLimit)
		}
		total += n
	}
	if len(puts) < 3 || total <= frontLimit {
		t.Errorf("%d uploads of %d bytes in all, want the bundle in several parts larger than one request allows", len(puts), total)
	}
	if !strings.Contains(shared.String(), fmt.Sprintf("part %d of %d", len(puts), len(puts))) {
		t.Errorf("no part line in the output:\n%s", shared.String())
	}
	// The run was given every file.
	if len(r.runner.bundles) != 1 || len(r.runner.bundles[0]) != len(files) {
		t.Fatalf("the runner got %v, want one bundle of %d files", r.runner.bundles, len(files))
	}
}

func TestUploadPartsKeepOrderAndBound(t *testing.T) {
	b := &Bundle{Files: []model.ManifestEntry{
		{Path: "a", Digest: "da", Size: 6}, {Path: "b", Digest: "db", Size: 5},
		{Path: "c", Digest: "dc", Size: 12}, {Path: "d", Digest: "dd", Size: 1},
	}}
	got := b.UploadParts([]string{"da", "db", "dc", "dd"}, 10)
	want := [][]string{{"da"}, {"db"}, {"dc"}, {"dd"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parts %v, want %v", got, want)
	}
	got = b.UploadParts([]string{"da", "dd", "db"}, 12)
	want = [][]string{{"da", "dd", "db"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parts %v, want %v", got, want)
	}
	if got := b.UploadParts(nil, 10); len(got) != 0 {
		t.Errorf("parts of nothing: %v", got)
	}
}
