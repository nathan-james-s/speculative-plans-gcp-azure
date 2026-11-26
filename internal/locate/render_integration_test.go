package locate

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// These tests run the real terragrunt binary, with no cloud credentials, against
// the allowed source-check corpus. They prove the extraction works on what render
// actually prints, and that render's exit code is not what ScanStderr relies on.

func needTerragrunt(t *testing.T) string {
	t.Helper()
	if testing.Short() && !testtools.Required() {
		t.Skip("runs terragrunt")
	}
	return testtools.Require(t, "terragrunt")
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		b, err := os.ReadFile(p) //nolint:gosec // test copies its own fixture tree
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600) //nolint:gosec // target is under the test's temp dir
	})
	if err != nil {
		t.Fatal(err)
	}
}

// fixture copies an allowed corpus fixture, runs the source check on it, and
// only then gives it minimal git metadata, as the runner does, so get_repo_root
// works and the check never sees .git.
func fixture(t *testing.T, name string, catalog model.ApprovedCatalog, opts sourcecheck.Options) string {
	t.Helper()
	root := t.TempDir()
	copyTree(t, filepath.Join("../../tests/sourcecheck-corpus/allowed", name), root)
	res, err := sourcecheck.Check(root, catalog, opts)
	if err != nil || !res.OK() {
		t.Fatalf("the fixture must pass the source check first: %v %+v", err, res.Findings)
	}
	if git, err := exec.LookPath("git"); err == nil {
		cmd := exec.Command(git, "init", "-q", root) //nolint:gosec // git from PATH in a test
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}
	return root
}

func renderer(t *testing.T, bin string) ExecRenderer {
	home := t.TempDir()
	return ExecRenderer{Binary: bin, Env: []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
	}}
}

func TestExecRendererOnCorpus(t *testing.T) {
	bin := needTerragrunt(t)
	cases := []struct {
		fixture string
		unit    string
		want    model.StateRef
	}{
		{"tg-remote-state-azurerm", "live/dev/app",
			model.StateRef{Backend: model.BackendAzureRM, Account: "sttfstateexample", Container: "tfstate", Key: "live/dev/app/terraform.tfstate"}},
		{"tg-remote-state-azurerm", "live/prod/app",
			model.StateRef{Backend: model.BackendAzureRM, Account: "sttfstateexample", Container: "tfstate", Key: "live/prod/app/terraform.tfstate"}},
		{"tg-generate-backend-gcs", "units/fn",
			model.StateRef{Backend: model.BackendGCS, Bucket: "example-tfstate", Key: "units/fn"}},
		{"tg-dependency-mocks", "live/app",
			model.StateRef{Backend: model.BackendGCS, Bucket: "example-tfstate", Key: "live/app"}},
	}
	for _, c := range cases {
		t.Run(c.fixture+"/"+c.unit, func(t *testing.T) {
			root := fixture(t, c.fixture, model.ApprovedCatalog{
				Providers:     []string{"hashicorp/azurerm", "hashicorp/random", "hashicorp/google", "hashicorp/archive", "hashicorp/http"},
				ModuleSources: []string{"github.com/example-org/", "registry.opentofu.org/example-org"},
				DataHTTPHosts: []string{"api.example.com"},
				EnvAllowlist:  []string{"DEPLOY_REGION"},
			}, sourcecheck.Options{SameWorkspace: func(d string) bool { return !strings.HasPrefix(d, "other-ws/") }})
			units, err := findUnits(root, c.unit, false)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			got, err := stateRef(ctx, root, units[0], renderer(t, bin))
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// TestExecRendererReportsErrors shows that an evaluation error fails extraction
// through stderr, whatever the exit code.
func TestExecRendererReportsErrors(t *testing.T) {
	bin := needTerragrunt(t)
	root := t.TempDir()
	write(t, root, map[string]string{"u/terragrunt.hcl": "locals {\n  x = nosuchfn()\n}\nremote_state {\n  backend = \"gcs\"\n  config = {\n    bucket = \"st-1\"\n  }\n}\n"})
	r := renderer(t, bin)
	rendered, stderr, runErr := r.Render(context.Background(), root, "u")
	scanErr := ScanStderr(stderr)
	if scanErr == nil {
		t.Fatalf("ScanStderr missed the error; exit error %v; stdout %s; stderr %s", runErr, rendered, stderr)
	}
	if _, err := stateRef(context.Background(), root, Unit{Dir: "u", Terragrunt: true}, r); err == nil {
		t.Fatal("stateRef must fail")
	}
}
