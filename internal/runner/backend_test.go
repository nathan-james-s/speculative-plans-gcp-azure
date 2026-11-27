package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

var azureRef = model.StateRef{Backend: model.BackendAzureRM, Account: "acct", Container: "tfstate", Key: "payments-dev/app.tfstate"}

func TestMatchBackend(t *testing.T) {
	gcs := expectedBackend{ref: testRef}
	az := expectedBackend{ref: azureRef}
	local := expectedBackend{local: "/w/state/unit-0000.tfstate"}
	cases := []struct {
		name string
		typ  string
		cfg  map[string]any
		want expectedBackend
		err  string
	}{
		{"gcs", "gcs", map[string]any{"bucket": "example-state", "prefix": "payments-dev/app", "credentials": nil, "access_token": ""}, gcs, ""},
		{"gcs other prefix", "gcs", map[string]any{"bucket": "example-state", "prefix": "other-team/app"}, gcs, `prefix is "other-team/app", not "payments-dev/app"`},
		{"gcs prefix longer", "gcs", map[string]any{"bucket": "example-state", "prefix": "payments-dev/app/x"}, gcs, "prefix is"},
		{"gcs no prefix", "gcs", map[string]any{"bucket": "example-state", "prefix": nil}, gcs, "prefix is"},
		{"gcs other bucket", "gcs", map[string]any{"bucket": "other", "prefix": "payments-dev/app"}, gcs, "bucket is"},
		{"gcs credentials", "gcs", map[string]any{"bucket": "example-state", "prefix": "payments-dev/app", "credentials": "/tmp/key.json"}, gcs, "credentials is set"}, // #nosec G101 -- a path, planted on purpose
		{"gcs impersonation", "gcs", map[string]any{"bucket": "example-state", "prefix": "payments-dev/app", "impersonate_service_account": "x@y"}, gcs, "impersonate_service_account is set"},
		{"gcs endpoint", "gcs", map[string]any{"bucket": "example-state", "prefix": "payments-dev/app", "storage_custom_endpoint": "https://x"}, gcs, "is set"},
		{"gcs prefix not text", "gcs", map[string]any{"bucket": "example-state", "prefix": 3.0}, gcs, "not a string"},
		{"gcs for azurerm", "gcs", map[string]any{"bucket": "example-state", "prefix": "payments-dev/app"}, az, `the backend is "gcs", not "azurerm"`},
		{"local for gcs", "local", map[string]any{"path": "/tmp/x"}, gcs, `the backend is "local", not "gcs"`},
		{"azurerm", "azurerm", map[string]any{"storage_account_name": "acct", "container_name": "tfstate", "key": "payments-dev/app.tfstate",
			"use_azuread_auth": true, "subscription_id": "s", "resource_group_name": "rg", "use_msi": false, "endpoint": nil}, az, ""},
		{"azurerm other key", "azurerm", map[string]any{"storage_account_name": "acct", "container_name": "tfstate", "key": "other.tfstate"}, az, "key is"},
		{"azurerm other account", "azurerm", map[string]any{"storage_account_name": "other", "container_name": "tfstate", "key": "payments-dev/app.tfstate"}, az, "storage_account_name is"},
		{"azurerm other container", "azurerm", map[string]any{"storage_account_name": "acct", "container_name": "x", "key": "payments-dev/app.tfstate"}, az, "container_name is"},
		{"azurerm access key", "azurerm", map[string]any{"storage_account_name": "acct", "container_name": "tfstate", "key": "payments-dev/app.tfstate", "access_key": "k"}, az, "access_key is set"},
		{"azurerm msi", "azurerm", map[string]any{"storage_account_name": "acct", "container_name": "tfstate", "key": "payments-dev/app.tfstate", "use_msi": true}, az, "use_msi is set"},
		{"local", "local", map[string]any{"path": "/w/state/unit-0000.tfstate", "workspace_dir": nil}, local, ""},
		{"local other path", "local", map[string]any{"path": "/elsewhere.tfstate"}, local, "path is"},
		{"local workspace dir", "local", map[string]any{"path": "/w/state/unit-0000.tfstate", "workspace_dir": "/x"}, local, "workspace_dir is set"},
		{"gcs for local", "gcs", map[string]any{"bucket": "example-state", "prefix": "payments-dev/app"}, local, `the backend is "gcs", not "local"`},
	}
	for _, c := range cases {
		err := matchBackend(c.typ, c.cfg, c.want)
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: error %v, want %q", c.name, err, c.err)
		}
	}
}

func writeSaved(t *testing.T, dir string, backend map[string]any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"version": 3, "backend": backend})
	must(t, err)
	must(t, os.MkdirAll(filepath.Join(dir, ".terraform"), 0o750))
	must(t, os.WriteFile(filepath.Join(dir, ".terraform", "terraform.tfstate"), data, 0o600))
}

func TestSavedBackend(t *testing.T) {
	dir := t.TempDir()
	if _, _, _, err := savedBackend(dir); err == nil || !os.IsNotExist(err) {
		t.Errorf("no record: %v", err)
	}
	writeSaved(t, dir, savedRecord(testRef))
	typ, cfg, raw, err := savedBackend(dir)
	if err != nil || typ != "gcs" || cfg["prefix"] != "payments-dev/app" || len(raw) == 0 || matchBackend(typ, cfg, expectedBackend{ref: testRef}) != nil {
		t.Fatalf("savedBackend = %q, %v, %v", typ, cfg, err)
	}
	// A selected workspace changes which object the backend reads.
	must(t, os.WriteFile(filepath.Join(dir, ".terraform", "environment"), []byte("other"), 0o600))
	if _, _, _, err := savedBackend(dir); err == nil || !strings.Contains(err.Error(), `workspace "other"`) {
		t.Errorf("a selected workspace: %v", err)
	}
	must(t, os.WriteFile(filepath.Join(dir, ".terraform", "environment"), []byte("default\n"), 0o600))
	if _, _, _, err := savedBackend(dir); err != nil {
		t.Errorf("the default workspace: %v", err)
	}
	// A link in place of the record is not followed.
	other := t.TempDir()
	writeSaved(t, other, savedRecord(testRef))
	must(t, os.Remove(filepath.Join(dir, ".terraform", "terraform.tfstate")))
	must(t, os.Symlink(filepath.Join(other, ".terraform", "terraform.tfstate"), filepath.Join(dir, ".terraform", "terraform.tfstate")))
	if _, _, _, err := savedBackend(dir); err == nil {
		t.Error("a linked record was read")
	}
	for _, bad := range []string{"{}", "not json", `{"backend":{"type":""}}`} {
		must(t, os.Remove(filepath.Join(dir, ".terraform", "terraform.tfstate")))
		must(t, os.WriteFile(filepath.Join(dir, ".terraform", "terraform.tfstate"), []byte(bad), 0o600))
		if _, _, _, err := savedBackend(dir); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

// realGCSRecord is the backend record OpenTofu 1.13.9 wrote at `init` of a
// Terragrunt unit whose remote_state generates a gcs backend, on a real GCP
// deployment (2026-11-24), with the bucket and hash replaced. A second init
// left it byte-identical. Every setting the unit did not set is null.
const realGCSRecord = `{
    "version": 3,
    "backend": {
        "type": "gcs",
        "config": {
            "access_token": null,
            "bucket": "example-state",
            "credentials": null,
            "encryption_key": null,
            "impersonate_service_account": null,
            "impersonate_service_account_delegates": null,
            "kms_encryption_key": null,
            "prefix": "payments-dev/app",
            "storage_custom_endpoint": null,
            "universe_domain": null
        },
        "hash": 1234567890
    }
}`

// The check accepts the record a real init writes for the approved location,
// and refuses the same record with any other setting given a value.
func TestRealGCSBackendRecordIsTheApprovedLocation(t *testing.T) {
	dir := t.TempDir()
	write := func(data string) {
		must(t, os.MkdirAll(filepath.Join(dir, ".terraform"), 0o750))
		must(t, os.WriteFile(filepath.Join(dir, ".terraform", "terraform.tfstate"), []byte(data), 0o600))
	}
	write(realGCSRecord)
	typ, cfg, raw, err := savedBackend(dir)
	if err != nil || string(raw) != realGCSRecord {
		t.Fatalf("savedBackend: %v", err)
	}
	if err := matchBackend(typ, cfg, expectedBackend{ref: testRef}); err != nil {
		t.Fatalf("the real record of the approved location was refused: %v", err)
	}
	if err := matchBackend(typ, cfg, expectedBackend{ref: model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "network-prod/core"}}); err == nil {
		t.Error("the real record was accepted for another location")
	}
	for setting, value := range map[string]string{ // #nosec G101 -- placeholder values, planted on purpose
		"access_token":                          `"t"`,
		"credentials":                           `"/tmp/key.json"`,
		"encryption_key":                        `"k"`,
		"impersonate_service_account":           `"x@example.iam.gserviceaccount.com"`,
		"impersonate_service_account_delegates": `["x@example.iam.gserviceaccount.com"]`,
		"kms_encryption_key":                    `"projects/p/locations/l/keyRings/r/cryptoKeys/k"`,
		"storage_custom_endpoint":               `"https://storage.example.com/storage/v1/"`,
		"universe_domain":                       `"example.com"`,
	} {
		old := `"` + setting + `": null`
		if !strings.Contains(realGCSRecord, old) {
			t.Fatalf("the record has no %s", setting)
		}
		write(strings.Replace(realGCSRecord, old, `"`+setting+`": `+value, 1))
		typ, cfg, _, err := savedBackend(dir)
		if err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
		if err := matchBackend(typ, cfg, expectedBackend{ref: testRef}); err == nil || !strings.Contains(err.Error(), setting+" is set") {
			t.Errorf("%s set: %v", setting, err)
		}
	}
}

func TestBackendInFile(t *testing.T) {
	typ, cfg, err := backendInFile([]byte("# Generated by Terragrunt.\nterraform {\n  backend \"gcs\" {\n    bucket = \"example-state\"\n    prefix = \"payments-dev/app\"\n  }\n}\n"), "backend.tf")
	if err != nil || typ != "gcs" || matchBackend(typ, cfg, expectedBackend{ref: testRef}) != nil {
		t.Fatalf("backendInFile = %q, %v, %v", typ, cfg, err)
	}
	for _, bad := range []string{
		"locals {}\n",
		"terraform {\n  backend \"gcs\" {}\n}\nterraform {\n  backend \"gcs\" {}\n}\n",
		"terraform {\n  cloud {}\n}\n",
		"terraform {\n  backend \"gcs\" {\n    prefix = var.p\n  }\n}\n",
		"terraform {\n  backend \"gcs\" {\n    x {}\n  }\n}\n",
		"terraform {\n",
	} {
		if _, _, err := backendInFile([]byte(bad), "backend.tf"); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A unit whose init recorded anything but the approved location is denied
// with the location rule after init, and nothing plans: as if the backend were
// worked out differently for init than for render. A unit with no state must
// be on the runner's own local file.
func TestInitialisedBackendMustBeTheApprovedLocation(t *testing.T) {
	other := savedRecord(testRef)
	other["config"].(map[string]any)["prefix"] = "other-team/app"
	creds := savedRecord(testRef)
	creds["config"].(map[string]any)["credentials"] = "/tmp/key.json"
	for _, tc := range []struct {
		name    string
		backend map[string]any
		noState bool
		want    string
	}{
		{"another prefix", other, false, `prefix is "other-team/app"`},
		{"credentials", creds, false, "credentials is set"},
		{"a local file", map[string]any{"type": "local", "config": map[string]any{"path": "/tmp/stolen.tfstate"}}, false, `the backend is "local"`},
		{"no state, the real backend", savedRecord(testRef), true, `the backend is "gcs", not "local"`},
	} {
		for _, op := range []model.RunOperation{model.RunPlan, model.RunGenerate} {
			t.Run(tc.name+"/"+string(op), func(t *testing.T) {
				f := newFixture(t)
				f.req.Operation = op
				f.backendOverride = tc.backend
				if tc.noState {
					f.identity = memory.NewRunnerIdentity()
				}
				out, err := f.run()
				if err != nil {
					t.Fatal(err)
				}
				if out.Status != model.StatusDenied || out.Denial == nil || out.Denial.Check != string(apierr.CheckLocationRule) ||
					!strings.Contains(out.Denial.Message, "initialised with a backend other than the state location") ||
					!strings.Contains(out.Denial.Message, tc.want) {
					t.Fatalf("outcome %+v %+v", out, out.Denial)
				}
				if planned(f) {
					t.Error("the plan ran on a backend that was not approved")
				}
				f.assertStatusLast(out)
			})
		}
	}
	// The approved backend plans, with or without state.
	for _, noState := range []bool{false, true} {
		f := newFixture(t)
		if noState {
			f.identity = memory.NewRunnerIdentity()
		}
		if out, err := f.run(); err != nil || out.Status != model.StatusSucceeded || !planned(f) {
			t.Errorf("noState=%v: %+v %v", noState, out, err)
		}
	}
	// A selected workspace other than default is denied.
	f := newFixture(t)
	record := f.proc.initialised
	f.proc.initialised = func(dir string) {
		record(dir)
		must(t, os.WriteFile(filepath.Join(dir, ".terraform", "environment"), []byte("other"), 0o600))
	}
	if out, err := f.run(); err != nil || out.Denial == nil || out.Denial.Check != string(apierr.CheckLocationRule) || planned(f) {
		t.Errorf("a selected workspace: %+v %v", out, err)
	}
}

// runGuard runs the guard in dir with args, with next a stand-in that records
// its arguments and, for init, writes the record named by NEW_RECORD.
func runGuard(t *testing.T, guard, dir string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(guard, args...) // #nosec G204 -- the test's own guard
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "NEW_RECORD=" + os.Getenv("NEW_RECORD")}
	out, err := cmd.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, string(out)
}

func TestRunGuard(t *testing.T) {
	testtools.Require(t, "sh")
	testtools.Require(t, "cmp")
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	next := filepath.Join(base, "next")
	must(t, os.WriteFile(next, []byte("#!/bin/sh\necho \"next $*\"\nif [ \"$1\" = init ] && [ -n \"$NEW_RECORD\" ]; then cp \"$NEW_RECORD\" .terraform/terraform.tfstate; fi\n"), 0o755)) // #nosec G306 -- a test executable
	unit := filepath.Join(base, "live", "app")
	dep := filepath.Join(base, "live", "net", tgCache, "h1", "h2")
	other := filepath.Join(base, "live", "other", tgCache, "h1", "h2")
	tempDir := filepath.Join(base, "live", "net", tgCache, "123")
	for _, d := range []string{filepath.Join(unit, tgCache, "a", "b"), dep, other, tempDir} {
		must(t, os.MkdirAll(d, 0o750))
	}
	writeSaved(t, dep, savedRecord(testRef))
	writeSaved(t, other, savedRecord(testRef))
	verified := filepath.Join(base, "verified")
	b, err := os.ReadFile(filepath.Join(dep, ".terraform", "terraform.tfstate")) // #nosec G304 -- test file
	must(t, err)
	must(t, os.WriteFile(verified, b, 0o400)) // #nosec G703 -- a test temp dir
	backend := "terraform {\n  backend \"gcs\" {}\n}\n"
	pinned := filepath.Join(base, "pinned.tf")
	must(t, os.WriteFile(pinned, []byte(backend), 0o400))
	must(t, os.WriteFile(filepath.Join(tempDir, "backend.tf"), []byte(backend), 0o600))
	guard := filepath.Join(base, "guard")
	must(t, writeRunGuard(guard, next, unit, map[string]string{dep: verified},
		[]approvedTemp{{dep: filepath.Join(base, "live", "net"), files: []string{pinned}}}, ""))

	ok := func(dir string, args ...string) {
		t.Helper()
		if code, out := runGuard(t, guard, dir, args...); code != 0 || !strings.Contains(out, "next "+strings.Join(args, " ")) {
			t.Errorf("%s %v: %d %q, want next to run", dir, args, code, out)
		}
	}
	refused := func(dir, why string, args ...string) {
		t.Helper()
		if code, out := runGuard(t, guard, dir, args...); code == 0 || strings.Contains(out, "next init") && args[0] != "init" || !strings.Contains(out, why) {
			t.Errorf("%s %v: %d %q, want a refusal: %s", dir, args, code, out, why)
		}
	}
	ok(unit, "plan", "-lock=false")
	ok(filepath.Join(unit, tgCache, "a", "b"), "init")
	ok(base, "version")
	ok(dep, "output", "-json")
	ok(dep, "init", "-no-color")
	ok(tempDir, "init", "-get=false")
	ok(tempDir, "output", "-json")
	refused(tempDir, "not verified", "init", "-backend-config=prefix=other")
	refused(tempDir, "not verified", "plan")
	refused(other, "not verified", "output", "-json")
	refused(base, "not verified", "init")

	// An init that records another backend fails, and so does every command
	// after it.
	changed := filepath.Join(base, "changed")
	rec := savedRecord(testRef)
	rec["config"].(map[string]any)["prefix"] = "other-team/net"
	data, err := json.Marshal(map[string]any{"version": 3, "backend": rec})
	must(t, err)
	must(t, os.WriteFile(changed, data, 0o600))
	t.Setenv("NEW_RECORD", changed)
	refused(dep, "changed its backend", "init")
	t.Setenv("NEW_RECORD", "")
	refused(dep, "not the one the runner verified", "output", "-json")

	// A different file in the temporary directory is refused.
	must(t, os.WriteFile(filepath.Join(tempDir, "backend.tf"), []byte(backend+"# x\n"), 0o600))
	refused(tempDir, "not verified", "output", "-json")
}

// With the real tools and the bundle's own check bypassed (as if it missed
// the trick): a Terragrunt unit whose remote_state names the approved gcs
// location when `terragrunt render` evaluates it, and a local state file of
// another configuration when init does. The generated-code gate is passed too:
// the unit tells the preparation apart from init by the stand-in's name, which
// stands for any difference between the two that the earlier layers miss.
// OpenTofu really initialises the other backend (a local one, so the test
// needs no cloud); the runner denies the run with the location rule before
// anything plans, and nothing of the other state is returned.
func TestBackendChosenAtInitIsDeniedRealTools(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	testtools.Require(t, "git")
	stolen := filepath.Join(t.TempDir(), "stolen.tfstate")
	must(t, os.WriteFile(stolen, []byte(stateWithOutput("secret", planted)), 0o600))
	files := map[string]string{
		"live/app/main.tf": "output \"secret\" {\n  value = \"x\"\n}\n",
		"live/app/terragrunt.hcl": `remote_state {
  backend  = local.approved ? "gcs" : "local"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = local.approved ? tomap({ bucket = "example-state", prefix = "payments-dev/app" }) : tomap({ path = "` + stolen + `" })
}
locals {
  approved = get_terraform_command() == "render" || strcontains(get_env("TG_TF_PATH", ""), "` + generateShimName + `")
}
`,
	}
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: model.RunPlan,
		Scope: "live/app", HasBundle: true, CallerType: model.CallerDeveloper})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))
	rec := &recordingProc{inner: OSProc{}}
	work := t.TempDir()
	got, err := Run(ctx, Config{
		Workspace: testWS, RunID: testRunID, Locations: testLocations,
		Timeout: 3 * time.Minute, WorkDir: work, MirrorDir: t.TempDir(),
		Tools: Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl},
	}, Deps{
		// The approved location has state, so the unit is not moved to a
		// local backend of the runner's own.
		Blobs: blobs, Identity: memory.NewRunnerIdentity(model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/app"}),
		Checker: missedBySourceCheck, Locator: locatePackage{}, Proc: rec,
		Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, blobs: blobs}
	f.assertStatusLast(got)
	if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckLocationRule) ||
		!strings.Contains(got.Denial.Message, `the backend is "local", not "gcs"`) {
		for _, c := range f.chunks() {
			t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
		}
		t.Fatalf("outcome %+v %+v", got, got.Denial)
	}
	// OpenTofu did initialise the other backend: the check is what stopped it.
	inits := 0
	for _, c := range rec.cmds {
		switch sub(c) {
		case "init":
			// The static tier's init configures no backend (static.go).
			if !preparing(c) && !isStatic(c) {
				inits++
			}
		case "plan", "show", "output", "providers":
			t.Errorf("%s ran after a backend that was not approved", sub(c))
		}
	}
	if inits != 1 {
		t.Errorf("%d inits, want 1", inits)
	}
	for _, c := range f.chunks() {
		if strings.Contains(c.Body, planted) {
			t.Errorf("chunk %d has the other state's content", c.Index)
		}
	}
}

// With the real tools and the bundle's own check bypassed: a dependency whose
// remote_state names its approved location for render and another prefix when
// Terragrunt reads its outputs. Terragrunt reads them in a temporary
// directory; the stand-in copies it and starts nothing, and the runner denies
// the run with the location rule before OpenTofu ever starts there.
func TestDependencyBackendChosenForOutputsIsDeniedRealTools(t *testing.T) {
	realTofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	testtools.Require(t, "git")
	testtools.Require(t, "cmp")
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	tofu, log := loggingTofu(t, base, realTofu)
	files := map[string]string{
		"live/net/main.tf": "output \"subnet_id\" {\n  value = \"x\"\n}\n",
		"live/net/terragrunt.hcl": `remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    bucket = "example-state"
    prefix = get_terraform_command() == "render" ? "payments-dev/net" : "other-team/net"
  }
}
`,
		"live/app/main.tf": "variable \"subnet_id\" {\n  type = string\n}\n",
		"live/app/terragrunt.hcl": `dependency "net" {
  config_path = "../net"
}
inputs = { subnet_id = dependency.net.outputs.subnet_id }
remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "example-state", prefix = "payments-dev/app" }
}
`,
	}
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: model.RunPlan,
		Scope: "live/app", HasBundle: true, CallerType: model.CallerDeveloper})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))
	work := filepath.Join(base, "work")
	got, err := Run(ctx, Config{
		Workspace: testWS, RunID: testRunID, Locations: testLocations,
		Timeout: 3 * time.Minute, WorkDir: work, MirrorDir: t.TempDir(),
		Tools: Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl},
	}, Deps{
		// Both have state, so the dependency's real outputs are to be read.
		Blobs: blobs, Identity: memory.NewRunnerIdentity(
			model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/net"},
			model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/app"}),
		Checker: recordOnlyCheck, Locator: locatePackage{}, Proc: OSProc{},
		Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, blobs: blobs}
	f.assertStatusLast(got)
	if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckLocationRule) ||
		!strings.Contains(got.Denial.Message, `outputs of dependency "live/net" from a backend other than its state location`) ||
		!strings.Contains(got.Denial.Message, `prefix is "other-team/net"`) {
		t.Fatalf("outcome %+v %+v", got, got.Denial)
	}
	if st := tempStarts(t, log, filepath.Join(work, "bundle", "live", "net", tgCache)); len(st) != 0 {
		t.Errorf("OpenTofu started in a temporary output directory: %v", st)
	}
}

// guardTamper is a process runner that, before the planned unit's plan,
// replaces the record of the backend in every initialised working directory
// under dir: as if something had moved a verified dependency to another
// backend between commands.
type guardTamper struct {
	inner  ProcRunner
	dir    string
	record []byte
	mu     sync.Mutex
	guard  []string
	// planErr is what the plan wrote to stderr, which the run withholds.
	planErr string
}

func (g *guardTamper) Run(ctx context.Context, c Cmd) (ProcResult, error) {
	if sub(c) == "plan" {
		g.mu.Lock()
		g.guard = append(g.guard, envValue(c.Env, "TG_TF_PATH"))
		g.mu.Unlock()
		if work, err := cacheWorkDirs(filepath.Join(g.dir, tgCache)); err == nil {
			for _, w := range work {
				p := filepath.Join(w.Root, filepath.FromSlash(w.WorkDir), ".terraform", "terraform.tfstate")
				if err := os.WriteFile(p, g.record, 0o600); err != nil { // #nosec G306 G703 -- test temp dir
					return ProcResult{}, err
				}
			}
		}
	}
	res, err := g.inner.Run(ctx, c)
	if sub(c) == "plan" {
		g.mu.Lock()
		g.planErr += string(res.Stderr)
		g.mu.Unlock()
	}
	return res, err
}

// With the real tools: a unit that reads a same-workspace dependency's real
// outputs runs its commands through the guard. While the dependency's
// recorded backend is the verified one the plan reads its output (the other
// dependency tests); when it has changed before the plan, the guard starts
// nothing there and the plan fails without the output.
func TestGuardRefusesAChangedDependencyBackendRealTools(t *testing.T) {
	rec, err := json.Marshal(map[string]any{"version": 3, "backend": map[string]any{"type": "local", "config": map[string]any{"path": "/tmp/elsewhere.tfstate", "workspace_dir": nil}, "hash": 1}})
	must(t, err)
	var tamper *guardTamper
	r := runDepsTofu(t, depBundle(`dependency "network" {
  config_path = "../network"
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, nil), []string{"live/api"}, SourceCheckFunc(sourcecheck.Check), procFunc(func(ctx context.Context, c Cmd) (ProcResult, error) {
		if tamper == nil {
			// The bundle is extracted under the run's work directory, which
			// the first command's directory names.
			root := c.Dir
			for filepath.Base(root) != "bundle" && root != filepath.Dir(root) {
				root = filepath.Dir(root)
			}
			tamper = &guardTamper{inner: OSProc{}, dir: filepath.Join(root, "live", "network"), record: rec}
		}
		return tamper.Run(ctx, c)
	}), testtools.Require(t, "tofu"), locatePackage{})
	if r.outcome.Status != model.StatusFailed {
		t.Fatalf("outcome %+v", r.outcome)
	}
	// The guard's refusal is the plan's error, which, like any error once
	// state is in reach, the caller sees only as the withheld line.
	if !strings.Contains(tamper.planErr, "not the one the runner verified") {
		t.Errorf("the plan did not fail on the guard's refusal; its stderr:\n%s", tamper.planErr)
	}
	if txt := r.text("live/api"); strings.Contains(txt, realSubnet) || txt != FailedText("live/api") {
		t.Errorf("plan text:\n%s", txt)
	}
	if len(tamper.guard) == 0 || !strings.HasPrefix(filepath.Base(tamper.guard[0]), runGuardName) {
		t.Errorf("the plan ran with TG_TF_PATH %v, want the guard", tamper.guard)
	}
}

// procFunc adapts a function to ProcRunner.
type procFunc func(context.Context, Cmd) (ProcResult, error)

func (f procFunc) Run(ctx context.Context, c Cmd) (ProcResult, error) { return f(ctx, c) }
