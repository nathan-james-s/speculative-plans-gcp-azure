package locate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate/locatetest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, s := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const azBackend = `terraform {
  backend "azurerm" {
    storage_account_name = "sttfstate"
    container_name       = "tfstate"
    key                  = "net/terraform.tfstate"
    use_azuread_auth     = true
  }
}
`

func TestFindUnits(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"plain/main.tf":                             azBackend,
		"live/a/terragrunt.hcl":                     "",
		"live/b/terragrunt.hcl.json":                "{}",
		"live/b/.terragrunt-cache/x/terragrunt.hcl": "",
		"live/modules/m/main.tf":                    "",
		"root.hcl":                                  "",
	})
	got, err := findUnits(root, "live", true)
	if err != nil {
		t.Fatal(err)
	}
	want := []Unit{{Dir: "live/a", Terragrunt: true}, {Dir: "live/b", Terragrunt: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("all: got %+v, want %+v", got, want)
	}
	got, err = findUnits(root, "plain", false)
	if err != nil || !reflect.DeepEqual(got, []Unit{{Dir: "plain"}}) {
		t.Errorf("plain: got %+v, %v", got, err)
	}
	got, err = findUnits(root, "./live/a/", false)
	if err != nil || !reflect.DeepEqual(got, []Unit{{Dir: "live/a", Terragrunt: true}}) {
		t.Errorf("single: got %+v, %v", got, err)
	}
	for _, bad := range []string{"../x", "/etc", "live/../../x", "nope", "live"} {
		if _, err := findUnits(root, bad, false); err == nil {
			t.Errorf("scope %q: want an error", bad)
		}
	}
	// A plain root counts with all; modules beside it don't.
	got, err = findUnits(root, "plain", true)
	if err != nil || !reflect.DeepEqual(got, []Unit{{Dir: "plain"}}) {
		t.Errorf("all over a plain root: got %+v, %v", got, err)
	}
	if _, err := findUnits(root, "live/modules", true); err == nil {
		t.Error("all over modules only: want an error")
	}
}

// With all, every unit counts: Terragrunt units, and plain roots, told from the
// modules beside them by a backend block with arguments in their own files.
func TestFindAllUnitsIncludesPlainRoots(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"live/app/main.tf":        azBackend,
		"live/db/backend.tf.json": `{"terraform": {"backend": {"gcs": {"bucket": "my-state", "prefix": "db"}}}}`,
		"live/db/main.tf":         "module \"net\" {\n  source = \"../../modules/net\"\n}\n",
		"live/tg/terragrunt.hcl":  "",
		"live/tg/main.tf":         "terraform {\n  backend \"gcs\" {}\n}\n",
		// A root whose backend can't be read is still a root: planning it says why.
		"live/odd/main.tf":          "variable \"k\" {}\nterraform {\n  backend \"gcs\" {\n    bucket = var.k\n  }\n}\n",
		"modules/net/main.tf":       "variable \"cidr\" {}\n",
		"modules/partial/main.tf":   "terraform {\n  backend \"azurerm\" {}\n}\n",
		"live/vars/x.tfvars":        "a = 1\n",
		"live/.terraform/m/main.tf": azBackend,
	})
	got, err := findUnits(root, ".", true)
	if err != nil {
		t.Fatal(err)
	}
	want := []Unit{{Dir: "live/app"}, {Dir: "live/db"}, {Dir: "live/odd"}, {Dir: "live/tg", Terragrunt: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestPlainRoot(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  model.StateRef
		err   string
	}{
		{"azurerm", map[string]string{"main.tf": azBackend},
			model.StateRef{Backend: model.BackendAzureRM, Account: "sttfstate", Container: "tfstate", Key: "net/terraform.tfstate"}, ""},
		{"gcs json", map[string]string{"main.tf.json": `{"terraform": {"backend": {"gcs": {"bucket": "my-state", "prefix": "a/b"}}}}`},
			model.StateRef{Backend: model.BackendGCS, Bucket: "my-state", Key: "a/b"}, ""},
		{"gcs no prefix", map[string]string{"main.tf": "terraform {\n  backend \"gcs\" {\n    bucket = \"my-state\"\n  }\n}\n"},
			model.StateRef{Backend: model.BackendGCS, Bucket: "my-state"}, ""},
		{"tofu shadows tf", map[string]string{
			"main.tf":   azBackend,
			"main.tofu": strings.Replace(azBackend, "net/", "other/", 1),
		}, model.StateRef{Backend: model.BackendAzureRM, Account: "sttfstate", Container: "tfstate", Key: "other/terraform.tfstate"}, ""},
		{"none", map[string]string{"main.tf": "locals {}\n"}, model.StateRef{}, "no azurerm or gcs backend"},
		{"variable", map[string]string{"main.tf": "variable \"k\" {}\nterraform {\n  backend \"gcs\" {\n    bucket = \"b-1\"\n    prefix = var.k\n  }\n}\n"}, model.StateRef{}, "not a literal"},
		{"function", map[string]string{"main.tf": "terraform {\n  backend \"gcs\" {\n    bucket = lower(\"B-1\")\n  }\n}\n"}, model.StateRef{}, "not a literal"},
		{"template", map[string]string{"main.tf.json": `{"terraform": {"backend": {"gcs": {"bucket": "b-${local.x}"}}}}`}, model.StateRef{}, "not a literal"},
		{"s3", map[string]string{"main.tf": "terraform {\n  backend \"s3\" {\n    bucket = \"b\"\n  }\n}\n"}, model.StateRef{}, "not supported"},
		{"credentials", map[string]string{"main.tf": strings.Replace(azBackend, "use_azuread_auth     = true", "access_key = \"x\"", 1)}, model.StateRef{}, "not allowed"},
		{"two backends", map[string]string{"main.tf": azBackend, "b.tf": strings.Replace(azBackend, "net/", "x/", 1)}, model.StateRef{}, "more than one"},
		{"dotdot key", map[string]string{"main.tf": strings.Replace(azBackend, "net/", "teamA/../teamB/", 1)}, model.StateRef{}, `".." segment`},
		{"encoded key", map[string]string{"main.tf": strings.Replace(azBackend, "net/", "teamA%2F..%2FteamB/", 1)}, model.StateRef{}, "plain relative path"},
		{"leading slash", map[string]string{"main.tf": strings.Replace(azBackend, "net/", "/net/", 1)}, model.StateRef{}, "plain relative path"},
		{"bad account", map[string]string{"main.tf": strings.Replace(azBackend, "sttfstate", "evil.blob.core.windows.net", 1)}, model.StateRef{}, "not a valid account"},
		{"cloud", map[string]string{"main.tf": "terraform {\n  cloud {\n    organization = \"x\"\n  }\n}\n"}, model.StateRef{}, "cloud block"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{}
			for k, v := range c.files {
				files["u/"+k] = v
			}
			write(t, root, files)
			got, err := stateRef(context.Background(), root, Unit{Dir: "u"}, nil)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("want error containing %q, got %v (%+v)", c.err, err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestNoBackendIsErrNoBackend(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{"u/main.tf": "locals {}\n"})
	if _, err := stateRef(context.Background(), root, Unit{Dir: "u"}, nil); !errors.Is(err, ErrNoBackend) {
		t.Fatalf("got %v", err)
	}
}

func TestTerragruntUnit(t *testing.T) {
	const warn = `{"time":"x", "level":"warn", "msg":"mock outputs used"}` + "\n"
	cases := []struct {
		name     string
		files    map[string]string
		rendered string
		stderr   string
		renderer error
		want     model.StateRef
		err      string
	}{
		{"remote_state", nil,
			`{"remote_state":{"backend":"azurerm","config":{"storage_account_name":"sttfstate","container_name":"tfstate","key":"live/app/terraform.tfstate","use_azuread_auth":true},"generate":null}}`,
			warn, nil, model.StateRef{Backend: model.BackendAzureRM, Account: "sttfstate", Container: "tfstate", Key: "live/app/terraform.tfstate"}, ""},
		{"remote_state with partial backend block", map[string]string{"u/backend.tf": "terraform {\n  backend \"gcs\" {}\n}\n"},
			`{"remote_state":{"backend":"gcs","config":{"bucket":"st-1","prefix":"u","project":"p","location":"us"}}}`,
			"", nil, model.StateRef{Backend: model.BackendGCS, Bucket: "st-1", Key: "u"}, ""},
		{"generate", nil,
			`{"remote_state":null,"generate":{"provider":{"path":"provider.tf","contents":"provider \"google\" {}\n","disable":false},"backend":{"path":"backend.tf","contents":"terraform {\n  backend \"gcs\" {\n    bucket = \"st-1\"\n    prefix = \"units/fn\"\n  }\n}\n","disable":false}}}`,
			"", nil, model.StateRef{Backend: model.BackendGCS, Bucket: "st-1", Key: "units/fn"}, ""},
		{"disabled generate is ignored", nil,
			`{"generate":{"backend":{"path":"backend.tf","contents":"terraform {\n  backend \"gcs\" {\n    bucket = \"st-1\"\n  }\n}\n","disable":true}}}`,
			"", nil, model.StateRef{}, "no azurerm or gcs backend"},
		{"own files", map[string]string{"u/main.tf": azBackend}, `{}`, "", nil,
			model.StateRef{Backend: model.BackendAzureRM, Account: "sttfstate", Container: "tfstate", Key: "net/terraform.tfstate"}, ""},
		{"local source module", map[string]string{"modules/app/backend.tf": azBackend},
			`{"terraform":{"source":"../modules//app"}}`, "", nil,
			model.StateRef{Backend: model.BackendAzureRM, Account: "sttfstate", Container: "tfstate", Key: "net/terraform.tfstate"}, ""},
		{"error on stderr with exit 0", nil, `{"remote_state":{"backend":"gcs","config":{"bucket":"st-1"}}}`,
			`{"level":"error", "msg":"Call to unknown function"}` + "\n", nil, model.StateRef{}, "Call to unknown function"},
		{"plain text on stderr", nil, `{}`, "panic: boom\n", nil, model.StateRef{}, "unexpected output"},
		{"render fails", nil, ``, "", errors.New("exit status 1"), model.StateRef{}, "exit status 1"},
		{"not json", nil, `remote_state {}`, "", nil, model.StateRef{}, "not JSON"},
		{"unrendered template", nil, `{"remote_state":{"backend":"gcs","config":{"bucket":"st-1","prefix":"${get_env(\"X\")}"}}}`,
			"", nil, model.StateRef{}, "not a literal"},
		{"object value", nil, `{"remote_state":{"backend":"gcs","config":{"bucket":{"a":1}}}}`,
			"", nil, model.StateRef{}, "not a literal"},
		{"credential in remote_state", nil, `{"remote_state":{"backend":"azurerm","config":{"storage_account_name":"sttfstate","container_name":"tfstate","key":"k","sas_token":"x"}}}`,
			"", nil, model.StateRef{}, "not allowed"},
		{"generated backend not literal", nil, `{"generate":{"b":{"path":"b.tf","contents":"terraform {\n  backend \"gcs\" {\n    bucket = var.b\n  }\n}\n"}}}`,
			"", nil, model.StateRef{}, "not a literal"},
		{"two generated backends", nil, `{"generate":{"a":{"contents":"terraform {\n  backend \"gcs\" {\n    bucket = \"st-1\"\n  }\n}\n"},"b":{"contents":"terraform {\n  backend \"gcs\" {\n    bucket = \"st-2\"\n  }\n}\n"}}}`,
			"", nil, model.StateRef{}, "more than one generate"},
		{"remote_state conflicts with own backend", map[string]string{"u/main.tf": azBackend},
			`{"remote_state":{"backend":"gcs","config":{"bucket":"st-1"}}}`, "", nil, model.StateRef{}, "declares backend"},
		{"remote_state and generate disagree", nil,
			`{"remote_state":{"backend":"gcs","config":{"bucket":"st-1","prefix":"a"}},"generate":{"b":{"contents":"terraform {\n  backend \"gcs\" {\n    bucket = \"st-1\"\n    prefix = \"b\"\n  }\n}\n"}}}`,
			"", nil, model.StateRef{}, "different state locations"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{"u/terragrunt.hcl": ""}
			for k, v := range c.files {
				files[k] = v
			}
			write(t, root, files)
			r := &locatetest.Renderer{Units: map[string]locatetest.Output{
				"u": {Rendered: []byte(c.rendered), Stderr: []byte(c.stderr), Err: c.renderer},
			}}
			got, err := stateRef(context.Background(), root, Unit{Dir: "u", Terragrunt: true}, r)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("want error containing %q, got %v (%+v)", c.err, err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestTerragruntUnitNeedsRenderer(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{"u/terragrunt.hcl": ""})
	if _, err := stateRef(context.Background(), root, Unit{Dir: "u", Terragrunt: true}, nil); err == nil {
		t.Fatal("want an error")
	}
}

func TestStateRefRejectsEscapingUnitDir(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"../x", "/etc", "a/../../b"} {
		if _, err := stateRef(context.Background(), root, Unit{Dir: d}, nil); err == nil {
			t.Errorf("unit %q: want an error", d)
		}
	}
}

func TestScanStderr(t *testing.T) {
	ok := []string{"", "\n", `{"level":"info","msg":"x"}` + "\n" + `{"level":"warn","msg":"y"}`}
	for _, s := range ok {
		if err := ScanStderr([]byte(s)); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	bad := []string{`{"level":"error","msg":"x"}`, `{"level":"fatal","msg":"x"}`, `{"msg":"no level"}`, "ERROR something", `[1]`}
	for _, s := range bad {
		if err := ScanStderr([]byte(s)); !errors.Is(err, ErrRenderFailed) {
			t.Errorf("%q: want ErrRenderFailed, got %v", s, err)
		}
	}
}

func TestSanitizedEnv(t *testing.T) {
	got := SanitizedEnv([]string{"PATH=/bin", "TG_SOURCE=x", "TERRAGRUNT_IAM_ROLE=y", "TF_CLI_ARGS_plan=-lock=true", "HOME=/h"})
	if !reflect.DeepEqual(got, []string{"PATH=/bin", "HOME=/h"}) {
		t.Errorf("got %v", got)
	}
}

func TestPublicAPIIsWired(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{"u/main.tf": azBackend})
	units, err := FindUnits(root, "u", false)
	if err != nil || len(units) != 1 {
		t.Fatalf("FindUnits: %+v %v", units, err)
	}
	ref, err := StateRef(context.Background(), root, units[0], nil)
	if err != nil || ref.Account != "sttfstate" {
		t.Fatalf("StateRef: %+v %v", ref, err)
	}
}
