package rules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func dataBundle(typ string) map[string][]byte {
	return map[string][]byte{"main.tf": []byte(`data "` + typ + `" "x" {
}

output "x" {
  value     = data.` + typ + `.x
  sensitive = true
}
`)}
}

// TestContentDataSourcesRefusedUnlessAllowed: every listed type is refused by
// default and passes when the catalog's data_source_allowlist names it. Naming
// one type allows that type only.
func TestContentDataSourcesRefusedUnlessAllowed(t *testing.T) {
	if len(contentDataSources) < 30 {
		t.Fatalf("the default list has only %d types", len(contentDataSources))
	}
	cat := model.ApprovedCatalog{Providers: []string{"hashicorp/google", "hashicorp/azurerm", "hashicorp/aws"}}
	for typ := range contentDataSources {
		files := dataBundle(typ)
		got := Run(Input{Files: files, Catalog: cat})
		if !hasRuleIn(got, TFDataContent) {
			t.Errorf("%s: want %s by default, got%s", typ, TFDataContent, show(got))
		}
		if got := Run(Input{Files: files, Catalog: cat, DataSourceAllowlist: []string{typ}}); len(got) != 0 {
			t.Errorf("%s: allowlisted, want no findings, got%s", typ, show(got))
		}
		other := "google_kms_secret"
		if typ == other {
			other = "azurerm_key_vault_secret"
		}
		if got := Run(Input{Files: files, Catalog: cat, DataSourceAllowlist: []string{other}}); !hasRuleIn(got, TFDataContent) {
			t.Errorf("%s: allowing %s must not allow it, got%s", typ, other, show(got))
		}
	}
}

// TestContentDataSourceEverywhere: the rule applies in check blocks, JSON files,
// generated files, and with an explicit provider.
func TestContentDataSourceEverywhere(t *testing.T) {
	cat := model.ApprovedCatalog{Providers: []string{"hashicorp/google"}}
	cases := map[string]map[string][]byte{
		"check":     {"main.tf": []byte("check \"c\" {\n  data \"google_secret_manager_secret_version\" \"x\" {\n    secret = \"s\"\n  }\n  assert {\n    condition = true\n    error_message = \"x\"\n  }\n}\n")},
		"json":      {"main.tf.json": []byte(`{"data": {"google_storage_bucket_object_content": {"x": {"bucket": "b", "name": "o"}}}}`)},
		"alias":     {"main.tf": []byte("provider \"google\" {\n  alias = \"b\"\n}\ndata \"google_kms_secret\" \"x\" {\n  provider = google.b\n}\n")},
		"generated": {"terragrunt.hcl": []byte("generate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  contents = <<EOF\ndata \"google_client_config\" \"x\" {}\nEOF\n}\n")},
	}
	for name, files := range cases {
		if got := Run(Input{Files: files, Catalog: cat}); !hasRuleIn(got, TFDataContent) {
			t.Errorf("%s: want %s, got%s", name, TFDataContent, show(got))
		}
	}
}

// TestRemoteStateNotAllowlistable: terraform_remote_state chooses its own backend,
// so the allowlist does not apply to it.
func TestRemoteStateNotAllowlistable(t *testing.T) {
	got := Run(Input{Files: dataBundle("terraform_remote_state"), DataSourceAllowlist: []string{"terraform_remote_state"}})
	if !hasRuleIn(got, TFRemoteState) {
		t.Fatalf("want %s, got%s", TFRemoteState, show(got))
	}
}

// TestContentDataSourcesHaveFixtures keeps the denied corpus and the list in
// step: each refused type has a fixture that expects the rule.
func TestContentDataSourcesHaveFixtures(t *testing.T) {
	expected, err := os.ReadFile(filepath.Join(corpusDir, "denied", "expected.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for typ := range contentDataSources {
		name := "tf-data-content-" + strings.ReplaceAll(typ, "_", "-")
		if !strings.Contains(string(expected), "\n"+name+" "+TFDataContent+"\n") {
			t.Errorf("%s has no line %q in the denied corpus's expected.txt", typ, name+" "+TFDataContent)
		}
		src, err := os.ReadFile(filepath.Join(corpusDir, "denied", name, "main.tf")) //nolint:gosec // the test reads its own corpus
		if err != nil || !strings.Contains(string(src), `data "`+typ+`"`) {
			t.Errorf("%s: fixture %s missing or does not use the type: %v", typ, name, err)
		}
	}
}

// TestLocalCommandDataSourceRefused: data "local_command" (hashicorp/local 2.6.0
// and later) runs a program when it is read. It is refused wherever a data
// source can be written, and neither an approved provider nor the data source
// allowlist permits it.
func TestLocalCommandDataSourceRefused(t *testing.T) {
	cat := model.ApprovedCatalog{Providers: []string{"hashicorp/local"}, DataSourceAllowlist: []string{"local_command"}}
	block := "data \"local_command\" \"x\" {\n  command = \"id\"\n}\n"
	cases := map[string]map[string][]byte{
		"plain":     {"main.tf": []byte(block)},
		"module":    {"main.tf": []byte("module \"m\" {\n  source = \"./m\"\n}\n"), "m/main.tf": []byte(block)},
		"tofu":      {"main.tofu": []byte(block)},
		"json":      {"main.tf.json": []byte(`{"data": {"local_command": {"x": {"command": "id"}}}}`)},
		"check":     {"main.tf": []byte("check \"c\" {\n  data \"local_command\" \"x\" {\n    command = \"id\"\n  }\n  assert {\n    condition = true\n    error_message = \"x\"\n  }\n}\n")},
		"alias":     {"main.tf": []byte("provider \"local\" {\n  alias = \"b\"\n}\ndata \"local_command\" \"x\" {\n  provider = local.b\n  command = \"id\"\n}\n")},
		"generated": {"terragrunt.hcl": []byte("generate \"x\" {\n  path = \"x.tf\"\n  if_exists = \"overwrite\"\n  contents = <<EOF\n" + block + "EOF\n}\n")},
	}
	for name, files := range cases {
		got := Run(Input{Files: files, Catalog: cat, DataSourceAllowlist: []string{"local_command"}})
		if !hasRuleIn(got, TFDataLocalCommand) {
			t.Errorf("%s: want %s, got%s", name, TFDataLocalCommand, show(got))
		}
	}
	// The provider's file data sources are not affected.
	ok := map[string][]byte{"main.tf": []byte("data \"local_file\" \"x\" {\n  filename = \"${path.module}/a.txt\"\n}\n"), "a.txt": []byte("a\n")}
	if got := Run(Input{Files: ok, Catalog: cat}); len(got) != 0 {
		t.Errorf("local_file: want no findings, got%s", show(got))
	}
}
