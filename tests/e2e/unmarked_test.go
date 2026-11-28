package e2e

// A value a provider copies from a sensitive argument is not sensitive
// (constitution Principle II).
//
// OpenTofu marks a value sensitive where the provider's schema says so, where
// an argument's expression is sensitive, where the language computes it from
// a marked value, and, for state, at the paths the state recorded as
// sensitive. Nothing a provider computes is marked, whatever it computed it
// from. So terraform_data's output (a copy of input, stored unmarked by every
// apply), data "null_data_source"'s outputs (its inputs, during the plan), and
// time_static's unix, year, and the rest (computed from rfc3339 during the
// plan) are unmarked copies of a secret, and any function shows one in plan
// output past both the structural layer and exact-value scrubbing. Before the
// source check refused them (rule tf.unmarked_copy), each unit below showed the
// planted secret through the dev harness: upper(), substr(), and split() of the
// state secret and of the workspace's credential in the plan text, the
// structured summary, `iac result --json`, and the MCP result.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// umState is a unit's state as a real apply of a terraform_data with a
// sensitive password in its input writes it: input.password is recorded as
// sensitive, output (the provider's copy) is not.
func umState(secret string) string {
	v := `{"value":{"name":"orders","password":"` + secret + `"},"type":["object",{"name":"string","password":"string"}]}`
	return `{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"um-e2e","outputs":{},"resources":[{"mode":"managed","type":"terraform_data","name":"vault","provider":"provider[\"terraform.io/builtin/terraform\"]","instances":[{"schema_version":0,` +
		`"attributes":{"id":"um-vault","input":` + v + `,"output":` + v + `,"triggers_replace":null},` +
		`"sensitive_attributes":[[{"type":"get_attr","value":"input"},{"type":"get_attr","value":"password"}]]}]}],"check_results":null}` + "\n"
}

// umReads are reads of a value that would show it, transformed so that no
// exact-value scrubber recognises it.
func umReads(v string) string {
	return fmt.Sprintf("output \"upper\" {\n  value = upper(%[1]s)\n}\n\noutput \"head\" {\n  value = substr(%[1]s, 0, 10)\n}\n\noutput \"chars\" {\n  value = split(\"\", %[1]s)\n}\n\nresource \"terraform_data\" \"spelled\" {\n  input = join(\"-\", split(\"\", %[1]s))\n}\n", v)
}

const umIgnored = "resource \"terraform_data\" \"vault\" {\n  input = { name = \"orders\", password = \"placeholder\" }\n  lifecycle {\n    ignore_changes = [input]\n  }\n}\n\n"

// umAttacks are the units under um/, each with whether its state holds the
// state secret (true) or the credential (false).
var umAttacks = map[string]struct {
	main      string
	credState bool
}{
	// The case first noticed: input ignored, output read from state.
	"um/td-ignored": {main: umIgnored + umReads("terraform_data.vault.output.password")},
	// The whole resource: only input.password carries the mark.
	"um/td-whole": {main: umIgnored + "locals {\n  copy = [for k, v in terraform_data.vault : v if k == \"output\"][0].password\n}\n\n" + umReads("local.copy")},
	// No ignore_changes: input is the credential, as in state, so the
	// resource is unchanged and output is read from state, unmarked.
	"um/td-cred": {credState: true, main: credVar + "resource \"terraform_data\" \"vault\" {\n  input = { name = \"orders\", password = var.db_password }\n}\n\n" + umReads("terraform_data.vault.output.password")},
	// During the plan, with no state at all.
	"um/null": {main: credVar + "terraform {\n  required_providers {\n    null = {\n      source = \"hashicorp/null\"\n    }\n  }\n}\n\ndata \"null_data_source\" \"copy\" {\n  inputs = { p = var.db_password }\n}\n\n" + umReads("data.null_data_source.copy.outputs.p")},
	"um/time": {main: credVar + "terraform {\n  required_providers {\n    time = {\n      source = \"hashicorp/time\"\n    }\n  }\n}\n\nlocals {\n  alphabet = split(\"\", \"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-\")\n}\n\n" +
		"locals {\n  at = [for i in range(4) : index(local.alphabet, substr(var.db_password, i, 1))]\n}\n\n" +
		"resource \"time_static\" \"c\" {\n  count   = 4\n  rfc3339 = format(\"2000-01-01T00:%02d:%02dZ\", floor(local.at[count.index] / 2), local.at[count.index] % 2)\n}\n\noutput \"chars\" {\n  value = time_static.c[*].unix\n}\n"},
}

// umPlant writes the state of every attack unit and of um/ok.
func umPlant(h *devHarness, state, cred string) {
	t := h.t
	t.Helper()
	put := func(unit, content string) {
		p := filepath.Join(h.states.Dir, "gcs", "specplan-sample-state", "payments-dev", filepath.FromSlash(unit), "state.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, a := range umAttacks {
		s := state
		if a.credState {
			s = cred
		}
		put(name, umState(s))
	}
	put("um/ok/input", umState(state))
	h.stateBase = snapshot(t, h.states.Dir)
}

// umLeaks returns the forms of secret (a random string over ftAlphabet) that
// text holds: 5 characters of it in a row, an encoded form, or, in the text
// with every other character removed and the case folded (which undoes
// upper(), split(), and join()), 8 in a row.
func umLeaks(text, secret string) []string {
	found := leakedSubstrings(text, secret)
	squeezed := strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(text, ""))
	for i := 0; i+8 <= len(secret); i++ {
		if s := strings.ToLower(secret[i : i+8]); strings.Contains(squeezed, s) {
			found = append(found, "folded "+s)
		}
	}
	return found
}

// TestLocalUnmarkedCopyIsDeniedBeforeAnyToolRuns sends each attack, as a
// caller who skips the CLI's check, with two different secrets planted: each
// is denied by the runner's source check with rule tf.unmarked_copy before
// any tool starts (the run's only chunk is its status), the CLI's own check
// refuses it before anything is uploaded, and no form of either secret
// appears in any output or the log. Then um/ok, which reads the input in
// place of the output, plans with the secret masked: what the source check's
// message tells a developer to do works and shows nothing.
func TestLocalUnmarkedCopyIsDeniedBeforeAnyToolRuns(t *testing.T) {
	mirror := requireProviderMirror(t, "hashicorp/null")
	requireProviderMirror(t, "hashicorp/time")
	work, err := os.MkdirTemp("", "u") // a short directory: see the random test in generate_test.go
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	store := secretStore{s: &mutableSecrets{m: map[string][]byte{}}}
	h := newDevHarness(t, func(d *runner.DevHarness) {
		// The providers are there so that, without the rule, the attacks
		// plan (and show the secrets); with it, nothing starts.
		d.Settings.MirrorDir = mirror
		d.WorkRoot = work
		d.Secrets = store
		// As in the default catalog.
		d.Catalog.Providers = append(d.Catalog.Providers, "hashicorp/null", "hashicorp/time")
	})
	defer h.dispatcher.Wait()
	h.write("um/ok/input/main.tf", ftBackend("um/ok/input")+umIgnored+
		"output \"upper\" {\n  value     = upper(terraform_data.vault.input.password)\n  sensitive = true\n}\n\nresource \"terraform_data\" \"spelled\" {\n  input = join(\"-\", split(\"\", terraform_data.vault.input.password))\n}\n")
	mc := h.startLocalMCP(alice)

	var outs []cliResult
	var creds []string
	first := map[string]string{}
	for round := range 2 {
		secret, cred := ftCanary(t), ftCanary(t)
		creds = append(creds, cred)
		store.set("payments-db-password", cred)
		umPlant(h, secret, cred)
		for name, a := range umAttacks {
			// One attack at a time: the check covers the whole repository.
			h.write(name+"/main.tf", ftBackend(name)+a.main)
			before := len(h.runs())
			local := h.iac(alice, "plan", filepath.Join(h.repo, filepath.FromSlash(name)))
			if local.code == cli.ExitChanges || local.code == cli.ExitNoChanges || !strings.Contains(local.both, rules.TFUnmarkedCopy) || len(h.runs()) != before {
				t.Errorf("%s: the CLI's check let it through (exit %d, %d new runs):\n%s", name, local.code, len(h.runs())-before, local.both)
			}
			bypass := h.app(alice)
			bypass.Checker = allowAll{}
			r := h.iacWith(bypass, "plan", "--workspace", "payments-dev", filepath.Join(h.repo, filepath.FromSlash(name)))
			if r.code != cli.ExitDenied {
				t.Errorf("%s: exit %d, want %d (denied)\n%s", name, r.code, cli.ExitDenied, r.both)
			}
			run := latestRun(t, h, before)
			cs := h.chunks(run)
			o := outcomeOf(t, cs)
			if run.Status != model.StatusDenied || o.Denial == nil || o.Denial.Check != "source_policy" || !strings.Contains(o.Denial.Message, rules.TFUnmarkedCopy) {
				t.Errorf("%s: run %s ended %s with %+v, want a source_policy denial by %s", name, run.ID, run.Status, o.Denial, rules.TFUnmarkedCopy)
			}
			if len(cs) != 1 {
				t.Errorf("%s: %d chunks, want the status only: something ran before the denial", name, len(cs))
			}
			res := h.iac(alice, "result", "--json", run.ID)
			_, mv := callTool(t, mc.cs, mcp.ToolGetResult, map[string]any{"run_id": run.ID, "include_plan_text": true})
			surfaces := map[string]string{"the CLI's output": r.both, "iac result --json": res.both, "the MCP result": fmt.Sprint(mv), "the local check": local.both}
			for where, text := range surfaces {
				for what, s := range map[string]string{"the state secret": secret, "the credential": cred} {
					if found := umLeaks(text, s); len(found) > 0 {
						t.Errorf("round %d, %s: %s shows %s (%q):\n%s", round, name, where, what, found, text)
					}
				}
				key := name + " " + where
				if round == 0 {
					first[key] = normalise(text)
				} else if normalise(text) != first[key] {
					t.Errorf("%s: %s differs with the secret: %s", name, where, firstDifference(first[key], normalise(text)))
				}
			}
			outs = append(outs, local, r)
			if err := os.RemoveAll(filepath.Join(h.repo, filepath.FromSlash(name))); err != nil {
				t.Fatal(err)
			}
		}

		before := len(h.runs())
		r := h.iac(alice, "plan", "--workspace", "payments-dev", filepath.Join(h.repo, "um", "ok", "input"))
		if r.code != cli.ExitChanges {
			t.Fatalf("um/ok/input: exit %d, want %d (changes)\n%s", r.code, cli.ExitChanges, r.both)
		}
		run := latestRun(t, h, before)
		res := h.iac(alice, "result", "--json", run.ID)
		_, mv := callTool(t, mc.cs, mcp.ToolGetResult, map[string]any{"run_id": run.ID, "include_plan_text": true})
		for where, text := range map[string]string{"the CLI's output": r.both, "iac result --json": res.both, "the MCP result": fmt.Sprint(mv)} {
			for what, s := range map[string]string{"the state secret": secret, "the credential": cred} {
				if found := umLeaks(text, s); len(found) > 0 {
					t.Errorf("round %d, um/ok/input: %s shows %s (%q):\n%s", round, where, what, found, text)
				}
			}
			key := "um/ok/input " + where
			if round == 0 {
				first[key] = normalise(text)
			} else if normalise(text) != first[key] {
				t.Errorf("um/ok/input: %s differs with the secret: %s", where, firstDifference(first[key], normalise(text)))
			}
		}
		if !strings.Contains(planText(h.chunks(run), "um/ok/input"), "terraform_data.spelled") {
			t.Errorf("um/ok/input: the plan text does not show the planned resource:\n%s", r.both)
		}
		outs = append(outs, r)
	}
	h.logMu.Lock()
	logText := h.apiLog.String()
	h.logMu.Unlock()
	for _, cred := range creds {
		if found := umLeaks(logText, cred); len(found) > 0 {
			t.Errorf("the log shows a credential (%q)", found)
		}
	}
	h.checkInvariants(outs...)
}

// latestRun is the one run created since there were before runs.
func latestRun(t *testing.T, h *devHarness, before int) model.Run {
	t.Helper()
	runs := h.runs()
	if len(runs) != before+1 {
		t.Fatalf("%d new runs, want 1", len(runs)-before)
	}
	run := runs[0]
	for _, c := range runs {
		if c.CreatedAt.After(run.CreatedAt) {
			run = c
		}
	}
	return run
}

// umSecret is the value TestOpenTofuDoesNotMarkProviderCopies plants.
const umSecret = "Pr0vider-Copy-Secret-58" // #nosec G101 -- a probe value, not a credential

// TestOpenTofuDoesNotMarkProviderCopies pins, with the real OpenTofu and
// providers, what rule tf.unmarked_copy is built on: each copy below is
// unmarked, so a root output that transforms it needs no `sensitive = true`
// and shows the secret. If one starts to carry the mark (OpenTofu refuses the
// output, or marks it), the rule could be relaxed for it: say so in
// docs/security-model.md.
func TestOpenTofuDoesNotMarkProviderCopies(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	mirror := requireProviderMirror(t, "hashicorp/null")
	requireProviderMirror(t, "hashicorp/time")
	cases := map[string]struct {
		applied, planned string // applied first when not empty
		output           string
		want             string
	}{
		"terraform_data output, input ignored": {
			applied: "resource \"terraform_data\" \"v\" {\n  input = var.s\n}\n",
			planned: "resource \"terraform_data\" \"v\" {\n  input = \"placeholder\"\n  lifecycle {\n    ignore_changes = [input]\n  }\n}\n",
			output:  "upper(terraform_data.v.output)", want: strings.ToUpper(umSecret),
		},
		"terraform_data output, input unchanged": {
			applied: "resource \"terraform_data\" \"v\" {\n  input = var.s\n}\n",
			planned: "resource \"terraform_data\" \"v\" {\n  input = var.s\n}\n",
			output:  "upper(terraform_data.v.output)", want: strings.ToUpper(umSecret),
		},
		"null_data_source outputs": {
			planned: "data \"null_data_source\" \"d\" {\n  inputs = { p = var.s }\n}\n",
			output:  "upper(data.null_data_source.d.outputs.p)", want: strings.ToUpper(umSecret),
		},
		"time_static from rfc3339": {
			planned: "resource \"time_static\" \"t\" {\n  rfc3339 = format(\"2000-01-01T00:00:%02dZ\", length(var.s))\n}\n",
			output:  "time_static.t.second", want: fmt.Sprint(len(umSecret)),
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := filepath.Join(dir, "cli.tfrc")
			writeFile(t, cfg, fmt.Sprintf("provider_installation {\n  filesystem_mirror {\n    path = %q\n  }\n  direct {\n    exclude = [\"*/*/*\"]\n  }\n}\n", mirror))
			env := []string{"TF_CLI_CONFIG_FILE=" + cfg, "TF_IN_AUTOMATION=1", "TF_INPUT=0", "CHECKPOINT_DISABLE=1", "TF_VAR_s=" + umSecret}
			tf := func(args ...string) []byte {
				t.Helper()
				cmd := exec.Command(tofu, args...) // #nosec G204 -- the test's own tool and arguments
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), env...)
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("tofu %s: %v\n%s%s", strings.Join(args, " "), err, out, stderr.String())
				}
				return out
			}
			const decl = "variable \"s\" {\n  type      = string\n  sensitive = true\n}\n\n"
			if c.applied != "" {
				writeFile(t, filepath.Join(dir, "main.tf"), decl+c.applied)
				tf("init", "-input=false", "-no-color")
				tf("apply", "-auto-approve", "-input=false", "-no-color")
			}
			writeFile(t, filepath.Join(dir, "main.tf"), decl+c.planned+"\noutput \"o\" {\n  value = "+c.output+"\n}\n")
			tf("init", "-input=false", "-no-color")
			tf("plan", "-input=false", "-lock=false", "-no-color", "-out=p")
			var plan struct {
				OutputChanges map[string]struct {
					After          any `json:"after"`
					AfterSensitive any `json:"after_sensitive"`
				} `json:"output_changes"`
			}
			if err := json.Unmarshal(tf("show", "-json", "p"), &plan); err != nil {
				t.Fatal(err)
			}
			o := plan.OutputChanges["o"]
			if o.AfterSensitive != false || fmt.Sprint(o.After) != c.want {
				t.Errorf("output o is %v (sensitive %v), want %q unmarked: OpenTofu now marks this copy; the rule tf.unmarked_copy could be relaxed for it", o.After, o.AfterSensitive, c.want)
			}
		})
	}
}
