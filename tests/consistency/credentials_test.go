package consistency

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// Both deployment roots refuse, at plan time, the third-party credential names
// the runner refuses (runner.ForbiddenCredential), so a mistake shows when the
// deployment is planned and not as a broken run. This test fails if a root's
// list and the runner's drift apart in either direction.
func TestRootsRefuseTheRunnersCredentialNames(t *testing.T) {
	re := credentialNameRegex()
	compiled := regexp.MustCompile(re)
	for _, root := range []string{"../../deploy/azure/variables.tf", "../../deploy/gcp/validation.tf"} {
		data, err := os.ReadFile(root) //nolint:gosec // fixed repository paths from this test
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), `"`+re+`"`); n != 1 {
			t.Errorf("%s: want the runner's refused credential names exactly once as\n  %q\nfound %d (regenerate it from runner.CredentialNameRules)", root, re, n)
		}
	}

	// The expression refuses exactly what ForbiddenCredential refuses, for every
	// name a root accepts at all (UPPER_CASE, or TF_VAR_ and a variable name).
	form := regexp.MustCompile(`^([A-Z_][A-Z0-9_]*|TF_VAR_[A-Za-z_][A-Za-z0-9_-]*)$`)
	for _, name := range credentialNameCorpus() {
		if !form.MatchString(name) {
			continue
		}
		if got, want := compiled.MatchString(name), runner.ForbiddenCredential(name); got != want {
			t.Errorf("%s: roots refuse = %v, runner refuses = %v", name, got, want)
		}
	}
}

// credentialNameRegex builds the expression the roots must use from the
// runner's lists: tool prefixes and names as written, cloud authentication
// prefixes and names in any case.
func credentialNameRegex() string {
	toolPrefixes, toolNames, cloudPrefixes, cloudNames := runner.CredentialNameRules()
	alt := func(s []string) string {
		q := make([]string, len(s))
		for i, v := range s {
			q[i] = regexp.QuoteMeta(v)
		}
		return strings.Join(q, "|")
	}
	return "^(" + alt(toolPrefixes) + ")|^(" + alt(toolNames) + ")$|(?i:^(" + alt(cloudPrefixes) + ")|^(" + alt(cloudNames) + ")$)"
}

// credentialNameCorpus is every listed prefix and name, extended, in other
// cases, and next to names that are allowed.
func credentialNameCorpus() []string {
	toolPrefixes, toolNames, cloudPrefixes, cloudNames := runner.CredentialNameRules()
	var out []string
	for _, l := range [][]string{toolPrefixes, toolNames, cloudPrefixes, cloudNames} {
		for _, v := range l {
			out = append(out, v, v+"X", v+"_SECRET", "X"+v, strings.ToLower(v), strings.ToLower(v)+"x", v[:len(v)-1])
		}
	}
	return append(out, "GITHUB_TOKEN", "DATADOG_API_KEY", "TF_VAR_token", "TF_VAR_ARM_CLIENT_SECRET", "TF_TOKEN_app_example_com",
		"SYSTEM", "SYSTEM_ACCESSTOKENX", "HOMEX", "MY_HOME", "TF_VAR_HOME", "GOOGLE", "ARM")
}
