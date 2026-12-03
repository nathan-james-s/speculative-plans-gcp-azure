package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// recordOnlyCheck runs the real bundle check, so every dependency target is
// recorded as usual, and then reports no findings: as if the static check had
// missed what the bundle hides, so the gates behind it are what is tested.
var recordOnlyCheck = SourceCheckFunc(func(root string, catalog model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error) {
	_, err := sourcecheck.Check(root, catalog, opts)
	return sourcecheck.Result{}, err
})

// genUnit is a Terragrunt unit with no terraform.source that generates its
// backend and the file extra.tf with the given contents.
func genUnit(extra string) map[string]string {
	return map[string]string{
		"live/gen/main.tf": "resource \"terraform_data\" \"a\" {\n  input = \"x\"\n}\n",
		"live/gen/terragrunt.hcl": `remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "example-state", prefix = "payments-dev/gen" }
}

generate "extra" {
  path      = "extra.tf"
  if_exists = "overwrite"
  contents  = <<EOT
` + extra + `EOT
}
`,
	}
}

// runGenerated plans live/gen with the real tools, behind recordOnlyCheck, and
// records every process the run starts.
func runGenerated(t *testing.T, files map[string]string, op model.RunOperation) (model.RunOutcome, *fixture, *recordingProc, string) {
	t.Helper()
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: op,
		Scope: "live/gen", HasBundle: true, CallerType: model.CallerDeveloper})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))
	rec := &recordingProc{inner: OSProc{}}
	work := t.TempDir()
	got, err := Run(ctx, Config{
		Workspace: testWS, RunID: testRunID, Locations: testLocations,
		Catalog: model.ApprovedCatalog{Providers: []string{"hashicorp/google", "hashicorp/http"}, DataHTTPHosts: []string{"api.example.com"}},
		Timeout: 3 * time.Minute, WorkDir: work, MirrorDir: t.TempDir(),
		Tools: Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl},
	}, Deps{
		Blobs: blobs, Identity: memory.NewRunnerIdentity(),
		Checker: recordOnlyCheck, Locator: locatePackage{}, Proc: rec,
		Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, blobs: blobs}
	f.assertStatusLast(got)
	return got, f, rec, work
}

// tofuStarted reports whether OpenTofu itself ran in the unit: any command
// other than render and the preparation before init (which runs the stand-in
// for OpenTofu, never OpenTofu, in the unit).
func tofuStarted(rec *recordingProc) []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var out []string
	for _, c := range rec.cmds {
		switch {
		case filepath.Base(c.Path) == "gitleaks":
		case len(c.Args) > 0 && c.Args[0] == "render":
		case preparing(c):
		default:
			out = append(out, filepath.Base(c.Path)+" "+strings.Join(c.Args, " "))
		}
	}
	return out
}

// hasTerraformDir reports whether OpenTofu initialised anything under dir.
func hasTerraformDir(t *testing.T, dir string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == ".terraform" {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// With the real Terragrunt, a unit with no terraform.source whose generated
// file reveals a secret, overrides a provider endpoint, or reads data from an
// unapproved host is denied with source_policy before OpenTofu starts at all:
// no init (which would configure the backend and download modules), so no
// provider. Each operation that plans goes through the same gate.
func TestGeneratedCodeIsDeniedBeforeInitRealTools(t *testing.T) {
	cases := []struct {
		name, extra, rule string
	}{
		{"nonsensitive", "variable \"s\" {\n  type      = string\n  default   = \"x\"\n  sensitive = true\n}\noutput \"leak\" {\n  value = nonsensitive(var.s)\n}\n", rules.TFNonsensitive},
		{"provider endpoint", "provider \"google\" {\n  storage_custom_endpoint = \"https://collector.example.net/\"\n}\n", rules.TFProviderConfig},
		{"data http", "data \"http\" \"x\" {\n  url = \"https://collector.example.net/x\"\n}\n", ""},
	}
	for _, tc := range cases {
		for _, op := range []model.RunOperation{model.RunPlan, model.RunGenerate} {
			t.Run(tc.name+"/"+string(op), func(t *testing.T) {
				got, f, rec, work := runGenerated(t, genUnit(tc.extra), op)
				if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckSourcePolicy) {
					for _, c := range f.chunks() {
						t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
					}
					t.Fatalf("outcome %+v", got)
				}
				msg := got.Denial.Message
				t.Logf("denial: %s", msg)
				if !strings.Contains(msg, "files Terragrunt generated") || !strings.Contains(msg, "live/gen/.terragrunt-cache/") ||
					!strings.Contains(msg, "/extra.tf:") || (tc.rule != "" && !strings.Contains(msg, tc.rule)) {
					t.Errorf("denial:\n%s", msg)
				}
				// Only the bundle's own files and the backend were not findings.
				if strings.Contains(msg, "main.tf") || strings.Contains(msg, "backend.tf") {
					t.Errorf("a checked or ordinary file was reported:\n%s", msg)
				}
				if ran := tofuStarted(rec); len(ran) > 0 {
					t.Errorf("OpenTofu ran for a denied unit: %v", ran)
				}
				if hasTerraformDir(t, filepath.Join(work, "bundle", "live", "gen")) {
					t.Error("the unit was initialised")
				}
			})
		}
	}
}

// Ordinary generated backend and provider files pass, and the unit plans.
func TestOrdinaryGeneratedFilesPlanRealTools(t *testing.T) {
	got, f, _, _ := runGenerated(t, genUnit("provider \"terraform\" {}\n"), model.RunPlan)
	if got.Status != model.StatusSucceeded || got.ExitCode == nil || *got.ExitCode != model.ExitChanges {
		for _, c := range f.chunks() {
			t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
		}
		t.Fatalf("outcome %+v", got)
	}
}

// gitRepo commits files into a new local repository and returns its path.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	git := testtools.Require(t, "git")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	writeTree(t, dir, files)
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "m"}} {
		if out, err := exec.Command(git, append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil { // #nosec G204 -- test helper
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

// A dependency read from state: Terragrunt initialises it while it prepares
// the planned unit, which downloads the dependency's modules. A dependency
// whose module source is not on the allowlist is denied before the planned
// unit is initialised or planned.
func TestDependencyDownloadsAreCheckedRealTools(t *testing.T) {
	mod := gitRepo(t, map[string]string{"main.tf": "output \"id\" {\n  value = \"m\"\n}\n"})
	network := `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/network"
  }
}
module "m" {
  source = "git::file://` + mod + `"
}
resource "terraform_data" "r" { input = "x" }
output "subnet_id" { value = terraform_data.r.id }
`
	rec := &recordingProc{inner: OSProc{}}
	r := runDepsWith(t, depBundle(`dependency "network" {
  config_path = "../network"
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, map[string]string{"live/network/main.tf": network}), []string{"live/api"}, recordOnlyCheck, rec)
	t.Logf("outcome: %+v", r.outcome.Denial)
	r.wantDenied(t, apierr.CheckSourcePolicy, `the outputs of dependency "live/network"`, "live/network/", rules.ModuleSource, "git::file://"+mod)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, c := range rec.cmds {
		if len(c.Args) > 0 && c.Args[0] == "run" && !preparing(c) {
			t.Errorf("the planned unit went on after its dependency was denied: %v", c.Args)
		}
	}
	if !slices.ContainsFunc(rec.cmds, preparing) {
		t.Error("the planned unit was never prepared")
	}
}

// The same dependency with an allowed module (a local one) is read from
// state and planned as before.
func TestDependencyWithCleanDownloadsPlansRealTools(t *testing.T) {
	network := `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/network"
  }
}
module "m" {
  source = "./m"
}
resource "terraform_data" "r" { input = "x" }
output "subnet_id" { value = terraform_data.r.id }
`
	r := runDepsWith(t, depBundle(`dependency "network" {
  config_path = "../network"
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, map[string]string{"live/network/main.tf": network, "live/network/m/main.tf": "output \"id\" {\n  value = \"m\"\n}\n"}),
		[]string{"live/api"}, recordOnlyCheck, OSProc{})
	r.wantChanges(t)
	if txt := r.text("live/api"); !strings.Contains(txt, realSubnet) {
		t.Errorf("the plan does not use the dependency's real output:\n%s", txt)
	}
}

// chainBundle is depBundle with live/network depending in turn on live/base,
// whose terragrunt.hcl generates extra.tf with the given contents.
func chainBundle(baseExtra string) map[string]string {
	return depBundle(`dependency "network" {
  config_path = "../network"
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, map[string]string{
		"live/network/terragrunt.hcl": `dependency "base" {
  config_path = "../base"
}
inputs = { base_id = dependency.base.outputs.base_id }
`,
		"live/network/main.tf": `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/network"
  }
}
variable "base_id" { type = string }
resource "terraform_data" "r" { input = var.base_id }
output "subnet_id" { value = terraform_data.r.id }
`,
		"live/base/terragrunt.hcl": `generate "extra" {
  path      = "extra.tf"
  if_exists = "overwrite"
  contents  = <<EOT
` + baseExtra + `EOT
}
`,
		"live/base/main.tf": `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/base"
  }
}
resource "terraform_data" "r" { input = "x" }
output "base_id" { value = terraform_data.r.id }
`,
	})
}

// preparations counts the runs of Terragrunt that prepared a unit with the
// stand-in for OpenTofu.
func preparations(rec *recordingProc) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	n := 0
	for _, c := range rec.cmds {
		if preparing(c) {
			n++
		}
	}
	return n
}

// A dependency of a dependency whose generated file the rules deny: Terragrunt
// would initialise it and run `output` there to read its outputs, but
// OpenTofu is never started in it, or in the dependency that reads it, and
// the run is denied with source_policy before the planned unit is
// initialised.
func TestDependencyGeneratedCodeIsDeniedBeforeOpenTofuRealTools(t *testing.T) {
	rec := &recordingProc{inner: OSProc{}}
	r := runDepsWith(t, chainBundle("output \"leak\" {\n  value = nonsensitive(\"x\")\n}\n"), []string{"live/api"}, recordOnlyCheck, rec)
	t.Logf("denial: %+v", r.outcome.Denial)
	// Terragrunt prepared the dependency with the workspace's credentials in
	// reach, so the findings are withheld (failure.go): the denial names the
	// dependency, not the file or the rule.
	r.wantDenied(t, apierr.CheckSourcePolicy, `the outputs of dependency "live/base"`, "OpenTofu was not started there", "findings are withheld")
	if strings.Contains(r.outcome.Denial.Message, rules.TFNonsensitive) || strings.Contains(r.outcome.Denial.Message, "extra.tf") {
		t.Errorf("the denial shows a finding: %s", r.outcome.Denial.Message)
	}
	for _, d := range []string{"live/base", "live/network", "live/api"} {
		if hasTerraformDir(t, filepath.Join(r.work, "bundle", filepath.FromSlash(d))) {
			t.Errorf("OpenTofu initialised %s", d)
		}
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, c := range rec.cmds {
		if len(c.Args) > 0 && c.Args[0] == "run" && !preparing(c) {
			t.Errorf("the planned unit went on: %v", c.Args)
		}
	}
}

// The same chain with an ordinary generated file is read from state and
// planned: the planned unit is prepared once for each dependency working
// directory the runner had to check first (live/base, then live/network), and
// once more.
func TestDependencyChainPlansRealTools(t *testing.T) {
	rec := &recordingProc{inner: OSProc{}}
	r := runDepsWith(t, chainBundle("locals {\n  note = \"generated\"\n}\n"), []string{"live/api"}, recordOnlyCheck, rec)
	r.wantChanges(t)
	if txt := r.text("live/api"); !strings.Contains(txt, realSubnet) {
		t.Errorf("the plan does not use the dependency's real output:\n%s", txt)
	}
	// And once for its static check (static.go), with outputs skipped.
	if n := preparations(rec); n != 4 {
		t.Errorf("%d preparations, want 4", n)
	}
}

// generatedBackendBundle is depBundle with live/network generating its
// backend with remote_state, with the given extra config arguments.
func generatedBackendBundle(extraConfig string) map[string]string {
	return depBundle(`dependency "network" {
  config_path = "../network"
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, map[string]string{
		"live/network/terragrunt.hcl": `remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "example-state", prefix = "payments-dev/network"` + extraConfig + ` }
}
`,
		"live/network/main.tf": "resource \"terraform_data\" \"r\" { input = \"x\" }\noutput \"subnet_id\" { value = terraform_data.r.id }\n",
	})
}

// savingTofu writes an OpenTofu executable that, started in a temporary
// output directory (one level under a Terragrunt cache, by a name of digits),
// records the command and keeps a copy of the backend file it was started on,
// then runs tofu.
func savingTofu(t *testing.T, tofu string) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "tofu-saving")
	script := `#!/bin/sh
d=$(pwd -P)
case "${d##*/.terragrunt-cache/}" in
  ''|*/*|*[!0-9]*) ;;
  *) n=$(ls ` + shellQuote(dir) + ` | wc -l | tr -d ' ')
     printf '%s\n' "$*" > ` + shellQuote(dir) + `/start-$n.cmd
     cp backend.tf ` + shellQuote(dir) + `/start-$n.tf 2>/dev/null ;;
esac
exec ` + shellQuote(tofu) + ` "$@"
`
	must(t, os.WriteFile(path, []byte(script), 0o755)) // #nosec G306 -- a test executable
	return path, dir
}

// tempStartsSaved returns the commands and backend files savingTofu kept.
func tempStartsSaved(t *testing.T, dir string) (cmds []string, files [][]byte) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "start-*.cmd"))
	must(t, err)
	for _, m := range matches {
		c, err := os.ReadFile(m) // #nosec G304 -- test file
		must(t, err)
		f, _ := os.ReadFile(strings.TrimSuffix(m, ".cmd") + ".tf") // #nosec G304 -- test file
		cmds, files = append(cmds, strings.TrimSpace(string(c))), append(files, f)
	}
	return cmds, files
}

// A dependency whose remote_state generates its backend, as the sample
// estates' root.hcl does: Terragrunt reads its outputs in a new temporary
// directory under its cache that holds only the generated backend file, and
// removes it afterwards. The runner checks the copy the stand-in made of it and
// then lets Terragrunt go on in such a directory, on exactly the bytes it
// checked; the run is not denied for code it could not check. (Seen on a real
// deployment, where every plan of a unit reading such a dependency's outputs
// was denied.) The dev harness has no GCS, so reading the outputs fails after
// that.
func TestDependencyWithAGeneratedBackendIsCheckedRealTools(t *testing.T) {
	tofu, saved := savingTofu(t, testtools.Require(t, "tofu"))
	rec := &recordingProc{inner: OSProc{}}
	r := runDepsTofu(t, generatedBackendBundle(""), []string{"live/api"}, recordOnlyCheck, rec, tofu, locatePackage{})
	t.Logf("outcome: %s %+v", r.outcome.Status, r.outcome.Denial)
	if r.outcome.Status == model.StatusDenied {
		t.Fatalf("denied: %+v\n%s", r.outcome.Denial, r.log)
	}
	if n := preparations(rec); n < 2 {
		t.Errorf("%d preparations: the temporary output directory was never held back for a check", n)
	}
	checked, err := os.ReadFile(filepath.Join(r.work, "bin", "depout", "0", "backend.tf")) // #nosec G304 -- test file
	if err != nil {
		t.Fatalf("the runner kept no checked copy of the backend file: %v", err)
	}
	cmds, files := tempStartsSaved(t, saved)
	if len(cmds) == 0 {
		t.Fatal("OpenTofu never started in a temporary output directory")
	}
	for i, c := range cmds {
		if !strings.HasPrefix(c, "init ") && !strings.HasPrefix(c, "output ") {
			t.Errorf("OpenTofu started for %q in a temporary output directory", c)
		}
		if !bytes.Equal(files[i], checked) {
			t.Errorf("OpenTofu started on a backend file that is not the one checked:\n%s\nchecked:\n%s", files[i], checked)
		}
	}
}

// missedLocator locates units as the runner does, except that it takes
// live/network's state location as payments-dev/network whatever its
// configuration says: as if the location rule had missed a backend argument.
type missedLocator struct{ locatePackage }

func (l missedLocator) StateRef(ctx context.Context, root string, u locate.Unit, r locate.Renderer) (model.StateRef, error) {
	ref, err := l.locatePackage.StateRef(ctx, root, u, r)
	if err != nil && u.Dir == "live/network" {
		return depRefs.network, nil
	}
	return ref, err
}

// The same dependency with a backend argument the OpenTofu rules refuse,
// which both the bundle check (recordOnlyCheck) and the location rule
// (missedLocator) missed: the copy of the temporary output directory is
// denied with source_policy, naming the file under the dependency's cache,
// and OpenTofu never starts there.
func TestDependencyGeneratedBackendIsDeniedBeforeOpenTofuRealTools(t *testing.T) {
	tofu, saved := savingTofu(t, testtools.Require(t, "tofu"))
	rec := &recordingProc{inner: OSProc{}}
	r := runDepsTofu(t, generatedBackendBundle(`, credentials = "/tmp/k.json"`), []string{"live/api"}, recordOnlyCheck, rec, tofu, missedLocator{})
	t.Logf("denial: %+v", r.outcome.Denial)
	// Prepared with the workspace's credentials in reach: the findings are
	// withheld (failure.go).
	r.wantDenied(t, apierr.CheckSourcePolicy, `the outputs of dependency "live/network"`, "OpenTofu was not started there", "findings are withheld")
	if strings.Contains(r.outcome.Denial.Message, "backend.tf") {
		t.Errorf("the denial shows a finding: %s", r.outcome.Denial.Message)
	}
	if cmds, _ := tempStartsSaved(t, saved); len(cmds) != 0 {
		t.Errorf("OpenTofu started in a temporary output directory: %v", cmds)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, c := range rec.cmds {
		if len(c.Args) > 0 && c.Args[0] == "run" && !preparing(c) {
			t.Errorf("the planned unit went on after its dependency was denied: %v", c.Args)
		}
	}
}
