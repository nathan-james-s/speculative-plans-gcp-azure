package conformance

import "testing"

func TestVaultACLWithOperatorRanges(t *testing.T) {
	deny := vaultACL{Bypass: "None", DefaultAction: "Deny", VirtualNetworkRules: []vaultVNetRule{{ID: "/subnets/runner"}}}
	got, changed := withOperatorRanges(deny, []string{"198.51.100.7", "203.0.113.0/24"})
	if !changed || len(got.IPRules) != 2 || got.IPRules[0].Value != "198.51.100.7" || got.DefaultAction != "Deny" ||
		len(got.VirtualNetworkRules) != 1 || got.Bypass != "None" {
		t.Errorf("deny: %+v, %v", got, changed)
	}
	if len(deny.IPRules) != 0 {
		t.Errorf("the original rules must be kept to restore them: %+v", deny)
	}
	// Already admitted (Key Vault writes a single address as /32): no change.
	have := deny
	have.IPRules = []vaultIPRule{{Value: "198.51.100.7/32"}}
	if _, changed := withOperatorRanges(have, []string{"198.51.100.7"}); changed {
		t.Error("an admitted address was added again")
	}
	// A vault that allows every network needs nothing.
	if _, changed := withOperatorRanges(vaultACL{DefaultAction: "Allow"}, []string{"198.51.100.7"}); changed {
		t.Error("an open vault was changed")
	}
}

// Without the outside proxy the vault is never opened: the network test's
// vault attempt is then made from this machine and must still meet the firewall.
func TestVaultNotOpenedWithoutOutsideProxy(t *testing.T) {
	t.Setenv(outsideProxyEnv, "")
	h := &AzureHost{profile: "hardened"}
	if p, err := h.admitOperatorToVault(t.Context()); p || err != nil || h.vaultAdmit.done {
		t.Errorf("opened without the proxy: %v %v %v", p, err, h.vaultAdmit.done)
	}
	t.Setenv(outsideProxyEnv, "http://p:x@proxy.example:3128")
	h = &AzureHost{profile: "minimal"}
	if p, err := h.admitOperatorToVault(t.Context()); p || err != nil || h.vaultAdmit.done {
		t.Errorf("opened on minimal: %v %v", p, err)
	}
}
