package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// Settings are the runner-specific parts of the job environment, which the
// platform's deployment sets per workspace. They are not secrets.
//
//	SPECPLAN_STATE_LOCATIONS           JSON array of model.StateLocation (required)
//	SPECPLAN_THIRD_PARTY_CREDENTIALS   JSON object: tool variable -> secret name
//	SPECPLAN_RUN_TIMEOUT               Go duration, default 30m
//	SPECPLAN_PLAN_POLICY_DIR           default /opt/specplan/policies/plan
//	SPECPLAN_PLAN_POLICY_BLOCKING      "true" makes a policy failure deny the run
//	SPECPLAN_PLAN_POLICY_ARCHIVE       blob key of the adopter's policy archive
//	                                   (policy/<name>.tar.gz); evaluated instead
//	                                   of the policy directory when set
//	SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256  its SHA-256, required with it
//	SPECPLAN_PROVIDER_MIRROR           default /opt/specplan/providers
//	SPECPLAN_TOOL_UID, SPECPLAN_TOOL_GID  non-root user for untrusted tools
//	SPECPLAN_TOFU, SPECPLAN_TERRAGRUNT, SPECPLAN_CONFTEST, SPECPLAN_GITLEAKS
//	                                   tool paths, default /usr/local/bin/<name>
type Settings struct {
	Locations      []model.StateLocation
	Credentials    map[string]string
	Timeout        time.Duration
	PolicyDir      string
	PolicyArchive  *PolicyArchive
	PolicyBlocking bool
	MirrorDir      string
	ToolUser       *ToolUser
	Tools          Tools
}

// LoadSettings reads Settings from the environment.
func LoadSettings(getenv func(string) string) (Settings, error) {
	get := func(name, def string) string {
		if v := strings.TrimSpace(getenv("SPECPLAN_" + name)); v != "" {
			return v
		}
		return def
	}
	s := Settings{
		Credentials: map[string]string{},
		PolicyDir:   get("PLAN_POLICY_DIR", "/opt/specplan/policies/plan"),
		MirrorDir:   get("PROVIDER_MIRROR", "/opt/specplan/providers"),
		Tools: Tools{
			Tofu:       get("TOFU", "/usr/local/bin/tofu"),
			Terragrunt: get("TERRAGRUNT", "/usr/local/bin/terragrunt"),
			Conftest:   get("CONFTEST", "/usr/local/bin/conftest"),
			Gitleaks:   get("GITLEAKS", "/usr/local/bin/gitleaks"),
		},
	}
	locs := get("STATE_LOCATIONS", "")
	if locs == "" {
		return s, fmt.Errorf("SPECPLAN_STATE_LOCATIONS is required")
	}
	if err := json.Unmarshal([]byte(locs), &s.Locations); err != nil {
		return s, fmt.Errorf("SPECPLAN_STATE_LOCATIONS: invalid JSON: %w", err)
	}
	if v := get("THIRD_PARTY_CREDENTIALS", ""); v != "" {
		if err := json.Unmarshal([]byte(v), &s.Credentials); err != nil {
			return s, fmt.Errorf("SPECPLAN_THIRD_PARTY_CREDENTIALS: invalid JSON: %w", err)
		}
	}
	for k := range s.Credentials {
		if ForbiddenCredential(k) {
			return s, fmt.Errorf("SPECPLAN_THIRD_PARTY_CREDENTIALS: %q may not be set for tools: it steers the tools or cloud authentication", k)
		}
	}
	d, err := time.ParseDuration(get("RUN_TIMEOUT", "30m"))
	if err != nil || d <= 0 {
		return s, fmt.Errorf("SPECPLAN_RUN_TIMEOUT: want a positive duration such as 30m")
	}
	s.Timeout = d
	switch get("PLAN_POLICY_BLOCKING", "false") {
	case "true":
		s.PolicyBlocking = true
	case "false":
	default:
		return s, fmt.Errorf("SPECPLAN_PLAN_POLICY_BLOCKING must be true or false")
	}
	archive, err := loadPolicyArchive(get("PLAN_POLICY_ARCHIVE", ""), get("PLAN_POLICY_ARCHIVE_SHA256", ""))
	if err != nil {
		return s, err
	}
	s.PolicyArchive = archive
	uid, gid := get("TOOL_UID", ""), get("TOOL_GID", "")
	if uid != "" || gid != "" {
		u, err1 := strconv.ParseUint(uid, 10, 32)
		g, err2 := strconv.ParseUint(gid, 10, 32)
		if err1 != nil || err2 != nil || u == 0 || g == 0 {
			return s, fmt.Errorf("SPECPLAN_TOOL_UID and SPECPLAN_TOOL_GID must both be non-zero numbers")
		}
		s.ToolUser = &ToolUser{UID: uint32(u), GID: uint32(g)}
	}
	for _, p := range []string{s.Tools.Tofu, s.Tools.Terragrunt, s.Tools.Conftest, s.Tools.Gitleaks, s.MirrorDir, s.PolicyDir} {
		if !filepath.IsAbs(p) {
			return s, fmt.Errorf("tool, mirror, and policy paths must be absolute, got %q", p)
		}
	}
	return s, nil
}

// CheckPrivileges refuses settings that would run untrusted Terragrunt and
// OpenTofu as root: a runner whose effective user is root must have a tool user
// configured (contracts/runner.md, "Tools run as a non-root user"). A runner
// that is not root runs the tools as its own user, which is how the dev harness
// and local runs work. euid is os.Geteuid(), injected for tests.
func (s Settings) CheckPrivileges(euid int) error {
	if euid == 0 && s.ToolUser == nil {
		return errors.New("the runner is running as root and no tool user is configured: set SPECPLAN_TOOL_UID and SPECPLAN_TOOL_GID to a non-root user, so untrusted tools never run as root")
	}
	return nil
}

// locatePackage adapts package locate to Locator.
type locatePackage struct{}

func (locatePackage) FindUnits(root, scope string, all bool) ([]locate.Unit, error) {
	return locate.FindUnits(root, scope, all)
}

func (locatePackage) StateRef(ctx context.Context, root string, u locate.Unit, r locate.Renderer) (model.StateRef, error) {
	return locate.StateRef(ctx, root, u, r)
}

// Production returns the configuration and collaborators for a real run: the
// real source check and location extraction, the operating system's processes,
// and gitleaks. host must come from wire.RunnerHost.
func Production(host iface.Host, s Settings, catalog model.ApprovedCatalog, workspace, runID, workDir string, environ []string, log *slog.Logger) (Config, Deps) {
	cfg := Config{
		Workspace:      workspace,
		RunID:          runID,
		Catalog:        catalog,
		Locations:      s.Locations,
		Credentials:    s.Credentials,
		Timeout:        s.Timeout,
		WorkDir:        workDir,
		Tools:          s.Tools,
		MirrorDir:      s.MirrorDir,
		PolicyDir:      s.PolicyDir,
		PolicyArchive:  s.PolicyArchive,
		PolicyBlocking: s.PolicyBlocking,
		Environ:        environ,
	}
	deps := Deps{
		Blobs:    host.Blobs,
		Secrets:  host.Secrets,
		Identity: host.Identity,
		Checker:  SourceCheckFunc(sourcecheck.Check),
		Locator:  locatePackage{},
		Proc:     OSProc{ToolUser: s.ToolUser},
		Scanner:  redact.Gitleaks{Binary: s.Tools.Gitleaks, TempDir: filepath.Join(workDir, "scratch")},
		Log:      log,
	}
	if s.ToolUser != nil {
		deps.ChownTree = chownTree(s.ToolUser.UID, s.ToolUser.GID)
	}
	return cfg, deps
}

// chownTree gives a directory tree to the tool user. It works through an
// os.Root, so nothing in the tree can redirect it outside, and never follows a
// link.
func chownTree(uid, gid uint32) func(string) error {
	return func(dir string) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		defer root.Close()
		return fs.WalkDir(root.FS(), ".", func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return root.Lchown(p, int(uid), int(gid))
		})
	}
}
