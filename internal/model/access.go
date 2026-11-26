package model

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// DefaultRunTimeout applies when a workspace doesn't set one.
const DefaultRunTimeout = 30 * time.Minute

var workspaceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$`)

// Workspace is the isolation boundary: a set of state locations with exactly one
// read-only plan identity and one runner.
type Workspace struct {
	Name           string          `json:"name"`
	StateLocations []StateLocation `json:"state_locations"`
	RunnerRef      string          `json:"runner_ref"`
	IdentityRef    string          `json:"identity_ref"`
	// ThirdPartyCredentials maps an environment variable name to the name of a
	// secret this workspace's runner may load.
	ThirdPartyCredentials map[string]string `json:"third_party_credentials,omitempty"`
	ExtraReadActions      []string          `json:"extra_read_actions,omitempty"` // Azure only
	RunTimeout            time.Duration     `json:"run_timeout,omitempty"`
}

// Validate checks the workspace name and its own state locations.
func (w Workspace) Validate() error {
	if !workspaceName.MatchString(w.Name) {
		return fmt.Errorf("workspace name %q: use lowercase letters, digits, and hyphens, 3-40 characters", w.Name)
	}
	if len(w.StateLocations) == 0 {
		return fmt.Errorf("workspace %q: at least one state location is required", w.Name)
	}
	for _, l := range w.StateLocations {
		if l.Workspace != w.Name {
			return fmt.Errorf("workspace %q: state location is registered to %q", w.Name, l.Workspace)
		}
	}
	if w.RunTimeout < 0 {
		return fmt.Errorf("workspace %q: run timeout must not be negative", w.Name)
	}
	return ValidateLocations(w.StateLocations)
}

// Timeout returns the workspace's run timeout or the default.
func (w Workspace) Timeout() time.Duration {
	if w.RunTimeout > 0 {
		return w.RunTimeout
	}
	return DefaultRunTimeout
}

// ValidateWorkspaces validates every workspace and rejects duplicate names and
// state locations that overlap across workspaces.
func ValidateWorkspaces(ws []Workspace) error {
	seen := map[string]bool{}
	var all []StateLocation
	for _, w := range ws {
		if err := w.Validate(); err != nil {
			return err
		}
		if seen[w.Name] {
			return fmt.Errorf("workspace name %q is used more than once", w.Name)
		}
		seen[w.Name] = true
		all = append(all, w.StateLocations...)
	}
	return ValidateLocations(all)
}

// CallerType is who is asking for a run.
type CallerType string

const (
	CallerDeveloper  CallerType = "developer"
	CallerLocalAgent CallerType = "local_agent"
	CallerCloudAgent CallerType = "cloud_agent"
	CallerService    CallerType = "service"
)

// Operation is what an assignment permits. Drift covers both drift modes.
type Operation string

const (
	OpPlan     Operation = "plan"
	OpDrift    Operation = "drift"
	OpGenerate Operation = "generate"
)

// Allows reports whether a caller type may ever run an operation (FR-027).
// Import/generate is limited to developers and their local agents.
func (c CallerType) Allows(op Operation) bool {
	switch op {
	case OpPlan, OpDrift:
		return true
	case OpGenerate:
		return c == CallerDeveloper || c == CallerLocalAgent
	}
	return false
}

// Quota limits a caller's load on one workspace.
type Quota struct {
	RunsPerHour   int `json:"runs_per_hour"`
	MaxConcurrent int `json:"max_concurrent"`
}

// Assignment grants a principal operations on a workspace.
type Assignment struct {
	Principal  string      `json:"principal"` // "<kind>:<value>"
	CallerType CallerType  `json:"caller_type"`
	Workspace  string      `json:"workspace"`
	Operations []Operation `json:"operations"`
	Quota      *Quota      `json:"quota,omitempty"`
}

// Validate enforces the assignment rules, including that generate is never granted
// to cloud agents or service callers and that service callers always have a quota.
func (a Assignment) Validate() error {
	kind, value, ok := strings.Cut(a.Principal, ":")
	if !ok || value == "" || !slices.Contains([]string{IssuerEntra, IssuerGoogle, IssuerGitHub}, kind) {
		return fmt.Errorf("assignment: principal %q must be \"<entra|google|github>:<value>\"", a.Principal)
	}
	switch a.CallerType {
	case CallerDeveloper, CallerCloudAgent, CallerService:
	case CallerLocalAgent:
		return fmt.Errorf("assignment: %q is derived from a developer's sign-in and can't be assigned", CallerLocalAgent)
	default:
		return fmt.Errorf("assignment: unknown caller type %q", a.CallerType)
	}
	if a.Workspace == "" {
		return fmt.Errorf("assignment: workspace is required")
	}
	if len(a.Operations) == 0 {
		return fmt.Errorf("assignment: at least one operation is required")
	}
	for _, op := range a.Operations {
		if !a.CallerType.Allows(op) {
			return fmt.Errorf("assignment: caller type %q may not be granted operation %q", a.CallerType, op)
		}
	}
	if a.CallerType == CallerService {
		if a.Quota == nil || a.Quota.RunsPerHour <= 0 || a.Quota.MaxConcurrent <= 0 {
			return fmt.Errorf("assignment: service caller %q requires a quota with positive limits", a.Principal)
		}
	}
	return nil
}

// Trusted issuer kinds. They are also the principal prefixes.
const (
	IssuerEntra  = "entra"
	IssuerGoogle = "google"
	IssuerGitHub = "github"
)

// TrustedIssuer is an OIDC issuer whose tokens the Plan API accepts.
type TrustedIssuer struct {
	Issuer    string   `json:"issuer"`
	Audiences []string `json:"audiences"`
	Kind      string   `json:"kind"`
}

// Validate checks the issuer is usable.
func (t TrustedIssuer) Validate() error {
	if !strings.HasPrefix(t.Issuer, "https://") {
		return fmt.Errorf("trusted issuer %q: must be an https URL", t.Issuer)
	}
	if len(t.Audiences) == 0 {
		return fmt.Errorf("trusted issuer %q: at least one audience is required", t.Issuer)
	}
	if !slices.Contains([]string{IssuerEntra, IssuerGoogle, IssuerGitHub}, t.Kind) {
		return fmt.Errorf("trusted issuer %q: unknown kind %q", t.Issuer, t.Kind)
	}
	return nil
}

// ApprovedCatalog is what submitted code may use and where runners may connect.
type ApprovedCatalog struct {
	Providers          []string `json:"providers"`
	ModuleSources      []string `json:"module_sources"`
	DataHTTPHosts      []string `json:"data_http_hosts"`
	EnvAllowlist       []string `json:"env_allowlist"`
	EgressDestinations []string `json:"egress_destinations"`
	// DataSourceAllowlist names data source types the source check refuses by
	// default, because they return stored content or secrets, that this
	// platform allows.
	DataSourceAllowlist []string `json:"data_source_allowlist,omitempty"`
}
