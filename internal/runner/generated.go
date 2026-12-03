package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// The generated-code gate (contracts/runner.md, step 6, before init). The
// bundle's source check sees a Terragrunt unit's configuration, but not the
// OpenTofu files Terragrunt writes from it: the files its generate and
// remote_state blocks generate, in the copy of the unit (or of its
// terraform.source) that Terragrunt prepares in its cache. Whatever their
// contents evaluated to is what OpenTofu reads, starting with init, which
// configures the backend and downloads modules.
//
// So before a unit's init, the runner has Terragrunt prepare the unit exactly
// as it does for init, with a stand-in for OpenTofu (writeGenerateShim) that
// runs nothing in the unit's own working directory and records where
// Terragrunt ran it. That directory is then checked with the source check's
// OpenTofu rules (sourcecheck.CheckDownloaded, the same rules as code
// downloaded at init), for every Terragrunt unit, with or without a
// terraform.source. Any finding denies the run with check source_policy
// before anything of the unit is initialised or planned. A plain OpenTofu
// root is not prepared: nothing generates files for it, and it runs in its
// own directory, whose every file passed step 2.
//
// When a unit reads its dependencies' outputs from state, Terragrunt
// initialises each dependency while it prepares the unit, in the dependency's
// own Terragrunt cache, and runs `output` there. The stand-in runs OpenTofu
// only in a dependency working directory the runner has checked: anywhere
// else it records the directory as pending and fails, the runner checks what
// Terragrunt generated there, and prepares the unit again with that directory
// allowed. A dependency's dependency is reached the same way, one round
// later. A dependency whose remote_state generates its backend is read in a
// temporary directory Terragrunt makes and removes each time: the stand-in
// copies the first one for the runner to check, and later starts OpenTofu in
// such a directory, for init and output only, when its one file has exactly
// the bytes that passed (writeGenerateShim). So OpenTofu starts in no
// directory whose generated files were not checked, as they are when it
// starts. The dependency's init then downloads its modules, and `output`,
// which reads state and evaluates no module code, runs before those are
// checked; they are checked before the unit's own init, and again after it
// (checkDownloads, checkDependencyDownloads).
//
// Terragrunt writes the generated files again on each later command (init,
// plan, show). A generate block whose contents differ between invocations
// (for example on get_terraform_command()) could differ from what was
// checked; the bundle's source check of generate blocks, which checks every
// arm of a condition it can't decide, and the check after init stand against
// that, and the residual risk is recorded in docs/security-model.md. Which
// state the backend names is checked after init, against the approved
// location, and held there for dependencies by the guard (backend.go).

// generateShimName is the stand-in for OpenTofu used while a unit is prepared.
const generateShimName = "tofu-generate"

// maxRecord caps the shim's record of working directories.
const maxRecord = 64 << 10

// shimTemps is what the shim does in a dependency's temporary output
// directory (writeGenerateShim): snapDir is where it copies one it may not run
// OpenTofu in, and allowed lists, for each dependency directory (physical
// path), the backend files the runner has checked (approvedTemp).
type shimTemps struct {
	snapDir string
	allowed []approvedTemp
	// capture, when set, is the directory where the shim keeps the result of
	// each `output` command it starts (runNextScript, sensitive.go).
	capture string
}

// approvedTemp is a dependency whose temporary output directories the shim may
// run OpenTofu in, and the runner's own copies (outside the tool user's reach)
// of the backend files it checked from them: the shim runs OpenTofu there only
// when the directory's one file has the bytes of one of these.
type approvedTemp struct {
	dep   string
	files []string
}

// tempDirName is the name Terragrunt gives a temporary output directory: the
// random part of os.MkdirTemp, decimal digits. Anything else under a cache is
// not one.
var tempDirName = regexp.MustCompile(`^[0-9]{1,20}$`)

// tempDirFile is the shell function the shim uses to find the one file in a
// dependency's temporary output directory: it sets f when the directory holds
// exactly one entry besides what OpenTofu's own init writes there (.terraform,
// .terraform.lock.hcl), and that entry is a regular .tf file, not a link.
// Terragrunt writes only the backend file there; init -get=false, which runs
// first, adds the rest before output.
const tempDirFile = `
temp_file() {
  n=0; f=
  for e in "$1"/* "$1"/.*; do
    case "${e##*/}" in
      .|..) continue ;;
      .terraform) if [ -d "$e" ] && [ ! -L "$e" ]; then continue; fi ;;
      .terraform.lock.hcl) if [ -f "$e" ] && [ ! -L "$e" ]; then continue; fi ;;
    esac
    if [ -e "$e" ] || [ -L "$e" ]; then n=$((n+1)); f=$e; fi
  done
  [ "$n" -eq 1 ] && [ -f "$f" ] && [ ! -L "$f" ] || return 1
  case "${f##*/}" in *.tf) return 0 ;; esac
  return 1
}`

// writeGenerateShim writes the stand-in for OpenTofu that Terragrunt runs while
// it prepares a unit. It answers version queries with next, the binary
// Terragrunt would have run. In the unit's own working directory (unitDir or
// under its Terragrunt cache) it appends the directory to record and exits 0
// without running anything. In a directory listed in allowed (a dependency
// working directory the runner has checked) it runs next. Anywhere else it
// appends the directory to pending and exits 1.
//
// Reading a dependency's outputs, Terragrunt may not use the dependency's
// working directory at all: when the dependency's remote_state generates its
// backend, it runs `init -get=false` and then `output -json` in a new
// temporary directory directly under the dependency's Terragrunt cache
// (<dep>/.terragrunt-cache/<random digits>), holding only the backend file it
// generated, and removes it afterwards, so a new one, with a new name, is made
// each time. Such a directory can't be checked where it is and then allowed,
// so the shim pins what it may run on instead:
//
//   - In a temporary output directory of a dependency listed in temps.allowed,
//     for init and output only, when the directory's one file (temp_file) has
//     the bytes of a backend file the runner checked from that dependency
//     (cmp), it runs next.
//   - Otherwise, in any directory directly under a Terragrunt cache by a name
//     of digits, it copies the directory to temps.snapDir/<name> before it
//     records it as pending, and the runner checks the copy
//     (allowDependencyDirs) and, if it passes, lists its file for the next
//     round.
//
// So OpenTofu starts in such a directory only on a file with exactly the
// bytes that passed the check, and Terragrunt, which writes the same backend
// file from the same configuration each time, reads the outputs in the next
// round.
func writeGenerateShim(shim, next, unitDir, record, pending string, allowed []string, temps shimTemps) error {
	paths := append([]string{shim, next, unitDir, record, pending}, allowed...)
	for _, a := range temps.allowed {
		if len(a.files) == 0 {
			return fmt.Errorf("dependency %q is allowed with no checked file", a.dep)
		}
		paths = append(append(paths, a.dep), a.files...)
	}
	if temps.snapDir != "" {
		paths = append(paths, temps.snapDir)
	}
	if temps.capture != "" {
		paths = append(paths, temps.capture)
	}
	for _, s := range paths {
		if !filepath.IsAbs(s) || strings.ContainsAny(s, "\n\r\x00") {
			return fmt.Errorf("path %q can't be used in the shim", s)
		}
	}
	unit := shellQuote(strings.TrimSuffix(unitDir, "/"))
	tempAllow := tempAllowScript(next, temps.allowed)
	snapshot := ""
	if temps.snapDir != "" {
		// Only a directory one level under some Terragrunt cache, by a name of
		// digits; anything else is checked where it is.
		snap := shellQuote(temps.snapDir)
		snapshot = `
case "$d" in
  */'` + tgCache + `'/*)
    rest=${d##*/'` + tgCache + `'/}
    case "$rest" in
      ''|*/*|*[!0-9]*) ;;
      *) [ -e ` + snap + `/"$rest" ] || cp -RP "$d" ` + snap + `/"$rest" 2>/dev/null ;;
    esac ;;
esac`
	}
	// Quoted pattern text is literal in a case pattern; only a trailing * is a
	// glob.
	allow := ""
	if len(allowed) > 0 {
		pats := make([]string, len(allowed))
		for i, a := range allowed {
			pats[i] = shellQuote(filepath.Clean(a))
		}
		allow = "\n  " + strings.Join(pats, "|") + `) run_next "$@" ;;`
	}
	script := `#!/bin/sh
# Written by the platform runner: Terragrunt runs this in place of OpenTofu
# while it prepares a unit, so that what it generates is checked before
# OpenTofu reads any of it. See generated.go.` + runNextScript(next, temps.capture) + `case "$1" in
  -version|--version|version) exec ` + shellQuote(next) + ` "$@" ;;
esac
d=$(pwd -P)
case "$d" in
  ` + unit + `|` + unit + `/'` + tgCache + `'/*)
    printf '%s\n' "$d" >> ` + shellQuote(record) + `
    exit 0 ;;` + allow + `
esac` + tempAllow + snapshot + `
printf '%s\n' "$d" >> ` + shellQuote(pending) + `
echo "OpenTofu is not started in $d until the runner has checked it." >&2
exit 1
`
	// The shim is rewritten between rounds; it is read-only once written.
	if err := os.Remove(shim); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(shim, []byte(script), 0o555) // #nosec G306 -- an executable the tool user runs
}

// tempAllowScript is the part of a shim that starts next in a temporary
// output directory of a dependency listed in temps, for init and output only,
// with no -backend-config argument (Terragrunt passes none there: the backend
// is the one generated file), and only when the directory's one file has the
// bytes of a checked file of that dependency. It needs $d set to the working
// directory; otherwise it falls through.
func tempAllowScript(next string, temps []approvedTemp) string {
	if len(temps) == 0 {
		return ""
	}
	script := tempDirFile
	for _, a := range temps {
		prefix := shellQuote(filepath.Clean(a.dep) + "/" + tgCache + "/")
		files := make([]string, len(a.files))
		for i, f := range a.files {
			files[i] = shellQuote(f)
		}
		script += `
case "$d" in
  ` + prefix + `*)
    rest=${d#` + prefix + `}
    case "$rest" in
      ''|*[!0-9]*) ;;
      *)
        case "$1" in
          init|output)
            plain=1
            for a do
              case "$a" in -backend-config*) plain= ;; esac
            done
            if [ -n "$plain" ] && temp_file "$d"; then
              for a in ` + strings.Join(files, " ") + `; do
                if cmp -s "$f" "$a"; then run_next "$@"; fi
              done
            fi ;;
        esac ;;
    esac ;;
esac`
	}
	return script
}

// runGuardName is the guard the unit's own commands run in place of OpenTofu
// when they read dependency outputs from state.
const runGuardName = "tofu-guard"

// writeRunGuard writes the guard Terragrunt runs in place of OpenTofu for the
// commands of a unit that reads its dependencies' outputs from state (init,
// plan, show, providers schema, and generate's plan), after the unit was
// prepared and checked (backend.go). Terragrunt reads those outputs again for
// every command, so what was checked must still hold each time:
//
//   - In the unit's own working directory (unitDir or under its Terragrunt
//     cache) it runs next: the unit's backend is checked after its init, and
//     OpenTofu refuses to use any other without a new init that would fail.
//   - In a dependency working directory listed in verified, it runs next only
//     while .terraform/terraform.tfstate has exactly the bytes of the
//     runner's verified copy, before the command and, for init, after it too.
//   - In a temporary output directory, as tempAllowScript allows.
//   - Anywhere else it starts nothing and fails.
func writeRunGuard(guard, next, unitDir string, verified map[string]string, temps []approvedTemp, capture string) error {
	paths := []string{guard, next, unitDir}
	if capture != "" {
		paths = append(paths, capture)
	}
	dirs := sortedKeys(verified)
	for _, d := range dirs {
		paths = append(paths, d, verified[d])
	}
	for _, a := range temps {
		if len(a.files) == 0 {
			return fmt.Errorf("dependency %q is allowed with no checked file", a.dep)
		}
		paths = append(append(paths, a.dep), a.files...)
	}
	for _, s := range paths {
		if !filepath.IsAbs(s) || strings.ContainsAny(s, "\n\r\x00") {
			return fmt.Errorf("path %q can't be used in the guard", s)
		}
	}
	n := shellQuote(next)
	unit := shellQuote(strings.TrimSuffix(unitDir, "/"))
	want := ""
	for _, d := range dirs {
		want += "\n  " + shellQuote(filepath.Clean(d)) + ") want=" + shellQuote(verified[d]) + " ;;"
	}
	script := `#!/bin/sh
# Written by the platform runner: Terragrunt runs this in place of OpenTofu for
# a unit that reads dependency outputs from state, so that OpenTofu reads them
# only from the backends the runner verified. See backend.go.` + runNextScript(next, capture) + `case "$1" in
  -version|--version|version) exec ` + n + ` "$@" ;;
esac
d=$(pwd -P)
case "$d" in
  ` + unit + `|` + unit + `/'` + tgCache + `'/*) exec ` + n + ` "$@" ;;
esac
want=
case "$d" in` + want + `
  *) ;;
esac
if [ -n "$want" ]; then
  if ! cmp -s .terraform/terraform.tfstate "$want"; then
    echo "OpenTofu is not started in $d: its backend is not the one the runner verified." >&2
    exit 1
  fi
  case "$1" in
    init)
      ` + n + ` "$@"
      rc=$?
      if ! cmp -s .terraform/terraform.tfstate "$want"; then
        echo "init in $d changed its backend from the one the runner verified." >&2
        exit 1
      fi
      exit $rc ;;
    -*) echo "OpenTofu is not started in $d with $1." >&2; exit 1 ;;
  esac
  run_next "$@"
fi` + tempAllowScript(next, temps) + `
echo "OpenTofu is not started in $d: the runner has not verified it." >&2
exit 1
`
	if err := os.Remove(guard); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(guard, []byte(script), 0o555) // #nosec G306 -- an executable the tool user runs
}

// envValue returns the value of name in an environment list.
func envValue(env []string, name string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v
		}
	}
	return ""
}

// withEnv returns env with name set to value.
func withEnv(env []string, name, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); k != name {
			out = append(out, kv)
		}
	}
	out = append(out, name+"="+value)
	sort.Strings(out)
	return out
}

// checkGenerated is the generated-code gate for one unit, before its init. It
// returns done when the unit must not go on: its preparation failed (the
// result says why) or the gate denied the run (result.denied).
func (p *pipeline) checkGenerated(ctx context.Context, u *unitRun) (unitResult, bool) {
	physRoot, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		return p.generatedUnlocatable(u, err)
	}
	physUnit, err := filepath.EvalSymlinks(u.dir)
	if err != nil {
		return p.generatedUnlocatable(u, err)
	}
	if !u.unit.Terragrunt {
		// A plain root runs in its own directory, as submitted: nothing is
		// generated for it, and every file OpenTofu reads there passed step 2.
		return unitResult{}, false
	}
	dirs, r, done := p.prepareUnit(ctx, u, physRoot, physUnit)
	if done {
		return r, true
	}
	findings, err := p.checkPrepared(physRoot, physUnit, u.unit.Dir, dirs)
	if err != nil {
		return p.generatedUnlocatable(u, err)
	}
	if len(findings) > 0 {
		// The same unit, prepared without credentials or dependency outputs,
		// passed its static check (static.go): what differs comes from them,
		// and a finding can quote it.
		return unitResult{exitCode: model.ExitError, denied: withheldFindings(fmt.Sprintf(
			"The source check denied the code Terragrunt prepared for unit %q with the workspace's credentials and its dependencies' outputs in reach; nothing of it was initialised or planned. "+
				"The same unit prepared without them passed, so look for generated code that changes when a credential (get_env) or a dependency's output is set.", u.unit.Dir))}, true
	}
	if s := p.checkDependencyDownloads(); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}, true
	}
	// The dependencies OpenTofu initialised to read outputs must be on their
	// approved locations, and stay there for the unit's own commands
	// (backend.go).
	if s := p.verifyDependencyDirs(physRoot); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}, true
	}
	// A variable that receives a sensitive output of a dependency must be
	// declared sensitive (sensitive.go).
	if s := p.checkSensitiveInputs(u, physRoot, dirs); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}, true
	}
	if u.realOutputs {
		guard := filepath.Join(p.cfg.WorkDir, "bin", fmt.Sprintf("%s-%04d", runGuardName, u.index))
		next := envValue(u.env, "TG_TF_PATH")
		if next == "" {
			next = p.cfg.Tools.Tofu
		}
		var temps []approvedTemp
		for _, d := range sortedKeys(p.allowedTemps) {
			temps = append(temps, approvedTemp{dep: d, files: p.allowedTemps[d]})
		}
		if err := writeRunGuard(guard, next, physUnit, p.verified, temps, captureDir(p.cfg.WorkDir, u.index)); err != nil {
			p.log.Error("writing the guard", "error", err)
			return unitResult{exitCode: model.ExitError, errText: "The runner could not prepare the unit."}, true
		}
		u.env = withEnv(u.env, "TG_TF_PATH", guard)
	}
	return unitResult{}, false
}

// checkPrepared checks the working directories Terragrunt prepared for the
// unit at the bundle-relative dir (physDir, physically), and returns the
// findings. An error means the code could not be located or checked.
func (p *pipeline) checkPrepared(physRoot, physDir, dir string, dirs []string) ([]string, error) {
	targets, bases, err := generatedTargets(physRoot, physDir, dir, dirs)
	if err != nil {
		return nil, err
	}
	var findings []string
	for i, t := range targets {
		mirror := dir
		if bases[i] == "." {
			mirror = "."
		}
		t.Skip = p.skipChecked(mirror)
		res, err := sourcecheck.CheckDownloaded(t, p.cfg.Catalog)
		if err != nil {
			return nil, fmt.Errorf("checking generated code: %w", err)
		}
		for _, f := range res.Findings {
			if f.Rule == rules.DownloadedModule {
				continue // a summary worded for downloads; the findings follow it
			}
			findings = append(findings, formatFinding(path.Join(bases[i], f.File), f))
		}
	}
	return findings, nil
}

// prepareUnit has Terragrunt prepare u as it does for init, with the stand-in
// for OpenTofu, and returns the working directories it recorded for u.
//
// A round in which Terragrunt tried to start OpenTofu in a directory the
// runner had not checked (a dependency whose outputs it reads) fails by
// design: each such directory must be a dependency target's working directory,
// is checked like the unit's, and the unit is prepared again with it allowed.
// Each round allows at least one more directory, so there are at most one
// more rounds than dependency targets.
func (p *pipeline) prepareUnit(ctx context.Context, u *unitRun, physRoot, physUnit string) ([]string, unitResult, bool) {
	genDir := filepath.Join(p.cfg.WorkDir, "gen")
	record := filepath.Join(genDir, fmt.Sprintf("unit-%04d.dirs", u.index))
	pending := filepath.Join(genDir, fmt.Sprintf("unit-%04d.pending", u.index))
	shim := filepath.Join(p.cfg.WorkDir, "bin", fmt.Sprintf("%s-%04d", generateShimName, u.index))
	next := envValue(u.env, "TG_TF_PATH")
	if next == "" {
		next = p.cfg.Tools.Tofu
	}
	unprepared := func(err error) ([]string, unitResult, bool) {
		r, done := p.generatedUnlocatable(u, err)
		return nil, r, done
	}
	snaps := filepath.Join(genDir, fmt.Sprintf("unit-%04d.snap", u.index))
	capture, err := p.prepareCaptureDir(u)
	if err != nil {
		return unprepared(err)
	}
	for round := 0; round <= len(p.targets); round++ {
		for _, f := range []string{record, pending} {
			if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return unprepared(err)
			}
		}
		// The shim (the tool user) copies temporary output directories here.
		if err := os.RemoveAll(snaps); err != nil {
			return unprepared(err)
		}
		if err := os.Mkdir(snaps, 0o755); err != nil { // #nosec G301 -- the tool user writes here; what it writes is checked
			return unprepared(err)
		}
		if p.deps.ChownTree != nil {
			if err := p.deps.ChownTree(snaps); err != nil {
				return unprepared(err)
			}
		}
		allowed := make([]string, 0, len(p.allowed))
		for d := range p.allowed {
			allowed = append(allowed, d)
		}
		sort.Strings(allowed)
		temps := shimTemps{snapDir: snaps, capture: capture}
		for _, d := range sortedKeys(p.allowedTemps) {
			temps.allowed = append(temps.allowed, approvedTemp{dep: d, files: p.allowedTemps[d]})
		}
		if err := writeGenerateShim(shim, next, physUnit, record, pending, allowed, temps); err != nil {
			p.log.Error("writing the generation shim", "error", err)
			return nil, unitResult{exitCode: model.ExitError, errText: "The runner could not prepare the unit."}, true
		}
		path, args := p.tool(u, initArgs()...)
		res, err := p.proc.Run(ctx, Cmd{Path: path, Args: args, Dir: u.dir, Env: withEnv(u.env, "TG_TF_PATH", shim), Untrusted: true})
		if ctx.Err() != nil {
			r, _ := toolFailure(ctx, "init", res, err)
			return nil, r, true
		}
		waiting, perr := readDirs(genDir, filepath.Base(pending), false)
		if perr != nil {
			return unprepared(perr)
		}
		if len(waiting) == 0 {
			if r, done := toolFailure(ctx, "init", res, err); done {
				return nil, r, true
			}
			dirs, err := readDirs(genDir, filepath.Base(record), true)
			if err != nil {
				return unprepared(err)
			}
			pinned := 0
			for _, files := range p.allowedTemps {
				pinned += len(files)
			}
			p.log.Info("unit prepared", "unit", u.unit.Dir, "rounds", round+1,
				"dependency_dirs_allowed", len(p.allowed), "dependency_output_files_pinned", pinned)
			return dirs, unitResult{}, false
		}
		if s := p.allowDependencyDirs(physRoot, waiting, snaps); s != nil {
			return nil, unitResult{exitCode: model.ExitError, denied: s}, true
		}
	}
	return unprepared(errors.New("terragrunt kept starting OpenTofu in directories the runner had not checked"))
}

// allowDependencyDirs checks the working directories Terragrunt prepared for
// dependencies whose outputs it reads (physical paths), before OpenTofu starts
// in them, and allows each that passes. Each must be the working directory of
// a recorded dependency target, in its directory or its Terragrunt cache.
func (p *pipeline) allowDependencyDirs(physRoot string, dirs []string, snaps string) *stop {
	byTarget := map[string][]string{}
	tempOf := map[string][]string{} // target -> names of its temporary output directories
	for _, d := range dirs {
		if p.allowed[d] {
			// Allowed directories run OpenTofu; one can only be listed if
			// the stand-in was changed under the runner.
			return denied(apierr.CheckSourcePolicy, "The code prepared for a dependency could not be checked, so the run is denied.")
		}
		target, ok := p.targetOf(physRoot, d)
		if !ok {
			p.log.Error("terragrunt prepared an unexpected working directory", "dir", d)
			return denied(apierr.CheckSourcePolicy, "Terragrunt prepared a working directory that is not a dependency of the unit, so the run is denied.")
		}
		physDep := filepath.Join(physRoot, filepath.FromSlash(target))
		if name, ok := tempOutputDir(physDep, d); ok {
			if t := p.targets[target]; t == nil || !t.inWS || !t.exists {
				// Outputs are read only from state in this workspace.
				p.log.Error("terragrunt read outputs of a dependency it should not", "dependency", target)
				return denied(apierr.CheckSourcePolicy, fmt.Sprintf("Terragrunt prepared to read the outputs of dependency %q, whose outputs this run does not read, so the run is denied.", target))
			}
			tempOf[target] = append(tempOf[target], name)
			continue
		}
		byTarget[target] = append(byTarget[target], d)
	}
	// A temporary output directory is gone by now (Terragrunt removes it), so
	// the copy the shim made of it is checked, as Terragrunt's own package,
	// from the runner's own copy of its one file, which the shim then compares
	// with the next such directory before it lets OpenTofu start there.
	for _, t := range sortedKeys(tempOf) {
		physDep := filepath.Join(physRoot, filepath.FromSlash(t))
		before := p.allowedTemps[physDep]
		for _, name := range tempOf[t] {
			checked := filepath.Join(p.cfg.WorkDir, "bin", "depout", strconv.Itoa(p.tempChecks))
			p.tempChecks++
			file, found, err := p.checkTempCopy(filepath.Join(snaps, name), checked, path.Join(t, tgCache, name), t)
			if err != nil {
				p.log.Error("checking the code prepared for a dependency's outputs", "error", err)
				return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code prepared for dependency %q could not be checked, so the run is denied.", t))
			}
			if len(found) > 0 {
				return withheldFindings(fmt.Sprintf("The source check denied the code Terragrunt prepared, with the workspace's credentials in reach, to read the outputs of %s; OpenTofu was not started there and nothing was planned.",
					quoteList([]string{t})))
			}
			// The rules check the backend's arguments; which state it names
			// must be the dependency's approved location (backend.go).
			if s := p.checkTempBackend(file, t); s != nil {
				return s
			}
			earlier, err := sameFile(file, before)
			if err != nil {
				p.log.Error("comparing the code prepared for a dependency's outputs", "error", err)
				return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code prepared for dependency %q could not be checked, so the run is denied.", t))
			}
			if earlier {
				// The shim had these bytes from an earlier round and still
				// refused: OpenTofu was started there for something other
				// than reading outputs.
				p.log.Error("terragrunt started OpenTofu for another command in a dependency output directory", "dependency", t)
				return denied(apierr.CheckSourcePolicy, fmt.Sprintf("Terragrunt started OpenTofu for something other than reading the outputs of dependency %q, so the run is denied.", t))
			}
			if now, err := sameFile(file, p.allowedTemps[physDep][len(before):]); err != nil {
				return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code prepared for dependency %q could not be checked, so the run is denied.", t))
			} else if now {
				continue // the same bytes twice in this round
			}
			if p.allowedTemps == nil {
				p.allowedTemps = map[string][]string{}
			}
			p.allowedTemps[physDep] = append(p.allowedTemps[physDep], file)
		}
	}
	names := make([]string, 0, len(byTarget))
	for t := range byTarget {
		names = append(names, t)
	}
	sort.Strings(names)
	var findings, who []string
	for _, t := range names {
		physDep := filepath.Join(physRoot, filepath.FromSlash(t))
		found, err := p.checkPrepared(physRoot, physDep, t, byTarget[t])
		if err != nil {
			p.log.Error("checking the code prepared for a dependency", "error", err)
			return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code prepared for dependency %q could not be checked, so the run is denied.", t))
		}
		if len(found) > 0 {
			findings = append(findings, found...)
			who = append(who, t)
		}
	}
	if len(findings) > 0 {
		return withheldFindings(fmt.Sprintf("The source check denied the code Terragrunt prepared, with the workspace's credentials in reach, to read the outputs of %s; OpenTofu was not started there and nothing was planned.",
			quoteList(who)))
	}
	if p.allowed == nil {
		p.allowed = map[string]bool{}
	}
	for _, d := range dirs {
		p.allowed[d] = true
	}
	return nil
}

// tempOutputDir reports whether d (physical) is a temporary output directory
// of the dependency at physDep: directly under its Terragrunt cache, by a
// name Terragrunt gives one, and returns that name.
func tempOutputDir(physDep, d string) (string, bool) {
	rel, err := filepath.Rel(physDep, filepath.Clean(d))
	if err != nil {
		return "", false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 2 || parts[0] != tgCache || !tempDirName.MatchString(parts[1]) {
		return "", false
	}
	return parts[1], true
}

// maxTempFile caps the backend file of a temporary output directory.
const maxTempFile = 1 << 20

// checkTempCopy checks the shim's copy (copyDir) of a dependency's temporary
// output directory, base by its bundle-relative name. The copy must hold what
// the shim lets OpenTofu run on (tempDirFile): one regular .tf file, beside
// at most OpenTofu's own .terraform and .terraform.lock.hcl. The runner
// copies that file into checkDir, a new directory the tool user can't write,
// checks it there with the OpenTofu rules as a package of its own (all
// OpenTofu can reach there), and returns the path of its copy, which the shim
// compares with the next such directory, and the findings under base. A
// missing or different copy is an error: it was not checked.
func (p *pipeline) checkTempCopy(copyDir, checkDir, base, dep string) (string, []string, error) {
	name, data, err := readTempCopy(copyDir)
	if err != nil {
		return "", nil, fmt.Errorf("the copy of %s: %w", base, err)
	}
	if err := os.MkdirAll(checkDir, 0o755); err != nil { // #nosec G301 -- the tool user's shim reads it
		return "", nil, err
	}
	file := filepath.Join(checkDir, name)
	if err := os.WriteFile(file, data, 0o444); err != nil { // #nosec G306 -- the tool user's shim reads it
		return "", nil, err
	}
	t := sourcecheck.Downloaded{Root: checkDir, WorkDir: ".", RootDownloaded: true, Skip: p.skipChecked(dep)}
	res, err := sourcecheck.CheckDownloaded(t, p.cfg.Catalog)
	if err != nil {
		return "", nil, fmt.Errorf("checking generated code: %w", err)
	}
	var findings []string
	for _, f := range res.Findings {
		if f.Rule == rules.DownloadedModule {
			continue
		}
		findings = append(findings, formatFinding(path.Join(base, f.File), f))
	}
	return file, findings, nil
}

// readTempCopy reads the one .tf file of the shim's copy of a temporary
// output directory, through an os.Root (the tool user wrote the copy), and
// refuses a copy that holds anything else but OpenTofu's own init files.
func readTempCopy(dir string) (string, []byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return "", nil, err
	}
	entries, err := d.ReadDir(-1)
	_ = d.Close()
	if err != nil {
		return "", nil, err
	}
	name := ""
	for _, e := range entries {
		switch {
		case e.Name() == ".terraform" && e.Type().IsDir(),
			e.Name() == ".terraform.lock.hcl" && e.Type().IsRegular():
		case name == "" && e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".tf"):
			name = e.Name()
		default:
			return "", nil, fmt.Errorf("it holds %q besides one backend file", e.Name())
		}
	}
	if name == "" {
		return "", nil, errors.New("it holds no backend file")
	}
	info, err := root.Lstat(name)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxTempFile {
		return "", nil, fmt.Errorf("%s is not a regular file of a sensible size", name)
	}
	data, err := root.ReadFile(name)
	return name, data, err
}

// sameFile reports whether the file at f has the bytes of one of files.
func sameFile(f string, files []string) (bool, error) {
	data, err := os.ReadFile(f) // #nosec G304 -- the runner's own copy
	if err != nil {
		return false, err
	}
	for _, o := range files {
		other, err := os.ReadFile(o) // #nosec G304 -- the runner's own copy
		if err != nil {
			return false, err
		}
		if bytes.Equal(data, other) {
			return true, nil
		}
	}
	return false, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// targetOf returns the recorded dependency target whose directory holds the
// physical working directory d: the target's directory itself or a directory
// under its Terragrunt cache.
func (p *pipeline) targetOf(physRoot, d string) (string, bool) {
	rel, err := filepath.Rel(physRoot, filepath.Clean(d))
	if err != nil || !filepath.IsAbs(d) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	for t := range p.targets {
		if rel == t || strings.HasPrefix(rel, t+"/"+tgCache+"/") {
			return t, true
		}
	}
	return "", false
}

func (p *pipeline) generatedUnlocatable(u *unitRun, err error) (unitResult, bool) {
	p.log.Error("finding the code prepared for a unit", "error", err)
	return unitResult{exitCode: model.ExitError, denied: denied(apierr.CheckSourcePolicy,
		fmt.Sprintf("The code prepared for unit %q could not be found to be checked, so the run is denied.", u.unit.Dir))}, true
}

// skipChecked leaves out of a check what step 2 already checked as it is: a
// file whose bytes are those of the bundle file at the same place, where
// mirror is the bundle-relative directory the check's root is a copy of (the
// bundle root itself for a unit prepared in place, the unit's directory for
// Terragrunt's copy of it in its cache). What remains is what Terragrunt
// generated or changed, and anything downloaded: a terraform.source's copy
// does not sit at the unit's paths, and is checked in full. The runner's own
// override is left out too.
func (p *pipeline) skipChecked(mirror string) func(string, []byte) bool {
	return func(rel string, data []byte) bool {
		if p.ownOverride(rel, data) {
			return true
		}
		sum, ok := p.checked[path.Join(mirror, rel)]
		return ok && sum == sha256.Sum256(data)
	}
}

// hashTree returns the SHA-256 of every regular file under dir, by
// slash-separated relative path. It reads through an os.Root and follows no
// link.
func hashTree(dir string) (map[string][sha256.Size]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	out := map[string][sha256.Size]byte{}
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		out[rel] = sha256.Sum256(data)
		return nil
	})
	return out, err
}

// readDirs reads a list of working directories the shim wrote. The tool user
// writes it, so it is read through an os.Root, must be a regular file, and is
// size-limited; what it says is then checked (generatedTargets, targetOf).
// When required, a missing or empty list is an error; otherwise it is none.
func readDirs(dir, name string, required bool) ([]string, error) {
	none := func() ([]string, error) {
		if required {
			return nil, errors.New("terragrunt prepared no working directory for the unit")
		}
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return none()
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRecord {
		return nil, errors.New("the record of working directories is not a regular file of a sensible size")
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		return none()
	}
	return out, nil
}

// generatedTargets turns working directories (physical paths) into what
// CheckDownloaded checks, and the bundle-relative directory each one's
// findings are reported under. A working directory must be the unit's own
// directory (Terragrunt ran in place) or under its Terragrunt cache, as
// <unit>/.terragrunt-cache/<hash>/<hash>[/<subdir>]: anything else is refused.
//
// In place, the root is the whole bundle, so the unit's local module calls
// and file reads resolve as the bundle check resolved them. In the cache, the
// root is the package Terragrunt prepared there, which is all the unit can
// reach.
func generatedTargets(physRoot, physUnit, unitDir string, dirs []string) ([]sourcecheck.Downloaded, []string, error) {
	var targets []sourcecheck.Downloaded
	var bases []string
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			return nil, nil, fmt.Errorf("working directory %q is not absolute", d)
		}
		rel, err := filepath.Rel(physUnit, filepath.Clean(d))
		if err != nil {
			return nil, nil, err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case rel == ".":
			if filepath.Join(physRoot, filepath.FromSlash(unitDir)) != physUnit {
				return nil, nil, fmt.Errorf("the unit's directory %q is not where the bundle puts it", physUnit)
			}
			targets = append(targets, sourcecheck.Downloaded{Root: physRoot, WorkDir: unitDir, RootDownloaded: true})
			bases = append(bases, ".")
		case strings.HasPrefix(rel, tgCache+"/"):
			parts := strings.Split(rel, "/")
			if len(parts) < 3 || parts[1] == ".." || parts[2] == ".." {
				return nil, nil, fmt.Errorf("unexpected Terragrunt working directory %q", rel)
			}
			pkg := path.Join(parts[0], parts[1], parts[2])
			work := "."
			if len(parts) > 3 {
				work = path.Join(parts[3:]...)
			}
			targets = append(targets, sourcecheck.Downloaded{
				Root: filepath.Join(physUnit, filepath.FromSlash(pkg)), WorkDir: work, RootDownloaded: true,
			})
			bases = append(bases, path.Join(unitDir, pkg))
		default:
			return nil, nil, fmt.Errorf("working directory %q is outside the unit's directory and its Terragrunt cache", rel)
		}
	}
	return targets, bases, nil
}

// checkDependencyDownloads checks what was downloaded while Terragrunt read
// dependency outputs: the modules of every dependency target in the bundle
// that has been initialised, in its own directory or its Terragrunt cache.
// A target nobody initialised has nothing to check.
func (p *pipeline) checkDependencyDownloads() *stop {
	dirs := make([]string, 0, len(p.targets))
	for d := range p.targets {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	var findings []string
	var who []string
	for _, d := range dirs {
		abs := filepath.Join(p.root, filepath.FromSlash(d))
		targets, err := initialisedTargets(abs)
		if err != nil {
			p.log.Error("finding the code downloaded for a dependency", "error", err)
			return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code downloaded for dependency %q could not be found to be checked, so the run is denied.", d))
		}
		before := len(findings)
		for _, t := range targets {
			// A dependency's own files, as submitted, passed step 2.
			t.Skip = p.skipChecked(d)
			res, err := sourcecheck.CheckDownloaded(t, p.cfg.Catalog)
			if err != nil {
				p.log.Error("checking code downloaded for a dependency", "error", err)
				return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code downloaded for dependency %q could not be checked, so the run is denied.", d))
			}
			rel, err := filepath.Rel(abs, t.Root)
			if err != nil {
				return denied(apierr.CheckSourcePolicy, "The code downloaded for a dependency could not be located.")
			}
			base := path.Join(d, filepath.ToSlash(rel))
			for _, f := range res.Findings {
				findings = append(findings, formatFinding(path.Join(base, f.File), f))
			}
		}
		if len(findings) > before {
			who = append(who, d)
		}
	}
	if len(findings) == 0 {
		return nil
	}
	return findingsDenial(fmt.Sprintf("The source check denied code downloaded while Terragrunt read the outputs of %s (%d finding(s)); nothing was planned:",
		quoteList(who), len(findings)), findings)
}

// initialisedTargets returns the working directories under a dependency's
// directory that OpenTofu has initialised (they hold .terraform), for
// CheckDownloaded: the directory itself, and each one in its Terragrunt
// cache, as a downloaded root.
func initialisedTargets(dir string) ([]sourcecheck.Downloaded, error) {
	var out []sourcecheck.Downloaded
	if info, err := os.Lstat(filepath.Join(dir, ".terraform")); err == nil && info.IsDir() {
		out = append(out, sourcecheck.Downloaded{Root: dir, WorkDir: "."})
	}
	cache := filepath.Join(dir, tgCache)
	info, err := os.Lstat(cache)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return out, nil
	case err != nil:
		return nil, err
	case !info.IsDir():
		return nil, fmt.Errorf("%s is not a directory", tgCache)
	}
	found, err := cacheWorkDirs(cache)
	if err != nil {
		return nil, err
	}
	return append(out, found...), nil
}

func quoteList(ds []string) string {
	q := make([]string, len(ds))
	for i, d := range ds {
		q[i] = fmt.Sprintf("%q", d)
	}
	return "dependency " + strings.Join(q, ", ")
}

// formatFinding is one finding line of a denial: location, rule, message.
func formatFinding(loc string, f apierr.Finding) string {
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", loc, f.Line)
	}
	return fmt.Sprintf("%s: %s: %s", loc, f.Rule, f.Message)
}

// withheldFindings denies the run with source_policy for findings in code
// Terragrunt prepared with credentials or dependency outputs in reach. The
// findings, and their number, are not shown: generated code can hold a value
// read from either, and a finding can quote it, or be there because of it
// (failure.go).
func withheldFindings(msg string) *stop {
	return denied(apierr.CheckSourcePolicy, msg+" The findings are withheld because they can quote secret values; a platform admin can run the same check with the workspace's access.")
}

// findingsDenial denies the run with source_policy, listing findings under
// header, redacted and cut to size.
func findingsDenial(header string, findings []string) *stop {
	const maxListed = 20
	var b strings.Builder
	b.WriteString(header)
	for i, f := range findings {
		if i == maxListed {
			fmt.Fprintf(&b, "\n... and %d more", len(findings)-maxListed)
			break
		}
		b.WriteString("\n" + f)
	}
	return denied(apierr.CheckSourcePolicy, redact.Truncate(b.String(), maxErrorText))
}
