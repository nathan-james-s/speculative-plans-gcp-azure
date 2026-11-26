// Package runner executes one run for one workspace: it reads the run's request
// and bundle from the workspace's blob prefix, passes the gates in
// contracts/runner.md in their fixed order, runs the operation read-only, and
// reports only through redacted output chunks ending in a status chunk.
//
// The runner has no record-store access (research.md R28). It trusts nothing in
// the bundle, and no Terragrunt or OpenTofu process starts before the source
// check passes, because `terragrunt render` executes code (research.md R3).
package runner

import (
	"context"
	"log/slog"
	"regexp"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// SourceChecker is the static source check (package sourcecheck).
type SourceChecker interface {
	Check(root string, catalog model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error)
}

// SourceCheckFunc adapts a function such as sourcecheck.Check.
type SourceCheckFunc func(root string, catalog model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error)

// Check implements SourceChecker.
func (f SourceCheckFunc) Check(root string, catalog model.ApprovedCatalog, opts sourcecheck.Options) (sourcecheck.Result, error) {
	return f(root, catalog, opts)
}

// Locator finds units and their real state locations (package locate).
type Locator interface {
	FindUnits(root, scope string, all bool) ([]locate.Unit, error)
	StateRef(ctx context.Context, root string, unit locate.Unit, r locate.Renderer) (model.StateRef, error)
}

// Config is everything the runner knows about its workspace and environment. The
// platform's deployment sets it; nothing in it comes from the bundle.
type Config struct {
	Workspace string
	RunID     string
	// Locations are the state locations registered to this workspace. The
	// runner denies a unit whose state is anywhere else.
	Locations []model.StateLocation
	// Credentials maps a tool environment variable to the name of a third-party
	// secret this workspace may load.
	Credentials map[string]string
	Catalog     model.ApprovedCatalog
	Timeout     time.Duration
	// WorkDir is an empty directory on a temporary filesystem. Everything the
	// run writes goes under it and is discarded at exit.
	WorkDir string
	Tools   Tools
	// MirrorDir is the provider filesystem mirror baked into the image.
	MirrorDir string
	// PolicyDir holds the adopter's plan policy. Empty means no policy. A set
	// directory that is missing, unreadable, or holds no policy fails the run
	// when PolicyBlocking is on, and is reported as skipped otherwise.
	PolicyDir string
	// PolicyArchive, when set, is the adopter's policy archive in platform
	// blob storage, evaluated instead of PolicyDir (policyarchive.go). One
	// that is missing, doesn't match its SHA-256, or can't be unpacked is
	// treated like an unusable PolicyDir.
	PolicyArchive *PolicyArchive
	// PolicyBlocking makes a policy failure deny the run, and a policy that
	// can't be evaluated fail it.
	PolicyBlocking bool
	// Environ is the runner's own environment; only PassThrough variables are
	// copied from it to tools.
	Environ      []string
	BundleLimits BundleLimits
	TextLimit    int
}

// Deps are the runner's collaborators. Blobs, Secrets, and Identity come from
// wire.RunnerHost; there is deliberately no record store or dispatcher.
type Deps struct {
	Blobs iface.BlobStore
	// Secrets may be nil when the workspace maps no third-party credentials.
	Secrets  iface.SecretStore
	Identity iface.RunnerIdentity
	Checker  SourceChecker
	Locator  Locator
	// Proc starts every tool process.
	Proc ProcRunner
	// Scanner is the secondary secret scan (redact.Gitleaks in production).
	Scanner redact.Scanner
	// ChownTree, when set, hands the extracted bundle and run directories to the
	// tool user. Production sets it when a tool user is configured.
	ChownTree func(dir string) error
	// StateCopies is set only by the dev harness on the memory host, which has
	// no real backend (dev.go). Production never sets it.
	StateCopies StateCopies
	Log         *slog.Logger
}

// StateCopies stands in for real state backends on the memory host. When it is
// set, a unit (or a dependency read from state) whose state exists is planned
// on an in-run local backend holding a copy of that state, so the plan reads
// state exactly as it would from a real backend, and nothing is written back.
type StateCopies interface {
	// Read returns the state object at ref. The runner calls it only for a ref
	// that has passed the location rule and that the identity reported as
	// existing.
	Read(ctx context.Context, ref model.StateRef) ([]byte, error)
}

// runIDPattern accepts run IDs that are safe as one blob-key segment. The API
// issues sortable unique IDs (data-model.md); this is deliberately stricter than
// any of them needs.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{7,63}$`)

// ValidRunID reports whether id is a well-formed run ID.
func ValidRunID(id string) bool { return runIDPattern.MatchString(id) }
