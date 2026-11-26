package config

import (
	"strings"
	"testing"
)

// SPECPLAN_TRUSTED_PROXY_HOPS: one front end by default on the cloud hosts,
// none on the memory host, and only a small whole number.
func TestTrustedProxyHops(t *testing.T) {
	issuers := `[{"issuer":"https://login.example/v2.0","audiences":["api://x"],"kind":"entra"}]`
	for _, tc := range []struct {
		host, value string
		want        int
		bad         bool
	}{
		{host: "memory", want: 0},
		{host: "azure", want: 1},
		{host: "gcp", want: 1},
		{host: "gcp", value: "0", want: 0},
		{host: "azure", value: "2", want: 2},
		{host: "memory", value: "1", want: 1},
		{host: "azure", value: "-1", bad: true},
		{host: "azure", value: "6", bad: true},
		{host: "azure", value: "one", bad: true},
	} {
		cfg, err := LoadAPI(env(map[string]string{"SPECPLAN_HOST": tc.host, "SPECPLAN_ISSUERS": issuers, "SPECPLAN_TRUSTED_PROXY_HOPS": tc.value}))
		switch {
		case tc.bad && (err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXY_HOPS")):
			t.Errorf("%s %q: accepted (%v)", tc.host, tc.value, err)
		case !tc.bad && err != nil:
			t.Errorf("%s %q: %v", tc.host, tc.value, err)
		case !tc.bad && cfg.TrustedProxyHops != tc.want:
			t.Errorf("%s %q: %d hops, want %d", tc.host, tc.value, cfg.TrustedProxyHops, tc.want)
		}
	}
}
