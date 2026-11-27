package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
)

// The dev harness: the real runner pipeline inside the Plan API's process on the
// memory host (`make dev`, tests/e2e). On a real host the deployment configures
// one runner job per workspace and the host starts it for each dispatch; here
// DevHarness plays both parts. It is never used on a real host: cmd/planapi
// builds it only when SPECPLAN_HOST=memory, and the memory host is the only one
// that runs a dispatch in process.

// DevStates stands in for real state backends: a directory of state files that
// answers the runner identity's StateExists and gives the runner a copy of each
// state to plan against. Nothing ever writes to it.
//
// A state lives at <backend>/<store>/<key>/state.json under Dir:
//
//	gcs/<bucket>/<prefix>/state.json
//	azurerm/<account>/<container>/<key>/state.json
type DevStates struct {
	Dir string
}

// StatePath returns the file of ref's state, relative to the directory, or
// false when ref can't be mapped to a clean relative path.
func StatePath(ref model.StateRef) (string, bool) {
	var parts []string
	switch ref.Backend {
	case model.BackendGCS:
		parts = []string{"gcs", ref.Bucket, ref.Key}
	case model.BackendAzureRM:
		parts = []string{"azurerm", ref.Account, ref.Container, ref.Key}
	default:
		return "", false
	}
	for _, p := range parts {
		p = strings.Trim(p, "/")
		if p == "" || strings.ContainsAny(p, "\\\x00") || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
			return "", false
		}
	}
	return path.Join(append(parts, "state.json")...), true
}

func (s DevStates) read(ref model.StateRef) ([]byte, error) {
	rel, ok := StatePath(ref)
	if !ok {
		return nil, fs.ErrNotExist
	}
	root, err := os.OpenRoot(s.Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.FromSlash(rel))
}

// Read implements StateCopies.
func (s DevStates) Read(_ context.Context, ref model.StateRef) ([]byte, error) {
	return s.read(ref)
}

// StateExists implements iface.RunnerIdentity.
func (s DevStates) StateExists(_ context.Context, ref model.StateRef) (bool, error) {
	if s.Dir == "" {
		return false, nil
	}
	_, err := s.read(ref)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// PrepareAzure implements iface.RunnerIdentity: no cloud, no credentials.
func (DevStates) PrepareAzure(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

// PrepareGCP implements iface.RunnerIdentity: no cloud, no credentials.
func (DevStates) PrepareGCP(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

// DevIdentity is what the dev harness needs from its stand-in for a workspace
// identity and its backends.
type DevIdentity interface {
	iface.RunnerIdentity
	StateCopies
}

// DevHarness runs each dispatched run with the production pipeline, the way a
// workspace's runner job would.
type DevHarness struct {
	Blobs iface.BlobStore
	// Secrets holds the third-party credentials workspaces map.
	Secrets iface.SecretStore
	// States answers state existence and supplies state copies.
	States DevIdentity
	// Workspace returns a workspace's registration, which on a real host
	// Terraform turns into the runner job's settings.
	Workspace func(ctx context.Context, name string) (model.Workspace, error)
	// Settings are the tool paths, mirror, policy, and default time limit. The
	// state locations and credential mapping come from the workspace.
	Settings Settings
	Catalog  model.ApprovedCatalog
	// WorkRoot holds each run's working directory, which is removed when the run
	// ends. Empty means the system temporary directory.
	WorkRoot string
	// RunClaim reports whether a workspace's runners claim each run before
	// reading it: true when the workspace's warm runner is on (DevWarm), as
	// SPECPLAN_RUN_CLAIM is on a real host. Nil means no workspace's do.
	RunClaim func(workspace string) bool
	// JobClaims, when set, is where the job's claims are created instead of
	// Blobs. Tests use it to make a job's claim fail.
	JobClaims iface.BlobStore
	// ClaimRetry is the wait before a held run's second claim attempt
	// (ClaimHeld); zero means one second.
	ClaimRetry time.Duration
	// BeforeRemove, for tests only, is called with each run's ID and working
	// directory once the pipeline is done with it and before the directory is
	// removed, so that a test can check what the run left there (its state
	// copies, for one), which is gone by the time the run's result is read.
	// It is called only inside a test binary (testing.Testing): nothing
	// outside tests sets it (cmd/planapi does not, and no setting or variable
	// does), and a deployed runner does not use the dev harness at all.
	BeforeRemove func(runID, workDir string)
	Log          *slog.Logger
}

func (h *DevHarness) log() *slog.Logger {
	if h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}

// Run executes one dispatched run, as the workspace's job would. Its signature
// is wire.RunHandler's. When the workspace's runners claim runs, it claims the
// run first, and returns without reading anything of it when another runner
// has it or the claim failed.
func (h *DevHarness) Run(ctx context.Context, workspace, runID string) {
	if h.claims(workspace) {
		c, err := h.jobClaimer(workspace, runID)
		if err == nil {
			err = c.Claim(ctx, runID)
		}
		if !h.claimed(workspace, runID, err) {
			return
		}
	}
	h.execute(ctx, workspace, runID)
}

// RunHeld executes one run whose dispatch message the job execution holds
// (memory.Dispatcher.SetJobHold), as an Azure job execution does. When the
// workspace's runners claim runs, it claims the run and then deletes the
// message (ClaimHeld); a claim that fails for a reason other than another
// runner holding it leaves the message, which comes back for another
// execution. Otherwise it deletes the message first, and runs nothing if that
// fails. Its signature is memory.HeldRunHandler's.
func (h *DevHarness) RunHeld(ctx context.Context, workspace, runID string, del func(context.Context) error) {
	if !h.claims(workspace) {
		if err := del(ctx); err != nil {
			h.log().Error("dev harness: deleting the dispatch message failed; the run is not executed", "run_id", runID, "error", err)
			return
		}
		h.execute(ctx, workspace, runID)
		return
	}
	c, err := h.jobClaimer(workspace, runID)
	if err == nil {
		err = ClaimHeld(ctx, c, runID, del, h.ClaimRetry, h.log())
	}
	if h.claimed(workspace, runID, err) {
		h.execute(ctx, workspace, runID)
	}
}

func (h *DevHarness) claims(workspace string) bool {
	return h.RunClaim != nil && h.RunClaim(workspace)
}

func (h *DevHarness) jobClaimer(workspace, runID string) (*Claimer, error) {
	nonce, err := NewNonce()
	if err != nil {
		return nil, err
	}
	blobs := h.Blobs
	if h.JobClaims != nil {
		blobs = h.JobClaims
	}
	return &Claimer{Blobs: blobs, Workspace: workspace, Executor: model.ExecutorJob, Nonce: nonce,
		Instance: "dev-job-" + runID, StartedAt: time.Now()}, nil
}

// claimed logs a job's claim outcome and reports whether the run is its own.
func (h *DevHarness) claimed(workspace, runID string, err error) bool {
	log := h.log()
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrClaimTaken):
		log.Info("dev harness: another runner has the run", "workspace", workspace, "run_id", runID)
	case errors.Is(err, ErrRunLeft):
		log.Error("dev harness: the claim failed; the message is left on the queue", "workspace", workspace, "run_id", runID, "error", err)
	default:
		log.Error("dev harness: the claim failed; the run is not executed here", "workspace", workspace, "run_id", runID, "error", err)
	}
	return false
}

// execute runs the pipeline for a run this process may execute: one dispatched
// with no claim, or one it has claimed.
func (h *DevHarness) execute(ctx context.Context, workspace, runID string) {
	log := h.log()
	ws, err := h.Workspace(ctx, workspace)
	if err != nil {
		log.Error("dev harness: unknown workspace", "workspace", workspace, "run_id", runID, "error", err)
		h.fail(ctx, workspace, runID, "The dev harness has no registration for this workspace.")
		return
	}
	s := h.Settings
	s.Locations = ws.StateLocations
	s.Credentials = ws.ThirdPartyCredentials
	if ws.RunTimeout > 0 {
		s.Timeout = ws.RunTimeout
	}
	if s.Timeout <= 0 {
		s.Timeout = model.DefaultRunTimeout
	}
	workDir, err := os.MkdirTemp(h.WorkRoot, "run-")
	if err != nil {
		log.Error("dev harness: creating the working directory", "error", err)
		h.fail(ctx, workspace, runID, "The dev harness could not create a working directory.")
		return
	}
	defer func() {
		if h.BeforeRemove != nil && testing.Testing() {
			h.BeforeRemove(runID, workDir)
		}
		if err := os.RemoveAll(workDir); err != nil {
			log.Error("dev harness: removing the working directory", "error", err)
		}
	}()
	if s.MirrorDir == "" {
		// No provider mirror: only built-in providers can be planned, and nothing
		// is ever downloaded.
		s.MirrorDir = filepath.Join(workDir, "mirror")
		if err := os.Mkdir(s.MirrorDir, 0o755); err != nil { // #nosec G301 -- the tool user reads it
			h.fail(ctx, workspace, runID, "The dev harness could not prepare the provider mirror.")
			return
		}
	}
	host := iface.Host{Blobs: h.Blobs, Secrets: h.Secrets, Identity: h.States}
	cfg, deps := Production(host, s, h.Catalog, workspace, runID, workDir, nil, log.With("component", "runner"))
	deps.StateCopies = h.States
	if _, err := Run(ctx, cfg, deps); err != nil {
		log.Error("dev harness: the run's status could not be reported", "run_id", runID, "error", err)
	}
}

// fail reports a run the harness could not start, so the API doesn't wait for
// the run's time limit.
func (h *DevHarness) fail(ctx context.Context, workspace, runID string, note string) {
	if !ValidRunID(runID) {
		return
	}
	w := &chunkWriter{blobs: h.Blobs, workspace: workspace, runID: runID, scrub: redact.NewScrubber()}
	one := model.ExitError
	_ = w.write(ctx, model.ChunkPlanText, "", note)
	_ = w.writeJSON(ctx, model.ChunkStatus, "", model.RunOutcome{Status: model.StatusFailed, ExitCode: &one})
}

// DevSettings reads the dev harness's tool settings from the environment. Tool
// paths default to the tools on PATH, there is no provider mirror unless one is
// named, and the plan policy is policies/plan when run from the repository root.
//
//	SPECPLAN_TOFU, SPECPLAN_TERRAGRUNT, SPECPLAN_CONFTEST, SPECPLAN_GITLEAKS
//	SPECPLAN_PROVIDER_MIRROR, SPECPLAN_PLAN_POLICY_DIR, SPECPLAN_RUN_TIMEOUT
func DevSettings(getenv func(string) string) (Settings, error) {
	get := func(name string) string { return strings.TrimSpace(getenv("SPECPLAN_" + name)) }
	tool := func(env, name string) string {
		if v := get(env); v != "" {
			return v
		}
		if p, err := exec.LookPath(name); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
		}
		return "/usr/local/bin/" + name
	}
	s := Settings{
		Tools: Tools{
			Tofu:       tool("TOFU", "tofu"),
			Terragrunt: tool("TERRAGRUNT", "terragrunt"),
			Conftest:   tool("CONFTEST", "conftest"),
			Gitleaks:   tool("GITLEAKS", "gitleaks"),
		},
		MirrorDir: get("PROVIDER_MIRROR"),
		PolicyDir: get("PLAN_POLICY_DIR"),
		Timeout:   model.DefaultRunTimeout,
	}
	if s.PolicyDir == "" {
		if abs, err := filepath.Abs(filepath.Join("policies", "plan")); err == nil {
			if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
				s.PolicyDir = abs
			}
		}
	}
	if v := get("RUN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return s, fmt.Errorf("SPECPLAN_RUN_TIMEOUT: want a positive duration such as 30m")
		}
		s.Timeout = d
	}
	for _, p := range []string{s.Tools.Tofu, s.Tools.Terragrunt, s.Tools.Conftest, s.Tools.Gitleaks, s.MirrorDir, s.PolicyDir} {
		if p != "" && !filepath.IsAbs(p) {
			return s, fmt.Errorf("tool, mirror, and policy paths must be absolute, got %q", p)
		}
	}
	return s, nil
}
