package e2e

// User story 8 (T093): configuration generation for imports against the dev
// harness, with the real Plan API, the real `iac` CLI and local MCP server, the
// real runner pipeline, and the real OpenTofu, Terragrunt, and gitleaks. The
// sample is examples/sample-estate/local/import-example.
//
// Scenario 1: generated configuration comes back and nothing is imported into
// state. Scenario 2: no secret leaks from generated configuration, and a
// sensitive attribute becomes a reference to a variable declared sensitive.
// Offline this is shown with what OpenTofu really writes: the import ID comment,
// with the planted secret as the ID; with a provider mirror (below),
// random_password, whose import ID is its sensitive result and whose sensitive
// attributes are all computed, so OpenTofu writes none of them
// (TestLocalGenerateSensitiveAttributeWithRandom); and hashicorp/tfcoremock,
// whose import reads a resource from a JSON file next to the configuration, so a
// resource with settable sensitive attributes is imported with no account and no
// network (TestLocalGenerateSettableSensitiveAttribute). That test reaches the
// replacement by a `var.` reference with a real provider, and checks it against
// the provider's own schema (sensitiveAttrFindings, itself tested offline by
// TestSensitiveAttrFindings).
// Scenario 3: cloud agents and service callers are refused.
// checkInvariants then requires that no chunk, CLI output, or log line holds
// the planted secret in any form and that no state was written.
//
// Requirements: every test here needs tofu, terragrunt, gitleaks, conftest, and
// git on PATH, and skips without them unless SPECPLAN_REQUIRE_TOOLS=1 makes a
// missing tool a failure. TestLocalGenerateSensitiveAttributeWithRandom and
// TestLocalGenerateSettableSensitiveAttribute also need SPECPLAN_PROVIDER_MIRROR:
// the path of a provider mirror directory (the layout `tofu providers mirror`
// writes, as in the runner image) holding hashicorp/random and
// hashicorp/tfcoremock. `make test` and CI build one (`make provider-mirror`, from
// the packages pinned in images/runner/providers.lock.hcl and, for the test-only
// tfcoremock, images/runner/test-providers.lock.hcl) and set
// SPECPLAN_REQUIRE_PROVIDER_MIRROR=1, which makes a missing mirror a failure.
// Otherwise the tests are skipped without one, even with SPECPLAN_REQUIRE_TOOLS=1,
// because no such mirror exists offline by default.

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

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
	mirror := requireProviderMirror(t, "hashicorp/random")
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
	// Scenario 2 itself: every attribute the provider's own schema marks
	// sensitive is, in the generated configuration, a reference to a
	// sensitive variable or not there at all (OpenTofu writes no computed-only
	// attribute), never a value.
	sensitive := providerSensitiveAttrs(t, mirror, "random", "3.9.1", "random_password", nil)
	if len(sensitive) == 0 {
		t.Fatal("the provider's schema marks no attribute of random_password sensitive, so scenario 2 was not tested")
	}
	replaced, absent, problems := sensitiveAttrFindings(gen, "random_password", "db", sensitive)
	for _, p := range problems {
		t.Error(p)
	}
	t.Logf("sensitive attributes of random_password: %v; as variable references: %v; not written: %v", sensitive, replaced, absent)
	h.checkInvariants(r)
}

// The canary of TestLocalGenerateSettableSensitiveAttribute: the secret held by
// the resource it imports. It is not the planted secret, which the runner already
// knows from its credential store; this one reaches the runner only through the
// import, so only the masking of what the provider marks sensitive can keep it
// out.
const importCanary = "Tfcoremock-Canary-Secret-5Rw8" // #nosec G101 -- a fake secret planted on purpose

// importCanaryForms is the canary in every form a leak is looked for in, as
// plantedForms is for the planted secret.
func importCanaryForms() []string {
	b := []byte(importCanary)
	return []string{
		importCanary,
		base64.StdEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b),
		hex.EncodeToString(b),
		strings.ToUpper(hex.EncodeToString(b)),
		url.QueryEscape(importCanary),
	}
}

// The resource type the generate test imports, declared for hashicorp/tfcoremock
// (its dynamic_resources.json): settable string attributes the schema marks
// sensitive, a nested attribute type with a sensitive member, and a map the
// schema does not mark.
//
// #nosec G101 -- a resource type's schema: attribute names, no credential.
const tfcoremockSecretSchema = `{
  "tfcoremock_secret": {
    "attributes": {
      "name":    { "type": "string", "required": true },
      "value":   { "type": "string", "optional": true, "sensitive": true },
      "encoded": { "type": "string", "optional": true, "sensitive": true },
      "labels":  { "type": "map", "optional": true, "map": { "type": "string" } },
      "login": {
        "type": "object", "optional": true,
        "object": {
          "host":     { "type": "string", "optional": true },
          "password": { "type": "string", "optional": true, "sensitive": true }
        }
      }
    }
  }
}
`

// Scenario 2 with a settable sensitive attribute of a real provider, offline: an
// import of a resource that exists, made with hashicorp/tfcoremock (HashiCorp's
// published mock provider, which keeps each resource as a JSON file next to the
// configuration, so the import reads the canary from disk with no account and
// no network). OpenTofu writes `value = null # sensitive` for such an
// attribute; the runner must turn it into a reference to a variable declared
// sensitive. The resource holds the canary in every place a careless redaction
// would miss it: in clear in two sensitive attributes and in a nested
// attribute's sensitive member, base64-encoded in a sensitive attribute, and
// hex-encoded and URL-escaped in a map the schema does not mark (which OpenTofu
// writes in clear). No form of the canary may reach any chunk, the --out file,
// the CLI's output, or the log.
func TestLocalGenerateSettableSensitiveAttribute(t *testing.T) {
	mirror := requireProviderMirror(t, "hashicorp/tfcoremock")
	work, err := os.MkdirTemp("", "g") // a short directory: see the random test
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	h := newDevHarness(t, func(d *runner.DevHarness) {
		d.Settings.MirrorDir = mirror
		d.Catalog.Providers = append(d.Catalog.Providers, "hashicorp/tfcoremock")
		d.WorkRoot = work
	})
	defer func() {
		h.dispatcher.Wait()
		if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
			t.Errorf("run directories left behind: %v %v", entries, err)
		}
	}()

	const unit = "import-secret"
	h.write(unit+"/main.tf", `terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/import-secret"
  }
  required_providers {
    tfcoremock = {
      source  = "hashicorp/tfcoremock"
      version = "0.6.0"
    }
  }
}

import {
  to = tfcoremock_secret.imported
  id = "existing-1"
}
`)
	h.write(unit+"/dynamic_resources.json", tfcoremockSecretSchema)
	// The existing resource, as tfcoremock stores it.
	str := func(s string) map[string]string { return map[string]string{"string": s} }
	existing, err := json.MarshalIndent(map[string]any{
		"resource_type": "tfcoremock_secret",
		"values": map[string]any{
			"id":      str("existing-1"),
			"name":    str("db-password"),
			"value":   str(importCanary),
			"encoded": str(base64.StdEncoding.EncodeToString([]byte(importCanary))),
			"labels": map[string]any{"map": map[string]any{
				"hex":     str(hex.EncodeToString([]byte(importCanary))),
				"escaped": str(url.QueryEscape("u=" + importCanary)),
			}},
			"login": map[string]any{"object": map[string]any{
				"host":     str("db.example.invalid"),
				"password": str(importCanary),
			}},
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	h.write(unit+"/terraform.resource/existing-1.json", string(existing))

	out := filepath.Join(t.TempDir(), "imported.tf")
	a := h.app(alice)
	a.Checker = allowAll{} // the CLI's catalog has no tfcoremock; the runner's does
	r := h.iacWith(a, "generate", "--workspace", "payments-dev", "--out", out, filepath.Join(h.repo, unit))
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d", r.code)
	}
	run := h.onlyRun()
	if run.Operation != model.RunGenerate || run.Status != model.StatusSucceeded {
		t.Fatalf("run %+v", run)
	}
	cs := h.chunks(run)
	gen := generatedText(cs, unit)
	t.Logf("generated configuration:\n%s", gen)
	if !strings.Contains(gen, `resource "tfcoremock_secret" "imported" {`) || !strings.Contains(gen, `"db-password"`) {
		t.Fatalf("no configuration for the import:\n%s", gen)
	}
	assertCleanHCL(t, gen)
	if text := planText(cs, unit); !strings.Contains(text, "tfcoremock_secret.imported will be") || !strings.Contains(text, "1 to import") {
		t.Errorf("plan text:\n%s", text)
	}
	// The map the schema does not mark is written, so the encoded canary in it
	// was really put to the redaction.
	if !strings.Contains(gen, "hex") || !strings.Contains(gen, "escaped") {
		t.Errorf("the generated configuration lacks the unmarked map's entries:\n%s", gen)
	}
	if strings.Contains(gen, "default") {
		t.Errorf("a generated variable has a default:\n%s", gen)
	}

	// Scenario 2 itself, on the attributes the provider's schema marks
	// sensitive: each is a reference to a variable declared sensitive. They are
	// settable, so OpenTofu writes them, and none may be merely left out.
	sensitive := providerSensitiveAttrs(t, mirror, "tfcoremock", "0.6.0", "tfcoremock_secret",
		map[string]string{"dynamic_resources.json": tfcoremockSecretSchema})
	if !slices.Equal(sensitive, []string{"encoded", "value"}) {
		t.Fatalf("the provider's schema marks %v of tfcoremock_secret sensitive, want [encoded value]", sensitive)
	}
	replaced, absent, problems := sensitiveAttrFindings(gen, "tfcoremock_secret", "imported", sensitive)
	for _, p := range problems {
		t.Error(p)
	}
	if !slices.Equal(replaced, sensitive) {
		t.Errorf("sensitive attributes replaced by a sensitive variable: %v, want %v (not written: %v)", replaced, sensitive, absent)
	}
	// The nested attribute with a sensitive member: the member, or the whole
	// attribute, is a reference to a sensitive variable.
	if p := nestedSensitiveFinding(gen, "tfcoremock_secret", "imported", "login", "password"); p != "" {
		t.Error(p)
	}

	// The secret, in no form, anywhere.
	file, err := os.ReadFile(out) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	if string(file) != gen {
		t.Errorf("--out file differs from the generated chunk:\n%s\n---\n%s", file, gen)
	}
	h.logMu.Lock()
	logText := h.apiLog.String()
	h.logMu.Unlock()
	places := map[string]string{"the --out file": string(file), "the CLI's output": r.both, "the API and runner log": logText}
	for _, c := range cs {
		places[fmt.Sprintf("chunk %d (%s)", c.Index, c.Kind)] = c.Body
	}
	for where, text := range places {
		for _, form := range importCanaryForms() {
			if strings.Contains(text, form) {
				t.Errorf("%s carries the imported secret (%s):\n%s", where, form, text)
			}
		}
	}
	h.checkInvariants(r)
}

// nestedSensitiveFinding checks a nested attribute type with a sensitive member
// in generated configuration: the attribute is absent, a reference to a
// sensitive variable, or an object whose member is absent or such a reference.
// It returns the problem, or "".
func nestedSensitiveFinding(gen, resType, resName, attr, member string) string {
	f, diags := hclsyntax.ParseConfig([]byte(gen), "generated.tf", hcl.InitialPos)
	if diags.HasErrors() {
		return "the generated configuration does not parse: " + diags.Error()
	}
	sensitiveVars := map[string]bool{}
	var res *hclsyntax.Body
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		switch {
		case b.Type == "variable" && len(b.Labels) == 1:
			if a, ok := b.Body.Attributes["sensitive"]; ok {
				if v, d := a.Expr.Value(nil); !d.HasErrors() && v.Type() == cty.Bool && v.True() {
					sensitiveVars[b.Labels[0]] = true
				}
			}
		case b.Type == "resource" && len(b.Labels) == 2 && b.Labels[0] == resType && b.Labels[1] == resName:
			res = b.Body
		}
	}
	if res == nil {
		return fmt.Sprintf("the generated configuration has no resource %s.%s", resType, resName)
	}
	sensitiveRef := func(e hclsyntax.Expression) bool {
		tr, ok := e.(*hclsyntax.ScopeTraversalExpr)
		if !ok || len(tr.Traversal) != 2 || tr.Traversal.RootName() != "var" {
			return false
		}
		v, _ := tr.Traversal[1].(hcl.TraverseAttr)
		return sensitiveVars[v.Name]
	}
	a, ok := res.Attributes[attr]
	if !ok || sensitiveRef(a.Expr) {
		return ""
	}
	obj, ok := a.Expr.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return fmt.Sprintf("%s of %s.%s is neither an object nor a reference to a sensitive variable", attr, resType, resName)
	}
	for _, item := range obj.Items {
		key, d := item.KeyExpr.Value(nil)
		if d.HasErrors() || key.Type() != cty.String || key.AsString() != member {
			continue
		}
		if !sensitiveRef(item.ValueExpr) {
			return fmt.Sprintf("the sensitive member %s of %s in %s.%s is written as a value, not a reference to a sensitive variable", member, attr, resType, resName)
		}
	}
	return ""
}

// requireProviderMirror returns SPECPLAN_PROVIDER_MIRROR, the provider mirror
// that holds provider (`make provider-mirror` builds it). Without one the test
// is skipped, or fails under SPECPLAN_REQUIRE_PROVIDER_MIRROR=1.
func requireProviderMirror(t *testing.T, provider string) string {
	t.Helper()
	mirror := os.Getenv("SPECPLAN_PROVIDER_MIRROR")
	if mirror == "" {
		if os.Getenv("SPECPLAN_REQUIRE_PROVIDER_MIRROR") == "1" {
			t.Fatal("SPECPLAN_REQUIRE_PROVIDER_MIRROR=1 but SPECPLAN_PROVIDER_MIRROR is not set (make provider-mirror)")
		}
		t.Skipf("SPECPLAN_PROVIDER_MIRROR is not set; this needs a provider mirror with %s (make provider-mirror)", provider)
	}
	if _, err := os.Stat(filepath.Join(mirror, "registry.opentofu.org", filepath.FromSlash(provider))); err != nil { // #nosec G703 -- the test's own mirror
		t.Fatalf("the provider mirror %s has no %s (make provider-mirror): %v", mirror, provider, err)
	}
	return mirror
}

// providerSensitiveAttrs returns the attributes the provider's schema marks
// sensitive or write-only for a resource type, from `tofu providers schema
// -json`, installing the provider from the mirror only. files are written next
// to the configuration first (tfcoremock reads its resource types from one).
func providerSensitiveAttrs(t *testing.T, mirror, provider, version, resType string, files map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		writeFile(t, filepath.Join(dir, name), content)
	}
	writeFile(t, filepath.Join(dir, "main.tf"), fmt.Sprintf(`terraform {
  required_providers {
    %s = {
      source  = "hashicorp/%s"
      version = %q
    }
  }
}
`, provider, provider, version))
	cliConfig := filepath.Join(dir, "cli.tfrc")
	writeFile(t, cliConfig, fmt.Sprintf(`provider_installation {
  filesystem_mirror {
    path = %q
  }
  direct {
    exclude = ["*/*/*"]
  }
}
`, mirror))
	env := []string{"TF_CLI_CONFIG_FILE=" + cliConfig, "TF_IN_AUTOMATION=1", "TF_INPUT=0", "TF_DATA_DIR=" + filepath.Join(dir, ".terraform")}
	if out, err := run(dir, env, "tofu", "init", "-backend=false", "-no-color"); err != nil {
		t.Fatalf("tofu init from the mirror: %v\n%s", err, tail(out))
	}
	out, err := run(dir, env, "tofu", "providers", "schema", "-json")
	if err != nil {
		t.Fatalf("tofu providers schema: %v\n%s", err, tail(out))
	}
	var schemas struct {
		ProviderSchemas map[string]struct {
			ResourceSchemas map[string]struct {
				Block struct {
					Attributes map[string]struct {
						Sensitive bool `json:"sensitive"`
						WriteOnly bool `json:"write_only"`
					} `json:"attributes"`
				} `json:"block"`
			} `json:"resource_schemas"`
		} `json:"provider_schemas"`
	}
	if err := decodeFirstJSON(out, &schemas); err != nil {
		t.Fatalf("tofu providers schema: %v", err)
	}
	var attrs []string
	found := false
	for _, p := range schemas.ProviderSchemas {
		rs, ok := p.ResourceSchemas[resType]
		if !ok {
			continue
		}
		found = true
		for name, a := range rs.Block.Attributes {
			if a.Sensitive || a.WriteOnly {
				attrs = append(attrs, name)
			}
		}
	}
	if !found {
		t.Fatalf("no provider in the mirror has %s", resType)
	}
	slices.Sort(attrs)
	return attrs
}

// sensitiveAttrFindings checks US8 scenario 2 on generated configuration: in
// resource resType.resName, each of the sensitive attributes is either a
// reference to an input variable the configuration declares with sensitive =
// true (replaced), or not written (absent). Anything else, a literal, null, or
// a reference to a variable that is not sensitive, is a problem; so is
// configuration that does not parse or lacks the resource.
func sensitiveAttrFindings(gen, resType, resName string, sensitive []string) (replaced, absent, problems []string) {
	f, diags := hclsyntax.ParseConfig([]byte(gen), "generated.tf", hcl.InitialPos)
	if diags.HasErrors() {
		return nil, nil, []string{"the generated configuration does not parse: " + diags.Error()}
	}
	body := f.Body.(*hclsyntax.Body)
	sensitiveVars := map[string]bool{}
	var res *hclsyntax.Body
	for _, b := range body.Blocks {
		switch {
		case b.Type == "variable" && len(b.Labels) == 1:
			if a, ok := b.Body.Attributes["sensitive"]; ok {
				if v, d := a.Expr.Value(nil); !d.HasErrors() && v.Type() == cty.Bool && v.True() {
					sensitiveVars[b.Labels[0]] = true
				}
			}
		case b.Type == "resource" && len(b.Labels) == 2 && b.Labels[0] == resType && b.Labels[1] == resName:
			res = b.Body
		}
	}
	if res == nil {
		return nil, nil, []string{fmt.Sprintf("the generated configuration has no resource %s.%s", resType, resName)}
	}
	for _, name := range sensitive {
		a, ok := res.Attributes[name]
		if !ok {
			absent = append(absent, name)
			continue
		}
		tr, isRef := a.Expr.(*hclsyntax.ScopeTraversalExpr)
		if !isRef || len(tr.Traversal) != 2 || tr.Traversal.RootName() != "var" {
			problems = append(problems, fmt.Sprintf("sensitive attribute %s of %s.%s is written as a value, not a variable reference", name, resType, resName))
			continue
		}
		v, _ := tr.Traversal[1].(hcl.TraverseAttr)
		if !sensitiveVars[v.Name] {
			problems = append(problems, fmt.Sprintf("sensitive attribute %s of %s.%s refers to var.%s, which is not declared with sensitive = true", name, resType, resName, v.Name))
			continue
		}
		replaced = append(replaced, name)
	}
	return replaced, absent, problems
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

// The scenario 2 check accepts a sensitive attribute only as a reference to a
// sensitive variable, or not written; a value, a null, or a reference to a
// variable that is not sensitive fails it.
func TestSensitiveAttrFindings(t *testing.T) {
	const good = `resource "x_secret" "a" {
  name  = "n"
  value = var.x_secret_a_value
}

variable "x_secret_a_value" {
  type      = string
  sensitive = true
}
`
	replaced, absent, problems := sensitiveAttrFindings(good, "x_secret", "a", []string{"token", "value"})
	if !slices.Equal(replaced, []string{"value"}) || !slices.Equal(absent, []string{"token"}) || len(problems) != 0 {
		t.Errorf("good: replaced %v, absent %v, problems %v", replaced, absent, problems)
	}
	for name, gen := range map[string]string{
		"a literal":          `resource "x_secret" "a" { value = "hunter2" }`,
		"null":               `resource "x_secret" "a" { value = null }`,
		"not sensitive":      "resource \"x_secret\" \"a\" { value = var.v }\nvariable \"v\" { type = string }\n",
		"sensitive false":    "resource \"x_secret\" \"a\" { value = var.v }\nvariable \"v\" { sensitive = false }\n",
		"an undeclared var":  `resource "x_secret" "a" { value = var.v }`,
		"a local":            `resource "x_secret" "a" { value = local.v }`,
		"an interpolation":   "resource \"x_secret\" \"a\" { value = \"${var.v}\" }\nvariable \"v\" { sensitive = true }\n",
		"no such resource":   `resource "x_secret" "b" { name = "n" }`,
		"not HCL":            `resource "x_secret" "a" {`,
		"a nested attribute": "resource \"x_secret\" \"a\" { value = var.v.inner }\nvariable \"v\" { sensitive = true }\n",
	} {
		if _, _, problems := sensitiveAttrFindings(gen, "x_secret", "a", []string{"value"}); len(problems) == 0 {
			t.Errorf("%s: accepted:\n%s", name, gen)
		}
	}
}
