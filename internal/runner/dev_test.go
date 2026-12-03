package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// BeforeRemove sees a run's working directory, in the harness's work root,
// after the pipeline is done with it and before it is removed; the directory
// is removed all the same. The run here has no request, so the pipeline stops
// early, which is enough: the hook is about the directory, not the plan.
func TestDevHarnessBeforeRemoveSeesTheRunDirectory(t *testing.T) {
	root := t.TempDir()
	blobs := memory.NewBlobStore()
	var seen []string
	h := &DevHarness{
		Blobs:   blobs,
		Secrets: memory.NewSecretStore(nil),
		States:  DevStates{},
		Workspace: func(context.Context, string) (model.Workspace, error) {
			return model.Workspace{Name: "payments-dev"}, nil
		},
		WorkRoot: root,
		BeforeRemove: func(runID, workDir string) {
			if runID != "run-0000000001" {
				t.Errorf("run ID %q", runID)
			}
			if filepath.Dir(workDir) != root {
				t.Errorf("working directory %s is not in the work root %s", workDir, root)
			}
			if fi, err := os.Stat(workDir); err != nil || !fi.IsDir() {
				t.Errorf("the working directory is already gone: %v", err)
			}
			// What the harness put there for the run: no provider mirror was
			// named, so an empty one.
			if _, err := os.Stat(filepath.Join(workDir, "mirror")); err != nil {
				t.Errorf("the run's mirror directory: %v", err)
			}
			seen = append(seen, workDir)
		},
	}
	h.Run(context.Background(), "payments-dev", "run-0000000001")
	if len(seen) != 1 {
		t.Fatalf("BeforeRemove called %d times, want once", len(seen))
	}
	if _, err := os.Stat(seen[0]); !os.IsNotExist(err) {
		t.Errorf("the working directory was left behind: %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("work root holds %v (%v)", entries, err)
	}
}
