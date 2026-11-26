package conformance

import (
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
)

// The GCP validation's secrets test counted a CLI run refused by the API's
// per-address limit as a violation; Suite.CLI now retries such a run.
func TestRateLimitedCLIRunIsRecognized(t *testing.T) {
	for _, c := range []struct {
		code   int
		stderr string
		want   bool
	}{
		{cli.ExitDenied, `iac drift: announcing the bundle: denied by check "rate_limit": Too many requests: Too many requests from your address. Wait a minute and try again.`, true},
		{cli.ExitDenied, `iac plan: denied by check "location_rule": not registered`, false},
		{cli.ExitDenied, `iac plan: denied by check "quota": Quota unavailable`, false},
		{cli.ExitError, `denied by check "rate_limit"`, false},
		{cli.ExitChanges, "", false},
	} {
		if got := rateLimited(c.code, c.stderr); got != c.want {
			t.Errorf("rateLimited(%d, %q) = %v, want %v", c.code, c.stderr, got, c.want)
		}
	}
}
