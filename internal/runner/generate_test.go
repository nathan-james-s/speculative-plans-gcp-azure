package runner

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// generatedWithSecrets is a generated file that carries the planted secret
// everywhere a careless generator or a hostile provider could put it: in the
// import ID comment, base64-encoded in a non-sensitive attribute, in a
// sensitive attribute OpenTofu failed to null, and in a trailing comment.
var generatedWithSecrets = `# __generated__ by OpenTofu
# Please review these resources and move them into your main configuration files.

# __generated__ by OpenTofu from "` + planted + `"
resource "terraform_data" "imported" {
  input            = "` + base64.StdEncoding.EncodeToString([]byte(planted)) + `"
  triggers_replace = null
}

# __generated__ by OpenTofu from "vm-1"
resource "example_vm" "vm" {
  admin_password = null # sensitive
  hex_copy       = "` + hex.EncodeToString([]byte(planted)) + `"
  name           = "vm-1" # ` + planted + `
  value_wo       = null # write-only
}
`

// generateFixture is a generate run whose plan writes content to the
// -generate-config-out file. It records every generated-file path.
func generateFixture(t *testing.T, content string) (*fixture, *[]string) {
	t.Helper()
	f := newFixture(t)
	f.req.Operation = model.RunGenerate
	var paths []string
	f.proc.before = func(_ context.Context, c Cmd) {
		if sub(c) != "plan" {
			return
		}
		for _, a := range c.Args {
			if p, ok := strings.CutPrefix(a, "-generate-config-out="); ok {
				paths = append(paths, p)
				if content != "" {
					if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
						t.Error(err)
					}
				}
			}
		}
	}
	return f, &paths
}

// assertNoPlanted fails if any chunk carries the planted secret in any form.
func assertNoPlanted(t *testing.T, f *fixture) {
	t.Helper()
	b := []byte(planted)
	forms := []string{planted, base64.StdEncoding.EncodeToString(b), base64.RawStdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b), hex.EncodeToString(b), url.QueryEscape(planted)}
	for _, c := range f.chunks() {
		for _, form := range forms {
			if strings.Contains(c.Body, form) || strings.Contains(c.Unit, form) {
				t.Errorf("%s chunk %d carries the planted secret (%s): %s", c.Kind, c.Index, form, c.Body)
			}
		}
	}
}

func generatedOf(f *fixture) string {
	var b strings.Builder
	for _, c := range f.chunksOf(model.ChunkGenerated) {
		b.WriteString(c.Body)
	}
	return b.String()
}

func planTextOf(f *fixture) string {
	var b strings.Builder
	for _, c := range f.chunksOf(model.ChunkPlanText) {
		b.WriteString(c.Body)
	}
	return b.String()
}

// variableAttrs parses generated configuration and returns the attributes of
// variable block name, each as its source text. It fails if there is no such
// block.
func variableAttrs(t *testing.T, src, name string) map[string]string {
	t.Helper()
	f, diags := hclsyntax.ParseConfig([]byte(src), "generated.tf", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("generated configuration does not parse: %v", diags)
	}
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		if b.Type != "variable" || len(b.Labels) != 1 || b.Labels[0] != name {
			continue
		}
		out := map[string]string{}
		for k, a := range b.Body.Attributes {
			r := a.Expr.Range()
			out[k] = strings.TrimSpace(string(r.SliceBytes([]byte(src))))
		}
		return out
	}
	t.Fatalf("no variable %q in the generated configuration:\n%s", name, src)
	return nil
}

func TestGenerateReturnsProcessedRedactedConfig(t *testing.T) {
	f, paths := generateFixture(t, generatedWithSecrets)
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(model.RunOutcome{Status: model.StatusSucceeded, ExitCode: intp(model.ExitChanges)})
	assertNoPlanted(t, f)

	gen := generatedOf(f)
	if gen == "" {
		t.Fatalf("no generated chunk; outcome %+v, chunks %+v", got, f.chunks())
	}
	toks, _ := hclsyntax.LexConfig([]byte(gen), "g.tf", hcl.InitialPos)
	for _, tok := range toks {
		if tok.Type == hclsyntax.TokenComment {
			t.Errorf("a comment was returned: %q", tok.Bytes)
		}
	}
	for _, want := range []string{"admin_password = var.example_vm_vm_admin_password", "value_wo       = var.example_vm_vm_value_wo",
		`variable "example_vm_vm_admin_password" {`, "ephemeral   = true", "[REDACTED]"} {
		if !strings.Contains(gen, want) {
			t.Errorf("generated configuration lacks %q:\n%s", want, gen)
		}
	}
	// Through the whole runner pipeline, the sensitive attribute's replacement
	// variable is declared sensitive = true (write-only: also ephemeral), so
	// whatever value the adopter later gives it stays masked.
	for name, ephemeral := range map[string]bool{"example_vm_vm_admin_password": false, "example_vm_vm_value_wo": true} {
		attrs := variableAttrs(t, gen, name)
		if attrs["sensitive"] != "true" {
			t.Errorf("variable %s is not declared sensitive = true: %v", name, attrs)
		}
		if ephemeral && attrs["ephemeral"] != "true" {
			t.Errorf("variable %s is not declared ephemeral = true: %v", name, attrs)
		}
	}
	text := planTextOf(f)
	if !strings.Contains(text, "Configuration was generated for 2 resource(s)") || !strings.Contains(text, "var.example_vm_vm_value_wo") {
		t.Errorf("plan text does not explain the generated configuration:\n%s", text)
	}

	// Chunk order: plan text, summary, generated, then the status.
	var kinds []model.ChunkKind
	for _, c := range f.chunks() {
		if c.Kind != model.ChunkProgress {
			kinds = append(kinds, c.Kind)
		}
	}
	if want := []model.ChunkKind{model.ChunkPlanText, model.ChunkSummary, model.ChunkGenerated, model.ChunkStatus}; !slices.Equal(kinds, want) {
		t.Errorf("chunk kinds %v, want %v", kinds, want)
	}

	// The plan was read-only, and the generated file was outside the bundle.
	if len(*paths) != 1 {
		t.Fatalf("generated paths %v", *paths)
	}
	p := (*paths)[0]
	if !strings.HasPrefix(p, filepath.Join(f.cfg.WorkDir, generatedDir)+string(filepath.Separator)) || strings.HasPrefix(p, filepath.Join(f.cfg.WorkDir, "bundle")) {
		t.Errorf("generated file %s is not in the run's generated directory", p)
	}
	for _, c := range f.proc.commands() {
		switch sub(c) {
		case "render", "init", "show", "providers", "validate", "prepare-static":
		case "plan":
			for _, want := range []string{"-lock=false", "-input=false", "-detailed-exitcode"} {
				if !slices.Contains(c.Args, want) {
					t.Errorf("plan lacks %s: %v", want, c.Args)
				}
			}
			if slices.Contains(c.Args, "-refresh=false") {
				t.Errorf("generate skipped refresh: %v", c.Args)
			}
		default:
			t.Errorf("unexpected command %s %v", c.Path, c.Args)
		}
	}
}

// The plan policy is evaluated as for a plan; a blocking failure denies the run
// and the configuration is still returned, redacted, like a denied plan's text.
func TestGenerateEvaluatesPlanPolicy(t *testing.T) {
	policyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(policyDir, "p.rego"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, _ := generateFixture(t, generatedWithSecrets)
	f.cfg.PolicyDir, f.cfg.PolicyBlocking = policyDir, true
	f.proc.policyOut = `[{"filename":"-","namespace":"main","failures":[{"msg":"imports need review ` + planted + `"}]}]`
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusDenied || got.PolicyResult != PolicyFail || got.Denial == nil || got.Denial.Check != string(apierr.CheckPlanPolicy) {
		t.Fatalf("outcome %+v", got)
	}
	var kinds []model.ChunkKind
	for _, c := range f.chunks() {
		if c.Kind != model.ChunkProgress {
			kinds = append(kinds, c.Kind)
		}
	}
	if want := []model.ChunkKind{model.ChunkPlanText, model.ChunkSummary, model.ChunkGenerated, model.ChunkPolicy, model.ChunkStatus}; !slices.Equal(kinds, want) {
		t.Errorf("chunk kinds %v, want %v", kinds, want)
	}
	assertNoPlanted(t, f)
}

// Fast is ignored: importing has to read the live resource.
func TestGenerateIgnoresFast(t *testing.T) {
	f, _ := generateFixture(t, generatedWithSecrets)
	f.req.Fast = true
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.proc.commands() {
		if sub(c) == "plan" && slices.Contains(c.Args, "-refresh=false") {
			t.Errorf("plan args %v", c.Args)
		}
	}
	if strings.Contains(planTextOf(f), FastPlanNote) {
		t.Error("the fast-plan note was added to a generate run")
	}
}

func TestGenerateWithNothingToGenerate(t *testing.T) {
	f, _ := generateFixture(t, "")
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(model.RunOutcome{Status: model.StatusSucceeded, ExitCode: intp(model.ExitChanges)})
	if len(f.chunksOf(model.ChunkGenerated)) != 0 {
		t.Error("a generated chunk was written with nothing generated")
	}
	if !strings.Contains(planTextOf(f), GenerateNothingNote) {
		t.Errorf("plan text:\n%s", planTextOf(f))
	}
	assertNoPlanted(t, f)
}

// OpenTofu writes the file and then fails the plan when the generated
// configuration is invalid. Like any failure once state is in reach, the unit
// shows the withheld line only: not the errors, and not the configuration,
// since which imports were generated before the plan failed can be chosen by
// a secret (failure.go).
func TestGeneratePlanFailsAfterGenerating(t *testing.T) {
	f, _ := generateFixture(t, generatedWithSecrets)
	f.proc.planExit = 1
	f.proc.planEvents = `{"type":"diagnostic","@level":"error","@message":"Error: Conflicting configuration arguments","diagnostic":{"severity":"error","summary":"Conflicting configuration arguments","detail":"number conflicts with numeric ` + planted + `"}}` + "\n"
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(model.RunOutcome{Status: model.StatusFailed, ExitCode: intp(model.ExitError)})
	if n := len(f.chunksOf(model.ChunkGenerated)); n != 0 {
		t.Errorf("%d generated chunks for a failed unit:\n%s", n, generatedOf(f))
	}
	if text := planTextOf(f); text != FailedText("app") {
		t.Errorf("plan text:\n%s", text)
	}
	assertNoPlanted(t, f)
	for _, c := range f.proc.commands() {
		if sub(c) == "show" {
			t.Error("show ran after a failed plan")
		}
	}
}

// What the runner refuses to return: a file that isn't a regular file (a link
// planted to make the runner read something else), a file that doesn't parse,
// and a file whose provider schemas can't be read. The unit fails, and like
// any failure once state is in reach shows only the withheld line: the reason
// is not shown either (note is the reason, which the runner logs).
func TestGenerateFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		note  string
	}{
		{"symlink", func(t *testing.T, f *fixture) {
			secret := filepath.Join(t.TempDir(), "runner-secret")
			if err := os.WriteFile(secret, []byte("resource \"x\" \"y\" {\n  a = \"RUNNER-ONLY-FILE\"\n}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.proc.before = func(_ context.Context, c Cmd) {
				for _, a := range c.Args {
					if p, ok := strings.CutPrefix(a, "-generate-config-out="); ok {
						if err := os.Symlink(secret, p); err != nil {
							t.Error(err)
						}
					}
				}
			}
		}, "could not be read"},
		{"not HCL", func(t *testing.T, f *fixture) {
			f.proc.before = writeGenerated(t, "resource \"x\" \"y\" {\n  a = \"RUNNER-ONLY-FILE\"\n")
		}, "does not parse"},
		{"too large", func(t *testing.T, f *fixture) {
			f.proc.before = writeGenerated(t, "# "+strings.Repeat("RUNNER-ONLY-FILE", maxGeneratedBytes/16+1)+"\n")
		}, "larger than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := generateFixture(t, "")
			tc.setup(t, f)
			if _, err := f.run(); err != nil {
				t.Fatal(err)
			}
			f.assertStatusLast(model.RunOutcome{Status: model.StatusFailed, ExitCode: intp(model.ExitError)})
			if n := len(f.chunksOf(model.ChunkGenerated)); n != 0 {
				t.Errorf("%d generated chunks", n)
			}
			for _, c := range f.chunks() {
				if strings.Contains(c.Body, "RUNNER-ONLY-FILE") {
					t.Errorf("chunk carries the file's content: %s", c.Body)
				}
			}
			if text := planTextOf(f); text != FailedText("app") || strings.Contains(text, tc.note) {
				t.Errorf("plan text, want the withheld line (not %q):\n%s", tc.note, text)
			}
		})
	}
}

func writeGenerated(t *testing.T, content string) func(context.Context, Cmd) {
	return func(_ context.Context, c Cmd) {
		for _, a := range c.Args {
			if p, ok := strings.CutPrefix(a, "-generate-config-out="); ok {
				if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
					t.Error(err)
				}
			}
		}
	}
}

// The runner refuses generate for every caller type that may never run it,
// before any tool runs, whatever the API decided.
func TestGenerateRefusedForCallerTypes(t *testing.T) {
	for _, ct := range []model.CallerType{model.CallerCloudAgent, model.CallerService, "", "admin"} {
		t.Run(string(ct), func(t *testing.T) {
			f, _ := generateFixture(t, generatedWithSecrets)
			f.req.CallerType = ct
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckOperationNotAllowed) {
				t.Fatalf("outcome %+v", got)
			}
			if n := f.proc.count(); n != 0 {
				t.Errorf("%d tool processes ran", n)
			}
		})
	}
	for _, ct := range []model.CallerType{model.CallerDeveloper, model.CallerLocalAgent} {
		f, _ := generateFixture(t, generatedWithSecrets)
		f.req.CallerType = ct
		if got, err := f.run(); err != nil || got.Status != model.StatusSucceeded {
			t.Errorf("%s: outcome %+v, %v", ct, got, err)
		}
	}
}

func TestGenerateArgs(t *testing.T) {
	args := generateArgs("/w/plans/unit-0000.tfplan", "/w/generated/unit-0000.tf")
	want := []string{"plan", "-lock=false", "-input=false", "-detailed-exitcode", "-json", "-out=/w/plans/unit-0000.tfplan", "-generate-config-out=/w/generated/unit-0000.tf"}
	if !slices.Equal(args, want) {
		t.Errorf("args %v, want %v", args, want)
	}
}
