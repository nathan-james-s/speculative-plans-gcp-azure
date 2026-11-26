package permcheck

import (
	"regexp"
	"slices"
	"strings"
)

// ReadActionRules is the read-only rule for a plan identity's refresh
// permissions: what an admin may add with extra_read_actions, and what the
// drift check accepts in the roles a plan identity holds outside protected
// resources. modules/read-actions/rules.json is the same rule for Terraform;
// TestReadActionRulesMatchTerraform fails if the two differ.
type ReadActionRules struct {
	Azure struct {
		ReadPattern string   `json:"read_pattern"`
		ListActions []string `json:"list_actions"`
	} `json:"azure"`
	GCP struct {
		Format          string   `json:"format"`
		Verbs           []string `json:"verbs"`
		RefusedPrefixes []string `json:"refused_prefixes"`
	} `json:"gcp"`
}

// readActionRules is the copy the drift check uses. See modules/read-actions
// for why each entry is there.
var readActionRules = func() ReadActionRules {
	var r ReadActionRules
	r.Azure.ReadPattern = `(?i)^[a-z0-9.]+(/[a-z0-9.]+)+/read$`
	r.Azure.ListActions = []string{}
	r.GCP.Format = `^[a-z][a-zA-Z0-9]*\.[a-zA-Z0-9]+\.[a-zA-Z]+$`
	r.GCP.Verbs = []string{"get", "list", "getIamPolicy"}
	r.GCP.RefusedPrefixes = []string{
		"storage.objects.",
		"datastore.",
		"firestore.",
		"run.executions.",
		"run.tasks.",
		"logging.logEntries.",
		"logging.privateLogEntries.",
		"secretmanager.versions.access",
		"iam.serviceAccounts.getAccessToken",
		"iam.serviceAccounts.getOpenIdToken",
		"container.secrets.",
		"gkehub.gateway.",
		"apigee.developerappkeys.",
		"apigee.developerapps.",
		"apigee.keyvaluemapentries.",
		"firebaseauth.users.",
	}
	return r
}()

var (
	azureReadPattern = regexp.MustCompile(readActionRules.Azure.ReadPattern)
	gcpFormat        = regexp.MustCompile(readActionRules.GCP.Format)
)

// ReadActionAllowed reports whether the rule lets a plan identity hold action
// (an Azure role action or a GCP permission). It is exactly the Terraform rule,
// with one addition for Azure that adopters can't use: a wildcard pattern ending
// in "/read" (Reader's "*/read") is accepted, because every action it can match
// ends in /read too.
func ReadActionAllowed(host, action string) bool {
	return adopterReadActionAllowed(host, action) || (host == "azure" && azureWildcardRead(action))
}

// adopterReadActionAllowed is the rule as modules/read-actions applies it to
// extra_read_actions.
func adopterReadActionAllowed(host, action string) bool {
	switch host {
	case "azure":
		return azureReadPattern.MatchString(action) ||
			slices.ContainsFunc(readActionRules.Azure.ListActions, func(a string) bool { return strings.EqualFold(a, action) })
	case "gcp":
		if !gcpFormat.MatchString(action) {
			return false
		}
		if !slices.Contains(readActionRules.GCP.Verbs, action[strings.LastIndexByte(action, '.')+1:]) {
			return false
		}
		return !slices.ContainsFunc(readActionRules.GCP.RefusedPrefixes, func(p string) bool { return strings.HasPrefix(action, p) })
	}
	return false
}

// azureWildcardRead accepts a pattern with "*" whose last segment is "read", as
// in Reader's "*/read": Azure's "*" matches any characters, but the pattern's
// literal "/read" suffix still has to match the end of the action.
func azureWildcardRead(action string) bool {
	return strings.Contains(action, "*") && strings.HasSuffix(strings.ToLower(action), "/read") &&
		azureReadPattern.MatchString(strings.ReplaceAll(action, "*", "x/x"))
}

// notReadOnly returns the actions the rule refuses, in order.
func notReadOnly(host string, actions []string) []string {
	var out []string
	for _, a := range actions {
		if !ReadActionAllowed(host, a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}
