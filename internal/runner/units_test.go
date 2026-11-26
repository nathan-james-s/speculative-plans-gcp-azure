package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// Which units a run plans. A request split across workspaces names each
// runner's own units, with all set; the runner must plan exactly those. With
// all and no units it discovers every unit under the scope, and units whose
// state is in another workspace are left out, not a reason to fail.

var splitRefs = map[string]model.StateRef{
	"mine/a":   {Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/a"},
	"mine/b":   {Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/b"},
	"theirs/c": {Backend: model.BackendGCS, Bucket: "example-state", Key: "other-team/c"},
}

func splitFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.locator.units = []locate.Unit{{Dir: "mine/a", Terragrunt: true}, {Dir: "mine/b", Terragrunt: true}, {Dir: "theirs/c", Terragrunt: true}}
	f.locator.refs = splitRefs
	for dir := range splitRefs {
		f.bundle[dir+"/terragrunt.hcl"] = "inputs = {}\n"
		f.bundle[dir+"/main.tf"] = "terraform {}\n"
	}
	f.identity = &tracingIdentity{tr: f.tr}
	f.req.Scope = "."
	return f
}

func plannedUnits(f *fixture) []string {
	var out []string
	for _, c := range f.chunksOf(model.ChunkProgress) {
		var p Progress
		if json.Unmarshal([]byte(c.Body), &p) == nil && p.Phase == PhaseStart {
			out = append(out, c.Unit)
		}
	}
	return out
}

func TestNamedUnitsArePlannedExactlyEvenWithAll(t *testing.T) {
	f := splitFixture(t)
	f.req.All = true
	f.req.Units = []string{"mine/b"}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v", got)
	}
	if units := plannedUnits(f); !slices.Equal(units, []string{"mine/b"}) {
		t.Errorf("planned %v, want exactly the named unit", units)
	}
	if !slices.Equal(f.locator.finds, []string{"mine/b all=false"}) {
		t.Errorf("unit lookups %v: the runner rediscovered units", f.locator.finds)
	}
}

// A named unit in another workspace is still denied: the caller asked for it.
func TestNamedUnitOfAnotherWorkspaceIsDenied(t *testing.T) {
	f := splitFixture(t)
	f.req.All = true
	f.req.Units = []string{"mine/a", "theirs/c"}
	got, _ := f.run()
	if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) ||
		!strings.Contains(got.Denial.Message, "theirs/c") {
		t.Fatalf("outcome = %+v", got)
	}
}

func TestDiscoveredUnitsOfOtherWorkspacesAreLeftOut(t *testing.T) {
	f := splitFixture(t)
	f.req.All = true
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(got)
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v", got)
	}
	if units := plannedUnits(f); !slices.Equal(units, []string{"mine/a", "mine/b"}) {
		t.Errorf("planned %v", units)
	}
	var note string
	for _, c := range f.chunksOf(model.ChunkPlanText) {
		if c.Unit == "" {
			note = c.Body
		}
	}
	if !strings.Contains(note, "1 unit(s)") || !strings.Contains(note, "another workspace") {
		t.Errorf("the caller is not told that units were left out: %q", note)
	}
	// Counted, never named: the requester of a recorded commit may hold no
	// copy of the repository, and the name is another workspace's.
	for _, c := range f.chunks() {
		if strings.Contains(c.Body, "theirs/c") || strings.Contains(c.Body, "theirs") {
			t.Errorf("chunk %d names another workspace's unit: %s", c.Index, c.Body)
		}
	}
	for _, e := range f.tr.all() {
		if e == "state-exists:other-team/c" {
			t.Error("the runner checked another workspace's state")
		}
	}
}

func TestDiscoveryWithNothingInThisWorkspaceIsDenied(t *testing.T) {
	f := splitFixture(t)
	f.locator.units = []locate.Unit{{Dir: "theirs/c", Terragrunt: true}}
	f.req.All = true
	got, _ := f.run()
	if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) {
		t.Fatalf("outcome = %+v", got)
	}
}

// A discovered unit whose state location can't be read still fails the run: it
// can't be told whether it is this workspace's.
func TestDiscoveredUnitWithUnknownLocationFailsClosed(t *testing.T) {
	f := splitFixture(t)
	f.req.All = true
	f.locator.refErr = locate.ErrNoBackend
	got, _ := f.run()
	if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) {
		t.Fatalf("outcome = %+v", got)
	}
}

// The real pipeline on a repository of plain OpenTofu roots, no Terragrunt at
// all, split across two workspaces: with all and no units, it plans this
// workspace's roots, leaves out the other workspace's root and the module, and
// succeeds; told the units, it plans exactly those.
func TestPlainRootsSplitAcrossWorkspacesRealTools(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	testtools.Require(t, "git")
	root := func(prefix, resource string) string {
		return `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "` + prefix + `"
  }
}
module "net" {
  source = "../../modules/net"
}
resource "terraform_data" "` + resource + `" { input = module.net.cidr }
`
	}
	files := map[string]string{
		"live/a/main.tf":      root("payments-dev/a", "a"),
		"live/b/main.tf":      root("payments-dev/b", "b"),
		"live/c/main.tf":      root("other-team/c", "c"),
		"modules/net/main.tf": "output \"cidr\" { value = \"10.0.0.0/24\" }\n",
	}
	run := func(t *testing.T, all bool, units []string) (model.RunOutcome, *fixture, string) {
		ctx := context.Background()
		blobs := memory.NewBlobStore()
		req, _ := json.Marshal(model.RunRequest{RunID: testRunID, Workspace: testWS, Operation: model.RunPlan,
			Scope: ".", All: all, Units: units, HasBundle: true, CallerType: model.CallerDeveloper})
		must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
		must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))
		var logs bytes.Buffer
		got, err := Run(ctx, Config{
			Workspace: testWS, RunID: testRunID,
			Locations: []model.StateLocation{{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "example-state", Prefix: "payments-dev/", Workspace: testWS}},
			Timeout:   3 * time.Minute, WorkDir: t.TempDir(), MirrorDir: t.TempDir(),
			Tools: Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl},
		}, Deps{
			Blobs: blobs, Identity: memory.NewRunnerIdentity(),
			Checker: SourceCheckFunc(sourcecheck.Check), Locator: locatePackage{}, Proc: OSProc{},
			Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
			Log:     slog.New(slog.NewJSONHandler(&logs, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		f := &fixture{t: t, blobs: blobs}
		f.assertStatusLast(got)
		return got, f, logs.String()
	}

	t.Run("discovered", func(t *testing.T) {
		got, f, _ := run(t, true, nil)
		if got.Status != model.StatusSucceeded || got.ExitCode == nil || *got.ExitCode != model.ExitChanges {
			for _, c := range f.chunks() {
				t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
			}
			t.Fatalf("outcome = %+v", got)
		}
		if units := plannedUnits(f); !slices.Equal(units, []string{"live/a", "live/b"}) {
			t.Errorf("planned %v, want this workspace's two plain roots", units)
		}
		texts := map[string]string{}
		for _, c := range f.chunksOf(model.ChunkPlanText) {
			texts[c.Unit] += c.Body
		}
		if !strings.Contains(texts["live/a"], "terraform_data.a will be created") || !strings.Contains(texts["live/b"], "terraform_data.b will be created") {
			t.Errorf("plan texts %v", texts)
		}
		if !strings.Contains(texts[""], "1 unit(s)") || strings.Contains(texts[""], "live/c") {
			t.Errorf("the other workspace's root is not reported as left out by count only: %q", texts[""])
		}
	})

	t.Run("named", func(t *testing.T) {
		got, f, _ := run(t, true, []string{"live/b"})
		if got.Status != model.StatusSucceeded {
			t.Fatalf("outcome = %+v", got)
		}
		if units := plannedUnits(f); !slices.Equal(units, []string{"live/b"}) {
			t.Errorf("planned %v, want exactly live/b", units)
		}
	})

	t.Run("the other workspace's runner", func(t *testing.T) {
		// The same request as the other half of the split: told its unit, this
		// runner refuses it, because live/c's state is not registered here.
		got, _, _ := run(t, true, []string{"live/c"})
		if got.Status != model.StatusDenied || got.Denial.Check != string(apierr.CheckLocationRule) {
			t.Fatalf("outcome = %+v", got)
		}
	})
}
