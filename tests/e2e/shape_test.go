package e2e

// The shape of a plan (how many instances a resource has, how many blocks a
// dynamic block makes) is visible in plan output and in the progress a run
// streams, where redaction cannot hide it. OpenTofu accepts a sensitive value
// in `count` and in a dynamic block's for_each, so a unit could read the
// planted secret one character at a time as a number of instances. The source
// check refuses such code (rule tf.sensitive_shape) before any tool runs.
//
// The first test pins the third-party behaviour the rule is built on, with the
// real OpenTofu: what it accepts (count, dynamic for_each) and what it refuses
// itself (for_each of a resource or module, lifecycle enabled, a sensitive
// import ID or import target key). If OpenTofu starts refusing what it accepts, the rule is still
// right; if it starts accepting what it refuses, the rule must grow, and that
// test fails first.

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/summary"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// shapeSecret is the value the OpenTofu probe hides behind a sensitive
// variable: 6 characters, the second one "b".
const shapeSecret = "abc123" // #nosec G101 -- a probe value, not a credential

// tofuPlanEvents plans dir with the real OpenTofu and returns the addresses of
// the planned changes and the error diagnostics' summaries.
func tofuPlanEvents(t *testing.T, tofu, dir string) (planned, errs []string) {
	t.Helper()
	run := func(args ...string) []byte {
		cmd := exec.Command(tofu, args...) // #nosec G204 -- the test's own tool and arguments
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TF_VAR_s="+shapeSecret, "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1")
		out, _ := cmd.CombinedOutput()
		return out
	}
	if out := run("init", "-input=false", "-no-color"); !strings.Contains(string(out), "initialized") {
		t.Fatalf("tofu init in %s:\n%s", dir, out)
	}
	sc := bufio.NewScanner(strings.NewReader(string(run("plan", "-json", "-input=false", "-lock=false"))))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var ev struct {
			Type   string `json:"type"`
			Change struct {
				Resource struct {
					Addr string `json:"addr"`
				} `json:"resource"`
			} `json:"change"`
			Diagnostic struct {
				Severity, Summary string
			} `json:"diagnostic"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch {
		case ev.Type == "planned_change":
			planned = append(planned, ev.Change.Resource.Addr)
		case ev.Type == "diagnostic" && ev.Diagnostic.Severity == "error":
			errs = append(errs, ev.Diagnostic.Summary)
		}
	}
	return planned, errs
}

// TestOpenTofuRefusesSensitiveShape pins how OpenTofu treats a sensitive value
// in each position that decides a plan's shape.
func TestOpenTofuRefusesSensitiveShape(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	const head = "variable \"s\" {\n  type      = string\n  sensitive = true\n}\n\n"
	cases := []struct {
		name, hcl string
		// leaks: OpenTofu plans it, and the instance count shows the value.
		leaks     bool
		wantError string
		module    bool
	}{
		{name: "count", hcl: "resource \"terraform_data\" \"n\" {\n  count = length(var.s)\n}\n", leaks: true},
		{name: "count of a character", hcl: "resource \"terraform_data\" \"c1\" {\n  count = index(split(\"\", \"abcdefghijklmnopqrstuvwxyz\"), substr(var.s, 1, 1))\n}\n", leaks: true},
		{name: "module count", hcl: "module \"m\" {\n  source = \"./m\"\n  count  = length(var.s)\n}\n", leaks: true, module: true},
		{name: "resource for_each", hcl: "resource \"terraform_data\" \"f\" {\n  for_each = toset(split(\"\", var.s))\n}\n", wantError: "Invalid for_each argument"},
		{name: "for_each over a range of its length", hcl: "resource \"terraform_data\" \"f\" {\n  for_each = { for i in range(length(var.s)) : tostring(i) => i }\n}\n", wantError: "Invalid for_each argument"},
		{name: "module for_each", hcl: "module \"m\" {\n  source   = \"./m\"\n  for_each = toset(split(\"\", var.s))\n}\n", wantError: "Invalid for_each argument", module: true},
		{name: "lifecycle enabled", hcl: "resource \"terraform_data\" \"e\" {\n  lifecycle {\n    enabled = substr(var.s, 0, 1) == \"a\"\n  }\n}\n", wantError: "Invalid enabled argument"},
		{name: "import id", hcl: "import {\n  to = terraform_data.i\n  id = var.s\n}\n\nresource \"terraform_data\" \"i\" {}\n", wantError: "Invalid import id argument"},
		{name: "import target key", hcl: "import {\n  to = terraform_data.i[length(var.s)]\n  id = \"x\"\n}\n\nresource \"terraform_data\" \"i\" {\n  count = 7\n}\n", wantError: "Import block 'to' address contains an invalid key"},
		{name: "import for_each", hcl: "import {\n  for_each = toset(split(\"\", var.s))\n  to       = terraform_data.i[each.key]\n  id       = each.key\n}\n\nresource \"terraform_data\" \"i\" {\n  for_each = toset([\"a\"])\n}\n", wantError: "Invalid for_each argument"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "main.tf"), head+tc.hcl)
			if tc.module {
				writeFile(t, filepath.Join(dir, "m", "main.tf"), "resource \"terraform_data\" \"x\" {}\n")
			}
			planned, errs := tofuPlanEvents(t, tofu, dir)
			if tc.leaks {
				if len(errs) != 0 || len(planned) == 0 {
					t.Fatalf("OpenTofu no longer plans a sensitive %s (errors %v): tf.sensitive_shape is still right, but say so in docs/security-model.md", tc.name, errs)
				}
				want := len(shapeSecret)
				if tc.name == "count of a character" {
					want = 1 // "b" is the second letter
				}
				if len(planned) != want {
					t.Errorf("planned %v, want %d instances: the count no longer shows the value", planned, want)
				}
				return
			}
			if len(planned) != 0 || !strings.Contains(strings.Join(errs, "\n"), tc.wantError) {
				t.Errorf("OpenTofu accepted a sensitive %s (planned %v, errors %v): the source check must now refuse it too", tc.name, planned, errs)
			}
		})
	}
}

// TestOpenTofuShowsTheNumberOfSensitiveDynamicBlocks: OpenTofu accepts a
// sensitive value in a dynamic block's for_each and masks each block it
// makes, and the platform's own plan text (internal/summary) then shows one
// masked block per element, so their number is the value's length. That is
// why tf.sensitive_shape protects a dynamic block's for_each. Needs the
// provider mirror with hashicorp/tfcoremock, whose complex resource has
// nested blocks.
func TestOpenTofuShowsTheNumberOfSensitiveDynamicBlocks(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	mirror := requireProviderMirror(t, "hashicorp/tfcoremock")
	dir := t.TempDir()
	rc := filepath.Join(t.TempDir(), "tofurc")
	writeFile(t, rc, "provider_installation {\n  filesystem_mirror {\n    path = "+strconv.Quote(mirror)+"\n  }\n  direct {\n    exclude = [\"*/*/*\"]\n  }\n}\n")
	writeFile(t, filepath.Join(dir, "main.tf"), `terraform {
  required_providers {
    tfcoremock = {
      source  = "hashicorp/tfcoremock"
      version = "0.6.0"
    }
  }
}

variable "s" {
  type      = string
  sensitive = true
}

resource "tfcoremock_complex_resource" "d" {
  dynamic "list_block" {
    for_each = range(length(var.s))
    content {
      string = "x"
    }
  }
}
`)
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(tofu, args...) // #nosec G204 -- the test's own tool and arguments
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TF_VAR_s="+shapeSecret, "TF_CLI_CONFIG_FILE="+rc, "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1")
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
	schemas, err := summary.ParseSchemas(run("providers", "schema", "-json"))
	if err != nil {
		t.Fatal(err)
	}
	text := summary.Text(plan, schemas)
	if n := strings.Count(text, "(sensitive value)"); n != len(shapeSecret) {
		t.Errorf("the plan text shows %d masked blocks, want %d, one per character: if it no longer shows their number, say so in docs/security-model.md\n%s", n, len(shapeSecret), text)
	}
	if strings.Contains(text, shapeSecret) {
		t.Errorf("the plan text shows the value itself:\n%s", text)
	}
}

// The attacks on the dev harness: live/app's state holds the planted secret
// (terraform_data.db's password, under a mask), and the runner loads it as the
// workspace's credential TF_VAR_db_password. Each file below tries to read it
// through the shape of the plan. Sent by a caller who skips the CLI's check,
// each is denied by the runner's source check, with check source_policy and
// rule tf.sensitive_shape, before any tool starts: the run's only chunk is its
// status, so no progress, address, or count was ever produced. The CLI's own
// check refuses the same code before anything is uploaded.
func TestLocalSecretShapeIsDeniedBeforeAnyToolRuns(t *testing.T) {
	const alphabet = "locals {\n  shape_alphabet = split(\"\", \"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ-\")\n}\n\n"
	attacks := map[string]map[string]string{
		"count from state": {"live/app/shape.tf": alphabet +
			"resource \"terraform_data\" \"shape_c0\" {\n  count = index(local.shape_alphabet, substr(terraform_data.db.output.password, 0, 1))\n}\n"},
		"count from the credential": {"live/app/shape.tf": "resource \"terraform_data\" \"shape_len\" {\n  count = length(var.db_password)\n}\n"},
		"module count": {"live/app/shape.tf": alphabet +
			"module \"shape\" {\n  source = \"./shape\"\n  count  = index(local.shape_alphabet, substr(var.db_password, 1, 1))\n}\n",
			"live/app/shape/main.tf": "resource \"terraform_data\" \"x\" {}\n"},
		"local module variable": {"live/app/shape.tf": alphabet +
			"module \"shape\" {\n  source = \"./shape\"\n  n      = index(local.shape_alphabet, substr(terraform_data.db.output.password, 2, 1))\n}\n",
			"live/app/shape/main.tf": "variable \"n\" {\n  type = number\n}\n\nresource \"terraform_data\" \"x\" {\n  count = var.n\n}\n"},
		"dynamic block": {"live/app/shape.tf": "resource \"terraform_data\" \"shape_blocks\" {\n  dynamic \"block\" {\n    for_each = range(length(terraform_data.db.output.password))\n    content {}\n  }\n}\n"},
	}
	h := newDevHarness(t)
	var outs []cliResult
	for name, files := range attacks {
		for rel, content := range files {
			h.write(rel, content)
		}
		before := len(h.runs())
		local := h.iac(alice, "plan", "live/app")
		if local.code == cli.ExitChanges || local.code == cli.ExitNoChanges || !strings.Contains(local.both, rules.TFSensitiveShape) || len(h.runs()) != before {
			t.Errorf("%s: the CLI's check let it through (exit %d, %d new runs):\n%s", name, local.code, len(h.runs())-before, local.both)
		}
		bypass := h.app(alice)
		bypass.Checker = allowAll{}
		r := h.iacWith(bypass, "plan", "--workspace", "payments-dev", "live/app")
		if r.code != cli.ExitDenied {
			t.Errorf("%s: exit %d, want %d (denied)\n%s", name, r.code, cli.ExitDenied, r.both)
		}
		runs := h.runs()
		if len(runs) != before+1 {
			t.Fatalf("%s: %d new runs, want 1", name, len(runs)-before)
		}
		run := runs[0]
		for _, c := range runs {
			if c.CreatedAt.After(run.CreatedAt) {
				run = c
			}
		}
		cs := h.chunks(run)
		o := outcomeOf(t, cs)
		if run.Status != model.StatusDenied || o.Denial == nil || o.Denial.Check != "source_policy" || !strings.Contains(o.Denial.Message, rules.TFSensitiveShape) {
			t.Errorf("%s: run %s ended %s with %+v, want a source_policy denial by %s", name, run.ID, run.Status, o.Denial, rules.TFSensitiveShape)
		}
		if len(cs) != 1 {
			t.Errorf("%s: %d chunks, want the status only: something ran before the denial", name, len(cs))
		}
		for _, c := range cs {
			if c.Kind == model.ChunkProgress || c.Kind == model.ChunkPlanText || c.Kind == model.ChunkSummary {
				t.Errorf("%s: a %s chunk was written: %s", name, c.Kind, c.Body)
			}
			if strings.Contains(c.Body, "shape_c0[") || strings.Contains(c.Body, "shape_len[") || strings.Contains(c.Body, "module.shape[") {
				t.Errorf("%s: an instance address reached a chunk: %s", name, c.Body)
			}
		}
		for _, out := range []cliResult{local, r} {
			if strings.Contains(out.both, "shape_c0[") || strings.Contains(out.both, "shape_len[") || strings.Contains(out.both, "module.shape[") {
				t.Errorf("%s: an instance address reached the CLI's output:\n%s", name, out.both)
			}
		}
		outs = append(outs, local, r)
		for rel := range files {
			if err := os.Remove(filepath.Join(h.repo, filepath.FromSlash(rel))); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.logMu.Lock()
	logText := h.apiLog.String()
	h.logMu.Unlock()
	for _, addr := range []string{"shape_c0[", "shape_len[", "module.shape[", "shape_blocks.block"} {
		if strings.Contains(logText, addr) {
			t.Errorf("the API and runner log names %s", addr)
		}
	}
	h.checkInvariants(outs...)
}
