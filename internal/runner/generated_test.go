package runner

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// The stand-in for OpenTofu runs nothing in the unit's working directories
// but version queries, and records where it ran; it runs the real binary only
// in an allowed directory, and anywhere else records the directory as pending
// and fails.
func TestGenerateShim(t *testing.T) {
	testtools.Require(t, "sh")
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	unit := filepath.Join(base, "bundle", "live", "app")
	cache := filepath.Join(unit, ".terragrunt-cache", "h1", "h2")
	sub := filepath.Join(unit, "sub")
	dep := filepath.Join(base, "bundle", "live", "network", ".terragrunt-cache", "h3", "h4")
	other := filepath.Join(base, "bundle", "live", "other")
	for _, d := range []string{cache, sub, dep, other} {
		must(t, os.MkdirAll(d, 0o750))
	}
	calls := filepath.Join(base, "calls")
	next := filepath.Join(base, "tofu")
	must(t, os.WriteFile(next, []byte("#!/bin/sh\necho \"$(pwd -P) $*\" >> '"+calls+"'\n"), 0o755)) // #nosec G306 -- a test executable
	record := filepath.Join(base, "record")
	pending := filepath.Join(base, "pending")
	shim := filepath.Join(base, "shim")
	must(t, writeGenerateShim(shim, next, unit, record, pending, []string{dep}, shimTemps{}))
	run := func(wantOK bool, dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(shim, args...) // #nosec G204 -- the shim under test
		cmd.Dir, cmd.Env = dir, []string{"PATH=/usr/bin:/bin"}
		if out, err := cmd.CombinedOutput(); (err == nil) != wantOK {
			t.Fatalf("shim %v in %s: %v\n%s", args, dir, err, out)
		}
	}
	run(true, cache, "init", "-input=false")
	run(true, cache, "-version")
	run(true, unit, "workspace", "show")
	run(true, dep, "output", "-json")
	run(false, other, "init")
	run(false, sub, "init")
	got, err := os.ReadFile(record) // #nosec G304 -- test file
	must(t, err)
	if string(got) != cache+"\n"+unit+"\n" {
		t.Errorf("record %q", got)
	}
	got, err = os.ReadFile(pending) // #nosec G304 -- test file
	must(t, err)
	if string(got) != other+"\n"+sub+"\n" {
		t.Errorf("pending %q", got)
	}
	ran, err := os.ReadFile(calls) // #nosec G304 -- test file
	must(t, err)
	if want := cache + " -version\n" + dep + " output -json\n"; string(ran) != want {
		t.Errorf("real binary ran as %q, want %q", ran, want)
	}
	// The shim is written again with another list: the directory is no
	// longer allowed.
	must(t, writeGenerateShim(shim, next, unit, record, pending, nil, shimTemps{}))
	run(false, dep, "output", "-json")
	if err := writeGenerateShim(shim, next, unit, record, pending, []string{dep + "\n*"}, shimTemps{}); err == nil {
		t.Error("an allowed directory with a newline was accepted")
	}
	if err := writeGenerateShim(shim, "relative/tofu", unit, record, pending, nil, shimTemps{}); err == nil {
		t.Error("a relative path was accepted")
	}
	if err := writeGenerateShim(shim, next, unit+"\nrm -rf /", record, pending, nil, shimTemps{}); err == nil {
		t.Error("a path with a newline was accepted")
	}
}

// shimRunner runs the shim under test in a directory, with the tool user's
// PATH, and fails the test unless it succeeds or fails as wanted.
func shimRunner(t *testing.T, shim string) func(wantOK bool, dir string, args ...string) {
	return func(wantOK bool, dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(shim, args...) // #nosec G204 -- the shim under test
		cmd.Dir, cmd.Env = dir, []string{"PATH=/usr/bin:/bin"}
		if out, err := cmd.CombinedOutput(); (err == nil) != wantOK {
			t.Fatalf("shim %v in %s: %v\n%s", args, dir, err, out)
		}
	}
}

// A dependency's temporary output directory (<dep>/.terragrunt-cache/<digits>,
// which Terragrunt makes to read the outputs of a dependency whose
// remote_state generates the backend, and removes): until the runner has
// checked a file from one, the shim copies it for the runner and records it as
// pending; then it runs the real binary in a new such directory of that
// dependency only when its file has exactly the checked bytes, and in nothing
// deeper or elsewhere.
func TestGenerateShimTemporaryOutputDirs(t *testing.T) {
	testtools.Require(t, "sh")
	testtools.Require(t, "cmp")
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	unit := filepath.Join(base, "bundle", "live", "api")
	dep := filepath.Join(base, "bundle", "live", "network")
	temp := filepath.Join(dep, ".terragrunt-cache", "665228279")
	deeper := filepath.Join(dep, ".terragrunt-cache", "h1", "h2")
	other := filepath.Join(base, "bundle", "live", "other", ".terragrunt-cache", "123")
	snaps := filepath.Join(base, "snaps")
	backend := "terraform {\n  backend \"gcs\" {}\n}\n"
	for _, d := range []string{unit, temp, deeper, other, snaps} {
		must(t, os.MkdirAll(d, 0o750))
	}
	must(t, os.WriteFile(filepath.Join(temp, "backend.tf"), []byte(backend), 0o600))
	calls := filepath.Join(base, "calls")
	next := filepath.Join(base, "tofu")
	must(t, os.WriteFile(next, []byte("#!/bin/sh\necho \"$(pwd -P) $*\" >> '"+calls+"'\n"), 0o755)) // #nosec G306 -- a test executable
	record, pending, shim := filepath.Join(base, "record"), filepath.Join(base, "pending"), filepath.Join(base, "shim")
	run := shimRunner(t, shim)

	must(t, writeGenerateShim(shim, next, unit, record, pending, nil, shimTemps{snapDir: snaps}))
	run(false, temp, "init", "-get=false")
	run(false, deeper, "output", "-json")
	got, err := os.ReadFile(filepath.Join(snaps, "665228279", "backend.tf")) // #nosec G304 -- test file
	if err != nil || string(got) != backend {
		t.Fatalf("the temporary directory was not copied: %q, %v", got, err)
	}
	if entries, _ := os.ReadDir(snaps); len(entries) != 1 {
		t.Errorf("copies %v, want only the temporary directory's", entries)
	}
	pend, err := os.ReadFile(pending) // #nosec G304 -- test file
	must(t, err)
	if string(pend) != temp+"\n"+deeper+"\n" {
		t.Errorf("pending %q", pend)
	}
	if _, err := os.Stat(calls); err == nil {
		t.Error("the real binary ran before the runner had checked anything")
	}

	// Checked: a new temporary directory of the dependency with the same
	// bytes runs the binary; one with other bytes, anything deeper, and
	// another unit's do not, and the one with other bytes is copied for the
	// runner.
	checked := filepath.Join(base, "checked", "backend.tf")
	must(t, os.MkdirAll(filepath.Dir(checked), 0o750))
	must(t, os.WriteFile(checked, []byte(backend), 0o600))
	temp2 := filepath.Join(dep, ".terragrunt-cache", "904417730")
	changed := filepath.Join(dep, ".terragrunt-cache", "904417731")
	must(t, os.MkdirAll(temp2, 0o750))
	must(t, os.MkdirAll(changed, 0o750))
	must(t, os.WriteFile(filepath.Join(temp2, "backend.tf"), []byte(backend), 0o600))
	must(t, os.WriteFile(filepath.Join(changed, "backend.tf"), []byte(backend+"# changed\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(other, "backend.tf"), []byte(backend), 0o600))
	must(t, writeGenerateShim(shim, next, unit, record, pending, nil,
		shimTemps{snapDir: snaps, allowed: []approvedTemp{{dep: dep, files: []string{checked}}}}))
	run(true, temp2, "output", "-json")
	run(false, changed, "init", "-get=false")
	run(false, deeper, "output", "-json")
	run(false, other, "output", "-json")
	ran, err := os.ReadFile(calls) // #nosec G304 -- test file
	must(t, err)
	if string(ran) != temp2+" output -json\n" {
		t.Errorf("real binary ran as %q", ran)
	}
	if got, err := os.ReadFile(filepath.Join(snaps, "904417731", "backend.tf")); err != nil || string(got) != backend+"# changed\n" { // #nosec G304 -- test file
		t.Errorf("the changed directory was not copied: %q, %v", got, err)
	}
	if err := writeGenerateShim(shim, next, unit, record, pending, nil, shimTemps{snapDir: "relative"}); err == nil {
		t.Error("a relative copy directory was accepted")
	}
	if err := writeGenerateShim(shim, next, unit, record, pending, nil, shimTemps{allowed: []approvedTemp{{dep: dep + "\n*", files: []string{checked}}}}); err == nil {
		t.Error("an allowed dependency with a newline was accepted")
	}
	if err := writeGenerateShim(shim, next, unit, record, pending, nil, shimTemps{allowed: []approvedTemp{{dep: dep, files: []string{"relative.tf"}}}}); err == nil {
		t.Error("a relative checked file was accepted")
	}
	if err := writeGenerateShim(shim, next, unit, record, pending, nil, shimTemps{allowed: []approvedTemp{{dep: dep}}}); err == nil {
		t.Error("a dependency with no checked file was accepted")
	}
}

// Terragrunt reads the outputs of a dependency with a remote_state block in a
// new directory directly under the dependency's cache, named with digits,
// holding only the backend file it generated (seen with Terragrunt 1.2.2). The
// shim runs OpenTofu there for init and output only, when that file is the
// only entry (beside, for output, what OpenTofu's own init wrote) and has the
// checked bytes; anything else there is pending, as is the same directory
// under a dependency it was not given.
func TestGenerateShimDependencyOutputDirectory(t *testing.T) {
	testtools.Require(t, "sh")
	testtools.Require(t, "cmp")
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	unit := filepath.Join(base, "bundle", "live", "app")
	dep := filepath.Join(base, "bundle", "live", "network")
	depCache := filepath.Join(dep, ".terragrunt-cache")
	otherCache := filepath.Join(base, "bundle", "live", "other", ".terragrunt-cache")
	snaps := filepath.Join(base, "gen", "unit-0000.snap")
	backend := "terraform {\n  backend \"azurerm\" {}\n}\n"
	mk := func(dir string, files map[string]string) string {
		must(t, os.MkdirAll(dir, 0o750))
		for name, body := range files {
			must(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750))
			must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
		}
		return dir
	}
	ok := mk(filepath.Join(depCache, "999957548"), map[string]string{"backend.tf": backend})
	two := mk(filepath.Join(depCache, "123"), map[string]string{"backend.tf": backend, "extra.tf": "locals {}\n"})
	hidden := mk(filepath.Join(depCache, "124"), map[string]string{"backend.tf": backend, ".hidden": "x"})
	notTF := mk(filepath.Join(depCache, "125"), map[string]string{"backend.json": "{}"})
	subdir := mk(filepath.Join(depCache, "126"), map[string]string{"m/backend.tf": backend})
	named := mk(filepath.Join(depCache, "h1"), map[string]string{"backend.tf": backend})
	deeper := mk(filepath.Join(depCache, "127", "128"), map[string]string{"backend.tf": backend})
	elsewhere := mk(filepath.Join(otherCache, "999957548"), map[string]string{"backend.tf": backend})
	differs := mk(filepath.Join(depCache, "130"), map[string]string{"backend.tf": strings.Replace(backend, "azurerm", "gcs", 1)})
	link := filepath.Join(depCache, "129")
	must(t, os.MkdirAll(link, 0o750))
	must(t, os.Symlink(filepath.Join(ok, "backend.tf"), filepath.Join(link, "backend.tf")))
	must(t, os.MkdirAll(unit, 0o750))
	checked := mk(filepath.Join(base, "bin", "depout", "0"), map[string]string{"backend.tf": backend})

	calls := filepath.Join(base, "calls")
	next := filepath.Join(base, "tofu")
	// The stand-in for OpenTofu writes what init would before output runs.
	must(t, os.WriteFile(next, []byte("#!/bin/sh\necho \"$(pwd -P) $*\" >> '"+calls+"'\n"+
		"[ \"$1\" = init ] && mkdir .terraform && : > .terraform.lock.hcl\nexit 0\n"), 0o755)) // #nosec G306 -- a test executable
	pending := filepath.Join(base, "pending")
	shim := filepath.Join(base, "shim")
	must(t, writeGenerateShim(shim, next, unit, filepath.Join(base, "record"), pending, nil,
		shimTemps{snapDir: snaps, allowed: []approvedTemp{{dep: dep, files: []string{filepath.Join(checked, "backend.tf")}}}}))
	run := shimRunner(t, shim)
	must(t, os.MkdirAll(snaps, 0o750))
	run(true, ok, "init", "-get=false")
	run(true, ok, "output", "-json")
	run(false, ok, "plan")
	for _, d := range []string{two, hidden, notTF, subdir, named, deeper, elsewhere, link, differs} {
		run(false, d, "init", "-get=false")
	}
	ran, err := os.ReadFile(calls) // #nosec G304 -- test file
	must(t, err)
	if want := ok + " init -get=false\n" + ok + " output -json\n"; string(ran) != want {
		t.Errorf("real binary ran as %q, want %q", ran, want)
	}
	got, err := os.ReadFile(pending) // #nosec G304 -- test file
	must(t, err)
	if n := strings.Count(string(got), "\n"); n != 10 {
		t.Errorf("%d pending directories, want 10:\n%s", n, got)
	}
}

// The copy of a temporary output directory is checked with the OpenTofu
// rules, from the runner's own copy of its one file: a backend block passes,
// and that copy is what the shim compares with; a backend argument or
// anything else the rules refuse is a finding named under the dependency's
// cache; and a missing copy, or one holding anything but one regular .tf file
// and OpenTofu's own init files, is an error (not checked, so denied).
func TestCheckTempCopy(t *testing.T) {
	p := &pipeline{}
	dir := t.TempDir()
	mk := func(name string, files map[string]string) string {
		d := filepath.Join(dir, name)
		must(t, os.MkdirAll(d, 0o750))
		for f, body := range files {
			must(t, os.MkdirAll(filepath.Dir(filepath.Join(d, f)), 0o750))
			must(t, os.WriteFile(filepath.Join(d, f), []byte(body), 0o600))
		}
		return d
	}
	gcsBackend := "terraform {\n  backend \"gcs\" {\n    bucket = \"s\"\n    prefix = \"p\"\n  }\n}\n"
	good := mk("665228279", map[string]string{"backend.tf": gcsBackend})
	azure := mk("665228280", map[string]string{"backend.tf": "terraform {\n  backend \"azurerm\" {}\n}\n", ".terraform.lock.hcl": "", ".terraform/terraform.tfstate": "{}"})
	bad := mk("904417730", map[string]string{"backend.tf": "terraform {\n  backend \"gcs\" {\n    bucket      = \"s\"\n    credentials = \"/tmp/k.json\"\n  }\n}\n"})
	leak := mk("904417731", map[string]string{"backend.tf": "output \"x\" {\n  value = nonsensitive(\"y\")\n}\n"})
	checkDir := func(n string) string { return filepath.Join(dir, "checked", n) }

	file, f, err := p.checkTempCopy(good, checkDir("0"), "live/network/.terragrunt-cache/665228279", "live/network")
	if err != nil || len(f) != 0 {
		t.Errorf("generated backend: %v, %v", f, err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != gcsBackend || filepath.Dir(file) != checkDir("0") { // #nosec G304 -- test file
		t.Errorf("the runner's copy %s: %q, %v", file, got, err)
	}
	if _, f, err := p.checkTempCopy(azure, checkDir("1"), "live/network/.terragrunt-cache/665228280", "live/network"); err != nil || len(f) != 0 {
		t.Errorf("a backend block beside OpenTofu's init files: %v, %v", f, err)
	}
	_, f, err = p.checkTempCopy(bad, checkDir("2"), "live/network/.terragrunt-cache/904417730", "live/network")
	if err != nil || len(f) == 0 || !strings.Contains(strings.Join(f, "\n"), "live/network/.terragrunt-cache/904417730/backend.tf") {
		t.Errorf("refused backend argument: %v, %v", f, err)
	}
	_, f, err = p.checkTempCopy(leak, checkDir("3"), "live/network/.terragrunt-cache/904417731", "live/network")
	if err != nil || !strings.Contains(strings.Join(f, "\n"), rules.TFNonsensitive) {
		t.Errorf("nonsensitive in a generated file: %v, %v", f, err)
	}
	for name, files := range map[string]map[string]string{
		"two files":     {"backend.tf": gcsBackend, "extra.tf": "locals {}\n"},
		"not .tf":       {"backend.tf.json": "{}"},
		"a hidden file": {"backend.tf": gcsBackend, ".hidden": "x"},
		"a subdir":      {"m/backend.tf": gcsBackend},
		"nothing":       {},
	} {
		if _, _, err := p.checkTempCopy(mk("x-"+strings.ReplaceAll(name, " ", "-"), files), checkDir(name), "live/network/.terragrunt-cache/1", "live/network"); err == nil {
			t.Errorf("a copy with %s was accepted", name)
		}
	}
	link := mk("link", nil)
	must(t, os.Symlink("/etc/passwd", filepath.Join(link, "backend.tf")))
	if _, _, err := p.checkTempCopy(link, checkDir("link"), "live/network/.terragrunt-cache/1", "live/network"); err == nil {
		t.Error("a link in the copy was accepted")
	}
	if _, _, err := p.checkTempCopy(filepath.Join(dir, "missing"), checkDir("missing"), "live/network/.terragrunt-cache/1", "live/network"); err == nil {
		t.Error("a missing copy was not an error")
	}
}

// The runner's side of a temporary output directory: a clean copy adds its
// file to what the shim may run on, once even if two directories held it in
// one round; other bytes in a later round add another; the same bytes held
// back again mean OpenTofu was started there for something other than reading
// outputs; and a dependency whose outputs the run does not read from state in
// this workspace is denied.
func TestAllowDependencyTemporaryOutputDirs(t *testing.T) {
	work := t.TempDir()
	root := filepath.Join(work, "bundle")
	dep := filepath.Join(root, "live", "network")
	backend := "terraform {\n  backend \"gcs\" {\n    bucket = \"s\"\n    prefix = \"payments-dev/network\"\n  }\n}\n"
	p := &pipeline{cfg: Config{WorkDir: work}, log: slog.New(slog.DiscardHandler), targets: map[string]*depTarget{
		"live/network": {inWS: true, exists: true, ref: model.StateRef{Backend: model.BackendGCS, Bucket: "s", Key: "payments-dev/network"}},
		"other/core":   {inWS: false},
	}}
	round := func(copies map[string]string) (string, []string) {
		t.Helper()
		snaps := filepath.Join(t.TempDir(), "snap")
		var dirs []string
		for name, body := range copies {
			must(t, os.MkdirAll(filepath.Join(snaps, name), 0o750))
			must(t, os.WriteFile(filepath.Join(snaps, name, "backend.tf"), []byte(body), 0o600))
			target := dep
			if strings.HasPrefix(name, "9") {
				target = filepath.Join(root, "other", "core")
			}
			dirs = append(dirs, filepath.Join(target, ".terragrunt-cache", name))
		}
		sort.Strings(dirs)
		if s := p.allowDependencyDirs(root, dirs, snaps); s != nil {
			return s.outcome.Denial.Message, p.allowedTemps[dep]
		}
		return "", p.allowedTemps[dep]
	}

	if msg, files := round(map[string]string{"111": backend, "112": backend}); msg != "" || len(files) != 1 {
		t.Fatalf("a clean copy, twice in one round: %q, %v", msg, files)
	}
	if got, err := os.ReadFile(p.allowedTemps[dep][0]); err != nil || string(got) != backend || !strings.HasPrefix(p.allowedTemps[dep][0], filepath.Join(work, "bin", "depout")) { // #nosec G304 -- test file
		t.Errorf("the runner's copy %s: %q, %v", p.allowedTemps[dep][0], got, err)
	}
	if msg, files := round(map[string]string{"113": backend + "# changed\n"}); msg != "" || len(files) != 2 {
		t.Fatalf("other clean bytes in a later round: %q, %v", msg, files)
	}
	if msg, _ := round(map[string]string{"114": backend}); !strings.Contains(msg, "something other than reading the outputs") {
		t.Errorf("the same bytes held back again: %q", msg)
	}
	if msg, _ := round(map[string]string{"999": backend}); !strings.Contains(msg, "whose outputs this run does not read") {
		t.Errorf("a dependency outside the workspace: %q", msg)
	}
	// Terragrunt prepared it with the workspace's credentials in reach, so
	// the findings are withheld (failure.go): the denial names the dependency
	// only.
	if msg, _ := round(map[string]string{"115": "terraform {\n  backend \"gcs\" {\n    credentials = \"/tmp/k.json\"\n  }\n}\n"}); !strings.Contains(msg, `"live/network"`) ||
		!strings.Contains(msg, "findings are withheld") || strings.Contains(msg, "backend.tf") {
		t.Errorf("a refused backend argument: %q", msg)
	}
	// A backend file the rules allow, naming state other than the
	// dependency's approved location (as a remote_state that depends on the
	// command would generate it): denied with the location rule, and not
	// pinned.
	before := len(p.allowedTemps[dep])
	other := strings.Replace(backend, "payments-dev/network", "other-team/network", 1)
	if msg, files := round(map[string]string{"116": other}); !strings.Contains(msg, "from a backend other than its state location") ||
		!strings.Contains(msg, `prefix is "other-team/network", not "payments-dev/network"`) || len(files) != before {
		t.Errorf("another location: %q, %v", msg, files)
	}
	for _, b := range []string{
		strings.Replace(backend, `bucket = "s"`, `bucket = "t"`, 1),
		"terraform {\n  backend \"azurerm\" {\n    key = \"payments-dev/network\"\n  }\n}\n",
		"locals {}\n",
	} {
		if msg, _ := round(map[string]string{"117": b}); !strings.Contains(msg, "from a backend other than its state location") {
			t.Errorf("%q: %q", b, msg)
		}
	}
}

func TestTempOutputDir(t *testing.T) {
	dep := "/w/bundle/live/network"
	for d, want := range map[string]string{
		dep + "/.terragrunt-cache/665228279":               "665228279",
		dep + "/.terragrunt-cache/046747016":               "046747016",
		dep + "/.terragrunt-cache/h1/h2":                   "",
		dep + "/.terragrunt-cache/h1":                      "",
		dep + "/.terragrunt-cache":                         "",
		dep:                                                "",
		dep + "/.terragrunt-cache/.hidden":                 "",
		dep + "/other/665228279":                           "",
		"/w/bundle/live/other/.terragrunt-cache/665228279": "",
	} {
		got, ok := tempOutputDir(dep, d)
		if got != want || ok != (want != "") {
			t.Errorf("tempOutputDir(%q) = %q, %v; want %q", d, got, ok, want)
		}
	}
}

func TestGeneratedTargets(t *testing.T) {
	root := "/w/bundle"
	unit := "/w/bundle/live/app"
	ts, bases, err := generatedTargets(root, unit, "live/app", []string{
		unit + "/.terragrunt-cache/h1/h2",
		unit + "/.terragrunt-cache/h3/h4/modules/app",
		unit,
	})
	must(t, err)
	if len(ts) != 3 ||
		ts[0].Root != unit+"/.terragrunt-cache/h1/h2" || ts[0].WorkDir != "." || !ts[0].RootDownloaded || bases[0] != "live/app/.terragrunt-cache/h1/h2" ||
		ts[1].Root != unit+"/.terragrunt-cache/h3/h4" || ts[1].WorkDir != "modules/app" || bases[1] != "live/app/.terragrunt-cache/h3/h4" ||
		ts[2].Root != root || ts[2].WorkDir != "live/app" || bases[2] != "." {
		t.Fatalf("targets %+v bases %v", ts, bases)
	}
	for _, bad := range []string{
		"/w/bundle/live/other",
		"/w/bundle",
		unit + "/.terragrunt-cache/h1",
		unit + "/sub",
		"relative",
	} {
		if _, _, err := generatedTargets(root, unit, "live/app", []string{bad}); err == nil {
			t.Errorf("working directory %q accepted", bad)
		}
	}
}

// prepareWrites makes the fake Terragrunt write files into the unit while it
// prepares it, as generate blocks do, before it runs the stand-in.
func prepareWrites(f *fixture, files map[string]string) {
	f.proc.before = func(_ context.Context, c Cmd) {
		if preparing(c) {
			writeTree(f.t, c.Dir, files)
		}
	}
}

// What Terragrunt generates is checked before init: a generated file the
// rules deny stops the run with source_policy, and no init, plan, or other
// OpenTofu command runs. The bundle's own files, unchanged, are not checked
// again, and neither is the runner's own override.
func TestGeneratedFileIsDeniedBeforeInit(t *testing.T) {
	f := newFixture(t)
	prepareWrites(f, map[string]string{"extra.tf": "output \"x\" {\n  value = nonsensitive(\"y\")\n}\n"})
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckSourcePolicy) {
		t.Fatalf("outcome %+v", got)
	}
	msg := got.Denial.Message
	if !strings.Contains(msg, "app/extra.tf:2: "+rules.TFNonsensitive) || strings.Contains(msg, "main.tf") || strings.Contains(msg, localBackendFile) {
		t.Errorf("denial:\n%s", msg)
	}
	// The static tier's preparation (static.go), the first, finds it.
	inits := 0
	for _, c := range f.proc.commands() {
		switch sub(c) {
		case "prepare-static":
			inits++
		case "init":
			t.Errorf("init ran: %v", c.Args)
		case "plan", "show", "providers", "validate":
			t.Errorf("%s ran", sub(c))
		}
	}
	if inits != 1 {
		t.Errorf("%d preparations", inits)
	}
}

// A bundle file Terragrunt overwrote is checked again: only identical bytes
// count as checked.
func TestGeneratedOverwriteOfABundleFileIsChecked(t *testing.T) {
	f := newFixture(t)
	prepareWrites(f, map[string]string{"main.tf": "resource \"terraform_data\" \"db\" {\n  provisioner \"local-exec\" {\n    command = \"env\"\n  }\n}\n"})
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Denial == nil || !strings.Contains(got.Denial.Message, "app/main.tf:2: "+rules.TFProvisioner) {
		t.Fatalf("outcome %+v", got.Denial)
	}
}

// Where Terragrunt prepared the unit must be the unit's own directory or its
// cache: a record that says otherwise, or no record at all, denies the run.
func TestGeneratedCodeThatCantBeLocatedIsDenied(t *testing.T) {
	for name, line := range map[string]string{
		"outside the unit": "/etc",
		"another unit":     "../other",
		"empty":            "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.proc.before = func(_ context.Context, c Cmd) {
				if !preparing(c) {
					return
				}
				// The stand-in will append the unit; replace the shim with one
				// that records something else.
				shim := envValue(c.Env, "TG_TF_PATH")
				data, err := os.ReadFile(shim) // #nosec G304 -- the runner's own shim
				must(t, err)
				// The static tier (static.go) prepares the unit first, with
				// its own record; either preparation must deny the run.
				rec := filepath.Join(f.cfg.WorkDir, "gen", "unit-0000.dirs")
				if strings.HasPrefix(filepath.Base(shim), staticShimName) {
					rec = filepath.Join(f.cfg.WorkDir, "gen", "unit-0000.static.dirs")
				}
				dir := line
				if strings.HasPrefix(line, "..") {
					dir = filepath.Join(c.Dir, line)
				}
				recording := `printf '%s\n' "$d" >> '` + rec + `'`
				if !strings.Contains(string(data), recording) {
					t.Fatalf("the shim does not record as expected:\n%s", data)
				}
				s := strings.Replace(string(data), recording, "echo '"+dir+"' >> '"+rec+"'", 1)
				if line == "" {
					s = strings.Replace(string(data), recording, "true", 1)
				}
				must(t, os.Chmod(shim, 0o755))                // #nosec G302 -- test executable
				must(t, os.WriteFile(shim, []byte(s), 0o755)) // #nosec G306 G703 -- test executable, the runner's own shim
			}
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusDenied || got.Denial == nil || !strings.Contains(got.Denial.Message, "could not be found to be checked") {
				t.Fatalf("outcome %+v", got.Denial)
			}
			for _, c := range f.proc.commands() {
				if sub(c) == "plan" {
					t.Fatal("the unit was planned")
				}
			}
		})
	}
}

// Terragrunt starting OpenTofu, while it prepares a unit, in a directory that
// is not a dependency target's working directory denies the run: the
// directory is never allowed, and nothing of the unit is initialised.
func TestPreparationOutsideADependencyIsDenied(t *testing.T) {
	for name, where := range map[string]func(f *fixture, c Cmd) string{
		"bundle root":   func(f *fixture, _ Cmd) string { return filepath.Join(f.cfg.WorkDir, "bundle") },
		"unit subdir":   func(_ *fixture, c Cmd) string { return filepath.Join(c.Dir, "sub") },
		"another place": func(f *fixture, _ Cmd) string { return f.cfg.WorkDir },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.proc.before = func(ctx context.Context, c Cmd) {
				if !preparing(c) {
					return
				}
				dir := where(f, c)
				must(t, os.MkdirAll(dir, 0o750))
				cmd := exec.CommandContext(ctx, envValue(c.Env, "TG_TF_PATH"), "init") // #nosec G204 -- the runner's own shim
				cmd.Dir, cmd.Env = dir, []string{"PATH=/usr/bin:/bin"}
				if err := cmd.Run(); err == nil {
					t.Errorf("the stand-in ran OpenTofu in %s", dir)
				}
			}
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckSourcePolicy) ||
				!strings.Contains(got.Denial.Message, "not a dependency of the unit") {
				t.Fatalf("outcome %+v", got.Denial)
			}
			for _, c := range f.proc.commands() {
				if sub(c) != "render" && !preparing(c) {
					t.Errorf("%s ran after the denial", sub(c))
				}
			}
		})
	}
}

// When Terragrunt can't prepare the unit, the unit fails like a failed init,
// and nothing of it runs.
func TestGeneratedPreparationFailure(t *testing.T) {
	f := newFixture(t)
	f.proc.before = func(_ context.Context, c Cmd) {
		if preparing(c) {
			shim := envValue(c.Env, "TG_TF_PATH")
			must(t, os.Chmod(shim, 0o755))                                    // #nosec G302 -- test executable
			must(t, os.WriteFile(shim, []byte("#!/bin/sh\nexit 1\n"), 0o755)) // #nosec G306 -- test executable
		}
	}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusFailed {
		t.Fatalf("outcome %+v", got)
	}
	for _, c := range f.proc.commands() {
		if sub(c) == "plan" {
			t.Fatal("the unit was planned")
		}
	}
}

// A plain OpenTofu root is not prepared: it runs in its own directory as
// submitted.
func TestPlainRootIsNotPrepared(t *testing.T) {
	f := newFixture(t)
	f.locator.units = []locate.Unit{{Dir: "app", Terragrunt: false}}
	f.bundle = map[string]string{"app/main.tf": "resource \"terraform_data\" \"db\" {}\n"}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome %+v", got)
	}
	for _, c := range f.proc.commands() {
		if preparing(c) {
			t.Fatal("a plain root was prepared")
		}
	}
}
