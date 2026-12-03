package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

const (
	testWS    = "payments-dev"
	testRunID = "run-0001-abcdef"
	// planted matches the secret in internal/summary/testdata/plan.json.
	planted = "Pl4nted-S3cret-Value-91c2"
)

var testRef = model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/app"}

var testLocations = []model.StateLocation{{
	Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "example-state", Prefix: "payments-dev/", Workspace: testWS,
}}

// tarZst builds a bundle from a map of path to content.
func tarZst(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(files[n])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[n])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// trace records the order of everything that matters to the gate order.
type trace struct {
	mu     sync.Mutex
	events []string
}

func (tr *trace) add(e string) {
	tr.mu.Lock()
	tr.events = append(tr.events, e)
	tr.mu.Unlock()
}

func (tr *trace) all() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.events)
}

type fakeChecker struct {
	tr       *trace
	proc     *fakeProc
	findings []apierr.Finding
	err      error
	sawGit   bool
	// depTargets are the dependency targets the check reports through
	// Options.SameWorkspace, as the real check does for every dependency block.
	depTargets []string
}

func (c *fakeChecker) Check(root string, _ model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error) {
	c.tr.add("sourcecheck")
	for _, d := range c.depTargets {
		if opts.SameWorkspace == nil {
			c.tr.add("VIOLATION: no SameWorkspace predicate")
		} else {
			opts.SameWorkspace(d)
		}
	}
	if n := c.proc.count(); n != 0 {
		c.tr.add("VIOLATION: tool ran before the source check")
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		c.sawGit = true
	}
	return sourcecheck.Result{Findings: c.findings}, c.err
}

type fakeLocator struct {
	tr      *trace
	units   []locate.Unit
	findErr error
	ref     model.StateRef
	// refs, when set, gives a unit directory its own state location.
	refs   map[string]model.StateRef
	refErr error
	// refErrs, when set, fails the state location of one unit directory.
	refErrs  map[string]error
	doRender bool
	// finds records each FindUnits call as "scope all=<bool>".
	finds []string
}

func (l *fakeLocator) FindUnits(_, scope string, all bool) ([]locate.Unit, error) {
	l.tr.add("find-units")
	l.finds = append(l.finds, fmt.Sprintf("%s all=%v", scope, all))
	if l.findErr != nil {
		return nil, l.findErr
	}
	if !all && l.units != nil {
		// The unit at scope, as locate.FindUnits returns it.
		for _, u := range l.units {
			if u.Dir == scope {
				return []locate.Unit{u}, nil
			}
		}
	}
	if l.units != nil {
		return l.units, nil
	}
	return []locate.Unit{{Dir: scope, Terragrunt: true}}, nil
}

func (l *fakeLocator) StateRef(ctx context.Context, root string, u locate.Unit, r locate.Renderer) (model.StateRef, error) {
	l.tr.add("state-ref")
	if l.doRender && u.Terragrunt {
		if _, _, err := r.Render(ctx, root, u.Dir); err != nil {
			return model.StateRef{}, err
		}
	}
	if l.refErr != nil {
		return model.StateRef{}, l.refErr
	}
	if err := l.refErrs[u.Dir]; err != nil {
		return model.StateRef{}, err
	}
	if r, ok := l.refs[u.Dir]; ok {
		return r, nil
	}
	return l.ref, nil
}

// fakeProc plays the tools. It records every command.
type fakeProc struct {
	tr       *trace
	mu       sync.Mutex
	cmds     []Cmd
	planJSON []byte
	// planExit is the plan's exit code; 0 means 2 (changes).
	planExit   int
	planEvents string
	block      bool // plan waits for the context to end
	policyOut  string
	failShow   bool
	// renders maps a unit directory (relative to the bundle root) to its
	// rendered configuration; the default renders no dependencies.
	renders map[string]string
	// before, when set, sees every command as it starts.
	before func(ctx context.Context, c Cmd)
	// gitleaksOut is the report the fake gitleaks writes; empty means no
	// findings.
	gitleaksOut string
	// initialised, when set, is called with the working directory of each
	// init that is not a preparation, as OpenTofu would record the backend
	// there (fixture.recordBackend).
	initialised func(dir string)
	// validateOut, when set, is what validate prints, exiting 1.
	validateOut string
	// planFor, when set, is what the plan of a unit does, by the base name of
	// its directory, in place of planEvents and planExit.
	planFor map[string]fakePlan
	// staticInitErr, when set, fails the static tier's init with it.
	staticInitErr string
}

// fakePlan is what a fake plan prints and how it exits.
type fakePlan struct {
	events, stderr string
	exit           int
}

// isStatic reports whether c is a command of the static tier (static.go):
// Terragrunt preparing a unit for it, init with no backend, or validate.
func isStatic(c Cmd) bool {
	return strings.HasPrefix(filepath.Base(envValue(c.Env, "TG_TF_PATH")), staticShimName) ||
		slices.Contains(c.Args, "-backend=false") || sub(c) == "validate"
}

// isScanner reports whether c is the secret scanner, which is not a tool
// that evaluates submitted code and may run before the source check.
func isScanner(c Cmd) bool { return filepath.Base(c.Path) == "gitleaks" }

// count returns how many tool processes (not counting the scanner) started.
func (f *fakeProc) count() int { return len(f.commands()) }

// commands returns the tool processes, not counting the scanner.
func (f *fakeProc) commands() []Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Cmd
	for _, c := range f.cmds {
		if !isScanner(c) {
			out = append(out, c)
		}
	}
	return out
}

// scans returns the scanner processes.
func (f *fakeProc) scans() []Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Cmd
	for _, c := range f.cmds {
		if isScanner(c) {
			out = append(out, c)
		}
	}
	return out
}

// sub is the subcommand c runs. Terragrunt preparing a unit for its static
// check (static.go) asks for `plan` but runs nothing: it is "prepare-static".
func sub(c Cmd) string {
	if strings.HasPrefix(filepath.Base(envValue(c.Env, "TG_TF_PATH")), staticShimName) {
		return "prepare-static"
	}
	args := c.Args
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[i+1:]
	}
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func (f *fakeProc) Run(ctx context.Context, c Cmd) (ProcResult, error) {
	f.mu.Lock()
	f.cmds = append(f.cmds, c)
	f.mu.Unlock()
	name := filepath.Base(c.Path) + ":" + sub(c)
	if isStatic(c) && sub(c) == "init" {
		name += "-static"
	}
	f.tr.add("proc:" + name)
	if f.before != nil {
		f.before(ctx, c)
	}
	switch {
	case filepath.Base(c.Path) == "gitleaks":
		// The scanner, as redact.Gitleaks starts it: the report goes where
		// --report-path says.
		report := ""
		for i, a := range c.Args {
			if a == "--report-path" && i+1 < len(c.Args) {
				report = c.Args[i+1]
			}
		}
		out := f.gitleaksOut
		if out == "" {
			out = "[]"
		}
		if report == "" {
			return ProcResult{ExitCode: 1}, nil
		}
		if err := os.WriteFile(report, []byte(out), 0o600); err != nil {
			return ProcResult{}, err
		}
		return ProcResult{}, nil
	case strings.Contains(c.Path, "conftest"):
		out := f.policyOut
		if out == "" {
			out = `[{"filename":"-","namespace":"main","successes":1}]`
		}
		return ProcResult{Stdout: []byte(out)}, nil
	case sub(c) == "render":
		for dir, out := range f.renders {
			if strings.HasSuffix(c.Dir, string(filepath.Separator)+filepath.FromSlash(dir)) {
				return ProcResult{Stdout: []byte(out)}, nil
			}
		}
		return ProcResult{Stdout: []byte(`{"remote_state":{}}`)}, nil
	case sub(c) == "validate":
		if f.validateOut != "" {
			return ProcResult{ExitCode: 1, Stdout: []byte(f.validateOut)}, nil
		}
		return ProcResult{Stdout: []byte(`{"format_version":"1.0","valid":true,"error_count":0,"warning_count":0,"diagnostics":[]}`)}, nil
	case sub(c) == "init" && slices.Contains(c.Args, "-backend=false"):
		// The static tier's init: no backend is recorded.
		if f.staticInitErr != "" {
			return ProcResult{ExitCode: 1, Stderr: []byte(f.staticInitErr)}, nil
		}
		return ProcResult{}, nil
	case sub(c) == "init":
		if shim := envValue(c.Env, "TG_TF_PATH"); strings.HasPrefix(filepath.Base(shim), generateShimName) {
			// Terragrunt preparing the unit in place: it runs the stand-in
			// for OpenTofu in the unit's directory.
			cmd := exec.CommandContext(ctx, shim, "init") // #nosec G204 -- the runner's own shim
			cmd.Dir, cmd.Env = c.Dir, []string{"PATH=/usr/bin:/bin"}
			if out, err := cmd.CombinedOutput(); err != nil {
				return ProcResult{ExitCode: 1, Stderr: out}, nil
			}
			return ProcResult{}, nil
		}
		if f.initialised != nil {
			f.initialised(c.Dir)
		}
		return ProcResult{}, nil
	case sub(c) == "prepare-static":
		// Terragrunt preparing the unit for its static check: it runs the
		// stand-in for OpenTofu in the unit's directory.
		cmd := exec.CommandContext(ctx, envValue(c.Env, "TG_TF_PATH"), "plan") // #nosec G204 -- the runner's own shim
		cmd.Dir, cmd.Env = c.Dir, []string{"PATH=/usr/bin:/bin"}
		if out, err := cmd.CombinedOutput(); err != nil {
			return ProcResult{ExitCode: 1, Stderr: out}, nil
		}
		return ProcResult{}, nil
	case sub(c) == "plan":
		if f.block {
			<-ctx.Done()
			return ProcResult{}, ctx.Err()
		}
		if b, ok := f.planFor[filepath.Base(c.Dir)]; ok {
			if c.Stdout != nil {
				_, _ = io.WriteString(c.Stdout, b.events)
			}
			return ProcResult{ExitCode: b.exit, Stderr: []byte(b.stderr)}, nil
		}
		ev := f.planEvents
		if ev == "" {
			ev = `{"type":"version","@message":"OpenTofu 1.13.9"}
{"type":"refresh_complete","@message":"terraform_data.db: Refresh complete [id=` + planted + `]","hook":{"resource":{"addr":"terraform_data.db"}}}
{"type":"planned_change","@message":"terraform_data.db: Plan to update","change":{"resource":{"addr":"terraform_data.db"},"action":"update"}}
{"type":"change_summary","@message":"Plan: 1 to add","changes":{"add":1,"change":1,"remove":1,"import":0}}
`
		}
		if c.Stdout != nil {
			_, _ = io.WriteString(c.Stdout, ev)
		}
		exit := f.planExit
		if exit == 0 {
			exit = 2
		}
		if exit == -1 {
			exit = 0
		}
		return ProcResult{ExitCode: exit, Stderr: []byte("Error: raw stderr " + planted)}, nil
	case sub(c) == "show":
		if f.failShow {
			return ProcResult{ExitCode: 1, Stderr: []byte("Error: show failed for " + planted)}, nil
		}
		return ProcResult{Stdout: f.planJSON}, nil
	case sub(c) == "providers":
		return ProcResult{Stdout: []byte(`{"format_version":"1.0","provider_schemas":{}}`)}, nil
	}
	return ProcResult{ExitCode: 1}, nil
}

// fixture is one pipeline run against fakes.
type fixture struct {
	t        *testing.T
	tr       *trace
	blobs    *memory.BlobStore
	secrets  *memory.SecretStore
	identity iface.RunnerIdentity
	checker  *fakeChecker
	locator  *fakeLocator
	proc     *fakeProc
	scanner  redact.Scanner
	cfg      Config
	req      model.RunRequest
	bundle   map[string]string
	noBundle bool
	rawReq   []byte
	log      *slog.Logger
	// ctx, when set, is the run's context.
	ctx context.Context
	// runBlobs, when set, is the store the run itself uses; f.blobs still
	// holds everything, so a wrapper can inject faults.
	runBlobs iface.BlobStore
	// chown, when set, is Deps.ChownTree.
	chown func(dir string) error
	// backendOverride, when set, is the backend the fake init records, in
	// place of the approved one (recordBackend).
	backendOverride map[string]any
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	tr := &trace{}
	proc := &fakeProc{tr: tr}
	planJSON, err := os.ReadFile("../summary/testdata/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	proc.planJSON = planJSON
	f := &fixture{
		t:        t,
		tr:       tr,
		blobs:    memory.NewBlobStore(),
		secrets:  memory.NewSecretStore(map[string][]byte{"api-token": []byte("tok/en+with space&x=1"), "db-password": []byte(planted)}),
		identity: memory.NewRunnerIdentity(testRef),
		checker:  &fakeChecker{tr: tr, proc: proc},
		locator:  &fakeLocator{tr: tr, ref: testRef, doRender: true},
		proc:     proc,
		// The real scanner type, started through the fake tool runner, as
		// production starts it (pipeline.scannerFor).
		scanner: redact.Gitleaks{Binary: "/opt/tools/gitleaks", TempDir: t.TempDir()},
		cfg: Config{
			Workspace:   testWS,
			RunID:       testRunID,
			Locations:   testLocations,
			Credentials: map[string]string{"TF_VAR_api_token": "api-token", "TF_VAR_db_password": "db-password"},
			Timeout:     time.Minute,
			WorkDir:     t.TempDir(),
			Tools:       Tools{Tofu: "/opt/tools/tofu", Terragrunt: "/opt/tools/terragrunt", Conftest: "/opt/tools/conftest", Gitleaks: "/opt/tools/gitleaks"},
			MirrorDir:   "/opt/specplan/providers",
			Environ:     []string{"TF_CLI_ARGS=-lock=true", "TF_CLI_ARGS_plan=-lock=true", "TG_TF_PATH=/evil", "HTTPS_PROXY=http://proxy:3128", "TF_LOG=trace", "SECRET_OF_RUNNER=x"},
		},
		req: model.RunRequest{
			RunID: testRunID, Workspace: testWS, Operation: model.RunPlan, Scope: "app",
			HasBundle: true, CallerType: model.CallerDeveloper,
		},
		bundle: map[string]string{
			"app/terragrunt.hcl": "remote_state {}\n",
			"app/main.tf":        "resource \"terraform_data\" \"db\" {}\n",
		},
	}
	proc.initialised = f.recordBackend
	return f
}

// recordBackend plays OpenTofu's record of the backend init configured in dir:
// the runner's local override when it wrote one there, otherwise the state
// location the fake locator gives the unit. backendOverride, when set, is
// recorded instead.
func (f *fixture) recordBackend(dir string) {
	f.t.Helper()
	var backend map[string]any
	if b, err := os.ReadFile(filepath.Join(dir, localBackendFile)); err == nil { // #nosec G304 -- test file
		_, cfg, err := backendInFile(b, localBackendFile)
		if err != nil {
			f.t.Fatal(err)
		}
		backend = map[string]any{"type": "local", "config": map[string]any{"path": cfg["path"], "workspace_dir": nil}}
	} else {
		rel, err := filepath.Rel(filepath.Join(f.cfg.WorkDir, "bundle"), dir)
		if err != nil {
			f.t.Fatal(err)
		}
		ref, ok := f.locator.refs[filepath.ToSlash(rel)]
		if !ok {
			ref = f.locator.ref
		}
		backend = savedRecord(ref)
	}
	if f.backendOverride != nil {
		backend = f.backendOverride
	}
	data, err := json.Marshal(map[string]any{"version": 3, "backend": backend})
	if err != nil {
		f.t.Fatal(err)
	}
	// Where the fake download put an initialised directory in Terragrunt's
	// cache, init ran there; otherwise in the unit.
	dirs := []string{}
	if work, err := cacheWorkDirs(filepath.Join(dir, tgCache)); err == nil {
		for _, w := range work {
			dirs = append(dirs, filepath.Join(w.Root, filepath.FromSlash(w.WorkDir)))
		}
	}
	if len(dirs) == 0 {
		dirs = []string{dir}
	}
	for _, d := range dirs {
		must(f.t, os.MkdirAll(filepath.Join(d, ".terraform"), 0o750))
		must(f.t, os.WriteFile(filepath.Join(d, ".terraform", "terraform.tfstate"), data, 0o600))
	}
}

// savedRecord is the backend part of OpenTofu's record for a state location.
func savedRecord(ref model.StateRef) map[string]any {
	switch ref.Backend {
	case model.BackendAzureRM:
		return map[string]any{"type": "azurerm", "hash": 1, "config": map[string]any{
			"storage_account_name": ref.Account, "container_name": ref.Container, "key": ref.Key,
			"use_azuread_auth": true, "access_key": nil, "endpoint": nil, "use_msi": nil,
		}}
	default:
		return map[string]any{"type": "gcs", "hash": 1, "config": map[string]any{
			"bucket": ref.Bucket, "prefix": ref.Key, "credentials": nil, "access_token": nil,
			"impersonate_service_account": nil, "storage_custom_endpoint": nil,
		}}
	}
}

type noopScanner struct{}

func (noopScanner) Scan(context.Context, []string) ([]string, error) { return nil, nil }

func (f *fixture) run() (model.RunOutcome, error) {
	f.t.Helper()
	ctx := context.Background()
	if f.ctx != nil {
		ctx = f.ctx
	}
	req := f.rawReq
	if req == nil {
		var err error
		if req, err = json.Marshal(f.req); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true); err != nil {
		f.t.Fatal(err)
	}
	if !f.noBundle {
		if err := f.blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(f.t, f.bundle)), true); err != nil {
			f.t.Fatal(err)
		}
	}
	var blobs iface.BlobStore = f.blobs
	if f.runBlobs != nil {
		blobs = f.runBlobs
	}
	return Run(ctx, f.cfg, Deps{
		Blobs: blobs, Secrets: f.secrets, Identity: f.identity,
		Checker: f.checker, Locator: f.locator, Proc: f.proc, Scanner: f.scanner, Log: f.log,
		ChownTree: f.chown,
	})
}

// chunks returns every chunk the run wrote, in order.
func (f *fixture) chunks() []model.OutputChunk {
	f.t.Helper()
	ctx := context.Background()
	keys, err := f.blobs.List(ctx, model.ChunkPrefix(testWS, testRunID), "")
	if err != nil {
		f.t.Fatal(err)
	}
	var out []model.OutputChunk
	for _, k := range keys {
		rc, err := f.blobs.Get(ctx, k)
		if err != nil {
			f.t.Fatal(err)
		}
		var c model.OutputChunk
		if err := json.NewDecoder(rc).Decode(&c); err != nil {
			f.t.Fatal(err)
		}
		if err := rc.Close(); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func (f *fixture) chunksOf(kind model.ChunkKind) []model.OutputChunk {
	var out []model.OutputChunk
	for _, c := range f.chunks() {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

// assertStatusLast checks chunk indexes run from 0 without gaps, that exactly one
// status chunk exists, that it is last, and that it matches the outcome.
func (f *fixture) assertStatusLast(want model.RunOutcome) {
	f.t.Helper()
	cs := f.chunks()
	if len(cs) == 0 {
		f.t.Fatal("no chunks written")
	}
	statuses := 0
	for i, c := range cs {
		if c.Index != i {
			f.t.Errorf("chunk %d has index %d", i, c.Index)
		}
		if c.Kind == model.ChunkStatus {
			statuses++
		}
	}
	last := cs[len(cs)-1]
	if statuses != 1 || last.Kind != model.ChunkStatus {
		f.t.Fatalf("want exactly one status chunk, last; got %d, last kind %q", statuses, last.Kind)
	}
	var got model.RunOutcome
	if err := json.Unmarshal([]byte(last.Body), &got); err != nil {
		f.t.Fatal(err)
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		f.t.Errorf("status chunk = %s, want %s", gb, wb)
	}
}
