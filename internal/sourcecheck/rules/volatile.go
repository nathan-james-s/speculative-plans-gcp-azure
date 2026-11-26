package rules

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Values that change from one Terragrunt command to the next.
//
// The runner learns a unit's state location from `terragrunt render`, and then
// runs init, plan, show and providers schema, each a new Terragrunt command
// that evaluates the configuration again. A value that differs between those
// commands can show the location rule one state location and give OpenTofu
// another: get_terraform_command() is "render" for the one and "init" or "plan"
// for the others, get_terraform_cli_args() differs with it, the time and random
// functions differ on every call, get_env sees a different environment (render
// runs before any credential is loaded), and a dependency's outputs are its
// stand-in outputs when the runner renders and may be its real outputs when it
// plans. The runner compares the backend OpenTofu actually initialised with the
// approved location after every init, whatever the configuration says; these
// rules deny the plain forms of the trick early, in the bundle check and in the
// CLI's local check.
//
// What chooses the state location may not depend on them: a remote_state
// config value, an include path or a terraform.source (which choose the files
// a backend comes from), and every setting of a generate block that writes a
// backend. Locals of the same file are followed; values read from other files
// (include.<name>.locals, read_terragrunt_config) are not, and the runner's
// comparison covers those.

// volatileFuncs maps each function whose value can change from one command to
// the next to what it depends on.
var volatileFuncs = map[string]string{
	"get_terraform_command":  "the command being run",
	"get_terraform_cli_args": "the command being run",
	"timestamp":              "the time",
	"plantimestamp":          "the time",
	"uuid":                   "a random value",
	"bcrypt":                 "a random value",
	"get_env":                "the environment",
	"run_cmd":                "a command's output",
}

// volatile returns what makes e's value change from one Terragrunt command to
// the next, following the file's own locals, or "" when nothing does.
func volatile(e hclsyntax.Expression, locals []*Attr) string {
	byName := map[string][]*Attr{}
	for _, a := range locals {
		byName[a.Name] = append(byName[a.Name], a)
	}
	seen := map[string]bool{}
	var walk func(e hclsyntax.Expression) string
	walk = func(e hclsyntax.Expression) string {
		if e == nil {
			return ""
		}
		var found []string
		_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
			if c, ok := n.(*hclsyntax.FunctionCallExpr); ok {
				if why, ok := volatileFuncs[c.Name]; ok {
					found = append(found, fmt.Sprintf("%s (%s())", why, c.Name))
				}
			}
			return nil
		})
		if len(found) > 0 {
			sort.Strings(found)
			return found[0]
		}
		for _, tr := range hclsyntax.Variables(e) {
			switch tr.RootName() {
			case "dependency":
				return "a dependency's outputs"
			case "local":
				if len(tr) < 2 {
					continue
				}
				step, ok := tr[1].(hcl.TraverseAttr)
				if !ok || seen[step.Name] {
					continue
				}
				seen[step.Name] = true
				for _, a := range byName[step.Name] {
					if why := walk(a.Expr); why != "" {
						return why
					}
				}
			}
		}
		return ""
	}
	return walk(e)
}

// volatileMessage explains a finding of volatile.
func volatileMessage(what, why string) string {
	return fmt.Sprintf("%s depends on %s, which can differ between the run that finds the unit's state location and the commands that read state; the state location must not depend on it", what, why)
}

// checkVolatileStructure denies the context-free forms: remote_state config
// values, include paths and terraform.source.
func (b *bundle) checkVolatileStructure(file string, info *tgInfo) {
	add := b.adder(file)
	for _, a := range info.rsConfig {
		if why := volatile(a.Expr, info.locals); why != "" {
			add(a.Range.Start.Line, BackendNonLiteral, volatileMessage("remote_state config "+a.Name, why))
		}
	}
	for _, a := range info.includes {
		if why := volatile(a.Expr, info.locals); why != "" {
			add(a.Range.Start.Line, PathNotStatic, volatileMessage("the include path", why))
		}
	}
	for _, a := range info.sources {
		if why := volatile(a.Expr, info.locals); why != "" {
			add(a.Range.Start.Line, PathNotStatic, volatileMessage("terraform.source", why))
		}
	}
}

// writesBackend reports whether OpenTofu code declares a backend or cloud
// block. Code that does not parse is denied by checkGenerated; here it counts
// as a backend if it names one.
func writesBackend(contents string) bool {
	f, diags := hclsyntax.ParseConfig([]byte(contents), "generated.tf", hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return strings.Contains(contents, "backend") || strings.Contains(contents, "cloud")
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return false
	}
	for _, tb := range body.Blocks {
		if tb.Type != "terraform" {
			continue
		}
		for _, inner := range tb.Body.Blocks {
			if inner.Type == "backend" || inner.Type == "cloud" {
				return true
			}
		}
	}
	return false
}

// checkGeneratedBackend denies a generate block that writes a backend (in any
// of the contents the check worked out) unless what it writes, and whether and
// where it writes it, is the same for every command: one value of contents,
// and no setting that depends on a volatile value.
func (b *bundle) checkGeneratedBackend(label string, line int, by map[string]*Attr, contents []string, locals []*Attr, add func(int, string, string)) {
	backend := false
	for _, c := range contents {
		if writesBackend(c) {
			backend = true
			break
		}
	}
	if !backend {
		return
	}
	if len(contents) > 1 {
		add(line, BackendNonLiteral, fmt.Sprintf("generate %q writes a backend, and its contents depend on a condition the check cannot decide; a generated backend must be the same for every command", label))
	}
	names := make([]string, 0, len(by))
	for n := range by {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		a := by[n]
		if why := volatile(a.Expr, locals); why != "" {
			add(a.Range.Start.Line, BackendNonLiteral, volatileMessage(fmt.Sprintf("generate %q writes a backend, and the value of its %s", label, n), why))
		}
	}
}
