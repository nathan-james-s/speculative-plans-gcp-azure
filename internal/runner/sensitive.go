package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/summary"
)

// A dependency's sensitive outputs (constitution Principle II; rule
// tg.sensitive_input).
//
// Terragrunt passes a dependency's outputs to the unit as plain input
// variables: an output the dependency's state marks sensitive arrives
// unmarked, and only the receiving variable's declaration decides whether
// OpenTofu masks it. Declared sensitive, OpenTofu masks the value and
// everything computed from it in plan data (so the plan text and summary,
// which never render a masked value, can't show it, transformed or not),
// refuses it in an output not itself declared sensitive, and keeps it out of
// its own error messages. Declared without, it is an ordinary string.
//
// Which outputs are sensitive is recorded only in the dependency's state, so
// the runner learns it from what Terragrunt reads: every OpenTofu start
// Terragrunt makes goes through the runner's stand-in (writeGenerateShim,
// writeRunGuard), which keeps a copy of the result of each `output` command
// in the unit's capture directory, where the runner reads it once the tool has
// exited (readCaptures). The source check worked out which variable each
// `inputs` entry may set from which dependency outputs
// (rules.DependencyInputs). With both, before the unit is initialised or
// planned, the runner denies the run unless every variable that receives a
// sensitive output is declared sensitive in the root module Terragrunt
// prepared (checkSensitiveInputs), and after the plan it checks the same
// against the declarations OpenTofu itself reports in the plan data
// (checkPlannedVariables), with every output read by then. A dependency
// whose outputs Terragrunt read where the runner could not see them denies
// the run: the runner does not guess.
//
// Two more layers stand behind that. Every value of a sensitive output joins
// the scrub set as soon as the runner sees it, so an exact copy, or a common
// encoding of one, is scrubbed wherever it appears. And Terragrunt's own error
// text, for a unit that read a sensitive output, is withheld: when Terragrunt
// fails to evaluate an expression it quotes the value of every reference in
// it ("dependency.db.outputs.password as ..."), and its function errors quote
// transformed values, which no scrubber recognises. OpenTofu's own
// diagnostics, which know what is sensitive, are kept.

// captureDirName is the per-unit directory where the stand-ins keep the
// result of each `output` command.
func captureDir(workDir string, index int) string {
	return filepath.Join(workDir, "gen", fmt.Sprintf("unit-%04d.outputs", index))
}

// maxCapture caps one captured `output -json` result.
const maxCapture = 16 << 20

// captureName is the record the stand-in writes for one `output` command:
// out.<random> holds the working directory, out.<random>.json the command's
// standard output, and out.<random>.rc its exit code.
var captureName = regexp.MustCompile(`^out\.[A-Za-z0-9]{6,32}$`)

// runNextScript is the shell function the stand-ins start OpenTofu with. For
// `output` it keeps a copy of what OpenTofu printed in capture, beside the
// working directory ($d) and the exit code, before Terragrunt sees any of it;
// anything else it simply starts. With no capture directory it only starts.
func runNextScript(next, capture string) string {
	n := shellQuote(next)
	if capture == "" {
		return "\nrun_next() { exec " + n + " \"$@\"; }\n"
	}
	c := shellQuote(capture)
	return `
run_next() {
  if [ "$1" = output ]; then
    o=$(mktemp ` + c + `/out.XXXXXXXX) || exit 1
    printf '%s\n' "$d" > "$o" || exit 1
    ` + n + ` "$@" > "$o.json"
    rc=$?
    printf '%s\n' "$rc" > "$o.rc" || exit 1
    cat "$o.json"
    exit $rc
  fi
  exec ` + n + ` "$@"
}
`
}

// prepareCaptureDir makes the unit's capture directory, which the tool user
// writes.
func (p *pipeline) prepareCaptureDir(u *unitRun) (string, error) {
	dir := captureDir(p.cfg.WorkDir, u.index)
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- the tool user writes here; the runner reads it as data
		return "", err
	}
	if p.deps.ChownTree != nil {
		if err := p.deps.ChownTree(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// readCaptures reads the outputs Terragrunt read for u that the runner has not
// read yet: which outputs of each dependency are sensitive, and the value of
// each sensitive one, which joins the scrub set. A capture the runner can't
// place or read denies the run.
func (p *pipeline) readCaptures(u *unitRun, physRoot string) *stop {
	dir := captureDir(p.cfg.WorkDir, u.index)
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		p.log.Error("opening the dependency output captures", "error", err)
		return capturesDenial(u)
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		p.log.Error("reading the dependency output captures", "error", err)
		return capturesDenial(u)
	}
	if u.seenCaptures == nil {
		u.seenCaptures = map[string]bool{}
	}
	for _, e := range entries {
		name := e.Name()
		if !captureName.MatchString(name) || u.seenCaptures[name] {
			continue
		}
		rc, ok := readSmall(root, name+".rc", 64)
		if !ok {
			// The stand-in writes the exit code before it passes the result
			// on, so Terragrunt received nothing from this command.
			continue
		}
		u.seenCaptures[name] = true
		where, ok := readSmall(root, name, 4096)
		if !ok {
			return capturesDenial(u)
		}
		target, ok := p.targetOf(physRoot, strings.TrimSpace(string(where)))
		if !ok {
			p.log.Error("terragrunt read outputs outside a dependency", "dir", strings.TrimSpace(string(where)))
			return capturesDenial(u)
		}
		data, ok := readSmall(root, name+".json", maxCapture)
		if !ok {
			return capturesDenial(u)
		}
		outs, err := parseOutputs(data)
		if err != nil {
			if strings.TrimSpace(string(rc)) != "0" {
				continue // the command failed and printed no outputs
			}
			p.log.Error("reading a dependency's outputs", "dependency", target, "error", err)
			return capturesDenial(u)
		}
		if u.outputs == nil {
			u.outputs = map[string]map[string]bool{}
		}
		if u.outputs[target] == nil {
			u.outputs[target] = map[string]bool{}
		}
		for n, o := range outs {
			u.outputs[target][n] = u.outputs[target][n] || o.Sensitive
			if o.Sensitive {
				u.readsSensitive = true
				p.scrubOutput(o.Value)
			}
		}
	}
	return nil
}

func capturesDenial(u *unitRun) *stop {
	return denied(apierr.CheckSourcePolicy, fmt.Sprintf(
		"The outputs Terragrunt read for unit %q could not be checked, so the runner can't tell whether they are sensitive, and the run is denied.", u.unit.Dir))
}

// readSmall reads a regular file of at most limit bytes.
func readSmall(root *os.Root, name string, limit int64) ([]byte, bool) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, false
	}
	data, err := root.ReadFile(name)
	if err != nil || int64(len(data)) > limit {
		return nil, false
	}
	return data, true
}

// output is one output in `tofu output -json`.
type output struct {
	Sensitive bool            `json:"sensitive"`
	Value     json.RawMessage `json:"value"`
}

func parseOutputs(data []byte) (map[string]output, error) {
	var outs map[string]output
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&outs); err != nil {
		return nil, err
	}
	if outs == nil {
		return nil, errors.New("no outputs object")
	}
	return outs, nil
}

// scrubOutput adds every string and number in a sensitive output's value to
// the scrub set, like a value under a mask in plan data.
func (p *pipeline) scrubOutput(raw json.RawMessage) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			p.scrub.AddMasked(x)
		case json.Number:
			p.scrub.AddMasked(string(x))
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for k, e := range x {
				p.scrub.AddMasked(k)
				walk(e)
			}
		}
	}
	walk(v)
}

// sensitiveNeed is one variable that must be declared sensitive, and why.
type sensitiveNeed struct {
	variable string
	file     string
	line     int
	why      string
}

// sensitiveNeeds works out, from the outputs read so far, which variables of
// u's root module receive a sensitive output, and the inputs whose
// dependency's outputs were read where the runner could not see them.
func (p *pipeline) sensitiveNeeds(u *unitRun) (needs []sensitiveNeed, unseen []sensitiveNeed) {
	byName := map[string]depBlock{}
	for _, b := range u.depends {
		byName[b.name] = b
	}
	sensitiveIn := func(target string) []string {
		var out []string
		for n, s := range u.outputs[target] {
			if s {
				out = append(out, n)
			}
		}
		sort.Strings(out)
		return out
	}
	// read reports the outputs read for the dependency named name, and
	// whether its outputs could have reached the unit unseen.
	read := func(name string) (target string, outs map[string]bool, missing bool) {
		b, ok := byName[name]
		if !ok || b.mocks.SkipOutputs {
			return "", nil, false
		}
		outs, ok = u.outputs[b.target]
		return b.target, outs, !ok && u.realOutputs
	}
	for _, e := range p.depInputs[u.unit.Dir] {
		if e.All != "" {
			target, _, missing := read(e.All)
			if missing {
				unseen = append(unseen, sensitiveNeed{file: e.File, line: e.Line, why: fmt.Sprintf("dependency %q (%s)", e.All, target)})
				continue
			}
			for _, n := range sensitiveIn(target) {
				needs = append(needs, sensitiveNeed{variable: n, file: e.File, line: e.Line,
					why: fmt.Sprintf("output %q of dependency %q (%s), passed under its own name", n, e.All, target)})
			}
			continue
		}
		why := ""
		for _, r := range e.Refs {
			target, outs, missing := read(r.Dependency)
			if missing {
				unseen = append(unseen, sensitiveNeed{variable: e.Variable, file: e.File, line: e.Line, why: fmt.Sprintf("dependency %q (%s)", r.Dependency, target)})
				continue
			}
			switch {
			case r.Output != "" && outs[r.Output]:
				why = fmt.Sprintf("output %q of dependency %q (%s)", r.Output, r.Dependency, target)
			case r.Output == "" && len(sensitiveIn(target)) > 0:
				why = fmt.Sprintf("any output of dependency %q (%s), which include the sensitive %s", r.Dependency, target, quotedNames(sensitiveIn(target)))
			}
			if why != "" {
				break
			}
		}
		if why == "" && e.AnyDependency {
			targets := make([]string, 0, len(u.outputs))
			for t := range u.outputs {
				targets = append(targets, t)
			}
			sort.Strings(targets)
			for _, t := range targets {
				if s := sensitiveIn(t); len(s) > 0 {
					why = fmt.Sprintf("outputs of a dependency it reads indirectly, which include the sensitive %s of %s", quotedNames(s), t)
					break
				}
			}
		}
		if why != "" {
			needs = append(needs, sensitiveNeed{variable: e.Variable, file: e.File, line: e.Line, why: why})
		}
	}
	return needs, unseen
}

// quotedNames lists names, quoted.
func quotedNames(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}

// sensitiveDenial lists the variables that must be declared sensitive and
// are not (declared reports each declared variable's sensitivity), and the
// dependencies the runner could not see read. It returns nil when there is
// none.
func sensitiveDenial(u *unitRun, needs, unseen []sensitiveNeed, declared map[string]bool, where string) *stop {
	var findings []string
	seen := map[string]bool{}
	for _, n := range needs {
		sensitive, ok := declared[n.variable]
		if !ok || sensitive {
			continue
		}
		key := n.variable + "\x00" + n.why
		if seen[key] {
			continue
		}
		seen[key] = true
		findings = append(findings, formatFinding(n.file, apierr.Finding{Line: n.line, Rule: rules.TGSensitiveInput, Message: fmt.Sprintf(
			"variable %q receives %s, which the dependency's state marks sensitive, but %s declares it without sensitive = true, so OpenTofu would show its value; "+
				"declare it with sensitive = true (and mark sensitive any output that uses it), or pass an output that is not sensitive",
			n.variable, n.why, where)}))
	}
	for _, n := range unseen {
		if n.variable != "" {
			// The value is masked, or never set, whatever it is.
			if sensitive, ok := declared[n.variable]; !ok || sensitive {
				continue
			}
		}
		msg := fmt.Sprintf("Terragrunt read the outputs of %s where the runner could not see them, so it can't tell whether they are sensitive", n.why)
		if seen[msg] {
			continue
		}
		seen[msg] = true
		findings = append(findings, formatFinding(n.file, apierr.Finding{Line: n.line, Rule: rules.TGSensitiveInput, Message: msg}))
	}
	if len(findings) == 0 {
		return nil
	}
	sort.Strings(findings)
	return findingsDenial(fmt.Sprintf("A variable of unit %q that receives a sensitive output of a dependency is not declared sensitive (%d finding(s)); nothing of the unit's plan is returned:",
		u.unit.Dir, len(findings)), findings)
}

// checkSensitiveInputs is the rule before the unit's init: the variables that
// receive sensitive outputs, as Terragrunt read them while it prepared the
// unit, must be declared sensitive in the root module it prepared (dirs).
func (p *pipeline) checkSensitiveInputs(u *unitRun, physRoot string, dirs []string) *stop {
	if s := p.readCaptures(u, physRoot); s != nil {
		return s
	}
	needs, unseen := p.sensitiveNeeds(u)
	if len(needs) == 0 && len(unseen) == 0 {
		return nil
	}
	declared, err := declaredIn(dirs)
	if err != nil {
		p.log.Error("reading the unit's variable declarations", "error", err)
		return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The variable declarations of unit %q could not be read, so the run is denied.", u.unit.Dir))
	}
	return sensitiveDenial(u, needs, unseen, declared, "the unit's OpenTofu code")
}

// checkPlannedVariables is the same rule after the plan, against the
// declarations OpenTofu reports in the plan data, with every output
// Terragrunt read by then.
func (p *pipeline) checkPlannedVariables(u *unitRun, physRoot string, planJSON []byte) *stop {
	if s := p.readCaptures(u, physRoot); s != nil {
		return s
	}
	needs, unseen := p.sensitiveNeeds(u)
	if len(needs) == 0 && len(unseen) == 0 {
		return nil
	}
	plan, err := summary.ParsePlan(planJSON)
	if err != nil || plan.Configuration == nil {
		return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The variable declarations of unit %q could not be read from its plan, so the run is denied.", u.unit.Dir))
	}
	declared := map[string]bool{}
	for name, v := range plan.Configuration.RootModule.Variables {
		declared[name] = v.Sensitive
	}
	return sensitiveDenial(u, needs, unseen, declared, "the plan")
}

// declaredIn returns the variables declared in the OpenTofu files of the
// working directories Terragrunt prepared for a unit. A variable counts as
// sensitive only if every directory that declares it declares it sensitive.
func declaredIn(dirs []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, d := range dirs {
		files, err := readModuleFiles(d)
		if err != nil {
			return nil, err
		}
		for name, s := range rules.DeclaredVariables(files) {
			if prev, ok := out[name]; ok {
				s = s && prev
			}
			out[name] = s
		}
	}
	return out, nil
}

// readModuleFiles reads the OpenTofu files directly in dir, through an
// os.Root, so links can't point it elsewhere.
func readModuleFiles(dir string) (map[string][]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !rules.KindOf(name).IsTofu() {
			continue
		}
		data, ok := readSmall(root, name, maxCapture)
		if !ok {
			return nil, fmt.Errorf("%s could not be read", name)
		}
		files[name] = data
	}
	return files, nil
}

// withheldToolText replaces Terragrunt's error text for a unit that read a
// sensitive dependency output.
func withheldToolText(unit string) string {
	return fmt.Sprintf("Unit %q reads sensitive outputs of its dependencies, and the error text of the tools quotes the values an expression used, "+
		"which redaction can't recognise once transformed, so it is withheld. Run the unit with Terragrunt yourself to see it.", unit)
}

// afterUnit finishes a unit's result: it reads the outputs Terragrunt read
// for the unit's last commands, and withholds tool error text for a unit that
// read a sensitive one.
func (p *pipeline) afterUnit(u *unitRun, r unitResult) unitResult {
	if !u.unit.Terragrunt || r.denied != nil {
		return r
	}
	physRoot, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		return unitResult{exitCode: model.ExitError, denied: capturesDenial(u)}
	}
	if s := p.readCaptures(u, physRoot); s != nil {
		return unitResult{exitCode: model.ExitError, denied: s}
	}
	if r.exitCode == model.ExitError && r.toolText && u.readsSensitive {
		r.errText = withheldToolText(u.unit.Dir)
		r.toolText = false
	}
	if r.planJSON != nil {
		if s := p.checkPlannedVariables(u, physRoot, r.planJSON); s != nil {
			return unitResult{exitCode: model.ExitError, denied: s}
		}
	}
	return r
}
