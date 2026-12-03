package runner

import (
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

const depSecret = "Captured-Dep-Secret-6Rk1" // #nosec G101 -- a fake secret for the test

// depOutputJSON is what `tofu output -json` prints for the dependency.
const depOutputJSON = `{"pw":{"sensitive":true,"type":"string","value":"` + depSecret + `"},` +
	`"creds":{"sensitive":true,"type":["object",{"key":"string"}],"value":{"key":"Nested-Captured-Key-2Vb7"}},` +
	`"pin":{"sensitive":true,"type":"number","value":90210334},` +
	`"id":{"sensitive":false,"type":"string","value":"subnet-not-secret-1"}}`

// The stand-ins keep a copy of every `output` result, with the directory
// and exit code, and pass the result and the exit code on unchanged; they
// start any other command as before, and keep nothing of it.
func TestStandInsCaptureOutputs(t *testing.T) {
	testtools.Require(t, "sh")
	testtools.Require(t, "mktemp")
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	unit := filepath.Join(base, "bundle", "live", "app")
	dep := filepath.Join(base, "bundle", "live", "db", tgCache, "h1", "h2")
	for _, d := range []string{unit, dep} {
		must(t, os.MkdirAll(d, 0o750))
	}
	next := filepath.Join(base, "tofu")
	must(t, os.WriteFile(next, []byte("#!/bin/sh\nif [ \"$1\" = output ]; then printf '%s' '"+depOutputJSON+"'; exit 0; fi\necho ran \"$@\"\n"), 0o755)) // #nosec G306 -- a test executable
	capture := filepath.Join(base, "capture")
	must(t, os.MkdirAll(capture, 0o750))
	verified := filepath.Join(base, "verified.tfstate")
	must(t, os.MkdirAll(filepath.Join(dep, ".terraform"), 0o750))
	must(t, os.WriteFile(filepath.Join(dep, ".terraform", "terraform.tfstate"), []byte("backend"), 0o600))
	must(t, os.WriteFile(verified, []byte("backend"), 0o600))

	gen := filepath.Join(base, "gen-shim")
	must(t, writeGenerateShim(gen, next, unit, filepath.Join(base, "record"), filepath.Join(base, "pending"), []string{dep}, shimTemps{capture: capture}))
	guard := filepath.Join(base, "guard")
	must(t, writeRunGuard(guard, next, unit, map[string]string{dep: verified}, nil, capture))
	for _, shim := range []string{gen, guard} {
		for _, f := range mustGlob(t, filepath.Join(capture, "*")) {
			must(t, os.Remove(f))
		}
		run := func(args ...string) (string, int) {
			cmd := exec.Command(shim, args...) // #nosec G204 -- the shim under test
			cmd.Dir, cmd.Env = dep, []string{"PATH=/usr/bin:/bin"}
			out, err := cmd.Output()
			code := 0
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			return string(out), code
		}
		out, code := run("output", "-json")
		if out != depOutputJSON || code != 0 {
			t.Errorf("%s: output passed on as %q (exit %d)", filepath.Base(shim), out, code)
		}
		if out, code = run("plan"); out != "ran plan\n" || code != 0 {
			t.Errorf("%s: another command: %q (exit %d)", filepath.Base(shim), out, code)
		}
		recs := mustGlob(t, filepath.Join(capture, "out.*"))
		var names []string
		for _, r := range recs {
			names = append(names, filepath.Base(r))
		}
		if len(recs) != 3 {
			t.Fatalf("%s: captured %v, want one record of the output command", filepath.Base(shim), names)
		}
		for _, r := range recs {
			data, err := os.ReadFile(r) // #nosec G304 -- test file
			must(t, err)
			switch {
			case strings.HasSuffix(r, ".json"):
				if string(data) != depOutputJSON {
					t.Errorf("%s: captured %q", filepath.Base(shim), data)
				}
			case strings.HasSuffix(r, ".rc"):
				if string(data) != "0\n" {
					t.Errorf("%s: exit code %q", filepath.Base(shim), data)
				}
			default:
				if string(data) != dep+"\n" {
					t.Errorf("%s: directory %q", filepath.Base(shim), data)
				}
			}
		}
	}
	// A failing output command's exit code is passed on and recorded.
	must(t, os.WriteFile(next, []byte("#!/bin/sh\necho oops\nexit 5\n"), 0o755)) // #nosec G306 -- a test executable
	cmd := exec.Command(gen, "output", "-json")                                  // #nosec G204 -- the shim under test
	cmd.Dir, cmd.Env = dep, []string{"PATH=/usr/bin:/bin"}
	var ee *exec.ExitError
	if err := cmd.Run(); err == nil {
		t.Error("a failing output command succeeded through the stand-in")
	} else if !errors.As(err, &ee) || ee.ExitCode() != 5 {
		t.Errorf("exit %v, want 5", err)
	}
	// A capture directory that can't be named in a script is refused.
	if err := writeGenerateShim(gen, next, unit, filepath.Join(base, "record"), filepath.Join(base, "pending"), nil, shimTemps{capture: "relative"}); err == nil {
		t.Error("a relative capture directory was accepted")
	}
	if err := writeRunGuard(guard, next, unit, nil, nil, base+"/x\ny"); err == nil {
		t.Error("a capture directory with a newline was accepted")
	}
}

func mustGlob(t *testing.T, pattern string) []string {
	t.Helper()
	m, err := filepath.Glob(pattern)
	must(t, err)
	return m
}

// sensitivePipeline is a pipeline with one Terragrunt unit, live/app, that
// reads the outputs of live/db (dependency "db"), and the capture of one
// `output` command in live/db's working directory.
func sensitivePipeline(t *testing.T, inputs []rules.DependencyInput, captured string) (*pipeline, *unitRun, string) {
	t.Helper()
	work := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	p := &pipeline{cfg: Config{WorkDir: work}, log: slog.New(slog.DiscardHandler), scrub: redact.NewScrubber(), root: root,
		targets:   map[string]*depTarget{"live/db": {inWS: true, exists: true}},
		depInputs: map[string][]rules.DependencyInput{"live/app": inputs}}
	u := &unitRun{index: 0, unit: locate.Unit{Dir: "live/app", Terragrunt: true}, realOutputs: true,
		depends: []depBlock{{name: "db", target: "live/db"}}}
	dir, err := p.prepareCaptureDir(u)
	must(t, err)
	if captured != "" {
		writeCapture(t, dir, "out.aaaaaaaa", filepath.Join(root, "live", "db", tgCache, "h1", "h2"), captured, "0")
	}
	return p, u, root
}

func writeCapture(t *testing.T, dir, name, where, data, rc string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(dir, name), []byte(where+"\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, name+".json"), []byte(data), 0o600))
	if rc != "" {
		must(t, os.WriteFile(filepath.Join(dir, name+".rc"), []byte(rc+"\n"), 0o600))
	}
}

// moduleDir writes a root module that declares the given variables.
func moduleDir(t *testing.T, decls string) string {
	t.Helper()
	d := t.TempDir()
	must(t, os.WriteFile(filepath.Join(d, "main.tf"), []byte(decls), 0o600))
	return d
}

func input(variable string, refs ...rules.DependencyRef) rules.DependencyInput {
	return rules.DependencyInput{File: "live/app/terragrunt.hcl", Line: 3, Variable: variable, Refs: refs}
}

// A variable that receives a sensitive output, however the input names it,
// must be declared sensitive; one that receives an output that is not
// sensitive needs nothing, and a variable the module does not declare is
// never set.
func TestCheckSensitiveInputs(t *testing.T) {
	db := func(out string) rules.DependencyRef { return rules.DependencyRef{Dependency: "db", Output: out} }
	plain := "variable \"pw\" {\n  type = string\n}\n\nvariable \"id\" {}\n\nvariable \"creds\" {}\n"
	marked := "variable \"pw\" {\n  sensitive = true\n}\n\nvariable \"id\" {}\n\nvariable \"creds\" {\n  sensitive = true\n}\n"
	cases := []struct {
		name   string
		inputs []rules.DependencyInput
		decls  string
		denied string // substring of the denial; "" means allowed
	}{
		{"a sensitive output", []rules.DependencyInput{input("pw", db("pw"))}, plain, `variable "pw" receives output "pw" of dependency "db"`},
		{"declared sensitive", []rules.DependencyInput{input("pw", db("pw"))}, marked, ""},
		{"an output that is not sensitive", []rules.DependencyInput{input("id", db("id"))}, plain, ""},
		{"any output of the dependency", []rules.DependencyInput{input("pw", db(""))}, plain, `any output of dependency "db"`},
		{"any dependency", []rules.DependencyInput{{File: "f", Line: 1, Variable: "pw", AnyDependency: true}}, plain, "reads indirectly"},
		{"a nested sensitive output", []rules.DependencyInput{input("creds", db("creds"))}, plain, `variable "creds"`},
		{"every output under its own name", []rules.DependencyInput{{File: "f", Line: 1, All: "db"}}, plain, `variable "pw" receives output "pw"`},
		{"every output, declared sensitive", []rules.DependencyInput{{File: "f", Line: 1, All: "db"}}, marked, ""},
		{"an undeclared variable", []rules.DependencyInput{input("nowhere", db("pw"))}, plain, ""},
		{"a dependency the unit does not read", []rules.DependencyInput{input("pw", rules.DependencyRef{Dependency: "other", Output: "pw"})}, plain, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, u, root := sensitivePipeline(t, tc.inputs, depOutputJSON)
			s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, tc.decls)})
			if tc.denied == "" {
				if s != nil {
					t.Fatalf("denied: %+v", s.outcome.Denial)
				}
				return
			}
			if s == nil || s.outcome.Denial == nil || s.outcome.Denial.Check != string(apierr.CheckSourcePolicy) ||
				!strings.Contains(s.outcome.Denial.Message, rules.TGSensitiveInput) || !strings.Contains(s.outcome.Denial.Message, tc.denied) ||
				!strings.Contains(s.outcome.Denial.Message, "sensitive = true") {
				t.Fatalf("want a source_policy denial by %s naming %q, got %+v", rules.TGSensitiveInput, tc.denied, s)
			}
			if strings.Contains(s.outcome.Denial.Message, depSecret) {
				t.Errorf("the denial shows the secret: %s", s.outcome.Denial.Message)
			}
		})
	}
}

// Every value of a sensitive output joins the scrub set as soon as the
// runner reads it, a value that is not sensitive does not, and the unit is
// marked as reading a sensitive output.
func TestCapturedSensitiveValuesAreScrubbed(t *testing.T) {
	p, u, root := sensitivePipeline(t, nil, depOutputJSON)
	if s := p.readCaptures(u, root); s != nil {
		t.Fatal(s.outcome.Denial)
	}
	if !u.readsSensitive {
		t.Error("the unit is not marked as reading a sensitive output")
	}
	text := "a " + depSecret + " b Nested-Captured-Key-2Vb7 c 90210334 d subnet-not-secret-1"
	got := p.scrub.String(text)
	for _, s := range []string{depSecret, "Nested-Captured-Key-2Vb7", "90210334"} {
		if strings.Contains(got, s) {
			t.Errorf("%q is not scrubbed: %s", s, got)
		}
	}
	if !strings.Contains(got, "subnet-not-secret-1") {
		t.Errorf("a value that is not sensitive was scrubbed: %s", got)
	}
	// A capture is read once.
	n := p.scrub.Len()
	if s := p.readCaptures(u, root); s != nil {
		t.Fatal(s.outcome.Denial)
	}
	if p.scrub.Len() != n {
		t.Error("a capture was read twice")
	}
}

// The runner never guesses: an output read where it can't place it, an
// unreadable capture, or a dependency whose outputs reached the unit unseen
// deny the run. A command that failed (and so printed nothing Terragrunt
// used) is not counted, nor is one whose exit code was never written.
func TestCapturesFailClosed(t *testing.T) {
	ref := []rules.DependencyInput{input("pw", rules.DependencyRef{Dependency: "db", Output: "pw"})}
	plain := "variable \"pw\" {}\n"
	t.Run("a directory outside the dependencies", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, ref, "")
		writeCapture(t, captureDir(p.cfg.WorkDir, 0), "out.bbbbbbbb", filepath.Join(root, "live", "elsewhere"), depOutputJSON, "0")
		if s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, plain)}); s == nil || !strings.Contains(s.outcome.Denial.Message, "could not be checked") {
			t.Fatalf("got %+v", s)
		}
	})
	t.Run("unreadable outputs", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, ref, "{not json")
		if s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, plain)}); s == nil || !strings.Contains(s.outcome.Denial.Message, "could not be checked") {
			t.Fatalf("got %+v", s)
		}
	})
	t.Run("no capture of a dependency the unit reads", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, ref, "")
		s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, plain)})
		if s == nil || !strings.Contains(s.outcome.Denial.Message, "could not see them") {
			t.Fatalf("got %+v", s)
		}
	})
	t.Run("no capture of a dependency, its variable declared sensitive", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, ref, "")
		if s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, "variable \"pw\" {\n  sensitive = true\n}\n")}); s != nil {
			t.Fatalf("denied a variable that is masked whatever it receives: %+v", s.outcome.Denial)
		}
	})
	t.Run("no capture, every output passed", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, []rules.DependencyInput{{File: "f", Line: 1, All: "db"}}, "")
		if s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, "variable \"pw\" {\n  sensitive = true\n}\n")}); s == nil {
			t.Fatal("outputs passed under names the runner never saw were accepted")
		}
	})
	t.Run("no capture, outputs not read", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, ref, "")
		u.realOutputs = false
		if s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, plain)}); s != nil {
			t.Fatalf("denied a unit that reads only stand-in outputs: %+v", s.outcome.Denial)
		}
	})
	t.Run("a failed output command", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, nil, "")
		writeCapture(t, captureDir(p.cfg.WorkDir, 0), "out.cccccccc", filepath.Join(root, "live", "db"), "Error: no state", "1")
		if s := p.readCaptures(u, root); s != nil || u.readsSensitive {
			t.Fatalf("got %+v, sensitive %v", s, u.readsSensitive)
		}
	})
	t.Run("no exit code", func(t *testing.T) {
		p, u, root := sensitivePipeline(t, nil, "")
		writeCapture(t, captureDir(p.cfg.WorkDir, 0), "out.dddddddd", filepath.Join(root, "live", "db"), "{", "")
		if s := p.readCaptures(u, root); s != nil {
			t.Fatalf("got %+v", s)
		}
	})
}

// After the plan, the same rule holds against the declarations in the plan
// data, with outputs read by the unit's later commands.
func TestCheckPlannedVariables(t *testing.T) {
	ref := []rules.DependencyInput{input("pw", rules.DependencyRef{Dependency: "db", Output: "pw"})}
	plan := func(sensitive bool) []byte {
		s := ""
		if sensitive {
			s = `,"sensitive":true`
		}
		return []byte(`{"format_version":"1.2","configuration":{"root_module":{"variables":{"pw":{"description":"x"` + s + `}}}}}`)
	}
	p, u, root := sensitivePipeline(t, ref, "")
	u.realOutputs = false // nothing read before the plan
	if s := p.checkSensitiveInputs(u, root, []string{moduleDir(t, "variable \"pw\" {}\n")}); s != nil {
		t.Fatal(s.outcome.Denial)
	}
	// The guard captured the output at plan time.
	writeCapture(t, captureDir(p.cfg.WorkDir, 0), "out.eeeeeeee", filepath.Join(root, "live", "db"), depOutputJSON, "0")
	if s := p.checkPlannedVariables(u, root, plan(false)); s == nil || !strings.Contains(s.outcome.Denial.Message, "the plan declares it without") {
		t.Fatalf("got %+v", s)
	}
	if s := p.checkPlannedVariables(u, root, plan(true)); s != nil {
		t.Fatalf("denied a variable the plan declares sensitive: %+v", s.outcome.Denial)
	}
	if s := p.checkPlannedVariables(u, root, []byte("{")); s == nil {
		t.Fatal("unreadable plan data was accepted")
	}
}

// Tool error text is withheld for a unit once its tools could reach state,
// credentials, or dependency outputs (failure.go), whether or not it read a
// sensitive output, and so are OpenTofu's diagnostics: afterUnit keeps the
// text as it is, and failureText shows the withheld line instead. (Until the
// two tiers, only a unit that had read a sensitive output had its tool text
// withheld, and OpenTofu's diagnostics were kept; function errors in them
// quote values too.)
func TestToolTextWithheld(t *testing.T) {
	p, u, _ := sensitivePipeline(t, nil, depOutputJSON)
	leak := `dependency.db.outputs.pw as "` + depSecret + `"`
	r := p.afterUnit(u, unitResult{exitCode: model.ExitError, errText: leak, toolText: true})
	if r.denied != nil {
		t.Fatalf("denied: %+v", r.denied.outcome.Denial)
	}
	if got := failureText(u, r); got != FailedText(u.unit.Dir) || strings.Contains(got, depSecret) {
		t.Errorf("tool text: %q", got)
	}
	diag := unitResult{exitCode: model.ExitError, errText: "Error: Invalid value for variable", diags: []diagnostic{{Summary: "Invalid value for variable"}}}
	if got := failureText(u, p.afterUnit(u, diag)); got != FailedText(u.unit.Dir) {
		t.Errorf("OpenTofu's diagnostics were shown: %q", got)
	}
	q, v, _ := sensitivePipeline(t, nil, `{"id":{"sensitive":false,"value":"x"}}`)
	if got := failureText(v, q.afterUnit(v, unitResult{exitCode: model.ExitError, errText: "tool says x", toolText: true})); got != FailedText(v.unit.Dir) {
		t.Errorf("tool text of a unit with no sensitive output was shown: %q", got)
	}
}
