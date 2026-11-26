package conformance

// On the hardened profile the platform's Key Vault admits only the platform's
// network, so a caller's request from the operator's machine is refused by the
// vault's firewall before access control sees it: an attempt that tests the
// network rules, not the caller's permissions, and is reported inconclusive.
// To test the permissions, the run admits the operator ranges
// (hardened.operator_cidrs, which platform storage already admits) to the vault
// for its length, and restores the vault's network rules exactly on Close.
//
// It does so only when SPECPLAN_AZURE_OUTSIDE_PROXY is set: the network test's
// vault attempt (TestPlatformStoresRefuseOtherNetworks) is then made from an
// address outside every operator range, so it still tests the vault's network
// rules. Without the proxy that attempt is made from this machine, and the
// vault is left alone.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

type vaultIPRule struct {
	Value string `json:"value"`
}

type vaultVNetRule struct {
	ID                               string `json:"id"`
	IgnoreMissingVnetServiceEndpoint bool   `json:"ignoreMissingVnetServiceEndpoint,omitempty"`
}

type vaultACL struct {
	Bypass              string          `json:"bypass,omitempty"`
	DefaultAction       string          `json:"defaultAction,omitempty"`
	IPRules             []vaultIPRule   `json:"ipRules"`
	VirtualNetworkRules []vaultVNetRule `json:"virtualNetworkRules"`
}

// withOperatorRanges returns acl admitting every range in ranges as well, and
// whether that changed anything. A vault whose default action is Allow admits
// every address already.
func withOperatorRanges(acl vaultACL, ranges []string) (vaultACL, bool) {
	if !strings.EqualFold(acl.DefaultAction, "Deny") {
		return acl, false
	}
	out := acl
	out.IPRules = slices.Clone(acl.IPRules)
	changed := false
	for _, r := range ranges {
		have := slices.ContainsFunc(out.IPRules, func(x vaultIPRule) bool {
			return strings.TrimSuffix(x.Value, "/32") == strings.TrimSuffix(r, "/32")
		})
		if !have {
			out.IPRules = append(out.IPRules, vaultIPRule{Value: r})
			changed = true
		}
	}
	return out, changed
}

type vaultAdmission struct {
	mu       sync.Mutex
	done     bool
	err      error
	admitted time.Time // zero when nothing had to change
}

// admitOperatorToVault opens the vault to the operator ranges once per run (see
// the top of this file). It reports whether a refusal by the vault's firewall
// may still be the change propagating.
func (h *AzureHost) admitOperatorToVault(ctx context.Context) (propagating bool, err error) {
	if h.profile != "hardened" || os.Getenv(outsideProxyEnv) == "" {
		return false, nil
	}
	h.vaultAdmit.mu.Lock()
	defer h.vaultAdmit.mu.Unlock()
	if !h.vaultAdmit.done {
		h.vaultAdmit.done = true
		h.vaultAdmit.admitted, h.vaultAdmit.err = h.openVaultToOperators(ctx)
	}
	if h.vaultAdmit.err != nil {
		return false, h.vaultAdmit.err
	}
	return !h.vaultAdmit.admitted.IsZero() && time.Since(h.vaultAdmit.admitted) < 3*time.Minute, nil
}

func (h *AzureHost) openVaultToOperators(ctx context.Context) (time.Time, error) {
	var acct struct {
		Props struct {
			NetworkACLs struct {
				IPRules []struct {
					Value string `json:"value"`
				} `json:"ipRules"`
			} `json:"networkAcls"`
		} `json:"properties"`
	}
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+h.platformAccountID()+"?api-version=2023-05-01", nil, &acct); err != nil {
		return time.Time{}, fmt.Errorf("reading the operator ranges from platform storage: %w", err)
	}
	var ranges []string
	for _, r := range acct.Props.NetworkACLs.IPRules {
		ranges = append(ranges, r.Value)
	}
	if len(ranges) == 0 {
		return time.Time{}, errors.New("platform storage admits no operator range, so the vault is not opened to one")
	}
	vault := strings.Split(strings.TrimPrefix(h.stores["secrets"], "https://"), ".")[0]
	u := permcheck.ARMEndpoint + "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup +
		"/providers/Microsoft.KeyVault/vaults/" + vault + "?api-version=2023-07-01"
	var v struct {
		Props struct {
			NetworkACLs vaultACL `json:"networkAcls"`
		} `json:"properties"`
	}
	if err := h.rest.Do(ctx, http.MethodGet, u, nil, &v); err != nil {
		return time.Time{}, fmt.Errorf("reading the vault's network rules: %w", err)
	}
	orig := v.Props.NetworkACLs
	next, changed := withOperatorRanges(orig, ranges)
	if !changed {
		return time.Time{}, nil
	}
	patch := func(ctx context.Context, acl vaultACL) error {
		// An empty list is sent as [], never null, which a PATCH would read as
		// "leave as is" and so never remove the run's own rule.
		if acl.IPRules == nil {
			acl.IPRules = []vaultIPRule{}
		}
		if acl.VirtualNetworkRules == nil {
			acl.VirtualNetworkRules = []vaultVNetRule{}
		}
		return h.rest.Do(ctx, http.MethodPatch, u, map[string]any{"properties": map[string]any{"networkAcls": acl}}, nil)
	}
	if err := patch(ctx, next); err != nil {
		return time.Time{}, fmt.Errorf("admitting the operator ranges to the vault for the run: %w", err)
	}
	h.addCleanup(func(ctx context.Context) error {
		if err := patch(ctx, orig); err != nil {
			return fmt.Errorf("restoring the vault's network rules: %w", err)
		}
		return nil
	})
	return time.Now(), nil
}
