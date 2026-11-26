package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

const (
	e2eAPIToken      = "tok/en+with space&x=1"  // #nosec G101 -- a fake secret planted on purpose
	e2eGenericSecret = "q8Zr3xVt9LmPw2Ks7Hd4Yb" // #nosec G101 -- a fake secret planted on purpose
)

// recordingChecker wraps a source check and records that it ran, so the tests
// also prove ordering against real tools.
type recordingChecker struct {
	check SourceChecker
	ran   bool
}

func (c *recordingChecker) Check(root string, catalog model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error) {
	c.ran = true
	return c.check.Check(root, catalog, opts)
}

// missedBySourceCheck allows everything. It is used only to test the layers
// behind the source check on a bundle the real check denies.
var missedBySourceCheck = SourceCheckFunc(func(string, model.ApprovedCatalog, sourcecheck.Options) (sourcecheck.Result, error) {
	return sourcecheck.Result{}, nil
})

// filesFromDirs reads fixture directories into one bundle; later directories
// replace files of earlier ones.
func filesFromDirs(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			b, err := os.ReadFile(p) // #nosec G304 G122 -- a fixture directory in the repository
			files[filepath.ToSlash(rel)] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

var e2eUnits = []string{"existing", "newunit", "tggen", "usesdep"}

// e2eRun is one run with the real location extraction and the real OpenTofu,
// Terragrunt, conftest, and gitleaks binaries against the in-memory host.
//
// There is no cloud here, so no unit can read a real backend: the identity
// reports every state object as missing and each unit is planned on the in-run
// local backend. For `existing` the state file is planted at that backend's path
// first, which is how its plan comes to read state with secrets in it.
type e2eRun struct {
	work    string
	outcome model.RunOutcome
	fixture *fixture
}

func runE2E(t *testing.T, files map[string]string, checker SourceChecker) e2eRun {
	t.Helper()
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	ct := testtools.Require(t, "conftest")
	testtools.Require(t, "git") // Terragrunt's get_repo_root runs it
	ctx := context.Background()
	policyDir, err := filepath.Abs("../../policies/plan")
	if err != nil {
		t.Fatal(err)
	}

	work := t.TempDir()
	// Units are planned in sorted order, and `existing` sorts first.
	_, seedPath := unitPaths(work, 0)
	if err := os.MkdirAll(filepath.Dir(seedPath), 0o755); err != nil { // #nosec G301 -- test temp dir
		t.Fatal(err)
	}
	seed, err := os.ReadFile("testdata/e2e/seed/existing-state.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seedPath, seed, 0o600); err != nil { // #nosec G703 -- test temp dir
		t.Fatal(err)
	}

	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{
		RunID: testRunID, Workspace: testWS, Operation: model.RunPlan, Scope: ".", Units: e2eUnits,
		HasBundle: true, CallerType: model.CallerLocalAgent,
	})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))

	cfg := Config{
		Workspace: testWS, RunID: testRunID, Locations: testLocations,
		Credentials: map[string]string{"TF_VAR_db_password": "db-password", "TF_VAR_api_token": "api-token"},
		Timeout:     3 * time.Minute,
		WorkDir:     work,
		Tools:       Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl, Conftest: ct},
		MirrorDir:   t.TempDir(), // the fixtures use only built-in resources
		PolicyDir:   policyDir,   // the starter policy warns on any destroy
		Environ:     []string{"TF_CLI_ARGS_plan=-lock=true", "TF_LOG=trace", "TG_TF_PATH=/nonexistent"},
	}
	deps := Deps{
		Blobs:    blobs,
		Secrets:  memory.NewSecretStore(map[string][]byte{"db-password": []byte(planted), "api-token": []byte(e2eAPIToken)}),
		Identity: memory.NewRunnerIdentity(),
		Checker:  checker,
		Locator:  locatePackage{},
		Proc:     OSProc{},
		Scanner:  redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
		Log:      slog.New(slog.NewTextHandler(testWriter{t}, nil)),
	}
	got, err := Run(ctx, cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, blobs: blobs}
	f.assertStatusLast(got)
	if testing.Verbose() || t.Failed() {
		for _, c := range f.chunks() {
			if c.Kind != model.ChunkProgress {
				t.Logf("chunk %d %s %s:\n%s", c.Index, c.Kind, c.Unit, c.Body)
			}
		}
	}
	after, _ := os.ReadFile(seedPath) // #nosec G304 -- test temp dir
	if !bytes.Equal(after, seed) {
		// -lock=false, and a plan never writes.
		t.Error("the plan changed the unit's state")
	}
	return e2eRun{work: work, outcome: got, fixture: f}
}

func (r e2eRun) texts() map[string]string {
	out := map[string]string{}
	for _, c := range r.fixture.chunksOf(model.ChunkPlanText) {
		out[c.Unit] = c.Body
	}
	return out
}

func (r e2eRun) wantSucceededWithChanges(t *testing.T) {
	t.Helper()
	got := r.outcome
	if got.Status != model.StatusSucceeded || got.ExitCode == nil || *got.ExitCode != model.ExitChanges || got.PolicyResult != PolicyWarn {
		for _, c := range r.fixture.chunks() {
			t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
		}
		t.Fatalf("outcome = %+v", got)
	}
}

func wantTexts(t *testing.T, texts map[string]string, want map[string][]string) {
	t.Helper()
	for unit, ws := range want {
		for _, w := range ws {
			if !strings.Contains(texts[unit], w) {
				t.Errorf("unit %s plan text lacks %q:\n%s", unit, w, texts[unit])
			}
		}
	}
}

// TestEndToEndRealTools plans four units of a bundle that passes the real source
// check, with the real location extraction and the real tools:
//
//   - existing: a plain root whose state holds a planted secret under a mask, in
//     cleartext in a computed attribute, base64-encoded in a resource being
//     destroyed, and in a sensitive output; and a literal client_secret only
//     gitleaks can know about.
//   - newunit: a Terragrunt unit with remote_state without generate, planned
//     through the no-state rewrite and the tofu shim.
//   - tggen: a Terragrunt unit with a generated backend and a local
//     terraform.source, so it is planned in Terragrunt's cache directory.
//   - usesdep: a Terragrunt unit with a dependency on another workspace's unit,
//     with mock outputs. Its plan must use the mocks and never touch the
//     dependency.
//
// No chunk may contain any planted value in any encoding.
func TestEndToEndRealTools(t *testing.T) {
	checker := &recordingChecker{check: SourceCheckFunc(sourcecheck.Check)}
	r := runE2E(t, filesFromDirs(t, "testdata/e2e/bundle"), checker)
	r.wantSucceededWithChanges(t)
	if !checker.ran {
		t.Fatal("source check did not run")
	}
	f := r.fixture
	chunks := f.chunks()
	wantTexts(t, r.texts(), map[string][]string{
		"existing": {"terraform_data.leaky will be destroyed", "terraform_data.db will be updated in-place",
			"password = (sensitive value)", "conn = (sensitive value)", `region = "westeurope"`, redact.Placeholder},
		"newunit": {"terraform_data.new will be created", `input = "fresh"`},
		"tggen":   {"terraform_data.gen will be created"},
		// The mock, not the dependency's real output.
		"usesdep": {"terraform_data.net will be created", `input = "mock-subnet"`},
	})
	var warned bool
	for _, c := range f.chunksOf(model.ChunkPolicy) {
		if c.Unit == "existing" && strings.Contains(c.Body, "terraform_data.leaky would be destroyed") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("the starter policy's warning is missing from the policy chunks")
	}
	if n := len(f.chunksOf(model.ChunkSummary)); n != len(e2eUnits) {
		t.Errorf("summary chunks = %d, want %d", n, len(e2eUnits))
	}
	// Every unit reported its own exit code in its `done` progress chunk.
	done := map[string]int{}
	for _, c := range f.chunksOf(model.ChunkProgress) {
		var p struct {
			Phase    string `json:"phase"`
			ExitCode *int   `json:"exit_code"`
		}
		if err := json.Unmarshal([]byte(c.Body), &p); err != nil {
			t.Fatal(err)
		}
		if p.Phase == PhaseDone && p.ExitCode != nil {
			done[c.Unit] = *p.ExitCode
		}
	}
	for _, u := range e2eUnits {
		if code, ok := done[u]; !ok || code != model.ExitChanges {
			t.Errorf("unit %s: done exit_code = %d (present %v), want %d", u, code, ok, model.ExitChanges)
		}
	}
	assertNoSecretInChunks(t, chunks, planted, e2eAPIToken, e2eGenericSecret, "real-subnet-from-another-workspace")

	// No unit read a real backend, and each wrote state only inside the run.
	for _, u := range e2eUnits {
		if _, err := os.Stat(filepath.Join(r.work, "bundle", u, localBackendFile)); err != nil {
			t.Errorf("%s was not rewritten to a local backend: %v", u, err)
		}
	}
	// The dependency was never initialised, planned, or read: nothing was
	// generated or cached in its directory.
	entries, err := os.ReadDir(filepath.Join(r.work, "bundle", "other-ws", "network"))
	if err != nil || len(entries) != 2 {
		t.Errorf("the dependency's directory was touched: %v %v", entries, err)
	}
}

// TestEndToEndLayersBehindSourceCheck assumes the source check missed two things
// it normally denies, and proves the layers behind it still hold with real tools:
//
//   - nonsensitive() unmasks a URL-encoded third-party token, as a provider that
//     copies a secret into an unmasked attribute would. The exact-value scrub
//     must remove it in that encoding.
//   - a bundle-supplied .gitleaks.toml and .gitleaksignore try to switch the
//     secret scan off. The scan must still find the literal client_secret.
//
// The same bundle is denied by the real source check.
func TestEndToEndLayersBehindSourceCheck(t *testing.T) {
	files := filesFromDirs(t, "testdata/e2e/bundle", "testdata/e2e/unchecked")

	r := runE2E(t, files, missedBySourceCheck)
	r.wantSucceededWithChanges(t)
	wantTexts(t, r.texts(), map[string][]string{
		"existing": {"terraform_data.api will be created", `region = "westeurope"`, redact.Placeholder},
	})
	assertNoSecretInChunks(t, r.fixture.chunks(), planted, e2eAPIToken, e2eGenericSecret)

	denied := runE2E(t, files, SourceCheckFunc(sourcecheck.Check))
	d := denied.outcome
	if d.Status != model.StatusDenied || d.Denial == nil || d.Denial.Check != string(apierr.CheckSourcePolicy) {
		t.Fatalf("the real source check let the bundle through: %+v", d)
	}
	for _, want := range []string{".gitleaks.toml", ".gitleaksignore", "nonsensitive"} {
		if !strings.Contains(d.Denial.Message, want) {
			t.Errorf("denial does not mention %s: %s", want, d.Denial.Message)
		}
	}
}

// A denied unit (state not registered to the workspace) stops before any
// credential is loaded, with real Terragrunt rendering.
func TestEndToEndLocationRuleRealRender(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: model.RunPlan, Scope: "u", HasBundle: true, CallerType: model.CallerDeveloper})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, map[string]string{
		"u/terragrunt.hcl": `remote_state {
  backend = "gcs"
  config  = { bucket = "example-state", prefix = "other-team/u" }
}
`,
		"u/main.tf": "terraform {\n  backend \"gcs\" {}\n}\n",
	})), true))
	secrets := &countingSecrets{}
	got, err := Run(ctx, Config{
		Workspace: testWS, RunID: testRunID, Locations: testLocations,
		Credentials: map[string]string{"TF_VAR_x": "x"}, WorkDir: t.TempDir(),
		Tools: Tools{Tofu: tofu, Terragrunt: tg}, MirrorDir: t.TempDir(),
	}, Deps{
		Blobs: blobs, Secrets: secrets, Identity: memory.NewRunnerIdentity(),
		Checker: SourceCheckFunc(sourcecheck.Check), Locator: locatePackage{}, Proc: OSProc{}, Scanner: noopScanner{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) {
		t.Fatalf("outcome = %+v", got)
	}
	if secrets.calls != 0 {
		t.Fatal("a credential was loaded for a run denied by the location rule")
	}
}

type countingSecrets struct{ calls int }

func (c *countingSecrets) Get(context.Context, string) ([]byte, error) {
	c.calls++
	return []byte("value"), nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}
