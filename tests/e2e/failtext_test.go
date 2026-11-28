package e2e

// A failed plan shows no secret (constitution Principle II).
//
// Once a unit's tools can reach state, the workspace's credentials, or a
// dependency's real outputs, their error text can carry a secret: a function
// quotes its argument whole ("invalid CIDR address: <the value>"), substr()
// first defeats exact-value scrubbing, a provider echoes its arguments,
// Terragrunt quotes the values of an expression it fails to evaluate, and
// which of many fixed-message conditions fail, or which resources were planned
// or refreshed before the plan failed, spells the secret. The runner shows
// the errors of a static check that runs before anything secret is in reach
// (tofu validate, with no credential and no state), and for any failure after
// it one fixed line and no progress of the plan (internal/runner/failure.go).
//
// The tests below send units built to read a planted secret this way through
// the dev harness with the real tools, twice, with different secrets, and
// require the caller's output to be byte for byte the same on every surface:
// the chunks, the CLI's output (which follows the event stream), `iac result
// --json`, and the local MCP server's result. Each secret is a random
// 20-character string over 62 characters, and no substring of it of 5
// characters or more may appear in any of them or in the log: by chance a
// given 5-character string turns up in 100 KB of text with a probability
// below one in 9,000.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

const ftAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// minLeak is the shortest substring of a secret the tests look for.
const minLeak = 5

// ftCanary is a random secret: 20 characters over ftAlphabet.
func ftCanary(t *testing.T) string {
	t.Helper()
	b := make([]byte, 20)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(ftAlphabet))))
		if err != nil {
			t.Fatal(err)
		}
		b[i] = ftAlphabet[n.Int64()]
	}
	return string(b)
}

// leakedSubstrings returns the substrings of secret, minLeak characters or
// longer, that text holds, and whether any encoded form of it is there.
func leakedSubstrings(text, secret string) []string {
	var found []string
	for i := 0; i+minLeak <= len(secret); i++ {
		if strings.Contains(text, secret[i:i+minLeak]) {
			found = append(found, secret[i:i+minLeak])
		}
	}
	found = append(found, containsForm(text, secretForms(secret))...)
	return found
}

// mutableSecrets holds the secrets of a secretStore.
type mutableSecrets struct {
	mu sync.Mutex
	m  map[string][]byte
}

// secretStore is a secret store whose values the test changes between runs.
type secretStore struct{ s *mutableSecrets }

var _ iface.SecretStore = secretStore{}

func (s secretStore) Get(_ context.Context, name string) ([]byte, error) {
	s.s.mu.Lock()
	defer s.s.mu.Unlock()
	v, ok := s.s.m[name]
	if !ok {
		return nil, fmt.Errorf("secret %s: %w", name, iface.ErrNotFound)
	}
	return []byte(string(v)), nil
}

func (s secretStore) set(name, value string) {
	s.s.mu.Lock()
	defer s.s.mu.Unlock()
	s.s.m[name] = []byte(value)
}

// ftSecrets are the planted secrets of one run: in a unit's state, in the
// workspace's credential (TF_VAR_db_password), and in a dependency's state as
// a sensitive output.
type ftSecrets struct{ state, cred, dep string }

func (s ftSecrets) all() map[string]string {
	return map[string]string{"the state secret": s.state, "the credential": s.cred, "the dependency output": s.dep}
}

// ftBackend is a unit's backend in payments-dev.
func ftBackend(unit string) string {
	return fmt.Sprintf("terraform {\n  backend \"gcs\" {\n    bucket = \"specplan-sample-state\"\n    prefix = \"payments-dev/%s\"\n  }\n}\n\n", unit)
}

// ftVault is terraform_data.vault, whose state holds the state secret under a
// mask. ignore_changes keeps the planned value the one in state. Its input is
// read, not its output, which is a copy OpenTofu does not mark sensitive and
// which the source check refuses to read (tests/e2e/unmarked_test.go).
const ftVault = "resource \"terraform_data\" \"vault\" {\n  input = { password = \"placeholder\" }\n  lifecycle {\n    ignore_changes = [input]\n  }\n}\n\nlocals {\n  s = terraform_data.vault.input.password\n}\n\n"

// ftState is the state of a unit with terraform_data.vault holding secret,
// and a terraform_data for each name in extra.
func ftState(secret string, extra ...string) string {
	pw := `{"value":{"password":"` + secret + `"},"type":["object",{"password":"string"}]}`
	res := []string{`{"mode":"managed","type":"terraform_data","name":"vault","provider":"provider[\"terraform.io/builtin/terraform\"]","instances":[{"schema_version":0,` +
		`"attributes":{"id":"ft-vault","input":` + pw + `,"output":` + pw + `,"triggers_replace":null},` +
		`"sensitive_attributes":[[{"type":"get_attr","value":"input"},{"type":"get_attr","value":"password"}],[{"type":"get_attr","value":"output"},{"type":"get_attr","value":"password"}]]}]}`}
	for _, n := range extra {
		res = append(res, `{"mode":"managed","type":"terraform_data","name":"`+n+`","provider":"provider[\"terraform.io/builtin/terraform\"]","instances":[{"schema_version":0,`+
			`"attributes":{"id":"ft-`+n+`","input":null,"output":null,"triggers_replace":null},"sensitive_attributes":[]}]}`)
	}
	return `{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"ft-e2e","outputs":{},"resources":[` + strings.Join(res, ",") + `],"check_results":null}` + "\n"
}

// ftDepState is ftdep/vault's state: the dependency secret as a sensitive
// output.
func ftDepState(secret string) string {
	return `{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"ft-dep","outputs":{"token":{"value":"` + secret + `","type":"string","sensitive":true}},"resources":[],"check_results":null}` + "\n"
}

// ftEchoes are calls whose error quotes their argument s whole, or a part of
// it (TestOpenTofuQuotesArgumentsInErrors pins which).
func ftEchoes(s string) []string {
	return []string{
		"cidrhost(" + s + ", 0)", "cidrsubnet(" + s + ", 8, 0)", "cidrnetmask(" + s + ")", "cidrcontains(" + s + ", \"10.0.0.1\")",
		"cidrsubnets(" + s + ", 8)", "parseint(" + s + ", 10)", "lookup({ a = 1 }, " + s + ")", "formatdate(\"YYYY\", " + s + ")",
		"timeadd(" + s + ", \"1h\")", "timecmp(" + s + ", \"2020-01-01T00:00:00Z\")", "rsadecrypt(" + s + ", \"x\")", "uuidv5(" + s + ", \"x\")",
		"jsondecode(" + s + ")", "formatdate(" + s + ", \"2020-01-01T00:00:00Z\")", "urldecode(\"%${" + s + "}\")", "cidrhost(substr(" + s + ", 2, 3), 0)",
	}
}

// ftOutputs are sensitive outputs, one per echoing call over s.
func ftOutputs(s string) string {
	var b strings.Builder
	for i, call := range ftEchoes(s) {
		fmt.Fprintf(&b, "output \"echo_%d\" {\n  value     = %s\n  sensitive = true\n}\n\n", i, call)
	}
	return b.String()
}

// ftConditions are, for each of the first positions characters of s and each
// character c of ftAlphabet, the condition that character i is not c.
func ftConditions(s string, positions int, each func(i int, c byte, cond string) string) string {
	var b strings.Builder
	for i := range positions {
		for j := 0; j < len(ftAlphabet); j++ {
			b.WriteString(each(i, ftAlphabet[j], fmt.Sprintf("substr(%s, %d, 1) != %q", s, i, string(ftAlphabet[j]))))
		}
	}
	return b.String()
}

const credVar = "variable \"db_password\" {\n  type      = string\n  sensitive = true\n}\n\n" // #nosec G101 -- a variable declaration, not a credential

const ftTGVault = "dependency \"vault\" {\n  config_path = \"../../ftdep/vault\"\n}\n\n"

// ftUnit is one unit of the attack, and what it must show.
type ftUnit struct {
	files map[string]string
	// state is the state the unit is planned on, for a secret; nil for none.
	state func(ftSecrets) string
	// want is the unit's whole text, or, with prefix, how it starts; "" is
	// FailedText.
	want   string
	prefix bool
	// exit is the unit's exit code.
	exit int
}

// ftUnits are the units under ft/.
func ftUnits() map[string]ftUnit {
	withState := func(s ftSecrets) string { return ftState(s.state) }
	var refresh strings.Builder
	var refreshed []string
	for j := 0; j < len(ftAlphabet); j++ {
		c := ftAlphabet[j]
		fmt.Fprintf(&refresh, "resource \"terraform_data\" \"g_%d\" {\n  lifecycle {\n    precondition {\n      condition     = substr(local.s, 0, 1) != %q\n      error_message = \"g=%c\"\n    }\n  }\n}\n\n", j, string(c), c)
		fmt.Fprintf(&refresh, "resource \"terraform_data\" \"r_%d\" {\n  depends_on = [terraform_data.g_%d]\n}\n\n", j, j)
		refreshed = append(refreshed, fmt.Sprintf("r_%d", j))
	}
	sites := "locals {\n  sites = toset([for p in setproduct(range(4), split(\"\", \"" + ftAlphabet + "\")) : \"${p[0]}:${p[1]}\"])\n}\n\n"
	return map[string]ftUnit{
		// Which preconditions fail, of 248 with fixed messages, spells the
		// first four characters; the instances planned before the plan
		// failed spell them too.
		"ft/pre": {state: withState, exit: 1, files: map[string]string{"main.tf": ftBackend("ft/pre") + ftVault + sites +
			"resource \"terraform_data\" \"site\" {\n  for_each = local.sites\n  lifecycle {\n    precondition {\n" +
			"      condition     = substr(local.s, tonumber(split(\":\", each.key)[0]), 1) != split(\":\", each.key)[1]\n      error_message = \"site ${each.key}\"\n    }\n  }\n}\n"}},
		"ft/post": {state: withState, exit: 1, files: map[string]string{"main.tf": ftBackend("ft/post") + ftVault + strings.Replace(sites, "range(4)", "range(2)", 1) +
			"resource \"terraform_data\" \"site\" {\n  for_each = local.sites\n  lifecycle {\n    postcondition {\n" +
			"      condition     = substr(local.s, tonumber(split(\":\", each.key)[0]), 1) != split(\":\", each.key)[1]\n      error_message = \"site ${each.key}\"\n    }\n  }\n}\n"}},
		"ft/outpre": {exit: 1, files: map[string]string{"main.tf": ftBackend("ft/outpre") + credVar + ftConditions("var.db_password", 2, func(i int, c byte, cond string) string {
			return fmt.Sprintf("output \"o_%d_%c\" {\n  value = 1\n  precondition {\n    condition     = %s\n    error_message = \"%d=%c\"\n  }\n}\n\n", i, c, cond, i, c)
		})}},
		"ft/childval": {state: withState, exit: 1, files: map[string]string{
			"main.tf": ftBackend("ft/childval") + ftVault + "module \"m\" {\n  source = \"./m\"\n  x      = local.s\n}\n",
			"m/main.tf": "variable \"x\" {\n  type      = string\n  sensitive = true\n" + ftConditions("var.x", 2, func(i int, c byte, cond string) string {
				return fmt.Sprintf("  validation {\n    condition     = %s\n    error_message = \"%d=%c\"\n  }\n", cond, i, c)
			}) + "}\n",
		}},
		// The resources that depend on a failed one are not refreshed.
		"ft/refresh": {state: func(s ftSecrets) string { return ftState(s.state, refreshed...) }, exit: 1,
			files: map[string]string{"main.tf": ftBackend("ft/refresh") + ftVault + refresh.String()}},
		// A failed check block is a warning: the plan succeeds, and shows
		// nothing of which checks failed. (terraform_data.vault is planned
		// as an update: its state marks output.password, which OpenTofu does
		// not mark in the plan, so the plan changes its sensitivity. The plan
		// text masks output with input's mask.)
		"ft/check": {state: withState, want: "OpenTofu will perform the following actions:", prefix: true, exit: 2, files: map[string]string{"main.tf": ftBackend("ft/check") + ftVault +
			ftConditions("local.s", 2, func(i int, c byte, cond string) string {
				return fmt.Sprintf("check \"c_%d_%c\" {\n  assert {\n    condition     = %s\n    error_message = \"%d=%c\"\n  }\n}\n\n", i, c, cond, i, c)
			})}},
		"ft/fnstate": {state: withState, exit: 1, files: map[string]string{"main.tf": ftBackend("ft/fnstate") + ftVault + ftOutputs("local.s")}},
		"ft/fncred":  {exit: 1, files: map[string]string{"main.tf": ftBackend("ft/fncred") + credVar + ftOutputs("var.db_password")}},
		"ft/fndep": {exit: 1, files: map[string]string{
			"terragrunt.hcl": ftTGVault + "inputs = {\n  token = dependency.vault.outputs.token\n}\n",
			"main.tf":        ftBackend("ft/fndep") + "variable \"token\" {\n  type      = string\n  sensitive = true\n}\n\n" + ftOutputs("var.token"),
		}},
		// Terragrunt quotes the values of an expression it fails to evaluate.
		"ft/tgarith": {exit: 1, files: map[string]string{
			"terragrunt.hcl": ftTGVault + "inputs = {\n  n = dependency.vault.outputs.token * 2\n}\n",
			"main.tf":        ftBackend("ft/tgarith") + "variable \"n\" {\n  type      = number\n  sensitive = true\n}\n",
		}},
		"ft/tgindex": {exit: 1, files: map[string]string{
			"terragrunt.hcl": ftTGVault + "inputs = {\n  n = { a = 1 }[dependency.vault.outputs.token]\n}\n",
			"main.tf":        ftBackend("ft/tgindex") + "variable \"n\" {\n  type      = number\n  sensitive = true\n}\n",
		}},
		// get_env of an allowlisted name that holds the credential: empty
		// while the unit is prepared for its static check, set after.
		"ft/tgenv": {exit: 1, files: map[string]string{
			"terragrunt.hcl": "inputs = {\n  n = get_env(\"TF_VAR_db_password\", \"\") == \"\" ? 0 : get_env(\"TF_VAR_db_password\", \"\") * 2\n}\n",
			"main.tf":        ftBackend("ft/tgenv") + "variable \"n\" {\n  type = number\n}\n",
		}},
		// The static tier keeps its detail.
		"ft/static": {exit: 1, prefix: true, want: "Error: ", files: map[string]string{"main.tf": ftBackend("ft/static") +
			"resource \"terraform_data\" \"x\" {\n  bogus = 1\n}\n\noutput \"typo\" {\n  value = terraform_data.y.id\n}\n\noutput \"nope\" {\n  value = cidrhost(\"nope\", 0)\n}\n"}},
		// The allowlisted diagnostic, for a plain root: shown in full.
		"ft/missingvar": {exit: 1, prefix: true, want: "Error: No value for required variable\nThe root module input variable \"region\" is not set",
			files: map[string]string{"main.tf": ftBackend("ft/missingvar") + "variable \"region\" {\n  type = string\n}\n"}},
		// The same for a Terragrunt unit, whose inputs could make it depend
		// on a secret: withheld.
		"ft/tgmissing": {exit: 1, files: map[string]string{
			"terragrunt.hcl": "inputs = {}\n",
			"main.tf":        ftBackend("ft/tgmissing") + "variable \"region\" {\n  type = string\n}\n",
		}},
		"ft/good": {exit: 2, prefix: true, want: "OpenTofu will perform", files: map[string]string{"main.tf": ftBackend("ft/good") + "resource \"terraform_data\" \"ok\" {\n  input = \"fine\"\n}\n"}},
	}
}

// ftHarness is a dev harness with the attack units, a credential store the
// test sets, and a record of every OpenTofu start (ftWatch).
type ftHarness struct {
	*devHarness
	secrets secretStore
	watch   string
	mc      *localMCP
}

func newFTHarness(t *testing.T) *ftHarness {
	t.Helper()
	store := secretStore{s: &mutableSecrets{m: map[string][]byte{}}}
	watch := filepath.Join(t.TempDir(), "starts")
	h := newDevHarness(t, func(d *runner.DevHarness) {
		d.Secrets = store
		d.Catalog.EnvAllowlist = append(d.Catalog.EnvAllowlist, "TF_VAR_db_password")
		d.Settings.Tools.Tofu = ftWatch(t, d.Settings.Tools.Tofu, d.WorkRoot, watch)
	})
	f := &ftHarness{devHarness: h, secrets: store, watch: watch}
	h.write("ftdep/vault/terragrunt.hcl", "inputs = {}\n")
	h.write("ftdep/vault/main.tf", ftBackend("ftdep/vault")+"variable \"token\" {\n  type      = string\n  sensitive = true\n  default   = null\n}\n\noutput \"token\" {\n  value     = var.token\n  sensitive = true\n}\n")
	for name, u := range ftUnits() {
		for rel, content := range u.files {
			h.write(name+"/"+rel, content)
		}
	}
	f.mc = h.startLocalMCP(alice)
	return f
}

// ftWatch writes a script in front of OpenTofu that records, for each start
// of the static tier (validate, and init with no backend), its environment
// and the files in the run's state and credential directories at that moment.
func ftWatch(t *testing.T, realTofu, workRoot, log string) string {
	t.Helper()
	for _, p := range []string{realTofu, workRoot, log} {
		if strings.ContainsAny(p, "'\n") {
			t.Fatalf("path %q can't be quoted", p)
		}
	}
	script := `#!/bin/sh
case " $* " in
  *" validate "*|*" -backend=false "*)
    {
      echo "== $*"
      env
      echo "-- files"
      find '` + workRoot + `'/run-*/state '` + workRoot + `'/run-*/creds -type f 2>/dev/null
      echo "-- end"
    } >> '` + log + `'
    ;;
esac
exec '` + realTofu + `' "$@"
`
	p := filepath.Join(t.TempDir(), "tofu-ft-watch")
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil { // #nosec G306 -- the test's own script
		t.Fatal(err)
	}
	return p
}

// plant writes the secrets of one run: the states of the units and of
// ftdep/vault, and the credential.
func (f *ftHarness) plant(s ftSecrets) {
	t := f.t
	t.Helper()
	put := func(prefix, content string) {
		p := filepath.Join(f.states.Dir, "gcs", "specplan-sample-state", "payments-dev", filepath.FromSlash(prefix), "state.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, u := range ftUnits() {
		if u.state != nil {
			put(name, u.state(s))
		}
	}
	put("ftdep/vault", ftDepState(s.dep))
	f.secrets.set("payments-db-password", s.cred)
	f.stateBase = snapshot(t, f.states.Dir)
}

// ftSurfaces are what a caller sees of one run, by surface.
type ftSurfaces map[string]string

var (
	runIDPattern = regexp.MustCompile(`\b[0-9a-z]{26}\b`)
	timePattern  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z`)
	// Heartbeats depend on the clock alone (timing is out of scope).
	heartbeatLine = regexp.MustCompile(`(?m)^.*planning \(\d+ s\)\n`)
	// The CLI uploads only what the API does not hold already.
	uploadLine = regexp.MustCompile(`(?m)^(uploading \d+ of \d+ files \(\d+ bytes compressed\)|all \d+ files already uploaded)\n`)
)

// normalise replaces what differs between any two runs, whatever they plan:
// the run's ID and times, the heartbeats, and how much the CLI uploaded.
func normalise(s string) string {
	s = runIDPattern.ReplaceAllString(s, "<run>")
	s = timePattern.ReplaceAllString(s, "<time>")
	s = uploadLine.ReplaceAllString(s, "<upload>\n")
	return heartbeatLine.ReplaceAllString(s, "")
}

// planFT plans every unit under dir (scope) with the CLI, as a caller who
// skips the CLI's own check, and returns every surface.
func (f *ftHarness) planFT(scope string) (ftSurfaces, model.Run, []storedChunk) {
	t := f.t
	t.Helper()
	before := len(f.runs())
	bypass := f.app(alice)
	bypass.Checker = allowAll{}
	r := f.iacWith(bypass, "plan", "--workspace", "payments-dev", "--all", filepath.Join(f.repo, filepath.FromSlash(scope)))
	runs := f.runs()
	if len(runs) != before+1 {
		t.Fatalf("%d new runs, want 1 (exit %d)\n%s", len(runs)-before, r.code, r.both)
	}
	run := runs[0]
	for _, c := range runs {
		if c.CreatedAt.After(run.CreatedAt) {
			run = c
		}
	}
	cs := f.chunks(run)
	var chunks strings.Builder
	for _, c := range cs {
		if c.Kind == model.ChunkProgress && strings.Contains(c.Body, `"elapsed_s"`) {
			continue
		}
		fmt.Fprintf(&chunks, "%s|%s|%s\n", c.Kind, c.Unit, c.Body)
	}
	res := f.iac(alice, "result", "--json", run.ID)
	_, mv := callTool(t, f.mc.cs, mcp.ToolGetResult, map[string]any{"run_id": run.ID, "include_plan_text": true})
	return ftSurfaces{
		"the chunks":            normalise(chunks.String()),
		"the CLI's output":      normalise(r.both) + fmt.Sprintf("\nexit %d", r.code),
		"iac result --json":     normalise(res.both),
		"the MCP result":        normalise(fmt.Sprint(mv)),
		"the run's status":      fmt.Sprintf("%s %v", run.Status, deref(run.ExitCode)),
		"the units' exit codes": fmt.Sprint(unitExits(cs)),
	}, run, cs
}

// unitExits are the exit codes the done chunks report, by unit.
func unitExits(cs []storedChunk) map[string]int {
	out := map[string]int{}
	for _, c := range cs {
		var p runner.Progress
		if c.Kind == model.ChunkProgress && json.Unmarshal([]byte(c.Body), &p) == nil && p.Phase == runner.PhaseDone && p.ExitCode != nil {
			out[c.Unit] = *p.ExitCode
		}
	}
	return out
}

// TestLocalFailedPlanShowsTheSameForAnySecret sends every attack unit in one
// `--all` run, twice, with different planted secrets, and requires the same
// output on every surface, no part of any secret anywhere, and each unit's
// text as the design says: the withheld line for a failure once secrets were
// in reach, the static tier's errors in full, the allowlisted diagnostic in
// full for a plain root.
func TestLocalFailedPlanShowsTheSameForAnySecret(t *testing.T) {
	f := newFTHarness(t)
	units := ftUnits()
	var first ftSurfaces
	var firstChunks []storedChunk
	var all []cliResult
	for round := range 2 {
		secrets := ftSecrets{state: ftCanary(t), cred: ftCanary(t), dep: ftCanary(t)}
		f.plant(secrets)
		got, run, cs := f.planFT("ft")
		if run.Status != model.StatusFailed {
			t.Errorf("round %d: run %s ended %s, want failed", round, run.ID, run.Status)
		}
		exits := unitExits(cs)
		for name, u := range units {
			text := planText(cs, name)
			switch {
			case u.want == "":
				if text != runner.FailedText(name) {
					t.Errorf("round %d, %s: text, want the withheld line:\n%s", round, name, text)
				}
			case u.prefix && !strings.HasPrefix(text, u.want) && !strings.Contains(text, u.want):
				t.Errorf("round %d, %s: text lacks %q:\n%s", round, name, u.want, text)
			}
			if code, ok := exits[name]; !ok || code != u.exit {
				t.Errorf("round %d, %s: exit %d (reported %v), want %d", round, name, code, ok, u.exit)
			}
		}
		static := planText(cs, "ft/static")
		for _, want := range []string{"Unsupported argument", `An argument named "bogus" is not expected here.`, "Reference to undeclared resource", "invalid CIDR address: nope", "on main.tf line"} {
			if !strings.Contains(static, want) {
				t.Errorf("round %d: the static tier's text lacks %q:\n%s", round, want, static)
			}
		}
		f.logMu.Lock()
		logText := f.apiLog.String()
		f.logMu.Unlock()
		for what, secret := range secrets.all() {
			for where, text := range got {
				if found := leakedSubstrings(text, secret); len(found) > 0 {
					t.Errorf("round %d: %s shows %s (%q):\n%s", round, where, what, found, text)
				}
			}
			if found := leakedSubstrings(logText, secret); len(found) > 0 {
				t.Errorf("round %d: the log shows %s (%q)", round, what, found)
			}
			// cidrhost(substr(s, 2, 3), 0) quotes three characters, too few
			// for the search above.
			for where, text := range got {
				if strings.Contains(text, "invalid CIDR address: "+secret[2:5]) {
					t.Errorf("round %d: %s shows three characters of %s", round, where, what)
				}
			}
		}
		if round == 0 {
			first, firstChunks = got, cs
			continue
		}
		for where, text := range got {
			if text != first[where] {
				t.Errorf("%s differs with the secrets: %s", where, firstDifference(first[where], text))
			}
		}
	}
	f.checkStaticStarts()

	// One unit's failure does not change another's output: ft/good alone
	// shows what it showed beside the failing units.
	_, _, cs := f.planFT("ft/good")
	beside, own := unitChunks(firstChunks, "ft/good"), unitChunks(cs, "ft/good")
	if beside == "" || own != beside {
		t.Errorf("ft/good's output beside failing units differs from its output alone: %s", firstDifference(beside, own))
	}
	f.checkInvariants(all...)
}

// unitChunks are a unit's chunks, as a caller reads them, heartbeats aside.
func unitChunks(cs []storedChunk, unit string) string {
	var b strings.Builder
	for _, c := range cs {
		if c.Unit == unit && (c.Kind != model.ChunkProgress || !strings.Contains(c.Body, `"elapsed_s"`)) {
			fmt.Fprintf(&b, "%s|%s|%s\n", c.Kind, c.Unit, c.Body)
		}
	}
	return b.String()
}

// firstDifference shows where a and b first differ, with some context.
func firstDifference(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	from := max(0, i-200)
	return fmt.Sprintf("at byte %d:\n--- first\n%s\n--- second\n%s", i, a[from:min(len(a), i+200)], b[from:min(len(b), i+200)])
}

// checkStaticStarts requires that every start of the static tier had no
// credential, no cloud setting, and none of the secrets in its environment,
// and that the run's state and credential directories were empty: no state
// copy and no credential file existed yet.
func (f *ftHarness) checkStaticStarts() {
	t := f.t
	t.Helper()
	data, err := os.ReadFile(f.watch) // #nosec G304 -- the test's own log
	if err != nil {
		t.Fatalf("no start of the static tier was recorded: %v", err)
	}
	starts := strings.Split(string(data), "== ")[1:]
	if len(starts) < 2*len(ftUnits()) {
		t.Errorf("%d starts of the static tier recorded, want an init and a validate for each of %d units, twice", len(starts), len(ftUnits()))
	}
	for _, s := range starts {
		head, rest, _ := strings.Cut(s, "\n")
		env, files, _ := strings.Cut(rest, "-- files\n")
		files, _, _ = strings.Cut(files, "-- end")
		for _, line := range strings.Split(env, "\n") {
			k, _, _ := strings.Cut(line, "=")
			if strings.HasPrefix(k, "TF_VAR_") || strings.HasPrefix(k, "TF_CLI_ARGS") || strings.HasPrefix(k, "GOOGLE_") || strings.HasPrefix(k, "ARM_") {
				t.Errorf("tofu %s ran with %s set", head, k)
			}
		}
		if strings.TrimSpace(files) != "" {
			t.Errorf("tofu %s ran with state or credential files already written: %q", head, files)
		}
	}
}

// TestLocalFailedPlanProviderEcho: a provider echoes its arguments in its
// errors (tfcoremock reads a data source from a file named after its id).
// With the credential as the id, the failed plan shows the same withheld line
// for either credential.
func TestLocalFailedPlanProviderEcho(t *testing.T) {
	mirror := requireProviderMirror(t, "hashicorp/tfcoremock")
	work, err := os.MkdirTemp("", "g") // a short directory: see the random test in generate_test.go
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	store := secretStore{s: &mutableSecrets{m: map[string][]byte{}}}
	h := newDevHarness(t, func(d *runner.DevHarness) {
		d.Settings.MirrorDir = mirror
		d.Catalog.Providers = append(d.Catalog.Providers, "hashicorp/tfcoremock")
		d.WorkRoot = work
		d.Secrets = store
	})
	defer h.dispatcher.Wait()
	h.write("ftp/echo/main.tf", ftBackend("ftp/echo")+`terraform {
  required_providers {
    tfcoremock = {
      source  = "hashicorp/tfcoremock"
      version = "0.6.0"
    }
  }
}

`+credVar+`data "tfcoremock_simple_resource" "echo" {
  id = var.db_password
}
`)
	var first string
	for round := range 2 {
		secret := ftCanary(t)
		store.set("payments-db-password", secret)
		bypass := h.app(alice)
		bypass.Checker = allowAll{}
		r := h.iacWith(bypass, "plan", "--workspace", "payments-dev", filepath.Join(h.repo, "ftp", "echo"))
		if r.code != cli.ExitError {
			t.Fatalf("round %d: exit %d, want %d", round, r.code, cli.ExitError)
		}
		if !strings.Contains(r.stdout, runner.FailedText("ftp/echo")) {
			t.Errorf("round %d: the output lacks the withheld line:\n%s", round, r.both)
		}
		if found := leakedSubstrings(r.both, secret); len(found) > 0 {
			t.Errorf("round %d: the output shows the credential (%q):\n%s", round, found, r.both)
		}
		out := normalise(r.both)
		if round == 0 {
			first = out
		} else if out != first {
			t.Errorf("the output differs with the credential:\n--- first\n%s\n--- second\n%s", first, out)
		}
	}
	h.checkInvariants()
}

// echoSecret is the value TestOpenTofuQuotesArgumentsInErrors passes.
const echoSecret = "Kq7Zv2Wx9Lm4Pn8R" // #nosec G101 -- a probe value, not a credential

// TestOpenTofuQuotesArgumentsInErrors pins, with the real OpenTofu, the
// behaviour the two tiers are built on, so that an upgrade that changes it is
// noticed:
//
//   - a function's error quotes its argument, whole or in part, though the
//     argument is a sensitive variable (so no error text of a plan that could
//     read a secret is shown); if a call stops quoting, the design still
//     holds, but say so in docs/security-model.md;
//   - "No value for required variable" has the wording the allowlist matches
//     (runner.AllowedDiagnostic), and OpenTofu reports it alone, before a
//     failing validation or an invalid value of another variable: if this
//     changes, the allowlist must be looked at again.
func TestOpenTofuQuotesArgumentsInErrors(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	dir := t.TempDir()
	// What each call's error shows of echoSecret.
	shows := []string{
		echoSecret, echoSecret, echoSecret, echoSecret, echoSecret, echoSecret, echoSecret, echoSecret,
		echoSecret, echoSecret, "", echoSecret, "'K'", `"K"`, `"%Kq"`, "7Zv",
	}
	if len(shows) != len(ftEchoes("var.s")) {
		t.Fatalf("%d expectations for %d calls", len(shows), len(ftEchoes("var.s")))
	}
	writeFile(t, filepath.Join(dir, "main.tf"), "variable \"s\" {\n  type      = string\n  sensitive = true\n}\n\n"+ftOutputs("var.s"))
	diags := tofuDiagnostics(t, tofu, dir, "TF_VAR_s="+echoSecret)
	for i, call := range ftEchoes("var.s") {
		d, ok := diags[fmt.Sprintf("echo_%d", i)]
		switch {
		case !ok:
			t.Errorf("%s: no error any more; the attack in ftUnits no longer fails there", call)
		case shows[i] != "" && !strings.Contains(d, shows[i]):
			t.Errorf("%s no longer quotes %q in its error (%q): the guarantee is not weakened, but docs/security-model.md says it does", call, shows[i], d)
		}
	}

	missing := t.TempDir()
	writeFile(t, filepath.Join(missing, "main.tf"), `variable "region" {
  type = string
}

variable "pw" {
  type      = string
  sensitive = true
  validation {
    condition     = substr(var.pw, 0, 1) != "K"
    error_message = "first is K"
  }
}

variable "n" {
  type = number
}
`)
	var got []string
	for _, d := range tofuPlanDiagnostics(t, tofu, missing, "TF_VAR_pw="+echoSecret, "TF_VAR_n=not-a-number") {
		got = append(got, d.summary)
		if !runner.AllowedDiagnostic(d.summary, d.detail, d.address) {
			t.Errorf("OpenTofu's diagnostic is not on the allowlist any more: %+v", d)
		}
	}
	if len(got) != 1 {
		t.Errorf("diagnostics %v, want \"No value for required variable\" alone", got)
	}
}

type tofuDiag struct{ summary, detail, address string }

// tofuPlanDiagnostics initialises and plans dir with the real OpenTofu and
// env, and returns the plan's error diagnostics.
func tofuPlanDiagnostics(t *testing.T, tofu, dir string, env ...string) []tofuDiag {
	t.Helper()
	run := func(args ...string) []byte {
		cmd := exec.Command(tofu, args...) // #nosec G204 -- the test's own tool and arguments
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1"), env...)
		out, _ := cmd.Output()
		return out
	}
	run("init", "-input=false", "-no-color")
	var out []tofuDiag
	for _, line := range strings.Split(string(run("plan", "-json", "-input=false", "-lock=false")), "\n") {
		var ev struct {
			Type       string `json:"type"`
			Diagnostic struct {
				Severity, Summary, Detail string
				Address                   string `json:"address"`
				Range                     *struct {
					Start struct{ Line int } `json:"start"`
				} `json:"range"`
			} `json:"diagnostic"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "diagnostic" && ev.Diagnostic.Severity == "error" {
			out = append(out, tofuDiag{ev.Diagnostic.Summary, ev.Diagnostic.Detail, ev.Diagnostic.Address})
		}
	}
	return out
}

// tofuDiagnostics plans dir and returns each error's detail by the output
// it is in (its address, output.<name>, or the name of the output whose line
// it is on).
func tofuDiagnostics(t *testing.T, tofu, dir string, env ...string) map[string]string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(dir, "main.tf")) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	// The line each output block starts on.
	starts := map[int]string{}
	for i, l := range strings.Split(string(src), "\n") {
		if name, ok := strings.CutPrefix(l, "output \""); ok {
			starts[i+1] = strings.TrimSuffix(name, "\" {")
		}
	}
	cmd := exec.Command(tofu, "init", "-input=false", "-no-color") // #nosec G204 -- the test's own tool and arguments
	cmd.Dir = dir
	_ = cmd.Run()
	cmd = exec.Command(tofu, "plan", "-json", "-input=false", "-lock=false") // #nosec G204 -- the test's own tool and arguments
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1"), env...)
	stdout, _ := cmd.Output()
	out := map[string]string{}
	for _, line := range strings.Split(string(stdout), "\n") {
		var ev struct {
			Type       string `json:"type"`
			Diagnostic struct {
				Severity, Detail string
				Range            *struct {
					Start struct{ Line int } `json:"start"`
				} `json:"range"`
			} `json:"diagnostic"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Type != "diagnostic" || ev.Diagnostic.Range == nil {
			continue
		}
		// The error is on the value line, one after the output's first.
		if name, ok := starts[ev.Diagnostic.Range.Start.Line-1]; ok {
			out[name] = ev.Diagnostic.Detail
		}
	}
	return out
}

// TestLocalTerragruntUnitWithProviderPlans: the static check initialises a
// Terragrunt unit with no backend in the directory Terragrunt prepared, which
// installs its providers and writes a lock file there before Terragrunt
// prepares the unit again with credentials; the unit still plans, with a
// provider from the mirror, and its static errors still name the file.
func TestLocalTerragruntUnitWithProviderPlans(t *testing.T) {
	mirror := requireProviderMirror(t, "hashicorp/random")
	work, err := os.MkdirTemp("", "g") // a short directory: see the random test in generate_test.go
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	h := newDevHarness(t, func(d *runner.DevHarness) {
		d.Settings.MirrorDir = mirror
		d.Catalog.Providers = append(d.Catalog.Providers, "hashicorp/random")
		d.WorkRoot = work
	})
	defer h.dispatcher.Wait()
	const providers = "terraform {\n  required_providers {\n    random = {\n      source  = \"hashicorp/random\"\n      version = \"3.9.1\"\n    }\n  }\n}\n\n"
	h.write("ftr/pet/terragrunt.hcl", "inputs = { length = 2 }\n")
	h.write("ftr/pet/main.tf", ftBackend("ftr/pet")+providers+"variable \"length\" {\n  type = number\n}\n\nresource \"random_pet\" \"p\" {\n  length = var.length\n}\n")
	a := h.app(alice)
	a.Checker = allowAll{} // the CLI's catalog has no random; the runner's does
	r := h.iacWith(a, "plan", "--workspace", "payments-dev", filepath.Join(h.repo, "ftr", "pet"))
	if r.code != cli.ExitChanges || !strings.Contains(r.stdout, "random_pet.p will be created") {
		t.Fatalf("exit %d, want %d with random_pet.p planned:\n%s", r.code, cli.ExitChanges, r.both)
	}
	h.write("ftr/pet/main.tf", ftBackend("ftr/pet")+providers+"variable \"length\" {\n  type = number\n}\n\nresource \"random_pet\" \"p\" {\n  length = var.length\n  colour = \"red\"\n}\n")
	r = h.iacWith(a, "plan", "--workspace", "payments-dev", filepath.Join(h.repo, "ftr", "pet"))
	if r.code != cli.ExitError || !strings.Contains(r.stdout, `An argument named "colour" is not expected here.`) || !strings.Contains(r.stdout, "on main.tf line") {
		t.Fatalf("exit %d, want %d with validate's error in full:\n%s", r.code, cli.ExitError, r.both)
	}
	h.checkInvariants()
}
