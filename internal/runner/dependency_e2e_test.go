package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// These tests plan Terragrunt dependencies with the real tools (T078, FR-043):
// same-workspace dependencies resolve from real state, and no route through a
// dependency reaches another workspace's state. There is no cloud: DevStates
// stands in for the backends, as in the dev harness, and records every state it
// is asked about.

const (
	depBucket = "example-state"
	// otherValue is the output in another workspace's state. It must never be
	// read, so it must never appear anywhere.
	otherValue = "vpc-of-another-workspace-4c1f"
	realSubnet = "subnet-from-state-77ab"
)

var depRefs = struct{ network, api, other, base model.StateRef }{
	network: model.StateRef{Backend: model.BackendGCS, Bucket: depBucket, Key: "payments-dev/network"},
	api:     model.StateRef{Backend: model.BackendGCS, Bucket: depBucket, Key: "payments-dev/api"},
	other:   model.StateRef{Backend: model.BackendGCS, Bucket: depBucket, Key: "other-team/core"},
	// base is a dependency of a dependency, used only by bundles that add it.
	base: model.StateRef{Backend: model.BackendGCS, Bucket: depBucket, Key: "payments-dev/base"},
}

// baseValue is the output in base's state.
const baseValue = "base-from-state-19cd"

// recordingStates is DevStates that records every ref it is asked about, and
// the bytes of every state it handed out to be copied.
type recordingStates struct {
	DevStates
	mu    sync.Mutex
	asks  []model.StateRef
	reads map[model.StateRef][]byte
}

func (r *recordingStates) note(ref model.StateRef) {
	r.mu.Lock()
	r.asks = append(r.asks, ref)
	r.mu.Unlock()
}

func (r *recordingStates) StateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	r.note(ref)
	return r.DevStates.StateExists(ctx, ref)
}

func (r *recordingStates) Read(ctx context.Context, ref model.StateRef) ([]byte, error) {
	r.note(ref)
	data, err := r.DevStates.Read(ctx, ref)
	if err == nil {
		r.mu.Lock()
		if r.reads == nil {
			r.reads = map[model.StateRef][]byte{}
		}
		r.reads[ref] = bytes.Clone(data)
		r.mu.Unlock()
	}
	return data, err
}

// copied returns the bytes of every state the runner read to copy, by ref.
func (r *recordingStates) copied() map[model.StateRef][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[model.StateRef][]byte{}
	for k, v := range r.reads {
		out[k] = v
	}
	return out
}

func (r *recordingStates) asked() []model.StateRef {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]model.StateRef(nil), r.asks...)
}

// stateWithOutput is a state holding one terraform_data whose id is value, and
// an output with that value.
func stateWithOutput(output, value string) string {
	return fmt.Sprintf(`{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"3b0c8a1e-7f00-4a8e-9a55-0c1d2e3f4a5b",
"outputs":{%q:{"value":%q,"type":"string"}},
"resources":[{"mode":"managed","type":"terraform_data","name":"r","provider":"provider[\"terraform.io/builtin/terraform\"]",
"instances":[{"schema_version":0,"attributes":{"id":%q,"input":{"value":"x","type":"string"},"output":{"value":"x","type":"string"},"triggers_replace":null},"sensitive_attributes":[]}]}],
"check_results":null}`, output, value, value)
}

func newDepStates(t *testing.T) *recordingStates {
	t.Helper()
	dir := t.TempDir()
	for ref, content := range map[model.StateRef]string{
		depRefs.network: stateWithOutput("subnet_id", realSubnet),
		depRefs.other:   stateWithOutput("vpc_id", otherValue),
		depRefs.base:    stateWithOutput("base_id", baseValue),
	} {
		rel, ok := StatePath(ref)
		if !ok {
			t.Fatalf("no path for %+v", ref)
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		must(t, os.MkdirAll(filepath.Dir(p), 0o750))
		must(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return &recordingStates{DevStates: DevStates{Dir: dir}}
}

// depBundle is a bundle with three units: live/network (payments-dev, has
// state), live/api (payments-dev, no state, depends on live/network), and
// other/core (another workspace, has state). apiHCL replaces live/api's
// terragrunt.hcl; extra files are added.
func depBundle(apiHCL string, extra map[string]string) map[string]string {
	files := map[string]string{
		"live/network/terragrunt.hcl": "inputs = {}\n",
		"live/network/main.tf": `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/network"
  }
}
resource "terraform_data" "r" { input = "x" }
output "subnet_id" { value = terraform_data.r.id }
`,
		"live/api/terragrunt.hcl": apiHCL,
		"live/api/main.tf": `variable "subnet_id" { type = string }
variable "vpc_id" {
  type    = string
  default = "none"
}
resource "terraform_data" "api" { input = { subnet = var.subnet_id, vpc = var.vpc_id } }
`,
		"other/core/terragrunt.hcl": "inputs = {}\n",
		"other/core/main.tf": `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "other-team/core"
  }
}
resource "terraform_data" "r" { input = "x" }
output "vpc_id" { value = terraform_data.r.id }
`,
	}
	for k, v := range extra {
		files[k] = v
	}
	return files
}

const apiBackend = `
remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "example-state", prefix = "payments-dev/api" }
}
`

type depRun struct {
	outcome model.RunOutcome
	f       *fixture
	work    string
	states  *recordingStates
	log     string
	// tofu is every OpenTofu process of the run, whoever started it.
	tofu []tofuCall
	// stateCopies is what the run's state directory held when the run ended,
	// by file name: the copies the tools planned on.
	stateCopies map[string][]byte
}

// tofuCall is one OpenTofu process: where it started, its arguments, and the
// two environment settings that change what an argument list means.
type tofuCall struct {
	dir      string
	args     []string
	initArgs []string // TF_CLI_ARGS_init
	tfInput  string   // TF_INPUT
}

func (c tofuCall) String() string {
	return fmt.Sprintf("tofu %s (in %s, TF_CLI_ARGS_init=%q, TF_INPUT=%q)", strings.Join(c.args, " "), c.dir, strings.Join(c.initArgs, " "), c.tfInput)
}

// recordingTofu writes an OpenTofu executable that records every start (its
// directory, TF_CLI_ARGS_init, TF_INPUT, and arguments, in a file of its own
// under dir) and then runs tofu. The runner starts it, and so does Terragrunt,
// which the runner gives the same executable: this is how the tests see the
// OpenTofu commands Terragrunt starts by itself to read a dependency's outputs.
func recordingTofu(t *testing.T, tofu string) (path, dir string) {
	t.Helper()
	bin := t.TempDir()
	dir = t.TempDir()
	path = filepath.Join(bin, "tofu")
	script := `#!/bin/sh
f=$(mktemp ` + shellQuote(dir) + `/call.XXXXXX) || exit 97
{ pwd -P; printf '%s\n' "${TF_CLI_ARGS_init:-}" "${TF_INPUT:-}" "$*"; } > "$f" || exit 97
exec ` + shellQuote(tofu) + ` "$@"
`
	must(t, os.WriteFile(path, []byte(script), 0o755)) // #nosec G306 -- a test executable
	return path, dir
}

// tofuCalls reads what recordingTofu recorded.
func tofuCalls(t *testing.T, dir string) []tofuCall {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "call.*"))
	must(t, err)
	var out []tofuCall
	for _, m := range matches {
		data, err := os.ReadFile(m) // #nosec G304 -- test file
		must(t, err)
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if len(lines) != 4 {
			t.Fatalf("malformed record of an OpenTofu start: %q", data)
		}
		out = append(out, tofuCall{dir: lines[0], initArgs: strings.Fields(lines[1]), tfInput: lines[2], args: strings.Fields(lines[3])})
	}
	return out
}

// checkTofuCalls fails unless every OpenTofu process of a run, including the
// ones Terragrunt started by itself, is a subcommand that can't write state,
// and every one that could take a state lock or prompt had both turned off.
func checkTofuCalls(t *testing.T, calls []tofuCall) {
	t.Helper()
	for _, c := range calls {
		if len(c.args) == 0 {
			t.Errorf("OpenTofu started with no subcommand: %s", c)
			continue
		}
		for _, a := range append(append([]string{}, c.args...), c.initArgs...) {
			if strings.HasPrefix(a, "-lock=") && a != "-lock=false" || strings.HasPrefix(a, "-lock-timeout") {
				t.Errorf("locking argument %q: %s", a, c)
			}
		}
		sub := c.args[0]
		effective := c.args
		switch sub {
		case "init":
			// TF_CLI_ARGS_init is added to init's own arguments by OpenTofu.
			effective = append(append([]string{}, c.args...), c.initArgs...)
		case "plan":
		case "show", "providers", "output", "validate", "version", "-version", "--version":
			// Read-only, and they take no lock. validate is the static
			// tier's (static.go): it reads no state at all.
			continue
		default:
			// apply, destroy, refresh, import, state, taint, force-unlock,
			// workspace, ...: nothing that can write state may ever start.
			t.Errorf("OpenTofu was started for %q, which the runner never runs: %s", sub, c)
			continue
		}
		if !slices.Contains(effective, "-lock=false") {
			t.Errorf("%s without -lock=false in effect: %s", sub, c)
		}
		if !slices.Contains(effective, "-input=false") && c.tfInput != "0" && c.tfInput != "false" {
			t.Errorf("%s could prompt: neither -input=false nor TF_INPUT=0 is in effect: %s", sub, c)
		}
	}
}

// sealedState runs each tool process with the run's state directory, and the
// state copies in it, read-only. That is where the runner puts the state the
// tools plan on (unitPaths): a tool that takes a state lock (a lock file
// beside the state, removed again before the tool exits) or writes state
// fails, and its plan with it, instead of leaving no trace. The runner itself
// writes there only between tools, so the directory is opened again after
// each one. It has no effect for root, which ignores file modes.
type sealedState struct {
	inner ProcRunner
	dir   string
	mu    sync.Mutex
	n     int // tool processes running now
}

func (s *sealedState) set(dirMode, fileMode os.FileMode) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return // not created yet
	}
	for _, e := range entries {
		_ = os.Chmod(filepath.Join(s.dir, e.Name()), fileMode)
	}
	_ = os.Chmod(s.dir, dirMode) // #nosec G302 -- a test directory
}

func (s *sealedState) Run(ctx context.Context, c Cmd) (ProcResult, error) {
	s.mu.Lock()
	if s.n++; s.n == 1 {
		s.set(0o555, 0o444)
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.n--; s.n == 0 {
			s.set(0o755, 0o600)
		}
		s.mu.Unlock()
	}()
	return s.inner.Run(ctx, c)
}

// checkStateCopies fails unless the run's state directory holds nothing but
// the copies the runner made, each with exactly the bytes it was copied from:
// no tool changed a state it planned on, wrote a state for a unit that has
// none, or left a lock or backup file.
func checkStateCopies(t *testing.T, copies map[string][]byte, read map[model.StateRef][]byte) {
	t.Helper()
	for name, data := range copies {
		if !stateCopyName.MatchString(name) {
			t.Errorf("the run's state directory holds %s, which is not a state copy the runner made (a lock, a backup, or a tool's own file)", name)
			continue
		}
		known := false
		for _, src := range read {
			known = known || bytes.Equal(data, src)
		}
		if !known {
			t.Errorf("%s in the run's state directory is not the bytes of any state the runner copied: a tool wrote state", name)
		}
	}
}

var stateCopyName = regexp.MustCompile(`^unit-[0-9]{4}\.tfstate$`)

// readDir returns the content of every entry of dir by name; a directory or
// any other non-regular entry has nil content.
func readDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	out := map[string][]byte{}
	for _, e := range entries {
		out[e.Name()] = nil
		if e.Type().IsRegular() {
			data, err := os.ReadFile(filepath.Join(dir, e.Name())) // #nosec G304 -- test temp dir
			must(t, err)
			out[e.Name()] = data
		}
	}
	return out
}

// hasCopyOf reports whether the tools had a copy of ref's state, with exactly
// the bytes of the state the runner read.
func (r depRun) hasCopyOf(ref model.StateRef) bool {
	src, ok := r.states.copied()[ref]
	if !ok {
		return false
	}
	for _, data := range r.stateCopies {
		if bytes.Equal(data, src) {
			return true
		}
	}
	return false
}

func runDeps(t *testing.T, files map[string]string, units []string) depRun {
	t.Helper()
	return runDepsWith(t, files, units, SourceCheckFunc(sourcecheck.Check), OSProc{})
}

// runDepsWith is runDeps with another bundle check and process runner.
func runDepsWith(t *testing.T, files map[string]string, units []string, checker SourceChecker, proc ProcRunner) depRun {
	t.Helper()
	return runDepsTofu(t, files, units, checker, proc, testtools.Require(t, "tofu"), locatePackage{})
}

// runDepsTofu is runDepsWith with another OpenTofu executable and locator.
func runDepsTofu(t *testing.T, files map[string]string, units []string, checker SourceChecker, proc ProcRunner, tofu string, loc Locator) depRun {
	t.Helper()
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	testtools.Require(t, "git")
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{
		RunID: testRunID, Workspace: testWS, Operation: model.RunPlan, Scope: ".", Units: units,
		HasBundle: true, CallerType: model.CallerDeveloper,
	})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, files)), true))
	states := newDepStates(t)
	before := snapshotDir(t, states.Dir)
	work := t.TempDir()
	// Every OpenTofu process is recorded, and every tool runs with the state
	// the tools plan on read-only.
	tofu, calls := recordingTofu(t, tofu)
	proc = &sealedState{inner: proc, dir: filepath.Join(work, "state")}
	var logs bytes.Buffer
	got, err := Run(ctx, Config{
		Workspace: testWS, RunID: testRunID,
		Locations: []model.StateLocation{{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: depBucket, Prefix: "payments-dev/", Workspace: testWS}},
		Timeout:   3 * time.Minute, WorkDir: work, MirrorDir: t.TempDir(),
		Tools: Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl},
	}, Deps{
		Blobs: blobs, Identity: states, StateCopies: states,
		Checker: checker, Locator: loc, Proc: proc,
		Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
		Log:     slog.New(slog.NewJSONHandler(&logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, blobs: blobs}
	f.assertStatusLast(got)
	// The states the runner reads from are not what the tools use: the runner
	// plans on copies under <work>/state. Both must be untouched.
	if after := snapshotDir(t, states.Dir); after != before {
		t.Error("a state the runner read from was changed")
	}
	copies := readDir(t, filepath.Join(work, "state"))
	checkStateCopies(t, copies, states.copied())
	started := tofuCalls(t, calls)
	checkTofuCalls(t, started)
	// Whatever happened, no state outside the workspace was ever asked about.
	for _, ref := range states.asked() {
		if !strings.HasPrefix(ref.Key, "payments-dev/") {
			t.Errorf("the runner asked about state outside its workspace: %+v", ref)
		}
	}
	for _, c := range f.chunks() {
		if strings.Contains(c.Body, otherValue) {
			t.Errorf("chunk %d has another workspace's output: %s", c.Index, c.Body)
		}
	}
	if strings.Contains(logs.String(), otherValue) {
		t.Error("the log has another workspace's output")
	}
	// Terragrunt never initialised or read the other workspace's unit.
	if _, err := os.Stat(filepath.Join(work, "bundle", "other", "core", ".terragrunt-cache")); err == nil {
		t.Error("Terragrunt read the other workspace's unit")
	}
	return depRun{outcome: got, f: f, work: work, states: states, log: logs.String(), tofu: started, stateCopies: copies}
}

// snapshotDir returns every file's path and content under dir, as one string.
func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- a test temp dir
		fmt.Fprintf(&b, "%s\n%s\n", p, data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func (r depRun) text(unit string) string {
	var b strings.Builder
	for _, c := range r.f.chunksOf(model.ChunkPlanText) {
		if c.Unit == unit {
			b.WriteString(c.Body)
		}
	}
	return b.String()
}

func (r depRun) wantChanges(t *testing.T) {
	t.Helper()
	if r.outcome.Status != model.StatusSucceeded || r.outcome.ExitCode == nil || *r.outcome.ExitCode != model.ExitChanges {
		for _, c := range r.f.chunks() {
			t.Logf("chunk %d %s %s: %s", c.Index, c.Kind, c.Unit, c.Body)
		}
		t.Fatalf("outcome = %+v", r.outcome)
	}
}

func (r depRun) wantDenied(t *testing.T, check apierr.Check, parts ...string) {
	t.Helper()
	d := r.outcome.Denial
	if r.outcome.Status != model.StatusDenied || d == nil || d.Check != string(check) {
		t.Fatalf("outcome = %+v", r.outcome)
	}
	for _, p := range parts {
		if !strings.Contains(d.Message, p) {
			t.Errorf("denial lacks %q:\n%s", p, d.Message)
		}
	}
}

// A same-workspace dependency resolves from the dependency's real state, with
// no mock outputs at all.
func TestDependencySameWorkspaceReadsRealState(t *testing.T) {
	r := runDeps(t, depBundle(`dependency "network" {
  config_path = "../network"
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, nil), []string{"live/api"})
	r.wantChanges(t)
	if txt := r.text("live/api"); !strings.Contains(txt, realSubnet) {
		t.Errorf("the plan does not use the dependency's real output:\n%s", txt)
	}
	// It read exactly the dependency's state and the planned unit's.
	var keys []string
	for _, ref := range r.states.asked() {
		keys = append(keys, ref.Key)
	}
	if !strings.Contains(strings.Join(keys, ","), "payments-dev/network") {
		t.Errorf("states asked: %v", keys)
	}
	// Terragrunt read the outputs itself: it started OpenTofu in the
	// dependency's directory for init and output, which the runner's own
	// command lines never show. runDeps has checked each of those processes
	// (no subcommand that writes state, -lock=false in effect on every init),
	// and that the copy of the dependency's state they read is unchanged, with
	// no lock or other file beside it. Here: those processes did run, and the
	// copy they read exists.
	inDep := map[string]int{}
	for _, c := range r.tofu {
		if strings.Contains(c.dir, filepath.Join("bundle", "live", "network")) {
			inDep[c.args[0]]++
			if c.args[0] == "init" && !slices.Contains(c.initArgs, "-lock=false") && !slices.Contains(c.args, "-lock=false") {
				t.Errorf("the dependency was initialised with locking on: %s", c)
			}
		}
	}
	if inDep["init"] == 0 || inDep["output"] == 0 {
		t.Errorf("OpenTofu commands in the dependency: %v, want init and output (all commands: %v)", inDep, r.tofu)
	}
	if !r.hasCopyOf(depRefs.network) {
		t.Errorf("the run's state directory has no unchanged copy of the dependency's state: %v", keysOf(r.stateCopies))
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The same with mock outputs set: real state still wins.
func TestDependencySameWorkspaceRealStateBeatsMocks(t *testing.T) {
	r := runDeps(t, depBundle(`dependency "network" {
  config_path                             = "../network"
  mock_outputs                            = { subnet_id = "mock-subnet" }
  mock_outputs_allowed_terraform_commands = ["plan"]
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, nil), []string{"live/api"})
	r.wantChanges(t)
	if txt := r.text("live/api"); !strings.Contains(txt, realSubnet) || strings.Contains(txt, "mock-subnet") {
		t.Errorf("want the real output, not the mock:\n%s", txt)
	}
}

// Attack: a dependency on another workspace's unit with no mock outputs. The
// runner's source check defers the rule, so this proves the runner's own gate
// denies it, before credentials, state checks, or any init.
func TestDependencyOtherWorkspaceWithoutMocksIsDenied(t *testing.T) {
	r := runDeps(t, depBundle(`dependency "core" {
  config_path = "../../other/core"
}
inputs = { subnet_id = "s", vpc_id = dependency.core.outputs.vpc_id }
`+apiBackend, nil), []string{"live/api"})
	r.wantDenied(t, apierr.CheckLocationRule, `dependency "core"`, "other/core", "add mock outputs", "workspace other than "+testWS)
	if n := len(r.states.asked()); n != 0 {
		t.Errorf("state was checked %d times for a denied run", n)
	}
	if !strings.Contains(r.log, `"gate":"dependencies"`) || strings.Contains(r.log, `"gate":"credentials"`) {
		t.Errorf("the dependency gate did not stop the run:\n%s", r.log)
	}
}

// Attack: a dependency on another workspace's unit with mock outputs, next to a
// same-workspace one. Terragrunt can't read one dependency's outputs and not
// another's, so no outputs are read: both use their mocks.
func TestDependencyOtherWorkspaceWithMocksReadsNothing(t *testing.T) {
	r := runDeps(t, depBundle(`dependency "network" {
  config_path                             = "../network"
  mock_outputs                            = { subnet_id = "mock-subnet" }
  mock_outputs_allowed_terraform_commands = ["plan"]
}
dependency "core" {
  config_path                             = "../../other/core"
  mock_outputs                            = { vpc_id = "mock-vpc" }
  mock_outputs_allowed_terraform_commands = ["plan"]
}
inputs = { subnet_id = dependency.network.outputs.subnet_id, vpc_id = dependency.core.outputs.vpc_id }
`+apiBackend, nil), []string{"live/api"})
	r.wantChanges(t)
	txt := r.text("live/api")
	if !strings.Contains(txt, "mock-subnet") || !strings.Contains(txt, "mock-vpc") || strings.Contains(txt, realSubnet) {
		t.Errorf("want both mocks:\n%s", txt)
	}
	if _, err := os.Stat(filepath.Join(r.work, "bundle", "live", "network", ".terragrunt-cache")); err == nil {
		t.Error("Terragrunt read a dependency's outputs in a run that must use mocks")
	}
}

// The same-workspace dependency then needs mocks too, and the message says why.
func TestDependencyMixedWithoutMocksIsDenied(t *testing.T) {
	r := runDeps(t, depBundle(`dependency "network" {
  config_path = "../network"
}
dependency "core" {
  config_path                             = "../../other/core"
  mock_outputs                            = { vpc_id = "mock-vpc" }
  mock_outputs_allowed_terraform_commands = ["plan"]
}
inputs = { subnet_id = dependency.network.outputs.subnet_id, vpc_id = dependency.core.outputs.vpc_id }
`+apiBackend, nil), []string{"live/api"})
	r.wantDenied(t, apierr.CheckLocationRule, `dependency "network"`, "another dependency in the bundle", "add mock outputs")
}

// Attack: the other workspace's dependency hides in a file read with
// read_terragrunt_config, where the unit's rendered dependency blocks don't show
// it. The source check still sees it, so no outputs are read: the unit's own
// same-workspace dependency uses its mock. Had the runner let Terragrunt read
// outputs, evaluating the read file would have read the other workspace's unit
// (runDeps fails on that).
func TestDependencyHiddenInReadConfigReadsNothing(t *testing.T) {
	r := runDeps(t, depBundle(`locals {
  shared = read_terragrunt_config("../../shared/core.hcl")
}
dependency "network" {
  config_path                             = "../network"
  mock_outputs                            = { subnet_id = "mock-subnet" }
  mock_outputs_allowed_terraform_commands = ["plan"]
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, map[string]string{
		"shared/core.hcl": `dependency "core" {
  config_path                             = "${get_repo_root()}/other/core"
  mock_outputs                            = { vpc_id = "mock-vpc" }
  mock_outputs_allowed_terraform_commands = ["plan"]
}
`,
	}), []string{"live/api"})
	r.wantChanges(t)
	if txt := r.text("live/api"); !strings.Contains(txt, "mock-subnet") || strings.Contains(txt, realSubnet) {
		t.Errorf("dependency outputs were read although the bundle depends on another workspace:\n%s", txt)
	}
}

// Attack: a dependency target with no state. Reading its outputs would make
// init create an empty state, so it can't be read: it needs mocks.
func TestDependencyWithoutStateNeedsMocks(t *testing.T) {
	files := depBundle(`dependency "network" {
  config_path = "../network"
}
inputs = { subnet_id = dependency.network.outputs.subnet_id }
`+apiBackend, nil)
	files["live/network/main.tf"] = strings.Replace(files["live/network/main.tf"], "payments-dev/network", "payments-dev/network-v2", 1)
	r := runDeps(t, files, []string{"live/api"})
	r.wantDenied(t, apierr.CheckLocationRule, `dependency "network"`, "no state yet", "add mock outputs")
}
