package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

// connCounter is an HTTP(S) proxy that answers nothing: it counts every
// connection a tool opens through it and closes it. Pointing HTTPS_PROXY and
// HTTP_PROXY at it makes any network attempt by OpenTofu visible.
type connCounter struct {
	ln    net.Listener
	conns atomic.Int32
}

func newConnCounter(t *testing.T) *connCounter {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &connCounter{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			c.conns.Add(1)
			_ = conn.Close()
		}
	}()
	return c
}

func (c *connCounter) url() string { return "http://" + c.ln.Addr().String() }

const mirrorUnit = `terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/app"
  }
  required_providers {
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}

resource "random_id" "x" {
  byte_length = 4
}
`

// Constitution III.3, with the real tools: a provider the catalog approves but
// the image's mirror doesn't hold makes `init` fail, and OpenTofu makes no
// network attempt to fetch it elsewhere. A proxy that counts connections
// stands in for the network; a control run without the platform's CLI
// configuration proves the same proxy does see OpenTofu's registry requests.
func TestMissingMirrorProviderFailsInitWithoutNetwork(t *testing.T) {
	tofu := testtools.Require(t, "tofu")
	tg := testtools.Require(t, "terragrunt")
	gl := testtools.Require(t, "gitleaks")
	ct := testtools.Require(t, "conftest")
	testtools.Require(t, "git")
	ctx := context.Background()

	// Control: without the platform CLI configuration, init goes to the
	// registry through the proxy.
	control := newConnCounter(t)
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "main.tf"), []byte(`terraform {
  required_providers {
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}
`), 0o600))
	cliCfg := filepath.Join(t.TempDir(), "plain.tfrc")
	must(t, os.WriteFile(cliCfg, []byte("disable_checkpoint = true\n"), 0o600))
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, tofu, "init", "-input=false", "-backend=false") // #nosec G204 -- the test's own tool and arguments
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "TF_CLI_CONFIG_FILE=" + cliCfg,
		"HTTPS_PROXY=" + control.url(), "HTTP_PROXY=" + control.url(), "TF_REGISTRY_DISCOVERY_RETRY=0", "TF_IN_AUTOMATION=1"}
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("the control init succeeded through a proxy that answers nothing:\n%s", out)
	}
	if control.conns.Load() == 0 {
		t.Fatal("the control init made no connection through the proxy, so the proxy can't show a network attempt")
	}

	// The platform: the same provider, approved by the catalog, missing from
	// the mirror.
	proxy := newConnCounter(t)
	blobs := memory.NewBlobStore()
	req, _ := json.Marshal(model.RunRequest{
		RunID: testRunID, Workspace: testWS, Operation: model.RunPlan, Scope: "app",
		HasBundle: true, CallerType: model.CallerDeveloper,
	})
	must(t, blobs.Put(ctx, model.RequestKey(testWS, testRunID), bytes.NewReader(req), true))
	must(t, blobs.Put(ctx, model.BundleKey(testWS, testRunID), bytes.NewReader(tarZst(t, map[string]string{"app/main.tf": mirrorUnit})), true))
	checker := &recordingChecker{check: SourceCheckFunc(sourcecheck.Check)}
	cfg := Config{
		Workspace: testWS, RunID: testRunID, Locations: testLocations,
		Catalog: model.ApprovedCatalog{Providers: []string{"hashicorp/random"}},
		Timeout: 3 * time.Minute, WorkDir: t.TempDir(),
		Tools:     Tools{Tofu: tofu, Terragrunt: tg, Gitleaks: gl, Conftest: ct},
		MirrorDir: t.TempDir(), // empty: the approved provider is not in it
		Environ:   []string{"HTTPS_PROXY=" + proxy.url(), "HTTP_PROXY=" + proxy.url()},
	}
	got, err := Run(ctx, cfg, Deps{
		Blobs: blobs, Identity: memory.NewRunnerIdentity(), Checker: checker, Locator: locatePackage{},
		Proc: OSProc{}, Scanner: redact.Gitleaks{Binary: gl, TempDir: t.TempDir()},
		Log: slog.New(slog.NewTextHandler(testWriter{t}, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !checker.ran {
		t.Fatal("the source check did not run")
	}
	if got.Status != model.StatusFailed || got.ExitCode == nil || *got.ExitCode != model.ExitError {
		t.Fatalf("outcome = %+v, want failed with exit 1: init must fail", got)
	}
	f := &fixture{t: t, blobs: blobs}
	text := ""
	for _, c := range f.chunksOf(model.ChunkPlanText) {
		text += c.Body
	}
	if !strings.Contains(text, "hashicorp/random") {
		t.Errorf("the failure does not name the missing provider:\n%s", text)
	}
	if n := proxy.conns.Load(); n != 0 {
		t.Fatalf("OpenTofu made %d network connection(s) for a provider missing from the mirror", n)
	}
}
