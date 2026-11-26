package rules

import (
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func TestNormalizeProvider(t *testing.T) {
	cases := map[string]string{
		"azurerm":                                 "registry.opentofu.org/hashicorp/azurerm",
		"hashicorp/azurerm":                       "registry.opentofu.org/hashicorp/azurerm",
		"HashiCorp/AzureRM":                       "registry.opentofu.org/hashicorp/azurerm",
		"registry.opentofu.org/hashicorp/google":  "registry.opentofu.org/hashicorp/google",
		"registry.terraform.io/hashicorp/google":  "registry.terraform.io/hashicorp/google",
		"registry.opentofu.org/hashicorp/x 1.2.3": "registry.opentofu.org/hashicorp/x",
		"hashicorp/x@1.2.3":                       "registry.opentofu.org/hashicorp/x",
	}
	for in, want := range cases {
		got, err := NormalizeProvider(in)
		if err != nil || got != want {
			t.Errorf("NormalizeProvider(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "a/../b", "a/b/c/d", "a//b"} {
		if _, err := NormalizeProvider(bad); err == nil {
			t.Errorf("NormalizeProvider(%q) should fail", bad)
		}
	}
}

func TestModuleSources(t *testing.T) {
	allow := []string{"github.com/example-org/", "registry.opentofu.org/example-org", "git::https://dev.azure.com/acme/"}
	cases := []struct {
		src   string
		tofu  bool
		allow bool
	}{
		{"github.com/example-org/mods//app?ref=v1", true, true},
		{"git::https://github.com/example-org/mods.git//app?ref=v1", true, true},
		{"git::ssh://git@github.com/example-org/mods.git", true, true},
		{"git@github.com:example-org/mods.git", true, true},
		{"example-org/vpc/azurerm", true, true},
		{"tfr:///example-org/vpc/azurerm?version=1.0.0", false, true},
		{"git::https://dev.azure.com/acme/proj/_git/mods", true, true},
		{"GIT::https://GitHub.com/example-org/mods.git", true, false}, // unknown getter casing
		{"https://GITHUB.COM/example-org/mods.git", true, true},
		{"github.com/example-org-evil/mods", true, false},
		{"github.com/example-orgevil", true, false},
		{"github.com/example-org/../evil/mods", true, false},
		{"github.com/example-org/%2e%2e/evil", true, false},
		{"https://user:pw@github.com/example-org/mods.git", true, false},
		{"https://github.com:x@evil.example/example-org/mods", true, false},
		{"http://github.com/example-org/mods.git", true, false},
		{"s3::https://s3.amazonaws.com/example-org/mods.zip", true, false},
		{"gcs::https://www.googleapis.com/storage/v1/example-org/m", true, false},
		{"hg::https://github.com/example-org/mods", true, false},
		{"evil-org/vpc/azurerm", true, false},
		{"example-org/vpc/azurerm", false, false}, // terragrunt has no registry shorthand
		{"tfr://registry.terraform.io/example-org/vpc/azurerm", false, false},
	}
	for _, c := range cases {
		canon, err := canonicalRemote(c.src, c.tofu)
		got := err == nil && sourceAllowed(canon, allow)
		if got != c.allow {
			t.Errorf("source %q (tofu=%v): allowed=%v (canon %q, err %v), want %v", c.src, c.tofu, got, canon, err, c.allow)
		}
	}
}

func TestClassifySources(t *testing.T) {
	for src, want := range map[string]sourceKind{
		"./m": sourceLocal, "../m": sourceLocal, "modules/app": sourceLocal, "/abs/x": sourceLocal,
		"github.com/x/y": sourceRemote, "git@github.com:x/y": sourceRemote, "s3::x": sourceRemote,
		"tfr:///x/y/z": sourceRemote, "my.module/x": sourceRemote,
	} {
		if got := classifyTGSource(src); got != want {
			t.Errorf("classifyTGSource(%q) = %v, want %v", src, got, want)
		}
	}
	if classifyTofuSource("modules/app") != sourceRemote {
		t.Error("OpenTofu treats modules/app as a remote address")
	}
}

func TestKindOfAndBundled(t *testing.T) {
	kinds := map[string]Kind{
		"main.tf": KindTofu, "a/main.tofu": KindTofu, "main.tf.json": KindTofuJSON, "x.tofu.json": KindTofuJSON,
		"terragrunt.hcl": KindTerragrunt, "root.hcl": KindTerragrunt, "terragrunt.hcl.json": KindTerragruntJSON,
		"terragrunt.stack.hcl": KindStack, "terragrunt.values.hcl": KindValues, ".terraform.lock.hcl": KindLock,
		"terraform.tfvars": KindTfvars, "a.auto.tfvars.json": KindTfvarsJSON, "x.tftest.hcl": KindTest,
		"t.tftpl": KindData, "README.md": KindData, ".terraformrc": KindDenied, ".gitleaks.toml": KindDenied,
		"main.TF": KindUnknown, "main.py": KindUnknown, "Makefile": KindUnknown,
	}
	for p, want := range kinds {
		if got := KindOf(p); got != want {
			t.Errorf("KindOf(%q) = %v, want %v", p, got, want)
		}
	}
	if Bundled(".terraform", true) || Bundled("a/.git", true) || Bundled("a/.terragrunt-cache", true) {
		t.Error("tool directories must not be bundled")
	}
	if !Bundled("modules", true) || !Bundled("a/.gitleaks.toml", false) || Bundled("x.exe", false) {
		t.Error("Bundled is wrong for ordinary paths")
	}
}

// TestNoDangerousFunctionAllowlisted guards the allowlists against edits that
// would let a known-dangerous function through.
func TestNoDangerousFunctionAllowlisted(t *testing.T) {
	for _, name := range []string{"run_cmd", "sops_decrypt_file", "get_env", "nonsensitive", "templatestring",
		"abspath", "pathexpand", "file", "templatefile", "read_terragrunt_config", "read_tfvars_file",
		"get_aws_account_id", "get_working_dir"} {
		if tofuFuncs[name] || tgFuncs[name] {
			t.Errorf("%s must not be on a free allowlist", name)
		}
	}
}

func TestRunFindingsHaveLines(t *testing.T) {
	files := map[string][]byte{
		"main.tf": []byte("locals {\n  a = 1\n}\n\noutput \"x\" {\n  value = nonsensitive(local.a)\n}\n"),
	}
	got := Run(Input{Files: files, Catalog: model.ApprovedCatalog{}})
	if len(got) != 1 || got[0].Line != 6 || got[0].Rule != TFNonsensitive || got[0].File != "main.tf" {
		t.Fatalf("got %+v", got)
	}
}

func TestVirtualRootIsUnguessable(t *testing.T) {
	a, b := newBundle(Input{}), newBundle(Input{})
	if a.vroot == b.vroot {
		t.Fatal("virtual roots must differ between checks")
	}
	// A literal path under a previous check's root must still be outside.
	files := map[string][]byte{"terragrunt.hcl": []byte("inputs = {\n  x = file(\"" + a.vroot + "/terragrunt.hcl\")\n}\n")}
	got := Run(Input{Files: files})
	if len(got) != 1 || got[0].Rule != PathOutsideBundle {
		t.Fatalf("got %+v", got)
	}
}
