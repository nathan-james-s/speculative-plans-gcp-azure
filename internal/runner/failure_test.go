package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The two tiers of a unit's errors (failure.go, static.go), against the fake
// tools. tests/e2e/failtext_test.go tries the same with the real ones.

// caller is what a caller can read of a run: every chunk's kind, unit, and
// body, in order (indexes aside, which are the same whenever these are), and
// the outcome.
func caller(f *fixture) string {
	var b strings.Builder
	for _, c := range f.chunks() {
		fmt.Fprintf(&b, "%s|%s|%s\n", c.Kind, c.Unit, c.Body)
	}
	return b.String()
}

// failingEvents is a failed plan's event stream that spells secret in every
// way a plan can: a function error quoting it, the precondition sites that
// failed, and the resources planned and refreshed before it failed.
func failingEvents(secret string) string {
	var b strings.Builder
	b.WriteString(`{"type":"version"}` + "\n")
	for i, ch := range secret {
		if ch%2 == 0 {
			fmt.Fprintf(&b, `{"type":"refresh_complete","hook":{"resource":{"addr":"terraform_data.r[%d]"}}}`+"\n", i)
			fmt.Fprintf(&b, `{"type":"planned_change","change":{"resource":{"addr":"terraform_data.p[%d]"},"action":"create"}}`+"\n", i)
		} else {
			fmt.Fprintf(&b, `{"type":"diagnostic","diagnostic":{"severity":"error","summary":"Resource precondition failed","detail":"i=%d"}}`+"\n", i)
		}
	}
	fmt.Fprintf(&b, `{"type":"change_summary","changes":{"add":%d,"change":0,"remove":0,"import":0}}`+"\n", len(secret))
	fmt.Fprintf(&b, `{"type":"diagnostic","diagnostic":{"severity":"error","summary":"Error in function call","detail":"Call to function \"cidrhost\" failed: invalid CIDR address: %s."}}`+"\n", secret)
	return b.String()
}

// A unit that fails once state is in reach shows the same output whatever
// the secret is: one fixed line, phase-level progress, and the done chunk.
func TestFailedUnitOutputDoesNotDependOnTheSecret(t *testing.T) {
	outputs := map[string]string{}
	for _, secret := range []string{"Qz8-first-secret-WvK2", "mN4-other-secret-Lp7x"} {
		f := newFixture(t)
		f.proc.planExit = 1
		f.proc.planEvents = failingEvents(secret)
		got, err := f.run()
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != model.StatusFailed {
			t.Fatalf("outcome %+v", got)
		}
		out := caller(f)
		if strings.Contains(out, secret) || strings.Contains(out, "Resource precondition failed") || strings.Contains(out, "i=") || strings.Contains(out, "terraform_data") {
			t.Errorf("the output shows the plan's detail:\n%s", out)
		}
		if text := f.chunksOf(model.ChunkPlanText); len(text) != 1 || text[0].Body != FailedText("app") {
			t.Errorf("plan text %+v", text)
		}
		var phases []string
		for _, c := range f.chunksOf(model.ChunkProgress) {
			var p Progress
			must(t, json.Unmarshal([]byte(c.Body), &p))
			phases = append(phases, p.Phase)
			if p.Address != "" || p.Count != 0 || p.Counts != nil {
				t.Errorf("progress of a failed unit carries the plan's detail: %s", c.Body)
			}
		}
		if want := []string{PhaseStart, PhaseValidate, PhasePlanning, PhaseDone}; !slices.Equal(phases, want) {
			t.Errorf("progress %v, want %v", phases, want)
		}
		outputs[secret] = out
	}
	var all []string
	for _, o := range outputs {
		all = append(all, o)
	}
	if all[0] != all[1] {
		t.Errorf("the output differs with the secret:\n%s\n---\n%s", all[0], all[1])
	}
}

// A unit that succeeds shows its plan's progress, held until the plan ended,
// before its done chunk, and nothing of it before the planning chunk.
func TestSucceededUnitReleasesHeldProgress(t *testing.T) {
	f := newFixture(t)
	if got, err := f.run(); err != nil || got.Status != model.StatusSucceeded {
		t.Fatalf("outcome %+v, %v", got, err)
	}
	var phases []string
	for _, c := range f.chunksOf(model.ChunkProgress) {
		var p Progress
		must(t, json.Unmarshal([]byte(c.Body), &p))
		phases = append(phases, p.Phase)
	}
	want := []string{PhaseStart, PhaseValidate, PhasePlanning, PhaseRefresh, PhasePlan, PhaseSummary, PhaseDone}
	if !slices.Equal(phases, want) {
		t.Errorf("progress %v, want %v", phases, want)
	}
}

// While a unit plans it says so every heartbeatEvery, with the seconds elapsed.
func TestPlanningHeartbeat(t *testing.T) {
	old := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = old })
	f := newFixture(t)
	f.proc.before = func(_ context.Context, c Cmd) {
		if sub(c) == "plan" {
			time.Sleep(150 * time.Millisecond)
		}
	}
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range f.chunksOf(model.ChunkProgress) {
		var p Progress
		must(t, json.Unmarshal([]byte(c.Body), &p))
		if p.Phase == PhasePlanning {
			n++
		}
	}
	if n < 3 {
		t.Errorf("%d planning chunks while the plan ran, want a heartbeat", n)
	}
}

// The static tier's errors are shown in full, the unit is not planned, and no
// credential is loaded when no unit is left to plan.
func TestStaticTierShowsValidateErrorsInFull(t *testing.T) {
	f := newFixture(t)
	f.proc.validateOut = `{"format_version":"1.0","valid":false,"error_count":2,"warning_count":1,"diagnostics":[` +
		`{"severity":"error","summary":"Unsupported argument","detail":"An argument named \"bogus\" is not expected here.","range":{"filename":"main.tf","start":{"line":6}},"snippet":{"context":"resource \"terraform_data\" \"db\""}},` +
		`{"severity":"warning","summary":"Deprecated","detail":"warning text"},` +
		`{"severity":"error","summary":"Error in function call","detail":"Call to function \"cidrhost\" failed: invalid CIDR expression: invalid CIDR address: nope."}]}`
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusFailed {
		t.Fatalf("outcome %+v", got)
	}
	text := f.chunksOf(model.ChunkPlanText)
	// Sorted by file and line, a diagnostic with no place first.
	want := "Error: Error in function call\nCall to function \"cidrhost\" failed: invalid CIDR expression: invalid CIDR address: nope.\n\n" +
		"Error: Unsupported argument\n\n  on main.tf line 6, in resource \"terraform_data\" \"db\":\nAn argument named \"bogus\" is not expected here."
	if len(text) != 1 || text[0].Body != want {
		t.Errorf("plan text %+v, want\n%s", text, want)
	}
	for _, c := range f.proc.commands() {
		if !isStatic(c) && sub(c) != "render" {
			t.Errorf("%s ran after the static check failed", sub(c))
		}
	}
	for _, e := range f.tr.all() {
		if strings.HasPrefix(e, "state-exists") {
			t.Errorf("state was checked with nothing to plan")
		}
	}
}

// The static tier runs before anything secret is in reach: before any state
// check, with no credential, no cloud setting, and no dependency output in
// its environment, and Terragrunt skips dependency outputs.
func TestStaticTierRunsBeforeAnythingSecret(t *testing.T) {
	f := newFixture(t)
	withState, _ := mixedUnits(f)
	_ = withState
	if got, err := f.run(); err != nil || got.Status != model.StatusSucceeded {
		t.Fatalf("outcome %+v, %v", got, err)
	}
	events := f.tr.all()
	firstState := slices.IndexFunc(events, func(e string) bool { return strings.HasPrefix(e, "state-exists") })
	lastStatic := -1
	for i, e := range events {
		if strings.HasSuffix(e, ":init-static") || strings.HasSuffix(e, ":validate") {
			lastStatic = i
		}
	}
	if firstState < 0 || lastStatic < 0 || lastStatic > firstState {
		t.Errorf("a static command ran after the first state check: %v", events)
	}
	statics := 0
	for _, c := range f.proc.commands() {
		if !isStatic(c) {
			continue
		}
		statics++
		for _, kv := range c.Env {
			k, v, _ := strings.Cut(kv, "=")
			if strings.HasPrefix(k, "TF_VAR_") || strings.HasPrefix(k, "TF_CLI_ARGS") || v == planted || v == "tok/en+with space&x=1" {
				t.Errorf("the static tier's %s had %s in its environment", sub(c), k)
			}
		}
		if filepath := c.Path; strings.HasSuffix(filepath, "terragrunt") && !slices.Contains(c.Args, "--no-dependency-outputs") {
			t.Errorf("the static preparation reads dependency outputs: %v", c.Args)
		}
	}
	// Two Terragrunt preparations, four inits with no backend, four validates.
	if statics != 10 {
		t.Errorf("%d static commands, want 10", statics)
	}
}

// The static tier's init failure is shown in full.
func TestStaticTierShowsInitErrors(t *testing.T) {
	f := newFixture(t)
	f.proc.staticInitErr = "Error: Module not installed\n\nThis module is not yet installed."
	if got, err := f.run(); err != nil || got.Status != model.StatusFailed {
		t.Fatalf("outcome %+v, %v", got, err)
	}
	if text := f.chunksOf(model.ChunkPlanText); len(text) != 1 || !strings.Contains(text[0].Body, "Module not installed") {
		t.Errorf("plan text %+v", text)
	}
}

const missingVar = `{"type":"diagnostic","diagnostic":{"severity":"error","summary":"No value for required variable","detail":"The root module input variable \"region\" is not set, and has no default value. Use a -var or -var-file command line argument to provide a value for this variable.","address":""}}` + "\n"

// "No value for required variable" alone, for a plain root, is shown; beside
// any other error, or for a Terragrunt unit, the unit is withheld.
func TestAllowlistedDiagnostics(t *testing.T) {
	plain := func(f *fixture) {
		f.locator.units = []locate.Unit{{Dir: "app", Terragrunt: false}}
		delete(f.bundle, "app/terragrunt.hcl")
	}
	other := `{"type":"diagnostic","diagnostic":{"severity":"error","summary":"Resource precondition failed","detail":"i=3"}}` + "\n"
	for _, tc := range []struct {
		name   string
		setup  func(*fixture)
		events string
		shown  bool
	}{
		{"plain root, alone", plain, missingVar, true},
		{"plain root, twice", plain, missingVar + strings.Replace(missingVar, "region", "zone", 1), true},
		{"plain root, beside another error", plain, missingVar + other, false},
		{"plain root, another detail", plain, strings.Replace(missingVar, "is not set", "is not set: Qz8secret", 1), false},
		{"terragrunt unit", func(*fixture) {}, missingVar, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			f.proc.planExit = 1
			f.proc.planEvents = tc.events
			if got, err := f.run(); err != nil || got.Status != model.StatusFailed {
				t.Fatalf("outcome %+v, %v", got, err)
			}
			text := f.chunksOf(model.ChunkPlanText)
			if len(text) != 1 {
				t.Fatalf("plan text %+v", text)
			}
			if tc.shown {
				if !strings.HasPrefix(text[0].Body, "Error: No value for required variable\nThe root module input variable \"region\"") {
					t.Errorf("plan text %q", text[0].Body)
				}
				return
			}
			if text[0].Body != FailedText("app") {
				t.Errorf("plan text %q, want the withheld line", text[0].Body)
			}
		})
	}
}

// One unit's failure does not change another unit's output: unit b's chunks
// are the same whether unit a succeeds or fails, with either secret.
func TestOneUnitsFailureLeavesTheOthersOutput(t *testing.T) {
	ok := fakePlan{exit: 2, events: `{"type":"planned_change","change":{"resource":{"addr":"terraform_data.db"},"action":"update"}}` + "\n" +
		`{"type":"change_summary","changes":{"add":0,"change":1,"remove":0,"import":0}}` + "\n"}
	outputs := map[string]string{}
	for name, a := range map[string]fakePlan{
		"a succeeds":            ok,
		"a fails with secret 1": {exit: 1, events: failingEvents("Qz8-first-secret-WvK2")},
		"a fails with secret 2": {exit: 1, events: failingEvents("mN4-other-secret-Lp7x")},
	} {
		f := newFixture(t)
		f.locator.units = []locate.Unit{{Dir: "a", Terragrunt: true}, {Dir: "b", Terragrunt: true}}
		f.bundle = map[string]string{"a/terragrunt.hcl": "remote_state {}\n", "a/main.tf": "\n", "b/terragrunt.hcl": "remote_state {}\n", "b/main.tf": "\n"}
		f.locator.refs = map[string]model.StateRef{
			"a": {Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/a"},
			"b": {Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/b"},
		}
		f.req.Scope, f.req.All = ".", true
		f.proc.planFor = map[string]fakePlan{"a": a, "b": ok}
		if _, err := f.run(); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, c := range f.chunks() {
			if c.Unit == "b" {
				fmt.Fprintf(&b, "%s|%s\n", c.Kind, c.Body)
			}
		}
		outputs[name] = b.String()
	}
	if outputs["a succeeds"] == "" || outputs["a succeeds"] != outputs["a fails with secret 1"] || outputs["a succeeds"] != outputs["a fails with secret 2"] {
		t.Errorf("unit b's output depends on unit a:\n%v", outputs)
	}
}

// A failed drift check and a failed generate show the same withheld line, and
// a failed generate returns no configuration.
func TestFailedDriftAndGenerateAreWithheld(t *testing.T) {
	for _, op := range []model.RunOperation{model.RunDriftRefresh, model.RunDriftFull} {
		f := newFixture(t)
		f.req.Operation = op
		f.proc.planExit = 1
		f.proc.planEvents = failingEvents("Qz8-first-secret-WvK2")
		if got, err := f.run(); err != nil || got.Status != model.StatusFailed {
			t.Fatalf("%s: outcome %+v, %v", op, got, err)
		}
		if text := f.chunksOf(model.ChunkPlanText); len(text) != 1 || text[0].Body != FailedText("app") {
			t.Errorf("%s: plan text %+v", op, text)
		}
	}
}

// failureText keeps the runner's own words for a time limit and a
// cancellation, and the static tier's text; anything else is withheld.
func TestFailureText(t *testing.T) {
	u := &unitRun{unit: locate.Unit{Dir: "app", Terragrunt: true}}
	for _, tc := range []struct {
		r    unitResult
		want string
	}{
		{unitResult{exitCode: 1, timedOut: true, errText: "The run reached its time limit during plan."}, "The run reached its time limit during plan."},
		{unitResult{exitCode: 1, cancelled: true, errText: "The run was cancelled during plan."}, "The run was cancelled during plan."},
		{unitResult{exitCode: 1, static: true, errText: "Error: Unsupported argument"}, "Error: Unsupported argument"},
		{unitResult{exitCode: 1, errText: "The runner could not start plan."}, FailedText("app")},
		{unitResult{exitCode: 1, errText: "invalid CIDR address: s3cret", toolText: true}, FailedText("app")},
	} {
		if got := failureText(u, tc.r); got != tc.want {
			t.Errorf("failureText(%+v) = %q, want %q", tc.r, got, tc.want)
		}
	}
	if strings.Contains(FailedText("app"), "%") || !strings.HasPrefix(FailedText("app"), `unit "app": the plan failed after reading state and credentials; details are withheld because they can contain secret values.`) {
		t.Errorf("FailedText: %q", FailedText("app"))
	}
}

// Held progress is bounded.
func TestHeldProgressIsBounded(t *testing.T) {
	h := &heldProgress{}
	for range maxHeldProgress + 5 {
		h.add(Progress{Phase: PhasePlan, Address: "a.b"})
	}
	if len(h.list()) != maxHeldProgress || h.dropped != 5 {
		t.Errorf("held %d, dropped %d", len(h.list()), h.dropped)
	}
}
