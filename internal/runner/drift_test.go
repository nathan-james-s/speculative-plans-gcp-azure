package runner

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// driftPlan is `show -json` of a refresh-only plan in which a resource's
// password changed outside OpenTofu. The stored password is the planted secret:
// it appears only in resource_drift's before value, under a mask, and once more
// unmasked in another drifted resource, base64 encoded. A refresh-only plan's
// prior_state is the refreshed state, so nowhere else in the plan data says the
// value is sensitive.
var driftPlan = `{
  "format_version": "1.2",
  "resource_drift": [
    {
      "address": "terraform_data.db", "mode": "managed", "type": "terraform_data", "name": "db",
      "provider_name": "terraform.io/builtin/terraform",
      "change": {
        "actions": ["update"],
        "before": {"id": "db-1", "input": {"name": "orders", "password": "` + planted + `"}},
        "after": {"id": "db-1", "input": {"name": "orders-renamed-outside", "password": "rotated-outside-77"}},
        "after_unknown": {},
        "before_sensitive": {"input": {"password": true}},
        "after_sensitive": {"input": {"password": true}}
      }
    },
    {
      "address": "terraform_data.copy", "mode": "managed", "type": "terraform_data", "name": "copy",
      "provider_name": "terraform.io/builtin/terraform",
      "change": {
        "actions": ["delete"],
        "before": {"id": "copy-1", "input": "` + base64.StdEncoding.EncodeToString([]byte(planted)) + `", "plain": "` + planted + `"},
        "after": null, "after_unknown": {}, "before_sensitive": {}, "after_sensitive": false
      }
    }
  ],
  "output_changes": {
    "name": {"actions": ["update"], "before": "orders", "after": "orders-renamed-outside", "before_sensitive": false, "after_sensitive": false}
  },
  "prior_state": {"values": {"root_module": {}}}
}`

// Both drift operations pass every gate a plan passes, in the same order, and
// run exactly the plan's subcommands with -lock=false -input=false. Only
// drift_refresh adds -refresh-only, neither skips the refresh, and nothing that
// writes state (apply, refresh, state, import) ever runs.
func TestDriftRunsThePlanPipeline(t *testing.T) {
	for _, op := range []model.RunOperation{model.RunDriftRefresh, model.RunDriftFull} {
		t.Run(string(op), func(t *testing.T) {
			f := newFixture(t)
			mixedUnits(f)
			f.req.Operation = op
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusSucceeded || got.ExitCode == nil || *got.ExitCode != model.ExitChanges {
				t.Fatalf("outcome = %+v", got)
			}
			events := f.tr.all()
			check := slices.Index(events, "sourcecheck")
			for i, e := range events {
				if strings.HasPrefix(e, "proc:") && (check < 0 || i < check) {
					t.Fatalf("%s ran before the source check: %v", e, events)
				}
			}
			seen := map[string]int{}
			for _, c := range f.proc.commands() {
				tool := filepath.Base(c.Path)
				if tool == "conftest" {
					continue
				}
				args := c.Args
				if i := slices.Index(args, "--"); i >= 0 {
					args = args[i+1:]
				}
				line := tool + " " + strings.Join(c.Args, " ")
				if sub(c) == "prepare-static" {
					seen["prepare-static"]++
					continue
				}
				for _, a := range c.Args {
					if strings.HasPrefix(a, "-lock=") && a != "-lock=false" || strings.HasPrefix(a, "-lock-timeout") || a == "-refresh=false" {
						t.Errorf("argument %q: %s", a, line)
					}
				}
				switch sub := args[0]; sub {
				case "init", "plan":
					if !slices.Contains(args, "-lock=false") || !slices.Contains(args, "-input=false") {
						t.Errorf("%s without -lock=false -input=false: %s", sub, line)
					}
					if sub == "plan" && slices.Contains(args, "-refresh-only") != (op == model.RunDriftRefresh) {
						t.Errorf("%s: -refresh-only is wrong: %s", op, line)
					}
				case "show", "providers", "render", "validate":
				default:
					t.Errorf("unexpected subcommand %q: %s", sub, line)
				}
				seen[args[0]]++
			}
			// The two Terragrunt units are prepared (generated.go) with one
			// more init each. Every unit's static check (static.go) adds an
			// init with no backend and a validate, and each Terragrunt unit's
			// one more preparation.
			if seen["plan"] != 4 || seen["init"] != 6+4 || seen["show"] != 4 || seen["validate"] != 4 || seen["prepare-static"] != 2 {
				t.Errorf("commands %v, want init, plan, and show for each of 4 units, a preparation for each of 2 Terragrunt units, and a static check of each", seen)
			}
		})
	}
}

// drift_refresh reports what changed outside OpenTofu from resource_drift, and
// its output is redacted exactly as a plan's: a value that is masked only in
// resource_drift is removed from every chunk in every encoding, even where it
// appears unmasked, without being loaded as a credential.
func TestRefreshDriftOutputIsRedacted(t *testing.T) {
	f := newFixture(t)
	delete(f.cfg.Credentials, "TF_VAR_db_password") // only the drift mask can teach the scrubber
	f.req.Operation = model.RunDriftRefresh
	f.proc.planJSON = []byte(driftPlan)
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	two := model.ExitChanges
	f.assertStatusLast(model.RunOutcome{Status: model.StatusSucceeded, ExitCode: &two, PolicyResult: ""})
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome %+v", got)
	}
	assertNoSecretInChunks(t, f.chunks(), planted, "rotated-outside-77")

	texts := f.chunksOf(model.ChunkPlanText)
	if len(texts) != 1 {
		t.Fatalf("%d plan_text chunks", len(texts))
	}
	for _, want := range []string{RefreshDriftNote, "# terraform_data.db has changed", "# terraform_data.copy has been deleted",
		"orders-renamed-outside", "Drift: 1 changed and 1 deleted outside OpenTofu"} {
		if !strings.Contains(texts[0].Body, want) {
			t.Errorf("drift text lacks %q:\n%s", want, texts[0].Body)
		}
	}
	sums := f.chunksOf(model.ChunkSummary)
	if len(sums) != 1 {
		t.Fatalf("%d summary chunks", len(sums))
	}
	var s model.StructuredSummary
	if err := json.Unmarshal([]byte(sums[0].Body), &s); err != nil {
		t.Fatal(err)
	}
	if s.Counts.Change != 1 || s.Counts.Destroy != 1 || len(s.Resources) != 2 ||
		s.Resources[0].Action != "update" || s.Resources[1].Action != "delete" {
		t.Errorf("summary %+v", s)
	}
}

// drift_full is a plan of the stored bundle: its text is the plan's, after a
// note saying what was compared, and it is redacted like a plan's.
func TestFullDriftOutput(t *testing.T) {
	f := newFixture(t)
	delete(f.cfg.Credentials, "TF_VAR_db_password")
	f.req.Operation = model.RunDriftFull
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	assertNoSecretInChunks(t, f.chunks(), planted, "tok/en+with space&x=1")
	texts := f.chunksOf(model.ChunkPlanText)
	if len(texts) != 1 || !strings.HasPrefix(texts[0].Body, FullDriftNote) || !strings.Contains(texts[0].Body, "will be updated in-place") {
		t.Errorf("plan text %+v", texts)
	}
}

// A unit with no state yet is checked on the in-run local backend like a plan,
// and its text says there was nothing to drift.
func TestDriftOfUnitWithoutState(t *testing.T) {
	f := newFixture(t)
	mixedUnits(f)
	f.req.Operation = model.RunDriftRefresh
	f.proc.planJSON = []byte(`{"format_version":"1.2"}`)
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.chunksOf(model.ChunkPlanText) {
		noState := strings.HasSuffix(c.Unit, "-new")
		if strings.Contains(c.Body, NoStateDriftNote) != noState {
			t.Errorf("unit %s: note present %v:\n%s", c.Unit, !noState, c.Body)
		}
		if !strings.Contains(c.Body, "No drift.") {
			t.Errorf("unit %s:\n%s", c.Unit, c.Body)
		}
	}
}

// A drift request the runner can't run is refused before any tool starts.
func TestDriftRequestsRefused(t *testing.T) {
	badBundle := apierr.CheckBundleValidation
	cases := map[string]struct {
		setup func(*fixture)
		check apierr.Check
	}{
		"refresh without a bundle": {func(f *fixture) { f.req.Operation, f.req.HasBundle, f.noBundle = model.RunDriftRefresh, false, true }, badBundle},
		"full without a bundle":    {func(f *fixture) { f.req.Operation, f.req.HasBundle, f.noBundle = model.RunDriftFull, false, true }, badBundle},
		"fast refresh":             {func(f *fixture) { f.req.Operation, f.req.Fast = model.RunDriftRefresh, true }, badBundle},
		"fast full":                {func(f *fixture) { f.req.Operation, f.req.Fast = model.RunDriftFull, true }, badBundle},
		"another workspace":        {func(f *fixture) { f.req.Operation, f.req.Workspace = model.RunDriftRefresh, "other-ws" }, apierr.CheckAuthorization},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(tc.check) {
				t.Fatalf("outcome %+v, want denied by %s", got, tc.check)
			}
			if n := f.proc.count(); n != 0 {
				t.Errorf("%d processes started", n)
			}
		})
	}
	// Every caller type may check for drift (FR-027).
	for _, ct := range []model.CallerType{model.CallerDeveloper, model.CallerLocalAgent, model.CallerCloudAgent, model.CallerService} {
		f := newFixture(t)
		f.req.Operation, f.req.CallerType = model.RunDriftFull, ct
		if got, err := f.run(); err != nil || got.Status != model.StatusSucceeded {
			t.Errorf("%s: %+v %v", ct, got, err)
		}
	}
}
