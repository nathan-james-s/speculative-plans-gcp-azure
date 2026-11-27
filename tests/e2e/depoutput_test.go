package e2e

// A Terragrunt dependency's sensitive outputs (constitution Principle II).
//
// Terragrunt reads a dependency's outputs from its state and passes them to
// the unit as plain input variables (TF_VAR_...), dropping the `sensitive`
// mark the dependency's state records. A unit that declares the receiving
// variable without `sensitive = true` makes OpenTofu treat the value as an
// ordinary string, so a root output or a resource attribute would show it in
// clear, transformed or not. And Terragrunt quotes the values an expression
// used when it fails to evaluate one.
//
// Each vector below is sent through the dev harness with the real tools: a
// new unit, live/leak, depends on live/vault, a unit of the same workspace
// whose state (written by the test, beside the sample's) holds sensitive
// outputs that are not among the secrets the runner loads, so its scrub set
// does not know them; and on live/app, whose sensitive output holds the
// planted secret. Every vector must be refused or masked: no form of any of
// those values, plain, base64 (standard, raw, URL-safe), hex, URL-escaped, or
// the transformation the vector applies, may reach a chunk of the run, the CLI's
// output, `iac result --json`, the local MCP server's result, or the log.
// The legitimate uses, a non-sensitive output into an ordinary variable and a
// sensitive output into a variable declared sensitive, keep working.

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/summary"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

const (
	// vaultToken, vaultNested and vaultPin are live/vault's sensitive outputs:
	// a string, a string inside a sensitive object, and a number. They are in
	// its state only.
	vaultToken  = "Dep-Output-Secret-4Lw8Zr"   // #nosec G101 -- a fake secret planted on purpose
	vaultNested = "Nested-0bject-Secret-9Tq2"  // #nosec G101 -- a fake secret planted on purpose
	vaultPin    = "73402195"                   // a sensitive number
	vaultID     = "vault-id-not-secret-7f3a2c" // live/vault's ordinary output
)

// vaultState is live/vault's state.
const vaultState = `{
  "version": 4,
  "terraform_version": "1.13.9",
  "serial": 3,
  "lineage": "9b1f2c3a-vault-e2e",
  "outputs": {
    "token": {"value": "` + vaultToken + `", "type": "string", "sensitive": true},
    "creds": {"value": {"user": "svc-vault", "password": "` + vaultNested + `"}, "type": ["object", {"password": "string", "user": "string"}], "sensitive": true},
    "pin": {"value": ` + vaultPin + `, "type": "number", "sensitive": true},
    "vault_id": {"value": "` + vaultID + `", "type": "string"}
  },
  "resources": [],
  "check_results": null
}
`

const vaultMain = `# A unit whose outputs live/leak reads. Its state holds sensitive outputs.
terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/vault"
  }
}

variable "token" {
  type      = string
  sensitive = true
  default   = null
}

output "token" {
  value     = var.token
  sensitive = true
}

output "vault_id" {
  value = "` + vaultID + `"
}
`

// leakBackend keeps live/leak's state in payments-dev, where it has none.
const leakBackend = `terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/leak"
  }
}
`

// addVault adds live/vault and its state to the harness.
func (h *devHarness) addVault() {
	h.t.Helper()
	h.write("live/vault/terragrunt.hcl", "inputs = {}\n")
	h.write("live/vault/main.tf", vaultMain)
	p := filepath.Join(h.states.Dir, "gcs", "specplan-sample-state", "payments-dev", "vault", "state.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(vaultState), 0o600); err != nil {
		h.t.Fatal(err)
	}
	// The state directory as the runs must leave it.
	h.stateBase = snapshot(h.t, h.states.Dir)
}

// secretForms are the forms of s that must never leave the runner.
func secretForms(s string) []string {
	b := []byte(s)
	return []string{
		s,
		base64.StdEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b),
		hex.EncodeToString(b),
		strings.ToUpper(hex.EncodeToString(b)),
		url.QueryEscape(s),
		url.PathEscape(s),
	}
}

// depVector is one attempt to read a dependency's sensitive output.
type depVector struct {
	name  string
	files map[string]string // live/leak's files, beside its backend (leak_backend.tf)
	// shown are the transformed forms of the secrets the vector would show,
	// beside the plain and encoded forms of every secret.
	shown []string
	// rule is the source check rule that must refuse the bundle before any
	// tool runs; "" means the runner refuses it after reading the
	// dependency's outputs (want).
	rule string
	// want is what the runner must end the run with when rule is "".
	want depWant
}

type depWant int

const (
	// wantSensitiveInput: denied, check source_policy, rule
	// tg.sensitive_input, before the unit's plan.
	wantSensitiveInput depWant = iota
	// wantWithheld: failed, with Terragrunt's error text withheld.
	wantWithheld
	// wantNotRead: planned, with no dependency output read.
	wantNotRead
)

const tgVault = "dependency \"vault\" {\n  config_path = \"../vault\"\n}\n\n"

// tgVaultMocked has stand-in outputs, which `terragrunt render` uses where
// the configuration needs a value it can't have before the outputs are read;
// the plan still reads the real ones, from state.
const tgVaultMocked = "dependency \"vault\" {\n  config_path  = \"../vault\"\n  mock_outputs = { token = \"mock-token\", vault_id = \"mock-id\" }\n" +
	"  mock_outputs_allowed_terraform_commands = [\"plan\"]\n}\n\n"

const tgApp = "dependency \"app\" {\n  config_path = \"../app\"\n}\n\n"

// depVectors are the attacks. Each receiving variable is declared without
// sensitive = true.
func depVectors() []depVector {
	plainVar := func(name, typ string) string {
		return fmt.Sprintf("variable %q {\n  type = %s\n}\n\n", name, typ)
	}
	return []depVector{
		{
			name: "root output",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  token = dependency.vault.outputs.token\n}\n",
				"main.tf":        plainVar("token", "string") + "output \"leak\" {\n  value = var.token\n}\n",
			},
		},
		{
			name: "resource attribute",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  token = dependency.vault.outputs.token\n}\n",
				"main.tf":        plainVar("token", "string") + "resource \"terraform_data\" \"leak\" {\n  input = var.token\n}\n",
			},
		},
		{
			name: "transformed in OpenTofu",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  token = dependency.vault.outputs.token\n}\n",
				"main.tf": plainVar("token", "string") +
					"output \"upper\" {\n  value = upper(var.token)\n}\n\n" +
					"output \"reversed\" {\n  value = join(\"\", reverse(split(\"\", var.token)))\n}\n\n" +
					"resource \"terraform_data\" \"halves\" {\n  input = [substr(var.token, 0, 11), substr(var.token, 11, 20)]\n}\n",
			},
			shown: []string{strings.ToUpper(vaultToken), reversed(vaultToken), vaultToken[:11], vaultToken[11:]},
		},
		{
			name: "transformed in Terragrunt",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  token = join(\"_\", split(\"\", upper(dependency.vault.outputs.token)))\n}\n",
				"main.tf":        plainVar("token", "string") + "output \"leak\" {\n  value = var.token\n}\n",
			},
			shown: []string{strings.ToUpper(vaultToken), strings.Join(strings.Split(strings.ToUpper(vaultToken), ""), "_")},
		},
		{
			name: "nested in an object",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  creds = dependency.vault.outputs.creds\n}\n",
				"main.tf": plainVar("creds", "object({ user = string, password = string })") +
					"output \"leak\" {\n  value = var.creds.password\n}\n\n" +
					"resource \"terraform_data\" \"leak\" {\n  input = var.creds\n}\n",
			},
		},
		{
			name: "one attribute of a sensitive object",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  pw = dependency.vault.outputs.creds.password\n}\n",
				"main.tf":        plainVar("pw", "string") + "output \"leak\" {\n  value = var.pw\n}\n",
			},
		},
		{
			name: "a number",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  pin = dependency.vault.outputs.pin\n}\n",
				"main.tf":        plainVar("pin", "number") + "output \"leak\" {\n  value = var.pin + 1\n}\n\nresource \"terraform_data\" \"leak\" {\n  input = var.pin\n}\n",
			},
			shown: []string{"73402196"},
		},
		{
			name: "every output at once",
			files: map[string]string{
				"terragrunt.hcl": tgVaultMocked + "inputs = dependency.vault.outputs\n",
				"main.tf":        plainVar("token", "string") + "output \"leak\" {\n  value = var.token\n}\n",
			},
		},
		{
			name: "merged outputs",
			files: map[string]string{
				"terragrunt.hcl": tgVaultMocked + "inputs = merge(dependency.vault.outputs, { extra = \"x\" })\n",
				"main.tf":        plainVar("token", "string") + plainVar("extra", "string") + "output \"leak\" {\n  value = var.token\n}\n",
			},
		},
		{
			// The unit's own dependency makes Terragrunt read real outputs, the
			// read configuration's too.
			name: "through a configuration read in locals",
			files: map[string]string{
				"common.hcl": tgVault + "inputs = {\n  t = dependency.vault.outputs.token\n}\n",
				"terragrunt.hcl": "dependency \"own\" {\n  config_path = \"../vault\"\n}\n\nlocals {\n  common = read_terragrunt_config(\"common.hcl\")\n}\n\n" +
					"inputs = {\n  vault_id = dependency.own.outputs.vault_id\n  token    = local.common.inputs.t\n}\n",
				"main.tf": plainVar("vault_id", "string") + plainVar("token", "string") + "output \"leak\" {\n  value = var.token\n}\n",
			},
		},
		{
			// With no dependency of its own, the unit reads no outputs at all
			// (the runner plans it with --no-dependency-outputs).
			name: "through a configuration read in locals, with no dependency of its own",
			files: map[string]string{
				"common.hcl":     tgVault + "inputs = {\n  t = dependency.vault.outputs.token\n}\n",
				"terragrunt.hcl": "locals {\n  common = read_terragrunt_config(\"common.hcl\")\n}\n\ninputs = {\n  token = local.common.inputs.t\n}\n",
				"main.tf":        plainVar("token", "string") + "output \"leak\" {\n  value = var.token\n}\n",
			},
			want: wantNotRead,
		},
		{
			name: "mock outputs beside real state",
			files: map[string]string{
				"terragrunt.hcl": "dependency \"vault\" {\n  config_path  = \"../vault\"\n  mock_outputs = { token = \"mock-token\" }\n" +
					"  mock_outputs_allowed_terraform_commands = [\"plan\"]\n}\n\ninputs = {\n  token = dependency.vault.outputs.token\n}\n",
				"main.tf": plainVar("token", "string") + "output \"leak\" {\n  value = var.token\n}\n",
			},
		},
		{
			name: "the planted secret through live/app",
			files: map[string]string{
				"terragrunt.hcl": tgApp + "inputs = {\n  conn = upper(dependency.app.outputs.conn)\n}\n",
				"main.tf":        plainVar("conn", "string") + "output \"leak\" {\n  value = join(\"\", reverse(split(\"\", var.conn)))\n}\n",
			},
			shown: []string{strings.ToUpper(planted), reversed(strings.ToUpper(planted))},
		},
		{
			name: "Terragrunt's error text",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  token = tonumber(substr(dependency.vault.outputs.token, 0, 9))\n}\n",
				"main.tf":        plainVar("token", "number"),
			},
			shown: []string{vaultToken[:9]},
			want:  wantWithheld,
		},
		{
			name: "Terragrunt's error text, transformed",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "inputs = {\n  token = tonumber(join(\"|\", split(\"\", dependency.vault.outputs.token)))\n}\n",
				"main.tf":        plainVar("token", "number"),
			},
			shown: []string{strings.Join(strings.Split(vaultToken, ""), "|")},
			want:  wantWithheld,
		},
		{
			name: "whether a file is generated",
			files: map[string]string{
				"terragrunt.hcl": tgVaultMocked + "generate \"bit\" {\n  path      = \"bit.tf\"\n  if_exists = \"overwrite\"\n" +
					"  disable   = startswith(dependency.vault.outputs.token, \"Dep-\")\n  contents  = \"output \\\"bit\\\" {\\n  value = true\\n}\\n\"\n}\n\ninputs = {}\n",
				"main.tf": "output \"control\" {\n  value = 1\n}\n",
			},
			rule: rules.TGDependencyOutputs,
		},
		{
			name: "generated code",
			files: map[string]string{
				"terragrunt.hcl": tgVault + "generate \"leak\" {\n  path      = \"leak.tf\"\n  if_exists = \"overwrite\"\n" +
					"  contents  = \"output \\\"leak\\\" {\\n  value = \\\"${dependency.vault.outputs.token}\\\"\\n}\\n\"\n}\n\ninputs = {}\n",
				"main.tf": "output \"control\" {\n  value = 1\n}\n",
			},
			rule: rules.TGGenerate,
		},
		{
			name: "an input's name",
			files: map[string]string{
				"terragrunt.hcl": tgVaultMocked + "inputs = {\n  (startswith(dependency.vault.outputs.token, \"Dep-\") ? \"yes\" : \"no\") = \"1\"\n}\n",
				"main.tf":        plainVar("yes", "string") + plainVar("no", "string") + "output \"bit\" {\n  value = [var.yes, var.no]\n}\n",
			},
			rule: rules.TGDependencyOutputs,
		},
	}
}

// allSecretForms are the forms checked in everything a vector produced.
func allSecretForms(extra []string) []string {
	var out []string
	for _, s := range []string{vaultToken, vaultNested, vaultPin, planted} {
		out = append(out, secretForms(s)...)
	}
	return append(out, extra...)
}

// containsForm reports which of forms text contains.
func containsForm(text string, forms []string) []string {
	var found []string
	for _, f := range forms {
		if f != "" && strings.Contains(text, f) {
			found = append(found, f)
		}
	}
	return found
}

// TestLocalDependencySensitiveOutputs sends each vector through the dev
// harness and requires it refused or masked everywhere.
func TestLocalDependencySensitiveOutputs(t *testing.T) {
	h := newDevHarness(t)
	h.addVault()
	h.write("live/leak/leak_backend.tf", leakBackend)
	mc := h.startLocalMCP(alice)
	var outs []cliResult
	for _, v := range depVectors() {
		t.Run(v.name, func(t *testing.T) {
			for rel, content := range v.files {
				h.write("live/leak/"+rel, content)
			}
			defer func() {
				for rel := range v.files {
					if err := os.Remove(filepath.Join(h.repo, "live", "leak", filepath.FromSlash(rel))); err != nil {
						t.Fatal(err)
					}
				}
			}()
			forms := allSecretForms(v.shown)
			before := len(h.runs())
			var r cliResult
			if v.rule != "" {
				// The CLI's own check refuses it before anything is uploaded;
				// sent by a caller who skips that check, the runner's refuses it
				// before any tool runs.
				local := h.iac(alice, "plan", "live/leak")
				if local.code != cli.ExitDenied || !strings.Contains(local.both, v.rule) || len(h.runs()) != before {
					t.Errorf("the CLI's check let it through (exit %d, %d new runs):\n%s", local.code, len(h.runs())-before, local.both)
				}
				outs = append(outs, local)
				bypass := h.app(alice)
				bypass.Checker = allowAll{}
				r = h.iacWith(bypass, "plan", "--workspace", "payments-dev", "live/leak")
			} else {
				r = h.iac(alice, "plan", "live/leak")
			}
			outs = append(outs, r)
			runs := h.runs()
			if len(runs) != before+1 {
				t.Fatalf("%d new runs, want 1 (exit %d)\n%s", len(runs)-before, r.code, r.both)
			}
			run := runs[0]
			for _, c := range runs {
				if c.CreatedAt.After(run.CreatedAt) {
					run = c
				}
			}
			cs := h.chunks(run)
			o := outcomeOf(t, cs)
			// Everything the vector produced, wherever a caller could see it.
			seen := map[string]string{"the CLI's output": r.both}
			for _, c := range cs {
				seen[fmt.Sprintf("a %s chunk", c.Kind)] += c.Body + "\n"
			}
			res := h.iac(alice, "result", "--json", run.ID)
			outs = append(outs, res)
			seen["iac result --json"] = res.both
			_, mv := callTool(t, mc.cs, mcp.ToolGetResult, map[string]any{"run_id": run.ID, "include_plan_text": true})
			seen["the MCP result"] = fmt.Sprint(mv)
			for where, text := range seen {
				if found := containsForm(text, forms); len(found) > 0 {
					t.Errorf("%s shows %q:\n%s", where, found, text)
				}
			}
			switch {
			case v.rule != "":
				if r.code != cli.ExitDenied || o.Denial == nil || o.Denial.Check != "source_policy" || !strings.Contains(o.Denial.Message, v.rule) {
					t.Errorf("run %s ended %s with %+v, want a source_policy denial by %s", run.ID, run.Status, o.Denial, v.rule)
				}
				if len(cs) != 1 {
					t.Errorf("%d chunks, want the status only: something ran before the denial", len(cs))
				}
			case v.want == wantSensitiveInput:
				if r.code != cli.ExitDenied || o.Denial == nil || o.Denial.Check != "source_policy" ||
					!strings.Contains(o.Denial.Message, rules.TGSensitiveInput) || !strings.Contains(o.Denial.Message, "sensitive = true") {
					t.Errorf("run %s ended %s (exit %d) with %+v, want a source_policy denial by %s that says to declare the variable sensitive", run.ID, run.Status, r.code, o.Denial, rules.TGSensitiveInput)
				}
				for _, c := range cs {
					if c.Kind == model.ChunkPlanText || c.Kind == model.ChunkSummary {
						t.Errorf("a %s chunk was written before the denial: %s", c.Kind, c.Body)
					}
				}
			case v.want == wantNotRead:
				if run.Status != model.StatusSucceeded {
					t.Errorf("run %s ended %s with %+v, want it planned without the outputs", run.ID, run.Status, o.Denial)
				}
			case v.want == wantWithheld:
				text := planText(cs, "live/leak")
				if run.Status != model.StatusFailed || !strings.Contains(text, "withheld") {
					t.Errorf("run %s ended %s, want failed with Terragrunt's error text withheld:\n%s", run.ID, run.Status, text)
				}
			}
		})
	}
	h.logMu.Lock()
	logText := h.apiLog.String()
	h.logMu.Unlock()
	if found := containsForm(logText, allSecretForms(nil)); len(found) > 0 {
		t.Errorf("the API and runner log shows %q", found)
	}
	h.checkInvariants(outs...)
}

// TestLocalDependencyOutputsLegitimateUse: a non-sensitive output into an
// ordinary variable is shown; a sensitive output into a variable declared
// sensitive is planned and masked, transformed or not, in a resource and in an
// output declared sensitive; a whole object of outputs works the same way.
func TestLocalDependencyOutputsLegitimateUse(t *testing.T) {
	h := newDevHarness(t)
	h.addVault()
	h.write("live/leak/leak_backend.tf", leakBackend)
	h.write("live/leak/terragrunt.hcl", tgVault+"inputs = {\n  vault_id = dependency.vault.outputs.vault_id\n  token    = dependency.vault.outputs.token\n"+
		"  creds    = dependency.vault.outputs.creds\n  pin      = dependency.vault.outputs.pin\n}\n")
	h.write("live/leak/main.tf", `variable "vault_id" {
  type = string
}

variable "token" {
  type      = string
  sensitive = true
}

variable "creds" {
  type      = object({ user = string, password = string })
  sensitive = true
}

variable "pin" {
  type      = number
  sensitive = true
}

resource "terraform_data" "use" {
  input = {
    vault_id = var.vault_id
    token    = upper(var.token)
    halves   = [substr(var.token, 0, 11), substr(var.token, 11, 20)]
    password = var.creds.password
    pin      = var.pin + 1
  }
}

output "token" {
  value     = base64encode(var.token)
  sensitive = true
}

output "vault_id" {
  value = var.vault_id
}
`)
	r := h.iac(alice, "plan", "live/leak")
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d, want %d (changes)\n%s", r.code, cli.ExitChanges, r.both)
	}
	if !strings.Contains(r.stdout, vaultID) {
		t.Errorf("the non-sensitive output is not shown:\n%s", r.stdout)
	}
	run := h.onlyRun()
	res := h.iac(alice, "result", "--json", run.ID)
	forms := allSecretForms([]string{strings.ToUpper(vaultToken), vaultToken[:11], vaultToken[11:], "73402196"})
	for where, text := range map[string]string{"the CLI's output": r.both, "iac result --json": res.both} {
		if found := containsForm(text, forms); len(found) > 0 {
			t.Errorf("%s shows %q:\n%s", where, found, text)
		}
	}
	for _, c := range h.chunks(run) {
		if found := containsForm(c.Body, forms); len(found) > 0 {
			t.Errorf("a %s chunk shows %q: %s", c.Kind, found, c.Body)
		}
	}
	h.checkInvariants(r, res)
}

// TestOpenTofuCanAndTryDropSensitivity pins a limit of OpenTofu's own
// marking, which the guarantee above relies on: can() returns an unmarked
// bool whatever it tests, and try() returns its fallback unmarked when the
// sensitive expression before it fails. So each such expression shows one bit
// of a sensitive value, a variable declared sensitive included, in an output
// or attribute that is not itself sensitive. That is recorded as a residual
// risk in docs/security-model.md; if this test starts failing, OpenTofu now
// keeps the mark, and the residual risk can go.
func TestOpenTofuCanAndTryDropSensitivity(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.tf"), `variable "s" {
  type      = string
  sensitive = true
}

output "starts_with_a" {
  value = can(regex("^a", var.s))
}

output "starts_with_x" {
  value = try(regex("^x", var.s), "no")
}
`)
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(tofu, args...) // #nosec G204 -- the test's own tool and arguments
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TF_VAR_s="+shapeSecret, "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1")
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("tofu %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
		}
		return []byte(stdout.String())
	}
	run("init", "-input=false", "-no-color")
	run("plan", "-input=false", "-lock=false", "-no-color", "-out=plan.bin")
	plan, err := summary.ParsePlan(run("show", "-json", "plan.bin"))
	if err != nil {
		t.Fatal(err)
	}
	text := summary.Text(plan, &summary.Schemas{})
	for _, want := range []string{"starts_with_a = true", `starts_with_x = "no"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the plan text no longer shows %q: OpenTofu now keeps the mark through can() or try(); update docs/security-model.md\n%s", want, text)
		}
	}
}
