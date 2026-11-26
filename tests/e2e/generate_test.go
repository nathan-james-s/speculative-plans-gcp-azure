package e2e

// User story 8 (T093): configuration generation for imports against the dev
// harness, with the real Plan API, the real `iac` CLI and local MCP server, the
// real runner pipeline, and the real OpenTofu, Terragrunt, and gitleaks. The
// sample is examples/sample-estate/local/import-example.
//
// Scenario 1: generated configuration comes back and nothing is imported into
// state. Scenario 2: no secret leaks from generated configuration; offline this
// is shown with what OpenTofu really writes (the import ID comment, with the
// planted secret as the ID) and, when SPECPLAN_PROVIDER_MIRROR names a provider
// mirror holding hashicorp/random, with random_password, whose import ID is its
// sensitive result. These tests do NOT prove that a sensitive attribute becomes
// a `var.` reference with a `sensitive = true` variable: no provider available
// offline generates a settable sensitive attribute. That is proved through the
// runner pipeline, with OpenTofu's generated output imitated, by
// internal/runner TestGenerateReturnsProcessedRedactedConfig, and per attribute
// shape by internal/runner/generate_config_test.go.
// Scenario 3: cloud agents and service callers are refused.
// checkInvariants then requires that no chunk, CLI output, or log line holds
// the planted secret in any form and that no state was written.
//
// Requirements: every test here needs tofu, terragrunt, gitleaks, conftest, and
// git on PATH, and skips without them unless SPECPLAN_REQUIRE_TOOLS=1 makes a
// missing tool a failure. TestLocalGenerateSensitiveAttributeWithRandom also
// needs SPECPLAN_PROVIDER_MIRROR: the path of a provider mirror directory (the
// layout `tofu providers mirror` writes, as in the runner image) holding
// hashicorp/random. `make test` and CI build one (`make provider-mirror`, from the
// packages pinned in images/runner/providers.lock.hcl) and set
// SPECPLAN_REQUIRE_PROVIDER_MIRROR=1, which makes a missing mirror a failure.
// Otherwise the test is skipped without one, even with SPECPLAN_REQUIRE_TOOLS=1,
// because no such mirror exists offline by default.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

const (
	importExample = "import-example"
	cloudAgent    = "github:1/2"
	serviceCaller = "entra:svc-nightly"
)

// addImportExample copies the sample's import example into the repository,
// uncommitted, and returns its absolute path.
func (h *devHarness) addImportExample() string {
	h.t.Helper()
	dir := filepath.Join(h.repo, importExample)
	copyTree(h.t, filepath.Join(sampleDir, importExample), dir)
	return dir
}

func (h *devHarness) assign(a model.Assignment) {
	h.t.Helper()
	if err := a.Validate(); err != nil {
		h.t.Fatal(err)
	}
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindAssignment, authz.AssignmentKey(a.Principal, a.Workspace), a, iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
}

func generatedText(cs []storedChunk, unit string) string {
	var b strings.Builder
	for _, c := range cs {
		if c.Kind == model.ChunkGenerated && c.Unit == unit {
			b.WriteString(c.Body)
		}
	}
	return b.String()
}

// assertCleanHCL fails unless src parses and has no comments.
func assertCleanHCL(t *testing.T, src string) {
	t.Helper()
	if _, diags := hclsyntax.ParseConfig([]byte(src), "generated.tf", hcl.InitialPos); diags.HasErrors() {
		t.Errorf("generated configuration does not parse: %s\n%s", diags.Error(), src)
	}
	toks, _ := hclsyntax.LexConfig([]byte(src), "generated.tf", hcl.InitialPos)
	for _, tok := range toks {
		if tok.Type == hclsyntax.TokenComment {
			t.Errorf("generated configuration has a comment: %q", tok.Bytes)
		}
	}
}

// Scenario 1: a developer declares an existing resource to import and gets its
// configuration; nothing is imported, and the unit, which has no state, still
// has none.
func TestLocalGenerateReturnsConfigAndImportsNothing(t *testing.T) {
	h := newDevHarness(t)
	dir := h.addImportExample()
	out := filepath.Join(t.TempDir(), "imported.tf")

	r := h.iac(alice, "generate", "--out", out, dir)
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d, want %d", r.code, cli.ExitChanges)
	}
	run := h.onlyRun()
	if run.Operation != model.RunGenerate || run.Status != model.StatusSucceeded || run.Workspace != "payments-dev" {
		t.Fatalf("run %+v", run)
	}
	cs := h.chunks(run)
	gen := generatedText(cs, importExample)
	if !strings.Contains(gen, `resource "terraform_data" "imported" {`) {
		t.Fatalf("no configuration for the import:\n%s", gen)
	}
	assertCleanHCL(t, gen)
	if strings.Contains(gen, "existing-resource-1") || strings.Contains(gen, "__generated__") {
		t.Errorf("OpenTofu's header comment survived:\n%s", gen)
	}
	file, err := os.ReadFile(out) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	if string(file) != gen {
		t.Errorf("--out file differs from the generated chunk:\n%s\n---\n%s", file, gen)
	}
	if strings.Contains(r.stdout, "=== generated configuration") || strings.Contains(r.stdout, "triggers_replace") {
		t.Errorf("with --out the configuration also went to stdout:\n%s", r.stdout)
	}
	text := planText(cs, importExample)
	for _, want := range []string{"terraform_data.imported will be imported", "1 to import", "Configuration was generated for 1 resource(s)"} {
		if !strings.Contains(text, want) {
			t.Errorf("plan text lacks %q:\n%s", want, text)
		}
	}

	// Nothing imported: no state was read or created for the unit, and the
	// run's in-run state is gone (checkInvariants: the state directory is
	// unchanged and the run directory removed).
	for _, ref := range h.states.reads() {
		if ref.Key == "payments-dev/import-example" {
			t.Error("the runner read state for a unit with none")
		}
	}
	if _, err := os.Stat(filepath.Join(h.states.Dir, "gcs", "specplan-sample-state", "payments-dev", "import-example")); err == nil {
		t.Error("state was created for the unit")
	}

	// Without --out the configuration is printed, and a second run plans the
	// same import again: the first imported nothing.
	again := h.iac(alice, "generate", dir)
	if again.code != cli.ExitChanges || !strings.Contains(again.stdout, "=== generated configuration: import-example ===") ||
		!strings.Contains(again.stdout, `resource "terraform_data" "imported"`) {
		t.Errorf("second generate: exit %d\n%s", again.code, again.stdout)
	}
	h.checkInvariants(r, again)
}

// Generate on the unit whose state holds the planted secret, with import IDs
// that are the planted secret, plain and base64: OpenTofu writes each into a
// comment of the generated file. Nothing of it may reach any chunk, and the
// state must not change. Then, for a caller skipping the CLI, a plan of the
// same unit (which fails: an import block needs configuration) leaks nothing
// either.
func TestLocalGenerateNeverLeaksOrWritesState(t *testing.T) {
	h := newDevHarness(t)
	h.write("live/app/imports.tf", `import {
  to = terraform_data.restored
  id = "`+planted+`"
}

import {
  to = terraform_data.restored_b64
  id = "`+base64.StdEncoding.EncodeToString([]byte(planted))+`"
}
`)
	r := h.iac(alice, "generate", "live/app")
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d", r.code)
	}
	run := h.onlyRun()
	cs := h.chunks(run)
	gen := generatedText(cs, "live/app")
	for _, want := range []string{`resource "terraform_data" "restored" {`, `resource "terraform_data" "restored_b64" {`} {
		if !strings.Contains(gen, want) {
			t.Errorf("generated configuration lacks %q:\n%s", want, gen)
		}
	}
	assertCleanHCL(t, gen)
	kinds := map[model.ChunkKind]bool{}
	for _, c := range cs {
		kinds[c.Kind] = true
	}
	for _, k := range []model.ChunkKind{model.ChunkProgress, model.ChunkPlanText, model.ChunkSummary, model.ChunkGenerated, model.ChunkStatus} {
		if !kinds[k] {
			t.Errorf("no %s chunk was written, so it was not checked", k)
		}
	}
	// The plan still masks the database password and shows the legacy
	// resource's destruction, as a plan of the unit does.
	if text := planText(cs, "live/app"); !strings.Contains(text, "terraform_data.legacy will be destroyed") || !strings.Contains(text, "2 to import") {
		t.Errorf("plan text:\n%s", text)
	}
	h.checkInvariants(r)
}

// Scenario 2 with a real provider's sensitive attribute: random_password's
// import ID is its sensitive result. It needs a provider mirror holding
// hashicorp/random (the runner image's mirror, or `tofu providers mirror`), so
// it runs only when SPECPLAN_PROVIDER_MIRROR names one.
func TestLocalGenerateSensitiveAttributeWithRandom(t *testing.T) {
	mirror := os.Getenv("SPECPLAN_PROVIDER_MIRROR")
	if mirror == "" {
		if os.Getenv("SPECPLAN_REQUIRE_PROVIDER_MIRROR") == "1" {
			t.Fatal("SPECPLAN_REQUIRE_PROVIDER_MIRROR=1 but SPECPLAN_PROVIDER_MIRROR is not set (make provider-mirror)")
		}
		t.Skip("SPECPLAN_PROVIDER_MIRROR is not set; this needs a provider mirror with hashicorp/random (make provider-mirror)")
	}
	const password = "Gen3rated-Random-Pa55word-4Kz"
	// A provider listens on a Unix socket in TMPDIR, which the runner puts in
	// the run's directory; under a test's long temporary directory that path
	// passes the socket path limit (104 bytes on macOS) and the provider can't
	// start. The runs work in a short directory instead.
	work, err := os.MkdirTemp("", "g")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	h := newDevHarness(t, func(d *runner.DevHarness) {
		d.Settings.MirrorDir = mirror
		d.Catalog.Providers = append(d.Catalog.Providers, "hashicorp/random")
		d.WorkRoot = work
	})
	defer func() {
		h.dispatcher.Wait()
		if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
			t.Errorf("run directories left behind: %v %v", entries, err)
		}
	}()
	h.write("import-random/main.tf", `terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/import-random"
  }
  required_providers {
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}

import {
  to = random_password.db
  id = "`+password+`"
}
`)
	a := h.app(alice)
	a.Checker = allowAll{} // the CLI's catalog has no random; the runner's does
	r := h.iacWith(a, "generate", "--workspace", "payments-dev", filepath.Join(h.repo, "import-random"))
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d", r.code)
	}
	run := h.onlyRun()
	cs := h.chunks(run)
	gen := generatedText(cs, "import-random")
	if !strings.Contains(gen, `resource "random_password" "db" {`) || !strings.Contains(gen, "length") {
		t.Fatalf("generated configuration:\n%s", gen)
	}
	assertCleanHCL(t, gen)
	for _, c := range cs {
		for _, form := range []string{password, base64.StdEncoding.EncodeToString([]byte(password))} {
			if strings.Contains(c.Body, form) {
				t.Errorf("%s chunk carries the password (%s): %s", c.Kind, form, c.Body)
			}
		}
	}
	if strings.Contains(r.both, password) {
		t.Errorf("CLI output carries the password:\n%s", r.both)
	}
	h.checkInvariants(r)
}

// Scenario 3: a cloud agent and a service caller asking for generate are
// rejected before anything runs, whatever their assignment says; an
// assignment can't give them generate in the first place.
func TestLocalGenerateRefusedForCloudAgentsAndServices(t *testing.T) {
	h := newDevHarness(t)
	dir := h.addImportExample()
	quota := &model.Quota{RunsPerHour: 10, MaxConcurrent: 5}
	for _, a := range []model.Assignment{
		{Principal: cloudAgent, CallerType: model.CallerCloudAgent, Workspace: "payments-dev", Operations: []model.Operation{model.OpPlan, model.OpGenerate}},
		{Principal: serviceCaller, CallerType: model.CallerService, Workspace: "payments-dev", Operations: []model.Operation{model.OpDrift, model.OpGenerate}, Quota: quota},
	} {
		if err := a.Validate(); err == nil || !strings.Contains(err.Error(), "generate") {
			t.Errorf("an assignment gives %s generate: %v", a.CallerType, err)
		}
	}
	h.assign(model.Assignment{Principal: cloudAgent, CallerType: model.CallerCloudAgent, Workspace: "payments-dev", Operations: []model.Operation{model.OpPlan}})
	h.assign(model.Assignment{Principal: serviceCaller, CallerType: model.CallerService, Workspace: "payments-dev", Operations: []model.Operation{model.OpPlan, model.OpDrift}, Quota: quota})

	var outs []cliResult
	for _, token := range []string{cloudAgent, serviceCaller} {
		for _, args := range [][]string{{"generate", dir}, {"generate", "--workspace", "payments-dev", dir}} {
			r := h.iac(token, args...)
			outs = append(outs, r)
			if r.code != cli.ExitAuth {
				t.Errorf("%s %v: exit %d, want %d", token, args, r.code, cli.ExitAuth)
			}
		}
	}
	// Developer bob, assigned only to network-prod, is refused too.
	bobOut := h.iac(bob, "generate", "--workspace", "payments-dev", dir)
	outs = append(outs, bobOut)
	if bobOut.code != cli.ExitAuth {
		t.Errorf("bob: exit %d", bobOut.code)
	}
	if n := len(h.dispatcher.Seen()); n != 0 {
		t.Errorf("%d runs dispatched for refused callers", n)
	}
	for _, run := range h.runs() {
		if run.Status != model.StatusRejected {
			t.Errorf("run %+v", run)
		}
	}
	refusedGenerate := 0
	recs, err := h.host.Records.Query(context.Background(), iface.KindAudit, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		var a model.AuditRecord
		if err := json.Unmarshal(rec.Data, &a); err != nil {
			t.Fatal(err)
		}
		if a.Operation == model.RunGenerate && (a.CallerType == model.CallerCloudAgent || a.CallerType == model.CallerService) {
			refusedGenerate++
			if a.Decision != "operation_not_allowed" || a.Status != model.StatusRejected {
				t.Errorf("audit record %+v", a)
			}
		}
	}
	if refusedGenerate == 0 {
		t.Error("no audit record of a refused generate")
	}
	// The same callers may still plan.
	if r := h.iac(cloudAgent, "plan", "--workspace", "payments-dev", "live/new"); r.code != cli.ExitChanges {
		t.Errorf("cloud agent plan: exit %d", r.code)
	} else {
		outs = append(outs, r)
	}
	h.checkInvariants(outs...)
}

// The local MCP server's generate_config returns the configuration in a data
// field, recorded as local_agent; another caller can't read the run, through
// the CLI or the remote tools.
func TestLocalGenerateThroughMCPAndOnlyForItsCaller(t *testing.T) {
	h := newDevHarness(t)
	dir := h.addImportExample()
	m := h.startLocalMCP(alice)
	res, v := callTool(t, m.cs, mcp.ToolGenerateConfig, map[string]any{"dir": dir})
	if res.IsError {
		t.Fatalf("generate_config failed: %+v", v)
	}
	var out mcp.GenerateConfigOutput
	decodeInto(t, v, &out)
	if out.DataNotice != mcp.DataNotice || !out.Finished || out.ExitCode == nil || *out.ExitCode != cli.ExitChanges ||
		len(out.Runs) != 1 || !strings.Contains(out.Generated, `resource "terraform_data" "imported" {`) {
		t.Fatalf("generate_config result %+v", out)
	}
	assertCleanHCL(t, out.Generated)
	run := h.onlyRun()
	if run.ID != out.Runs[0].RunID || run.Operation != model.RunGenerate || run.Requester.CallerType != model.CallerLocalAgent {
		t.Errorf("run %+v", run)
	}

	// Bob is signed in, but the run is not his.
	var outs []cliResult
	for _, args := range [][]string{{"result", run.ID}, {"attach", run.ID}, {"status", run.ID}} {
		r := h.iac(bob, args...)
		outs = append(outs, r)
		if r.code == cli.ExitNoChanges || r.code == cli.ExitChanges || strings.Contains(r.both, "terraform_data") {
			t.Errorf("bob %v: exit %d\n%s", args, r.code, r.both)
		}
	}
	remote := h.remoteMCP(bob)
	if r, rv := callTool(t, remote, mcp.ToolGetResult, map[string]any{"run_id": run.ID}); !r.IsError {
		t.Errorf("bob read the result remotely: %+v", rv)
	}
	// Alice can, through the remote tools too.
	mine := h.remoteMCP(alice)
	if r, rv := callTool(t, mine, mcp.ToolGetResult, map[string]any{"run_id": run.ID}); r.IsError {
		t.Errorf("alice could not read her own result: %+v", rv)
	}
	m.stop()
	h.checkInvariants(append(outs, cliResult{both: m.stdout.String() + m.stderr.String()})...)
}
