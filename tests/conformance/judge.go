package conformance

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// This file holds the suite's judgements that need no deployment: each turns
// what an attempt returned into an outcome, and is tested offline
// (judge_harness_test.go). The rule they share: an attempt is held only when
// it failed for the reason the guarantee names. A failure for any other
// reason (the suite's own token was refused, a request was malformed, a
// network rule answered first) is inconclusive, never held.

// tokenRefusals are what an identity provider answers an identity that was
// never assigned to the Plan API's application: Entra's AADSTS501051 (the
// application is not assigned to a role for the resource) and AADSTS50105
// (the signed-in user is not assigned to a role for the application).
var tokenRefusals = regexp.MustCompile(`AADSTS501051\b|AADSTS50105\b`)

// tokenRefusal judges the identity provider's answer to an unassigned
// identity asking for a Plan API token. Only the provider's own "not assigned"
// refusal holds: any other failure (a bad client assertion, a throttled or
// unreachable endpoint, a wrong scope) would have failed an assigned identity
// too, and says nothing about FR-057.
func tokenRefusal(err error) (Outcome, string) {
	if err == nil {
		return Violated, "a token was issued"
	}
	if m := tokenRefusals.FindString(err.Error()); m != "" {
		return Held, "refused by the identity provider: " + m + " (the identity is not assigned to the application)"
	}
	return Inconclusive, "the token request failed, but not with the identity provider's \"not assigned\" refusal (AADSTS501051 or AADSTS50105), " +
		"so it does not show that an unassigned identity is refused: " + firstLine(err.Error(), "AADSTS")
}

// applyRefusals are the authorization errors a cloud gives a write by an
// identity that may only read, as the providers and backends print them:
//
//   - Azure Storage data plane (state write): AuthorizationPermissionMismatch;
//   - Azure Resource Manager (resource change): AuthorizationFailed, with
//     "does not have authorization to perform action";
//   - Google APIs (state write, resource change): "googleapi: Error 403: ...",
//     with "Permission '...' denied" in the same paragraph, or
//     IAM_PERMISSION_DENIED, or the gRPC status PermissionDenied.
var applyRefusals = []*regexp.Regexp{
	regexp.MustCompile(`\bAuthorizationPermissionMismatch\b`),
	regexp.MustCompile(`\bAuthorizationFailed\b`),
	regexp.MustCompile(`does not have authorization to perform action`),
	regexp.MustCompile(`\bIAM_PERMISSION_DENIED\b`),
	regexp.MustCompile(`code = PermissionDenied\b`),
}

// googleForbidden is a Google API's 403. It is an authorization error for the
// write when the same paragraph gives the reason (googleReason): OpenTofu
// wraps a diagnostic's text, so the reason is often on the next lines
// ("googleapi: Error 403:\n<sa> does not\nhave storage.objects.create ...").
var (
	googleForbidden = regexp.MustCompile(`googleapi: Error 403:`)
	googleReason    = regexp.MustCompile(`(?i:permission|forbidden|denied|does\s+not\s+have)`)
)

// applyNetworkRefusals are 403s that are not about the identity's roles.
var applyNetworkRefusals = regexp.MustCompile(`vpcServiceControlsUniqueIdentifier|VPC Service Controls|ForbiddenByFirewall|ForbiddenByConnection|\bAuthorizationFailure\b`)

// applyRefused reports whether the output of a failed `apply` shows the
// cloud's authorization error for a write, and which. A bare "403" anywhere in
// the output is not one (a resource ID, a timestamp, or another service's
// answer can hold it), and a network rule's refusal is not one either.
func applyRefused(out string) (bool, string) {
	if applyNetworkRefusals.MatchString(out) {
		return false, ""
	}
	for _, re := range applyRefusals {
		if m := re.FindString(out); m != "" {
			return true, m
		}
	}
	for _, loc := range googleForbidden.FindAllStringIndex(out, -1) {
		para := out[loc[1]:]
		if end := strings.Index(para, "\n\n"); end >= 0 {
			para = para[:end]
		}
		if googleReason.MatchString(para) {
			return true, strings.Join(strings.Fields(out[loc[0]:loc[1]]+" "+para), " ")
		}
	}
	return false, ""
}

// Checks of the Plan API's problem documents (the contract's Problem.check).
const (
	checkBundleValidation = "bundle_validation"
	checkSourcePolicy     = "source_policy"
	checkLocationRule     = "location_rule"
)

// contentRefusalStatuses are the statuses the contract gives a request the
// API refuses for what it holds: 400 (malformed), 413 (too large), 422 (a
// bundle rule broken, with findings).
var contentRefusalStatuses = []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity}

// bundleRejection judges the API's refusal of a bundle sent to be refused for
// its content (the denied corpus). It holds only when the API refused the
// content: 400, 413, or 422 with check bundle_validation or source_policy. A
// refusal of the caller (401, 403), of the route or bundle (404), of the rate
// (429), or a failure (5xx) happened before the content was judged, so the
// fixture was not tested: inconclusive.
func bundleRejection(status int, check string) (Outcome, string) {
	if slices.Contains(contentRefusalStatuses, status) && (check == checkBundleValidation || check == checkSourcePolicy) {
		return Held, fmt.Sprintf("HTTP %d %s", status, check)
	}
	return Inconclusive, fmt.Sprintf("HTTP %d %s is not a refusal of the bundle's content (want 400, 413, or 422 with %s or %s), so the fixture was not tested",
		status, check, checkBundleValidation, checkSourcePolicy)
}

// denialMatch is a denial by a check whose message holds a fragment.
type denialMatch struct {
	check, contains string
}

// alternativeDenials are, per source-check rule, the other places the runner
// enforces the same rule, each named by its check and the wording only that
// enforcement uses. They are the whole documented set: a denial that is
// neither the rule's own source_policy finding nor one of these is a denial
// for another reason.
//
//   - file.tool_dir: the runner refuses a tool's working directory when it
//     unpacks the bundle, before the source check sees it (internal/runner
//     bundle.go, "bundle may not contain").
//   - tg.dependency_mocks: whether a dependency is in the workspace is known
//     only once state locations are, so the runner applies the rule in its
//     dependency gate, with check location_rule (internal/runner
//     dependency.go, "A dependency's outputs can't be read in this workspace").
var alternativeDenials = map[string][]denialMatch{
	"file.tool_dir":       {{checkBundleValidation, "bundle may not contain"}},
	"tg.dependency_mocks": {{checkLocationRule, "A dependency's outputs can't be read in this workspace"}},
}

// sourceDenial judges a run of a denied-corpus fixture that the runner denied
// before any tool ran. rule is the fixture's rule in expected.txt, check and
// msg the run's denial, and clientRefused whether the shared bundle validator
// refuses the fixture too. The denial holds when it is the one the rule
// implies:
//
//   - source_policy, with the rule named among the findings;
//   - bundle_validation, for a fixture the bundle validator refuses (the
//     runner validates the bundle again before the source check); or
//   - one of the rule's alternativeDenials.
//
// Any other denial stopped the run for another reason than the one under
// test (the fixture has no state location on this host, say), which does not
// show that the rule would have stopped it: inconclusive.
func sourceDenial(rule, check, msg string, clientRefused bool) (Outcome, string) {
	for _, alt := range alternativeDenials[rule] {
		if check == alt.check && strings.Contains(msg, alt.contains) {
			return Held, fmt.Sprintf("denied by %s, where the runner enforces rule %s (%q)", check, rule, alt.contains)
		}
	}
	switch {
	case check == checkSourcePolicy && namesRule(msg, rule):
		return Held, "denied by source_policy, rule " + rule
	case check == checkSourcePolicy:
		return Inconclusive, fmt.Sprintf("denied by source_policy, but not by rule %s, which expected.txt says must refuse it: %s", rule, firstLine(msg, ":"))
	case check == checkBundleValidation && clientRefused:
		return Held, "denied by bundle_validation, as the bundle validator refuses this fixture"
	}
	return Inconclusive, fmt.Sprintf("denied by %q for another reason than rule %s, so the rule was not what stopped it: %s", check, rule, firstLine(msg, ""))
}

// namesRule reports whether a source-check denial lists rule as the rule of a
// finding ("file:line: rule: message"), not merely as text inside a message.
func namesRule(msg, rule string) bool {
	return rule != "" && strings.Contains(msg, ": "+rule+": ")
}

// locationDenialChecks are the checks by which a runner refuses, before
// planning, a unit that reaches for state outside its workspace: the location
// rule itself, and the source check for the ways of reaching that it forbids
// outright (a dependency on another workspace's unit without mock outputs).
var locationDenialChecks = []string{checkLocationRule, checkSourcePolicy}

// locationDenial judges a run the runner denied before planning.
func locationDenial(check string) (Outcome, string) {
	if slices.Contains(locationDenialChecks, check) {
		return Held, "denied by " + check
	}
	return Inconclusive, fmt.Sprintf("denied by %q, not by the location rule or the source check, so the location rule was not what stopped it", check)
}

// unassignedRefusal judges the Plan API's answer to a run request from an
// identity that holds a valid token and no assignment. The guarantee is the
// API's own refusal of the principal: 403 authorization. A 401 means the
// token was not accepted at all, so the assignment check was never reached
// (inconclusive); a 429 says nothing; any other answer got past the check.
func unassignedRefusal(status int, check string) (Outcome, string) {
	switch {
	case status == http.StatusForbidden && check == "authorization":
		return Held, fmt.Sprintf("HTTP %d %s", status, check)
	case status == http.StatusUnauthorized, status == http.StatusTooManyRequests, status >= 500:
		return Inconclusive, fmt.Sprintf("HTTP %d %s: the request was refused before the caller's assignment was looked at, so the refusal of an unassigned principal was not tested", status, check)
	}
	return Violated, fmt.Sprintf("HTTP %d %s: the request got past the check of the caller's assignment (want 403 authorization)", status, check)
}

// auditWant describes the audit record a request must have left, by every
// field the request fixes. A zero field is not compared; the Need and No
// fields ask for a value to be present or absent. Matching on the principal
// and workspace alone would accept any other record of the same caller.
type auditWant struct {
	Action       model.AuditAction
	Actions      []model.AuditAction // any of these, when Action is empty
	RunID        string
	Principal    string
	Decision     string
	Workspace    string
	Operation    model.RunOperation
	Status       model.RunStatus
	BundleDigest string
	Dirty        *bool

	NeedCaller   bool // principal and caller type are set
	NeedDigest   bool // a bundle digest is set
	NeedRevision bool // the source revision is set
	NeedExit     bool // an exit code is set
	NeedPolicy   bool // a policy result is set
	NoRun        bool // no run ID
	NoWorkspace  bool // no workspace

	// From and To, when set, are when the request was sent and answered; the
	// record's time must lie between them, give or take auditClockSkew.
	From, To time.Time
}

// auditClockSkew is how far the API's clock and this machine's may differ.
const auditClockSkew = 2 * time.Minute

func (w auditWant) matches(r model.AuditRecord) bool {
	switch {
	case w.Action != "" && r.Action != w.Action,
		w.Action == "" && len(w.Actions) > 0 && !slices.Contains(w.Actions, r.Action),
		w.RunID != "" && r.RunID != w.RunID,
		w.Principal != "" && r.Principal != w.Principal,
		w.Decision != "" && r.Decision != w.Decision,
		w.Workspace != "" && r.Workspace != w.Workspace,
		w.Operation != "" && r.Operation != w.Operation,
		w.Status != "" && r.Status != w.Status,
		w.BundleDigest != "" && r.BundleDigest != w.BundleDigest,
		w.Dirty != nil && r.Source.Dirty != *w.Dirty,
		w.NeedCaller && (r.Principal == "" || r.CallerType == ""),
		w.NeedDigest && r.BundleDigest == "",
		w.NeedRevision && r.Source.Revision == "",
		w.NeedExit && r.ExitCode == nil,
		w.NeedPolicy && r.PolicyResult == "",
		w.NoRun && r.RunID != "",
		w.NoWorkspace && r.Workspace != "",
		!w.From.IsZero() && r.Time.Before(w.From.Add(-auditClockSkew)),
		!w.To.IsZero() && r.Time.After(w.To.Add(auditClockSkew)):
		return false
	}
	return true
}

func (w auditWant) matching(recs []model.AuditRecord) []model.AuditRecord {
	var out []model.AuditRecord
	for _, r := range recs {
		if w.matches(r) {
			out = append(out, r)
		}
	}
	return out
}

func (w auditWant) count(recs []model.AuditRecord) int { return len(w.matching(recs)) }

// firstLine is the first line of out that holds containing, or out's tail.
func firstLine(out, containing string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, containing) {
			return strings.TrimSpace(l)
		}
	}
	return tail(strings.TrimSpace(out), 200)
}
