package cli

import (
	"net/http"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
)

// A malformed request (HTTP 400) is a usage error even though the contract makes
// the API name a check for it; a bundle the checks refused (422) stays a denial.
func TestAPIErrorExitCodeSeparatesUsageFromDenial(t *testing.T) {
	for _, tc := range []struct {
		status int
		check  gen.ProblemCheck
		want   int
	}{
		{http.StatusBadRequest, gen.ProblemCheckBundleValidation, ExitUsage},
		{http.StatusUnprocessableEntity, gen.ProblemCheckBundleValidation, ExitDenied},
		{http.StatusRequestEntityTooLarge, gen.ProblemCheckBundleValidation, ExitDenied},
		{http.StatusTooManyRequests, gen.ProblemCheckRateLimit, ExitDenied},
		{http.StatusInternalServerError, gen.ProblemCheckNotReady, ExitError},
		{http.StatusForbidden, gen.ProblemCheckAuthorization, ExitAuth},
	} {
		e := &APIError{Status: tc.status, Problem: &gen.Problem{Check: tc.check, Status: tc.status, Title: "x"}}
		if got := e.ExitCode(); got != tc.want {
			t.Errorf("status %d check %s: exit %d, want %d", tc.status, tc.check, got, tc.want)
		}
	}
}
