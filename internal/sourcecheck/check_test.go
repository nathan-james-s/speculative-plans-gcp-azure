package sourcecheck

import (
	"path/filepath"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// The check skips nothing: every file and directory a bundle would not carry
// is a finding, so no file it is given goes unchecked (there is no lenient
// working-tree mode).
func TestCheckReportsWhatABundleWouldNotCarry(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "main.tf"), "locals {}\n")
	mustWrite(t, filepath.Join(root, ".git", "config"), "[core]\n")
	mustWrite(t, filepath.Join(root, ".terraform", "terraform.tfstate"), "{}\n")
	mustWrite(t, filepath.Join(root, "tools", "build.py"), "print(1)\n")
	mustWrite(t, filepath.Join(root, ".terraformrc"), "x\n")

	strict, err := check(root, model.ApprovedCatalog{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{rules.FileToolDir, rules.FileUnknownType, rules.FileCLIConfig} {
		if !hasRule(strict.Findings, rule) {
			t.Errorf("strict check: want %s, got:%s", rule, describe(strict.Findings))
		}
	}
}

func TestCheckMissingRootIsAnError(t *testing.T) {
	if _, err := check(filepath.Join(t.TempDir(), "nope"), model.ApprovedCatalog{}, Options{}); err == nil {
		t.Fatal("want an error for a missing root")
	}
}

func TestOversizedFileIsAFinding(t *testing.T) {
	root := t.TempDir()
	big := make([]byte, MaxFileSize+1)
	for i := range big {
		big[i] = 'a'
	}
	mustWrite(t, filepath.Join(root, "big.txt"), string(big))
	res, err := check(root, model.ApprovedCatalog{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasRule(res.Findings, rules.FileTooLarge) {
		t.Errorf("got:%s", describe(res.Findings))
	}
}

func TestNilSameWorkspaceTreatsEveryDependencyAsCrossWorkspace(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "a", "terragrunt.hcl"), "dependency \"b\" {\n  config_path = \"../b\"\n}\n")
	mustWrite(t, filepath.Join(root, "b", "terragrunt.hcl"), "inputs = {}\n")
	res, err := check(root, model.ApprovedCatalog{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasRule(res.Findings, rules.TGDependencyMocks) {
		t.Errorf("got:%s", describe(res.Findings))
	}
	res, err = check(root, model.ApprovedCatalog{}, Options{SameWorkspace: func(dir string) bool { return dir == "b" }})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Errorf("same-workspace dependency needs no mocks, got:%s", describe(res.Findings))
	}
}

func TestPublicCheckIsWired(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "terragrunt.hcl"), "locals {\n  x = run_cmd(\"id\")\n}\n")
	res, err := Check(root, model.ApprovedCatalog{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK() || !hasRule(res.Findings, rules.TGRunCmd) {
		t.Fatalf("got:%s", describe(res.Findings))
	}
}

// The catalog's data_source_allowlist reaches the rules through Check, the way
// the CLI and the runner call it: a refused data source type passes when the
// catalog names it, and only then.
func TestCatalogDataSourceAllowlistIsWired(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "main.tf"), "data \"azurerm_key_vault_secret\" \"x\" {\n  name         = \"n\"\n  key_vault_id = \"id\"\n}\n")
	catalog := model.ApprovedCatalog{Providers: []string{"hashicorp/azurerm"}}

	res, err := Check(root, catalog, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasRule(res.Findings, rules.TFDataContent) {
		t.Fatalf("without the allowlist: want %s, got:%s", rules.TFDataContent, describe(res.Findings))
	}

	catalog.DataSourceAllowlist = []string{"google_kms_secret"}
	if res, err = Check(root, catalog, Options{}); err != nil {
		t.Fatal(err)
	}
	if !hasRule(res.Findings, rules.TFDataContent) {
		t.Fatalf("another type on the allowlist: want %s, got:%s", rules.TFDataContent, describe(res.Findings))
	}

	catalog.DataSourceAllowlist = []string{"azurerm_key_vault_secret"}
	if res, err = Check(root, catalog, Options{}); err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("the type is on the catalog's allowlist: want no findings, got:%s", describe(res.Findings))
	}
}
