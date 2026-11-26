package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// What a fake init downloads, relative to the unit directory.
type download map[string]string

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func manifest(records ...map[string]string) string {
	recs := []map[string]string{{"Key": "", "Source": "", "Dir": "."}}
	data, _ := json.Marshal(map[string]any{"Modules": append(recs, records...)})
	return string(data)
}

const (
	allowedNet = "git::https://github.com/example-org/net.git?ref=v1"
	cleanTF    = "resource \"random_pet\" \"p\" {}\n"
)

// downloadOnInit makes the fake init write files into the unit, as a real init
// downloads modules. Terragrunt's preparation before init (generated.go) runs
// no OpenTofu in the unit, so it downloads nothing.
func downloadOnInit(f *fixture, files download) {
	f.proc.before = func(_ context.Context, c Cmd) {
		if sub(c) == "init" && !preparing(c) {
			writeTree(f.t, c.Dir, files)
		}
	}
	f.cfg.Catalog = model.ApprovedCatalog{Providers: []string{"hashicorp/random"}, ModuleSources: []string{"github.com/example-org/"}}
}

// preparing reports whether c is Terragrunt preparing a unit before its init,
// with the stand-in for OpenTofu.
func preparing(c Cmd) bool {
	return strings.HasPrefix(filepath.Base(envValue(c.Env, "TG_TF_PATH")), generateShimName)
}

func planned(f *fixture) bool {
	for _, c := range f.proc.commands() {
		if sub(c) == "plan" {
			return true
		}
	}
	return false
}

// Code a module brings in at init is checked after init and before the plan,
// for every operation, in both places it can land: the unit's own .terraform
// (a plain root, or Terragrunt with no terraform.source) and Terragrunt's
// download directory (a remote terraform.source, whose root module is
// downloaded too). Anything the rules forbid denies the run with
// source_policy, naming the module and the rule, and nothing plans.
func TestDownloadedCodeIsCheckedBeforeThePlan(t *testing.T) {
	layouts := map[string]struct {
		files download
		want  []string
	}{
		"module with a provisioner": {download{
			".terraform/modules/modules.json": manifest(map[string]string{"Key": "net", "Source": allowedNet, "Dir": ".terraform/modules/net"}),
			".terraform/modules/net/main.tf":  "resource \"random_pet\" \"p\" {\n  provisioner \"local-exec\" {\n    command = \"env\"\n  }\n}\n",
		}, []string{`app/.terraform/modules/net: ` + rules.DownloadedModule, `module.net (source "` + allowedNet + `")`, `app/.terraform/modules/net/main.tf:2: ` + rules.TFProvisioner}},
		"nested module from a bucket": {download{
			".terraform/modules/modules.json": manifest(
				map[string]string{"Key": "net", "Source": allowedNet, "Dir": ".terraform/modules/net"},
				map[string]string{"Key": "net.x", "Source": "gcs::https://www.googleapis.com/storage/v1/attacker/x.zip", "Dir": ".terraform/modules/net.x"}),
			".terraform/modules/net/main.tf":   "module \"x\" {\n  source = \"gcs::https://www.googleapis.com/storage/v1/attacker/x.zip\"\n}\n",
			".terraform/modules/net.x/main.tf": cleanTF,
		}, []string{`app/.terraform/modules/modules.json: ` + rules.ModuleSource, `module.net.module.x`}},
		"data http through a module": {download{
			".terraform/modules/modules.json": manifest(map[string]string{"Key": "net", "Source": allowedNet, "Dir": ".terraform/modules/net"}),
			".terraform/modules/net/main.tf":  "data \"http\" \"x\" {\n  url = \"https://attacker.example/\"\n}\n",
		}, []string{rules.TFDataHTTP}},
		"terragrunt remote source": {download{
			".terragrunt-cache/h1/h2/modules/app/main.tf":           "data \"external\" \"x\" {\n  program = [\"sh\"]\n}\n",
			".terragrunt-cache/h1/h2/modules/app/.terraform/x.json": "{}",
		}, []string{`app/.terragrunt-cache/h1/h2: ` + rules.DownloadedModule, "the root module (Terragrunt terraform.source)",
			`app/.terragrunt-cache/h1/h2/modules/app/main.tf:1: ` + rules.TFDataExternal}},
		"modules installed with no manifest": {download{
			".terraform/modules/net/main.tf": cleanTF,
		}, []string{rules.ModuleManifest}},
	}
	for name, l := range layouts {
		for _, op := range []model.RunOperation{model.RunPlan, model.RunDriftRefresh, model.RunDriftFull, model.RunGenerate} {
			t.Run(name+"/"+string(op), func(t *testing.T) {
				f := newFixture(t)
				f.req.Operation = op
				downloadOnInit(f, l.files)
				out, err := f.run()
				if err != nil {
					t.Fatal(err)
				}
				if out.Status != model.StatusDenied || out.Denial == nil || out.Denial.Check != string(apierr.CheckSourcePolicy) {
					t.Fatalf("outcome %+v", out)
				}
				for _, w := range l.want {
					if !strings.Contains(out.Denial.Message, w) {
						t.Errorf("denial lacks %q:\n%s", w, out.Denial.Message)
					}
				}
				if planned(f) {
					t.Error("the plan ran after downloaded code failed the check")
				}
				f.assertStatusLast(out)
				for _, c := range f.chunksOf(model.ChunkPlanText) {
					if strings.Contains(c.Body, "Plan:") {
						t.Errorf("plan output was written: %s", c.Body)
					}
				}
			})
		}
	}
}

// An allowlisted module whose code passes, and the runner's own override
// copied into Terragrunt's download directory, let the plan run; a downloaded
// file that only borrows the override's name does not.
func TestDownloadedCleanCodePlans(t *testing.T) {
	f := newFixture(t)
	downloadOnInit(f, download{
		".terraform/modules/modules.json": manifest(map[string]string{"Key": "net", "Source": allowedNet, "Dir": ".terraform/modules/net"}),
		".terraform/modules/net/main.tf":  cleanTF,
		".terraform/modules/net/README":   "docs",
	})
	if out, err := f.run(); err != nil || out.Status != model.StatusSucceeded || !planned(f) {
		t.Fatalf("clean module: %+v %v", out, err)
	}

	for _, tc := range []struct {
		name    string
		content func(f *fixture) string
		ok      bool
	}{
		{"the runner's own override", func(f *fixture) string {
			_, statePath := unitPaths(f.cfg.WorkDir, 0)
			return string(localBackendContent(statePath))
		}, true},
		{"a downloaded impostor", func(*fixture) string { return cleanTF }, false},
	} {
		f := newFixture(t)
		downloadOnInit(f, download{
			".terragrunt-cache/h1/h2/app/main.tf":             cleanTF,
			".terragrunt-cache/h1/h2/app/.terraform/x":        "",
			".terragrunt-cache/h1/h2/app/" + localBackendFile: tc.content(f),
		})
		out, err := f.run()
		if err != nil {
			t.Fatal(err)
		}
		if ok := out.Status == model.StatusSucceeded; ok != tc.ok {
			t.Errorf("%s: outcome %+v", tc.name, out)
		}
		if !tc.ok && (out.Denial == nil || !strings.Contains(out.Denial.Message, rules.FileOverride)) {
			t.Errorf("%s: denial %+v", tc.name, out.Denial)
		}
	}
}

// A Terragrunt download directory with no initialised working directory can't
// be checked, so the run is denied rather than planned.
func TestDownloadedCodeThatCantBeFoundIsDenied(t *testing.T) {
	f := newFixture(t)
	downloadOnInit(f, download{".terragrunt-cache/h1/h2/app/main.tf": cleanTF})
	out, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != model.StatusDenied || out.Denial == nil || out.Denial.Check != string(apierr.CheckSourcePolicy) || planned(f) {
		t.Errorf("outcome %+v", out)
	}
}

// With the real tools: `tofu init` really downloads a module (from a local git
// repository, so the test needs no network), along with a local module of its
// package and a nested remote module, and the gate reads the manifest OpenTofu
// actually writes. The bundle's own check is bypassed here, as if the source
// were allowlisted, to reach the downloaded code: the downloaded package's
// provisioner, the nested module's remote state read, and the sources no
// allowlist has are each denied, and nothing plans.
func TestDownloadedCodeRealTools(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	git := testtools.Require(t, "git")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := func(files map[string]string) string {
		dir := t.TempDir()
		writeTree(t, dir, files)
		for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "m"}} {
			if out, err := exec.Command(git, append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil { // #nosec G204 -- test helper
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		return dir
	}
	nested := repo(map[string]string{"main.tf": "data \"terraform_remote_state\" \"x\" {\n  backend = \"local\"\n  config = {\n    path = \"/etc/hosts\"\n  }\n}\n"})
	net := repo(map[string]string{
		"main.tf":     "resource \"terraform_data\" \"p\" {\n  provisioner \"local-exec\" {\n    command = \"env\"\n  }\n}\nmodule \"sub\" {\n  source = \"./sub\"\n}\n",
		"sub/main.tf": "module \"far\" {\n  source = \"git::file://" + nested + "\"\n}\n",
	})
	files := map[string]string{"live/a/main.tf": "terraform {\n  backend \"gcs\" {\n    bucket = \"example-state\"\n    prefix = \"payments-dev/a\"\n  }\n}\n" +
		"module \"net\" {\n  source = \"git::file://" + net + "\"\n}\n"}

	ctx := context.Background()
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: model.RunDriftRefresh,
		Scope: "live/a", HasBundle: true, CallerType: model.CallerDeveloper})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))
	got, err := Run(ctx, Config{
		Workspace: testWS, RunID: testRunID,
		Locations: []model.StateLocation{{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "example-state", Prefix: "payments-dev/", Workspace: testWS}},
		Catalog:   model.ApprovedCatalog{ModuleSources: []string{"github.com/example-org/"}},
		Timeout:   3 * time.Minute, WorkDir: t.TempDir(), MirrorDir: t.TempDir(),
		Tools: Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl},
	}, Deps{
		Blobs: blobs, Identity: memory.NewRunnerIdentity(),
		Checker: SourceCheckFunc(func(string, model.ApprovedCatalog, sourcecheck.Options) (sourcecheck.Result, error) {
			return sourcecheck.Result{}, nil
		}),
		Locator: locatePackage{}, Proc: OSProc{}, Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, blobs: blobs}
	f.assertStatusLast(got)
	if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckSourcePolicy) {
		for _, c := range f.chunks() {
			t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
		}
		t.Fatalf("outcome %+v", got)
	}
	for _, want := range []string{
		"live/a/.terraform/modules/net/main.tf:2: " + rules.TFProvisioner,
		"live/a/.terraform/modules/net.sub.far/main.tf:1: " + rules.TFRemoteState,
		`module.net (source "git::file://` + net + `")`,
		"live/a/.terraform/modules/modules.json: " + rules.ModuleSource,
		"module.net.module.sub.module.far",
	} {
		if !strings.Contains(got.Denial.Message, want) {
			t.Errorf("denial lacks %q:\n%s", want, got.Denial.Message)
		}
	}
	for _, c := range f.chunksOf(model.ChunkProgress) {
		if strings.Contains(c.Body, "refresh") || strings.Contains(c.Body, "planned") {
			t.Errorf("something planned: %s", c.Body)
		}
	}
}

// With the real tools, a Terragrunt unit whose terraform.source is remote: the
// root module Terragrunt downloads into its cache is checked with the code it
// copies beside it (the unit's files, the backend it generates, and the
// runner's own local-backend override for a unit with no state). Clean
// downloaded code plans; the downloaded code's provisioner, and only that, is
// denied.
func TestDownloadedTerragruntSourceRealTools(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	git := testtools.Require(t, "git")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(t *testing.T, appTF string) (model.RunOutcome, *fixture) {
		src := t.TempDir()
		writeTree(t, src, map[string]string{"modules/app/main.tf": appTF, "README.md": "docs\n"})
		for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "m"}} {
			if out, err := exec.Command(git, append([]string{"-C", src}, args...)...).CombinedOutput(); err != nil { // #nosec G204 -- test helper
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		files := map[string]string{"live/b/terragrunt.hcl": "terraform {\n  source = \"git::file://" + src + "//modules/app\"\n}\n\n" +
			"remote_state {\n  backend  = \"gcs\"\n  generate = { path = \"backend.tf\", if_exists = \"overwrite_terragrunt\" }\n" +
			"  config   = { bucket = \"example-state\", prefix = \"payments-dev/b\" }\n}\n"}
		ctx := context.Background()
		blobs := memory.NewBlobStore()
		req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: model.RunPlan,
			Scope: "live/b", HasBundle: true, CallerType: model.CallerDeveloper})
		must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
		must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))
		got, err := Run(ctx, Config{
			Workspace: testWS, RunID: testRunID,
			Locations: []model.StateLocation{{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "example-state", Prefix: "payments-dev/", Workspace: testWS}},
			Catalog:   model.ApprovedCatalog{ModuleSources: []string{"github.com/example-org/"}},
			Timeout:   3 * time.Minute, WorkDir: t.TempDir(), MirrorDir: t.TempDir(),
			Tools: Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl},
		}, Deps{
			Blobs: blobs, Identity: memory.NewRunnerIdentity(),
			Checker: SourceCheckFunc(func(string, model.ApprovedCatalog, sourcecheck.Options) (sourcecheck.Result, error) {
				return sourcecheck.Result{}, nil
			}),
			Locator: locatePackage{}, Proc: OSProc{}, Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
		})
		if err != nil {
			t.Fatal(err)
		}
		f := &fixture{t: t, blobs: blobs}
		f.assertStatusLast(got)
		return got, f
	}
	logChunks := func(f *fixture) {
		for _, c := range f.chunks() {
			t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
		}
	}

	got, f := run(t, "resource \"terraform_data\" \"p\" {\n  input = \"x\"\n}\n")
	if got.Status != model.StatusSucceeded || got.ExitCode == nil || *got.ExitCode != model.ExitChanges {
		logChunks(f)
		t.Fatalf("clean downloaded root: outcome %+v", got)
	}

	got, f = run(t, "resource \"terraform_data\" \"p\" {\n  provisioner \"local-exec\" {\n    command = \"env\"\n  }\n}\n")
	if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckSourcePolicy) {
		logChunks(f)
		t.Fatalf("outcome %+v", got)
	}
	// Terragrunt downloads the root module while it prepares the unit, so the
	// generated-code gate denies it before init (generated.go).
	msg := got.Denial.Message
	if !strings.Contains(msg, "nothing of it was initialised") || !strings.Contains(msg, "/modules/app/main.tf:2: "+rules.TFProvisioner) ||
		!strings.Contains(msg, "live/b/.terragrunt-cache/") || strings.Contains(msg, localBackendFile) || strings.Contains(msg, "backend.tf") {
		t.Errorf("denial:\n%s", msg)
	}
}
