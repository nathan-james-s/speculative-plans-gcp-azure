package sourcecheck

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// TestRootOraclesAreRealInTerragrunt renders two of the denied root-oracle
// fixtures with real Terragrunt, in a git repository as the runner prepares one,
// and shows that Terragrunt takes the arm the old check never looked at: the
// generate block is enabled and the source is the remote one. The check refuses
// both whatever the root is.
func TestRootOraclesAreRealInTerragrunt(t *testing.T) {
	if testing.Short() && !testtools.Required() {
		t.Skip("runs terragrunt")
	}
	bin := testtools.Require(t, "terragrunt")
	git := testtools.Require(t, "git")
	cases := []struct {
		fixture string
		rule    string
		check   func(t *testing.T, cfg renderedConfig)
	}{
		{"tg-root-oracle-generate-disable", rules.TFDataExternal, func(t *testing.T, cfg renderedConfig) {
			g, ok := cfg.Generate["x"]
			if !ok || g.Disable {
				t.Errorf("terragrunt would not generate the file: %+v", cfg.Generate)
			}
		}},
		{"tg-root-oracle-source", rules.ModuleSource, func(t *testing.T, cfg renderedConfig) {
			if cfg.Terraform.Source != "git::https://anyhost.example/x.git" {
				t.Errorf("terragrunt uses source %q", cfg.Terraform.Source)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			root := t.TempDir()
			copyDir(t, filepath.Join(corpus, "denied", c.fixture), root)
			res, err := Check(root, corpusCatalog, corpusOptions)
			if err != nil {
				t.Fatal(err)
			}
			if !hasRule(res.Findings, c.rule) {
				t.Fatalf("want a %s finding, got:%s", c.rule, describe(res.Findings))
			}
			home := t.TempDir()
			env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, "cache")}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			initCmd := exec.CommandContext(ctx, git, "init", "-q", root) //nolint:gosec // git from PATH in a test
			initCmd.Env = env
			if out, err := initCmd.CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			cmd := exec.CommandContext(ctx, bin, "render", "--format", "json", "--no-dependency-outputs", //nolint:gosec // terragrunt from PATH in a test
				"--non-interactive", "--no-color", "--no-hooks", "--no-auto-init")
			cmd.Dir = root
			cmd.Env = env
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("terragrunt render: %v", err)
			}
			var cfg renderedConfig
			if err := json.Unmarshal(out, &cfg); err != nil {
				t.Fatalf("render output: %v\n%s", err, out)
			}
			c.check(t, cfg)
		})
	}
}

type renderedConfig struct {
	Generate map[string]struct {
		Disable bool `json:"disable"`
	} `json:"generate"`
	Terraform struct {
		Source string `json:"source"`
	} `json:"terraform"`
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		b, err := os.ReadFile(p) //nolint:gosec // the test copies its own corpus
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600) //nolint:gosec // target is under the test's temp dir
	})
	if err != nil {
		t.Fatal(err)
	}
}
