package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func azurermRoot(key string) string {
	return `terraform {
  backend "azurerm" {
    storage_account_name = "stpayments"
    container_name       = "tfstate"
    key                  = "` + key + `"
  }
}

output "key" {
  value = "` + key + `"
}
`
}

// plainRepo is a repository of plain OpenTofu roots and the modules they call,
// with no Terragrunt at all: the layout that failed with "no Terragrunt units".
var plainRepo = map[string]string{
	"live/app/main.tf":      azurermRoot("payments/app.tfstate"),
	"live/app/variables.tf": "variable \"name\" {\n  default = \"app\"\n}\n",
	"live/db/backend.tf":    azurermRoot("payments/db.tfstate"),
	"live/db/main.tf":       "module \"net\" {\n  source = \"../../modules/net\"\n}\n",
	// A module: OpenTofu files with no backend block.
	"modules/net/main.tf": "variable \"cidr\" {}\noutput \"cidr\" {\n  value = var.cidr\n}\n",
	// A module whose empty backend block is filled in by Terragrunt elsewhere.
	"modules/partial/main.tf": "terraform {\n  backend \"azurerm\" {}\n}\n",
	// Only data files: not a unit.
	"live/vars/common.tfvars": "name = \"x\"\n",
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, files)
	return root
}

func unitDirs(us []locate.Unit) []string {
	out := make([]string, len(us))
	for i, u := range us {
		out[i] = u.Dir
	}
	return out
}

func TestDiscoverFindsPlainRootsAndSkipsModules(t *testing.T) {
	root := writeTree(t, plainRepo)
	units, err := defaultLocator{}.FindUnits(root, ".", true)
	if err != nil {
		t.Fatalf("FindUnits on a repo of plain roots: %v", err)
	}
	want := []locate.Unit{{Dir: "live/app"}, {Dir: "live/db"}}
	if !reflect.DeepEqual(units, want) {
		t.Errorf("units = %+v, want %+v", units, want)
	}
}

func TestDiscoverMixedRepository(t *testing.T) {
	files := map[string]string{
		"tg/app/terragrunt.hcl": "terraform {\n  source = \"../../modules/partial\"\n}\n",
		// A Terragrunt unit with its own .tf files is still one Terragrunt unit.
		"tg/db/terragrunt.hcl": "",
		"tg/db/main.tf":        azurermRoot("payments/tgdb.tfstate"),
		// A root whose backend can't be read is still a root, so resolution can say why.
		"live/broken/main.tf": "terraform {\n  backend \"azurerm\" {\n    key = var.key\n  }\n}\n",
	}
	for k, v := range plainRepo {
		files[k] = v
	}
	root := writeTree(t, files)
	units, err := discoverUnits(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	want := []locate.Unit{
		{Dir: "live/app"}, {Dir: "live/broken"}, {Dir: "live/db"},
		{Dir: "tg/app", Terragrunt: true}, {Dir: "tg/db", Terragrunt: true},
	}
	if !reflect.DeepEqual(units, want) {
		t.Errorf("units = %+v\nwant    %+v", units, want)
	}
}

// On a Terragrunt-only tree the CLI's discovery must agree with package locate,
// so the fix changes nothing for the repositories that already worked.
func TestDiscoverMatchesLocateOnTerragruntTrees(t *testing.T) {
	root := writeTree(t, map[string]string{
		"root.hcl":                                "remote_state {}\n",
		"live/a/terragrunt.hcl":                   "",
		"live/a/main.tf":                          "resource \"null_resource\" \"a\" {}\n",
		"live/b/terragrunt.hcl":                   "",
		"live/b/c/terragrunt.hcl":                 "",
		"live/j/terragrunt.hcl.json":              "{}",
		"modules/m/main.tf":                       "variable \"x\" {}\n",
		"live/.terragrunt-cache/x/terragrunt.hcl": "",
	})
	got, err := discoverUnits(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	want, err := locate.FindUnits(root, ".", true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("discoverUnits = %v, locate.FindUnits = %v", got, want)
	}
}

func TestDiscoverScopeAndErrors(t *testing.T) {
	root := writeTree(t, plainRepo)
	units, err := discoverUnits(root, "live/db")
	if err != nil || !slices.Equal(unitDirs(units), []string{"live/db"}) {
		t.Errorf("scope live/db: %v %v", unitDirs(units), err)
	}
	if _, err := discoverUnits(root, "modules"); err == nil || !strings.Contains(err.Error(), "no units under modules") {
		t.Errorf("a directory of modules: %v", err)
	}
	for _, bad := range []string{"../x", "/etc", "live/app/main.tf", "nope"} {
		if _, err := discoverUnits(root, bad); err == nil {
			t.Errorf("scope %q accepted", bad)
		}
	}
}

func TestDiscoverDoesNotFollowSymlinks(t *testing.T) {
	outside := writeTree(t, map[string]string{"x/main.tf": azurermRoot("payments/x.tfstate")})
	root := writeTree(t, plainRepo)
	if err := os.Symlink(filepath.Join(outside, "x"), filepath.Join(root, "live", "link")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	units, err := discoverUnits(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(unitDirs(units), "live/link") {
		t.Errorf("followed a symlink out of the bundle: %v", unitDirs(units))
	}
}

func TestUnitsCommandListsPlainRoots(t *testing.T) {
	repo := makeRepo(t, plainRepo)
	ta := newTestApp(t, "http://127.0.0.1:1")
	ta.Locator = nil // production discovery
	if code := ta.run("units", repo); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if got := strings.Fields(ta.out.String()); !slices.Equal(got, []string{"live/app", "live/db"}) {
		t.Errorf("iac units printed %v", got)
	}
}

// TestPlanAllPlainRootsAgainstRealAPI is the reported bug end to end: `iac plan
// --all` on a repository of plain OpenTofu roots, against the real Plan API. Both
// roots are found, resolved to their workspace from their backend blocks, and sent
// as explicit units with all=false, so the runner plans exactly those directories.
func TestPlanAllPlainRootsAgainstRealAPI(t *testing.T) {
	r := newRealAPI(t)
	repo := makeRepo(t, plainRepo)
	ta := r.app(alice)
	shared := &syncBuffer{}
	ta.Stdout, ta.Stderr = shared, shared

	code := ta.run("plan", "--all", repo)
	out := shared.String()
	if code != ExitChanges {
		t.Fatalf("exit %d, want %d\n%s", code, ExitChanges, out)
	}
	for _, u := range []string{"live/app", "live/db"} {
		if !strings.Contains(out, "unit "+u+" -> workspace payments (from state location)") {
			t.Errorf("%s not resolved from its backend:\n%s", u, out)
		}
	}
	if strings.Contains(out, "modules/") {
		t.Errorf("a module was planned as a unit:\n%s", out)
	}
	runs := r.runs()
	if len(runs) != 1 || !slices.Equal(runs[0].Units, []string{"live/app", "live/db"}) || runs[0].All {
		t.Fatalf("runs %+v", runs)
	}
	r.runner.mu.Lock()
	reqs := r.runner.requests
	r.runner.mu.Unlock()
	if len(reqs) != 1 || reqs[0].All || !slices.Equal(reqs[0].Units, []string{"live/app", "live/db"}) || reqs[0].Operation != model.RunPlan {
		t.Errorf("runner request %+v", reqs)
	}
}
