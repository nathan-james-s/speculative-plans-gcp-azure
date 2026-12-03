package runner

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// remoteStateLive is a Terragrunt estate whose root.hcl generates every
// unit's backend with remote_state, with live/api reading live/net's outputs
// from its state. A local backend stands in for azurerm or gcs, which
// Terragrunt treats the same way.
func remoteStateLive(t *testing.T, base string) (live string) {
	t.Helper()
	live = filepath.Join(base, "live")
	for p, c := range map[string]string{
		"root.hcl": "remote_state {\n  backend = \"local\"\n  generate = {\n    path      = \"backend.tf\"\n    if_exists = \"overwrite_terragrunt\"\n  }\n" +
			"  config = {\n    path = \"${get_terragrunt_dir()}/terraform.tfstate\"\n  }\n}\n",
		"net/terragrunt.hcl":    "include \"root\" {\n  path = find_in_parent_folders(\"root.hcl\")\n}\n",
		"net/main.tf":           "output \"subnet_id\" { value = \"x\" }\n",
		"net/terraform.tfstate": `{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"l","outputs":{"subnet_id":{"value":"real-subnet","type":"string"}},"resources":[]}`,
		"api/terragrunt.hcl": "include \"root\" {\n  path = find_in_parent_folders(\"root.hcl\")\n}\ndependency \"network\" {\n  config_path = \"../net\"\n}\n" +
			"inputs = { subnet_id = dependency.network.outputs.subnet_id }\n",
		"api/main.tf": "variable \"subnet_id\" {}\n",
	} {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(live, p)), 0o750))
		must(t, os.WriteFile(filepath.Join(live, p), []byte(c), 0o600))
	}
	return live
}

// loggingTofu writes an executable that records the directory and arguments
// of every OpenTofu start, then runs tofu.
func loggingTofu(t *testing.T, dir, tofu string) (path, log string) {
	t.Helper()
	path, log = filepath.Join(dir, "tofu-logged"), filepath.Join(dir, "tofu.log")
	script := "#!/bin/sh\nprintf '%s %s\\n' \"$(pwd -P)\" \"$*\" >> " + shellQuote(log) + "\nexec " + shellQuote(tofu) + " \"$@\"\n"
	must(t, os.WriteFile(path, []byte(script), 0o755)) // #nosec G306 -- a test executable
	return path, log
}

// tempStarts returns the OpenTofu starts in log that ran in a temporary output
// directory under cache.
func tempStarts(t *testing.T, log, cache string) []string {
	t.Helper()
	data, err := os.ReadFile(log) // #nosec G304 -- test file
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, cache+"/") {
			out = append(out, line)
		}
	}
	return out
}

// shimPrep prepares live/api with real Terragrunt through the shim, one round
// at a time as the runner does, and records every OpenTofu start.
type shimPrep struct {
	t                            *testing.T
	tg, live, cache, next, log   string
	shim, record, pending, snaps string
}

func newShimPrep(t *testing.T) *shimPrep {
	t.Helper()
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	testtools.Require(t, "cmp")
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	live := remoteStateLive(t, base)
	next, log := loggingTofu(t, base, tofu)
	return &shimPrep{t: t, tg: tg, live: live, cache: filepath.Join(live, "net", tgCache), next: next, log: log,
		shim: filepath.Join(base, "shim"), record: filepath.Join(base, "record"), pending: filepath.Join(base, "pending"), snaps: filepath.Join(base, "snaps")}
}

// round runs one preparation with temps and returns whether it succeeded and
// the directories left pending.
func (s *shimPrep) round(temps shimTemps) (bool, []string) {
	t := s.t
	t.Helper()
	for _, f := range []string{s.record, s.pending} {
		_ = os.Remove(f)
	}
	must(t, os.RemoveAll(s.snaps))
	must(t, os.Mkdir(s.snaps, 0o750))
	temps.snapDir = s.snaps
	must(t, writeGenerateShim(s.shim, s.next, filepath.Join(s.live, "api"), s.record, s.pending, nil, temps))
	cmd := exec.Command(s.tg, "init", "--non-interactive") // #nosec G204 -- the test's own tool
	cmd.Dir = filepath.Join(s.live, "api")
	cmd.Env = append(os.Environ(), "TG_TF_PATH="+s.shim)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("terragrunt init: %v\n%s", err, out)
	}
	// Terragrunt goes on to `output` after a failed `init`, so a directory
	// held back is listed twice; the runner reads the list as a set.
	got, _ := os.ReadFile(s.pending) // #nosec G304 -- test file
	var dirs []string
	for _, d := range strings.Fields(string(got)) {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return err == nil, dirs
}

// heldBack runs a round that must hold back one temporary output directory of
// live/net, copy it, and start nothing there, then checks the copy as the
// runner does. It returns the runner's copy of the file, the findings, and the
// directory held back.
func (s *shimPrep) heldBack(temps shimTemps, checkDir string) (string, []string, string) {
	t := s.t
	t.Helper()
	ok, dirs := s.round(temps)
	if ok {
		t.Fatal("terragrunt read the dependency's outputs before its backend file was checked")
	}
	if len(dirs) != 1 || filepath.Dir(dirs[0]) != s.cache {
		t.Fatalf("pending %q, want one temporary directory under %s", dirs, s.cache)
	}
	if st := tempStarts(t, s.log, s.cache); len(st) != 0 {
		t.Fatalf("OpenTofu started in a temporary output directory on a file that was not checked: %v", st)
	}
	name := filepath.Base(dirs[0])
	file, findings, err := (&pipeline{}).checkTempCopy(filepath.Join(s.snaps, name), checkDir, "live/net/.terragrunt-cache/"+name, "live/net")
	must(t, err)
	return file, findings, dirs[0]
}

// With real Terragrunt and OpenTofu: a unit that reads the outputs of a
// dependency with a remote_state block is prepared through the shim.
// Terragrunt reads those outputs in a new directory under the dependency's
// cache (init, then output). The first time, the shim copies that directory
// and starts nothing; the runner checks the copy (here the stand-in local
// backend is a finding, as it would be in a real run, so the test allows it
// as the runner allows a clean one). The second time, in a new directory with
// the same backend file, the shim lets OpenTofu run init and output there,
// and Terragrunt prepares the unit itself, which the shim records. Nothing is
// pending.
func TestGenerateShimReadsRemoteStateDependencyOutputsRealTools(t *testing.T) {
	s := newShimPrep(t)
	file, findings, first := s.heldBack(shimTemps{}, filepath.Join(t.TempDir(), "0"))
	// The copy is what Terragrunt generated: the rules see the stand-in
	// local backend, and nothing else (a real run's azurerm or gcs backend
	// passes).
	if len(findings) != 1 || !strings.Contains(findings[0], `backend "local" is not supported`) {
		t.Errorf("findings %v, want the local backend", findings)
	}

	ok, dirs := s.round(shimTemps{allowed: []approvedTemp{{dep: filepath.Join(s.live, "net"), files: []string{file}}}})
	if !ok || len(dirs) != 0 {
		t.Fatalf("terragrunt init with the checked backend file: %v, pending %q", ok, dirs)
	}
	if b, err := os.ReadFile(s.record); err != nil || !strings.Contains(string(b), filepath.Join(s.live, "api")) { // #nosec G304 -- test file
		t.Errorf("record: %q, %v", b, err)
	}
	starts := tempStarts(t, s.log, s.cache)
	if len(starts) != 2 || !strings.HasSuffix(starts[0], " init -get=false") || !strings.HasSuffix(starts[1], " output -json") ||
		strings.HasPrefix(starts[0], first+" ") {
		t.Errorf("OpenTofu started %q, want init and output in a new temporary directory", starts)
	}
}

// The same with the dependency's generated backend changed after the check
// (here in the root.hcl that generates it): the new directory's file does not
// have the checked bytes, so the shim starts nothing there, holds it back
// again, and copies it for another check.
func TestGenerateShimRefusesAChangedDependencyBackendRealTools(t *testing.T) {
	s := newShimPrep(t)
	file, _, _ := s.heldBack(shimTemps{}, filepath.Join(t.TempDir(), "0"))
	root := filepath.Join(s.live, "root.hcl")
	hcl, err := os.ReadFile(root) // #nosec G304 -- test file
	must(t, err)
	must(t, os.WriteFile(root, []byte(strings.Replace(string(hcl), "terraform.tfstate", "other.tfstate", 1)), 0o600)) // #nosec G703 -- a test file
	_, _, again := s.heldBack(shimTemps{allowed: []approvedTemp{{dep: filepath.Join(s.live, "net"), files: []string{file}}}}, filepath.Join(t.TempDir(), "1"))
	copied, err := os.ReadFile(filepath.Join(s.snaps, filepath.Base(again), "backend.tf")) // #nosec G304 -- test file
	if err != nil || !strings.Contains(string(copied), "other.tfstate") {
		t.Errorf("the changed backend file was not copied for a check: %q, %v", copied, err)
	}
}

// With real Terragrunt and OpenTofu: the outputs Terragrunt reads in a
// dependency's temporary output directory pass through the shim, which keeps
// a copy, so the runner sees which of them the dependency's state marks
// sensitive, and their values join the scrub set (sensitive.go).
func TestGenerateShimCapturesRemoteStateDependencyOutputsRealTools(t *testing.T) {
	s := newShimPrep(t)
	const secret = "Temp-Dir-Output-Secret-3Hd8" // #nosec G101 -- a fake secret for the test
	must(t, os.WriteFile(filepath.Join(s.live, "net", "terraform.tfstate"), []byte(`{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"l",`+
		`"outputs":{"subnet_id":{"value":"real-subnet","type":"string"},"token":{"value":"`+secret+`","type":"string","sensitive":true}},"resources":[]}`), 0o600))
	file, _, _ := s.heldBack(shimTemps{}, filepath.Join(t.TempDir(), "0"))
	capture := filepath.Join(t.TempDir(), "capture")
	must(t, os.Mkdir(capture, 0o750))
	ok, dirs := s.round(shimTemps{allowed: []approvedTemp{{dep: filepath.Join(s.live, "net"), files: []string{file}}}, capture: capture})
	if !ok || len(dirs) != 0 {
		t.Fatalf("terragrunt init with the checked backend file: %v, pending %q", ok, dirs)
	}
	work := t.TempDir()
	p := &pipeline{cfg: Config{WorkDir: work}, log: slog.New(slog.DiscardHandler), scrub: redact.NewScrubber(),
		targets: map[string]*depTarget{"live/net": {inWS: true, exists: true}}}
	u := &unitRun{unit: locate.Unit{Dir: "live/api", Terragrunt: true}, realOutputs: true}
	must(t, os.MkdirAll(filepath.Dir(captureDir(work, 0)), 0o750))
	must(t, os.Rename(capture, captureDir(work, 0)))
	if s := p.readCaptures(u, filepath.Dir(s.live)); s != nil {
		t.Fatal(s.outcome.Denial)
	}
	if got := u.outputs["live/net"]; !got["token"] || got["subnet_id"] || len(got) != 2 {
		t.Errorf("outputs read %v, want token sensitive and subnet_id not", got)
	}
	if out := p.scrub.String("x " + secret + " y real-subnet"); strings.Contains(out, secret) || !strings.Contains(out, "real-subnet") {
		t.Errorf("scrubbed %q", out)
	}
}
