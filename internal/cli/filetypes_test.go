package cli

import (
	"maps"
	"slices"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// Three places decide what an infrastructure file is: the CLI's selection
// (isInfraFile, driven by bundle.Extensions), the server's bundle validation
// (bundle.ValidatePath), and the source check (sourcecheck.Bundled). The first two
// must agree exactly. The source check is a separate list today; every name on
// which it differs is pinned below with the reason, so the test fails when a new
// difference appears and when a pinned one is fixed (delete its entry then).

// sourcecheckDataExtensions mirrors dataExtensions in internal/sourcecheck/rules.
var sourcecheckDataExtensions = []string{
	".tftpl", ".tpl", ".tmpl", ".json", ".yaml", ".yml", ".txt", ".md", ".csv", ".xml", ".cfg",
	".conf", ".ini", ".sh", ".ps1", ".sql", ".pub", ".pem", ".crt", ".cer",
}

// sourcecheckOnly are names sourcecheck.Bundled accepts and a bundle never holds.
// The CLI leaves these files out, so the check never sees them; the server would
// refuse them with file_type.
var sourcecheckOnly = map[string]string{
	"x.txt": "data extension", "x.md": "data extension", "x.csv": "data extension",
	"x.xml": "data extension", "x.cfg": "data extension", "x.conf": "data extension",
	"x.ini": "data extension", "x.sh": "data extension", "x.ps1": "data extension",
	"x.sql": "data extension", "x.pub": "data extension", "x.pem": "data extension",
	"x.crt": "data extension", "x.cer": "data extension",
	// Denied by name: sourcecheck wants them bundled so it can report them.
	".terraformrc": "denied name", "terraform.rc": "denied name", ".tofurc": "denied name",
	"tofu.rc": "denied name", ".terragrunt-filters": "denied name", ".gitleaks.toml": "denied name",
	"gitleaks.toml": "denied name", ".gitleaksignore": "denied name",
	// A bare extension is a name to sourcecheck and not to bundle (it needs a stem).
	".tf": "bare extension", ".json": "bare extension",
}

// bundleOnly are names a bundle holds that sourcecheck.Bundled rejects. These
// matter: the CLI selects the file and the local source check then reports it, so
// the plan is refused before anything is sent.
var bundleOnly = map[string]string{
	"MAIN.TF":     "bundle matches extensions without case; sourcecheck is case-sensitive",
	"Values.YAML": "bundle matches extensions without case; sourcecheck is case-sensitive",
}

func TestFileTypeListsAgree(t *testing.T) {
	names := []string{
		// sourcecheck's named kinds.
		".terraform.lock.hcl", "terragrunt.hcl", "root.hcl", "terragrunt.stack.hcl", "terragrunt.values.hcl",
		"terragrunt.hcl.json", "main.tf", "main.tofu", "main.tf.json", "main.tofu.json",
		"prod.tfvars", "prod.auto.tfvars", "prod.tfvars.json", "a.tftest.hcl", "a.tofutest.hcl",
		"a.tftest.json", "a.tofutest.json",
		// Neither accepts these.
		"terraform.tfstate", "terraform.tfstate.backup", "plan.tfplan", "tool.exe", "Makefile", "main.go",
		"lib.so", "archive.zip", "crash.log", ".gitignore", ".env", "key",
	}
	// Every extension of both lists, as a plain file name.
	for _, ext := range slices.Concat(bundle.Extensions, sourcecheckDataExtensions) {
		names = append(names, "x"+ext)
	}
	names = slices.AppendSeq(names, maps.Keys(sourcecheckOnly))
	names = slices.AppendSeq(names, maps.Keys(bundleOnly))
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		for _, p := range []string{name, "live/app/" + name} {
			cli := isInfraFile(p)
			if server := bundle.ValidatePath(p) == nil; server != cli {
				t.Errorf("%s: the CLI selects=%v but the server accepts=%v", p, cli, server)
			}
			check := sourcecheck.Bundled(p, false)
			_, onlyBundle := bundleOnly[name]
			_, onlyCheck := sourcecheckOnly[name]
			switch {
			case onlyBundle:
				if !cli || check {
					t.Errorf("%s: pinned as bundle-only, but bundle=%v sourcecheck=%v; update bundleOnly", p, cli, check)
				}
			case onlyCheck:
				if cli || !check {
					t.Errorf("%s: pinned as sourcecheck-only, but bundle=%v sourcecheck=%v; update sourcecheckOnly", p, cli, check)
				}
			case cli != check:
				t.Errorf("%s: bundle.Extensions says %v, sourcecheck.Bundled says %v", p, cli, check)
			}
		}
	}
}

// Directories: what the CLI leaves out, what the server refuses, and what the
// source check calls a tool directory.
func TestToolDirectoriesAgree(t *testing.T) {
	// Known differences: sourcecheck refuses these directories; the CLI bundles
	// files under them and the server accepts the paths. The local source check
	// then reports the directory, so nothing is sent.
	sourcecheckOnlyDirs := map[string]bool{"terraform.d": true, ".terragrunt-stack": true}
	// The CLI skips anything named .terraform*; the server only refuses .terraform.
	cliStricterThanServer := map[string]bool{".terraform.d": true}

	for _, dir := range []string{".git", ".terraform", ".terragrunt-cache", ".terraform.d", "terraform.d", ".terragrunt-stack", "modules", ".github"} {
		file := "a/" + dir + "/x.tf"
		cli := !excludedPath(file)
		server := bundle.ValidatePath(file) == nil
		check := sourcecheck.Bundled("a/"+dir, true)
		if cli != server && !cliStricterThanServer[dir] {
			t.Errorf("%s: the CLI bundles=%v but the server accepts=%v", dir, cli, server)
		}
		if cliStricterThanServer[dir] && (cli || !server) {
			t.Errorf("%s: pinned as skipped by the CLI and accepted by the server, got cli=%v server=%v", dir, cli, server)
		}
		if sourcecheckOnlyDirs[dir] {
			if !cli || check {
				t.Errorf("%s: pinned as refused only by sourcecheck, got cli=%v sourcecheck=%v", dir, cli, check)
			}
		} else if cli != check {
			t.Errorf("%s: the CLI bundles=%v but sourcecheck.Bundled=%v", dir, cli, check)
		}
	}
}
