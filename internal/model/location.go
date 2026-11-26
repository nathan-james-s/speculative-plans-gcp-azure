// Package model holds the platform's domain types and their validation rules.
// It has no cloud dependencies. See specs/001-speculative-plan-platform/data-model.md.
package model

import (
	"fmt"
	"strings"
)

// Cloud is the cloud a unit's state is stored in.
type Cloud string

// Backend is the OpenTofu backend type of a state location.
type Backend string

const (
	CloudAzure Cloud = "azure"
	CloudGCP   Cloud = "gcp"

	BackendAzureRM Backend = "azurerm"
	BackendGCS     Backend = "gcs"
)

// StateLocation is a registered place where a workspace's state lives: a whole
// container or bucket, or a path prefix inside one.
type StateLocation struct {
	Cloud     Cloud   `json:"cloud"`
	Backend   Backend `json:"backend"`
	Account   string  `json:"account,omitempty"`   // azurerm
	Container string  `json:"container,omitempty"` // azurerm
	Bucket    string  `json:"bucket,omitempty"`    // gcs
	Prefix    string  `json:"prefix,omitempty"`    // empty means the whole container or bucket
	Workspace string  `json:"workspace"`
}

// StateRef is the state location of one unit, as extracted from its configuration.
type StateRef struct {
	Backend   Backend `json:"backend"`
	Account   string  `json:"account,omitempty"`
	Container string  `json:"container,omitempty"`
	Bucket    string  `json:"bucket,omitempty"`
	Key       string  `json:"key"` // blob key (azurerm) or object prefix (gcs)
}

// Validate checks that the location is well formed for its backend.
func (l StateLocation) Validate() error {
	switch l.Backend {
	case BackendAzureRM:
		if l.Cloud != CloudAzure {
			return fmt.Errorf("state location: backend %q requires cloud %q", l.Backend, CloudAzure)
		}
		if l.Account == "" || l.Container == "" {
			return fmt.Errorf("state location: azurerm requires account and container")
		}
		if l.Bucket != "" {
			return fmt.Errorf("state location: azurerm must not set bucket")
		}
	case BackendGCS:
		if l.Cloud != CloudGCP {
			return fmt.Errorf("state location: backend %q requires cloud %q", l.Backend, CloudGCP)
		}
		if l.Bucket == "" {
			return fmt.Errorf("state location: gcs requires bucket")
		}
		if l.Account != "" || l.Container != "" {
			return fmt.Errorf("state location: gcs must not set account or container")
		}
	default:
		return fmt.Errorf("state location: unsupported backend %q", l.Backend)
	}
	if strings.HasPrefix(l.Prefix, "/") || strings.Contains(l.Prefix, "..") {
		return fmt.Errorf("state location: prefix %q must be relative and must not contain %q", l.Prefix, "..")
	}
	if l.Prefix != "" && !strings.HasSuffix(l.Prefix, "/") {
		return fmt.Errorf("state location: prefix %q must be empty or end in \"/\"", l.Prefix)
	}
	if l.Workspace == "" {
		return fmt.Errorf("state location: workspace is required")
	}
	return nil
}

// store identifies the container or bucket a location or ref lives in.
func storeOf(b Backend, account, container, bucket string) string {
	if b == BackendAzureRM {
		return "azurerm/" + account + "/" + container
	}
	return string(b) + "/" + bucket
}

// Overlaps reports whether two locations cover any common state. Two locations in
// the same container or bucket overlap when either prefix is a prefix of the other.
func Overlaps(a, b StateLocation) bool {
	if storeOf(a.Backend, a.Account, a.Container, a.Bucket) != storeOf(b.Backend, b.Account, b.Container, b.Bucket) {
		return false
	}
	return strings.HasPrefix(a.Prefix, b.Prefix) || strings.HasPrefix(b.Prefix, a.Prefix)
}

// ValidateLocations validates each location and rejects any overlap, so every piece
// of state belongs to exactly one workspace.
func ValidateLocations(locs []StateLocation) error {
	for i, l := range locs {
		if err := l.Validate(); err != nil {
			return err
		}
		for _, other := range locs[:i] {
			if Overlaps(l, other) {
				return fmt.Errorf("state locations overlap: %s (workspace %q) and %s (workspace %q)",
					l.describe(), l.Workspace, other.describe(), other.Workspace)
			}
		}
	}
	return nil
}

func (l StateLocation) describe() string {
	return storeOf(l.Backend, l.Account, l.Container, l.Bucket) + "/" + l.Prefix
}

// Covers reports whether the unit state at ref falls inside this location.
func (l StateLocation) Covers(ref StateRef) bool {
	if storeOf(l.Backend, l.Account, l.Container, l.Bucket) != storeOf(ref.Backend, ref.Account, ref.Container, ref.Bucket) {
		return false
	}
	return strings.HasPrefix(ref.Key, l.Prefix)
}

// Lookup returns the registered location that owns ref, choosing the longest
// matching prefix. It reports false when the location is not onboarded.
func Lookup(locs []StateLocation, ref StateRef) (StateLocation, bool) {
	var best StateLocation
	found := false
	for _, l := range locs {
		if !l.Covers(ref) {
			continue
		}
		if !found || len(l.Prefix) > len(best.Prefix) {
			best, found = l, true
		}
	}
	return best, found
}
