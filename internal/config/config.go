// Package config loads process configuration from the environment. Terraform sets
// these variables on the API and runner. Nothing here is a secret: credentials come
// from the host's identity, never from configuration.
package config

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// HostKind selects the cloud implementation.
type HostKind string

const (
	HostAzure  HostKind = "azure"
	HostGCP    HostKind = "gcp"
	HostMemory HostKind = "memory" // local dev and tests only
)

// Limits are the per-caller defaults; assignments may set tighter quotas.
type Limits struct {
	RequestsPerMinute int
	MaxConcurrentRuns int
	MaxFileBytes      int64
	MaxBundleBytes    int64
	// ServiceMaxConcurrentPerWorkspace is how many service-caller runs may be
	// unfinished at once in one workspace, across all service callers
	// (SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE, default 3). Keep it below the
	// workspace runner's concurrent execution limit so interactive runs always have
	// room; the deployment roots check that. Zero or less turns the shared cap off.
	ServiceMaxConcurrentPerWorkspace int
}

// Retention is how long run output and audit records are kept.
type Retention struct {
	Output time.Duration
	Audit  time.Duration
}

// Common is shared by the API and the runner.
type Common struct {
	Host    HostKind
	Profile string // "minimal" or "hardened"
	// Stores maps a store name ("records", "blobs", "secrets", "dispatch") to its
	// host-specific endpoint or resource name.
	Stores  map[string]string
	Catalog model.ApprovedCatalog
}

// API is the Plan API's configuration.
type API struct {
	Common
	Listen    string
	PublicURL string
	Issuers   []model.TrustedIssuer
	// AgentClientIDs are client applications whose developer tokens are recorded
	// as local_agent.
	AgentClientIDs []string
	Admins         []string
	Limits         Limits
	Retention      Retention
	// RefuseGcloudSignIn refuses Google tokens issued to gcloud's shared OAuth
	// client, the GCP host's default developer sign-in. It is set by
	// SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN=false ("true" by default), so only the
	// deployment's own OAuth client and service identities with the API's
	// audience can sign in. The zero value keeps gcloud sign-in.
	RefuseGcloudSignIn bool
	// SweepPrincipals may call the internal sweep endpoint, besides admins
	// (SPECPLAN_SWEEP_PRINCIPALS): the identity of the host's scheduled trigger.
	SweepPrincipals []string
	// TrustedProxyHops is how many proxies in front of the API append to
	// X-Forwarded-For (SPECPLAN_TRUSTED_PROXY_HOPS). The client address, which
	// the pre-authentication limit is keyed on, is that many entries from the
	// right; 0 uses the connection's own address and ignores the header. The
	// default is 1 on the cloud hosts, whose managed front end (Container Apps
	// ingress, Cloud Run) appends one entry, and 0 on the memory host, which
	// has no front end.
	TrustedProxyHops int
}

// MaxTrustedProxyHops bounds SPECPLAN_TRUSTED_PROXY_HOPS: no deployment puts
// more proxies than this in front of the API.
const MaxTrustedProxyHops = 5

// RunnerMode is how a runner process learns of its run.
type RunnerMode string

const (
	// ModeJob is one execution per run: the run ID comes from the execution
	// (GCP) or the workspace's queue (Azure).
	ModeJob RunnerMode = "job"
	// ModeWarm is the optional warm instance (FR-059): it waits for one offer,
	// claims the run, runs it, and exits.
	ModeWarm RunnerMode = "warm"
)

// Runner is the runner's configuration. The run ID is the only per-execution input.
type Runner struct {
	Common
	Workspace string
	RunID     string
	WorkDir   string
	// Mode is SPECPLAN_RUNNER_MODE, "job" (the default) or "warm". Warm mode
	// requires RunClaim and refuses a run ID.
	Mode RunnerMode
	// RunClaim is SPECPLAN_RUN_CLAIM ("true" or "false", default false), set on
	// the job and the warm instance of a workspace whose warm runner is on: the
	// runner claims each run (model.ClaimKey) before reading it.
	RunClaim bool
}

// Getenv looks up an environment variable; os.Getenv satisfies it.
type Getenv func(string) string

const prefix = "SPECPLAN_"

// LoadAPI reads the Plan API configuration.
func LoadAPI(getenv Getenv) (API, error) {
	l := loader{getenv: getenv}
	cfg := API{
		Common:         l.common(),
		Listen:         l.str("LISTEN", ":8080"),
		PublicURL:      l.str("PUBLIC_URL", ""),
		AgentClientIDs: l.list("AGENT_CLIENT_IDS"),
		Admins:         l.list("ADMINS"),
		Limits: Limits{
			RequestsPerMinute: l.int("RATE_REQUESTS_PER_MINUTE", 120),
			MaxConcurrentRuns: l.int("RATE_MAX_CONCURRENT_RUNS", 10),
			MaxFileBytes:      int64(l.int("BUNDLE_MAX_FILE_BYTES", 1<<20)),
			MaxBundleBytes:    int64(l.int("BUNDLE_MAX_BYTES", 64<<20)),

			ServiceMaxConcurrentPerWorkspace: l.int("SERVICE_MAX_CONCURRENT_PER_WORKSPACE", 3),
		},
		Retention: Retention{
			Output: time.Duration(l.int("RETENTION_OUTPUT_DAYS", 30)) * 24 * time.Hour,
			Audit:  time.Duration(l.int("RETENTION_AUDIT_DAYS", 365)) * 24 * time.Hour,
		},
		RefuseGcloudSignIn: !l.bool("GCP_ALLOW_GCLOUD_SIGNIN", true),
		SweepPrincipals:    l.list("SWEEP_PRINCIPALS"),
	}
	defaultHops := 1
	if cfg.Host == HostMemory {
		defaultHops = 0
	}
	cfg.TrustedProxyHops = l.int("TRUSTED_PROXY_HOPS", defaultHops)
	if cfg.TrustedProxyHops < 0 || cfg.TrustedProxyHops > MaxTrustedProxyHops {
		l.fail(fmt.Errorf("%sTRUSTED_PROXY_HOPS must be 0 to %d, got %d", prefix, MaxTrustedProxyHops, cfg.TrustedProxyHops))
	}
	l.json("ISSUERS", &cfg.Issuers)
	for _, iss := range cfg.Issuers {
		if err := iss.Validate(); err != nil {
			l.fail(err)
		}
	}
	if cfg.Host != HostMemory && len(cfg.Issuers) == 0 {
		l.fail(fmt.Errorf("%sISSUERS: at least one trusted issuer is required", prefix))
	}
	if cfg.Limits.RequestsPerMinute <= 0 || cfg.Limits.MaxConcurrentRuns <= 0 ||
		cfg.Limits.MaxFileBytes <= 0 || cfg.Limits.MaxBundleBytes <= 0 {
		l.fail(fmt.Errorf("rate and bundle limits must be positive"))
	}
	return cfg, l.err
}

// LoadRunner reads the runner configuration.
func LoadRunner(getenv Getenv) (Runner, error) {
	l := loader{getenv: getenv}
	cfg := Runner{
		Common:    l.common(),
		Workspace: l.str("WORKSPACE", ""),
		RunID:     l.str("RUN_ID", ""),
		WorkDir:   l.str("WORK_DIR", ""),
		Mode:      RunnerMode(l.str("RUNNER_MODE", string(ModeJob))),
		RunClaim:  l.bool("RUN_CLAIM", false),
	}
	if cfg.Workspace == "" {
		l.fail(fmt.Errorf("%sWORKSPACE is required", prefix))
	}
	switch cfg.Mode {
	case ModeJob:
	case ModeWarm:
		// A warm instance that did not claim would race the job and could
		// execute a run twice.
		if !cfg.RunClaim {
			l.fail(fmt.Errorf("%sRUNNER_MODE=warm requires %sRUN_CLAIM=true", prefix, prefix))
		}
		// A warm instance learns of its run from an offer, never from its
		// environment.
		if cfg.RunID != "" {
			l.fail(fmt.Errorf("%sRUN_ID must not be set in warm mode", prefix))
		}
	default:
		l.fail(fmt.Errorf("%sRUNNER_MODE must be %q or %q, got %q", prefix, ModeJob, ModeWarm, cfg.Mode))
	}
	return cfg, l.err
}

type loader struct {
	getenv Getenv
	err    error
}

func (l *loader) fail(err error) {
	if l.err == nil {
		l.err = err
	}
}

func (l *loader) common() Common {
	c := Common{
		Host:    HostKind(l.str("HOST", "")),
		Profile: l.str("PROFILE", "minimal"),
		Stores:  map[string]string{},
	}
	switch c.Host {
	case HostAzure, HostGCP, HostMemory:
	default:
		l.fail(fmt.Errorf("%sHOST must be %q, %q, or %q, got %q", prefix, HostAzure, HostGCP, HostMemory, c.Host))
	}
	if c.Profile != "minimal" && c.Profile != "hardened" {
		l.fail(fmt.Errorf("%sPROFILE must be \"minimal\" or \"hardened\", got %q", prefix, c.Profile))
	}
	l.json("STORES", &c.Stores)
	l.json("CATALOG", &c.Catalog)
	return c
}

func (l *loader) str(name, def string) string {
	if v := strings.TrimSpace(l.getenv(prefix + name)); v != "" {
		return v
	}
	return def
}

func (l *loader) int(name string, def int) int {
	v := l.str(name, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		l.fail(fmt.Errorf("%s%s: %q is not a whole number", prefix, name, v))
		return def
	}
	return n
}

// bool reads "true" or "false"; anything else is a configuration error rather
// than a guess.
func (l *loader) bool(name string, def bool) bool {
	switch v := l.str(name, ""); v {
	case "":
		return def
	case "true":
		return true
	case "false":
		return false
	default:
		l.fail(fmt.Errorf("%s%s: %q must be \"true\" or \"false\"", prefix, name, v))
		return def
	}
}

func (l *loader) list(name string) []string {
	var out []string
	for _, part := range strings.Split(l.str(name, ""), ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// json decodes a JSON-valued variable into out. An unset variable leaves out alone.
func (l *loader) json(name string, out any) {
	v := l.str(name, "")
	if v == "" {
		return
	}
	if err := json.Unmarshal([]byte(v), out); err != nil {
		l.fail(fmt.Errorf("%s%s: invalid JSON: %w", prefix, name, err))
	}
}
