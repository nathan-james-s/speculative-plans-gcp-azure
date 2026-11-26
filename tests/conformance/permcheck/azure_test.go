package permcheck

import (
	"fmt"
	"strings"
	"testing"
)

const (
	c        = "Microsoft.Storage/storageAccounts/blobServices/containers"
	platAcct = "/subscriptions/s/resourcegroups/rg-specplan/providers/microsoft.storage/storageaccounts/plat"
	stAcct   = "/subscriptions/s/resourcegroups/rg-estate/providers/microsoft.storage/storageaccounts/ststate"
)

// The conditions modules/azure-workspace writes, rendered for payments-dev.
var (
	runnerCondition = strings.NewReplacer("C", c).Replace(`(
 (
  !(ActionMatches{'C/blobs/read'})
 )
 OR
 (
  @Resource[C:name] StringEquals 'platform'
  AND
  @Resource[C/blobs:path] StringStartsWith 'ws/payments-dev/'
 )
)
AND
(
 (
  !(ActionMatches{'C/blobs/add/action'})
 )
 OR
 (
  @Resource[C:name] StringEquals 'platform'
  AND
  @Resource[C/blobs:path] StringLike 'ws/payments-dev/runs/*/out/*'
 )
)`)
	// modules/azure-workspace's grant of the plan policy archive.
	policyCondition = strings.NewReplacer("C", c).Replace(`(
 (
  !(ActionMatches{'C/blobs/read'})
 )
 OR
 (
  @Resource[C:name] StringEquals 'platform'
  AND
  @Resource[C/blobs:path] StringEquals 'policy/plan-policy.tar.gz'
 )
)`)
	stateCondition = strings.NewReplacer("C", c).Replace(`(
 (
  !(ActionMatches{'C/blobs/read'} AND NOT SubOperationMatches{'Blob.List'})
 )
 OR
 (
  @Resource[C/blobs:path] StringStartsWith 'payments-dev/'
 )
)
AND
(
 (
  !(ActionMatches{'C/blobs/read'} AND SubOperationMatches{'Blob.List'})
 )
 OR
 (
  @Request[C/blobs:prefix] StringStartsWith 'payments-dev/'
 )
)`)
)

func role(name string, actions, dataActions []string) armRoleDefinition {
	var d armRoleDefinition
	d.Properties.RoleName = name
	d.Properties.Permissions = append(d.Properties.Permissions, struct {
		Actions        []string `json:"actions"`
		NotActions     []string `json:"notActions"`
		DataActions    []string `json:"dataActions"`
		NotDataActions []string `json:"notDataActions"`
	}{Actions: actions, DataActions: dataActions})
	return d
}

func assignment(principal, scope, condition string) armRoleAssignment {
	var a armRoleAssignment
	a.Properties.PrincipalID, a.Properties.Scope, a.Properties.Condition = principal, scope, condition
	return a
}

var testProt = []protected{
	{id: stAcct + "/blobservices/default/containers/tfstate", res: Resource{Kind: KindState, Location: Location{Store: "ststate", Container: "tfstate"}}},
	{id: platAcct + "/blobservices/default/containers/platform", res: Resource{Kind: KindPlatform}},
	{id: platAcct + "/tableservices/default/tables/records", res: Resource{Kind: KindRecords}},
}

var (
	// The built-in role's actions, including generateUserDelegationKey.
	blobReader      = role("Storage Blob Data Reader", []string{"Microsoft.Storage/storageAccounts/blobServices/containers/read", "Microsoft.Storage/storageAccounts/blobServices/generateUserDelegationKey/action"}, []string{c + "/blobs/read"})
	planReader      = role("plan reader", []string{"Microsoft.Web/sites/read"}, nil)
	blobContributor = role("Storage Blob Data Contributor", nil, []string{c + "/blobs/delete", c + "/blobs/read", c + "/blobs/write", c + "/blobs/move/action", c + "/blobs/add/action"})
	runnerBlob      = role("runner blob", nil, []string{c + "/blobs/read", c + "/blobs/add/action"})
	policyReader    = role("policy reader", nil, []string{c + "/blobs/read"})
	contributor     = role("Contributor", []string{"*"}, nil)
	reader          = role("Reader", []string{"*/read"}, nil)
)

// The grants the workspace module makes translate into narrowed grants, and
// the rules find nothing.
func TestAzureModuleGrantsAreClean(t *testing.T) {
	var grants []Grant
	grants = append(grants, grantsFor(assignment(planA, stAcct+"/blobServices/default/containers/tfstate", stateCondition), blobReader, testProt)...)
	grants = append(grants, grantsFor(assignment(planA, platAcct+"/blobServices/default/containers/platform", runnerCondition), runnerBlob, testProt)...)
	grants = append(grants, grantsFor(assignment(planA, "/subscriptions/s/resourceGroups/workload", ""), reader, testProt)...)
	grants = append(grants, grantsFor(assignment(planA, "/subscriptions/s/resourceGroups/workload", ""), planReader, testProt)...)
	grants = append(grants, grantsFor(assignment(planA, platAcct+"/blobServices/default/containers/platform", policyCondition), policyReader, testProt)...)
	if len(grants) != 4 {
		t.Fatalf("grants: %+v", grants)
	}
	if p := grants[3].Resource.Paths; len(p) != 1 || p[0] != PlanPolicyArchiveKey || !grants[3].Resource.Exact || !grants[3].Access.Read || grants[3].Access.List {
		t.Errorf("policy archive grant (one object, no list): %+v", grants[3])
	}
	if grants[0].Resource.Location.Prefix != "payments-dev/" || !grants[0].Access.Read || grants[0].Access.Lock {
		t.Errorf("state grant: %+v", grants[0])
	}
	if p := grants[1].Resource.Paths; len(p) != 1 || p[0] != "ws/payments-dev/" || !grants[1].Access.Read || grants[1].Access.Create {
		t.Errorf("runner read grant: %+v", grants[1])
	}
	if p := grants[2].Resource.Paths; len(p) != 1 || p[0] != "ws/payments-dev/runs/*/out/*" || !grants[2].Access.Create || grants[2].Access.Write {
		t.Errorf("runner create grant: %+v", grants[2])
	}
	inv := Inventory{
		Workspaces: []Workspace{{Name: "payments-dev", PlanPrincipal: planA, Locations: []Location{{Store: "ststate", Container: "tfstate", Prefix: "payments-dev/"}}}},
		Grants:     grants,
	}
	if f := Check(inv); len(f) != 0 {
		t.Errorf("findings: %v", f)
	}
}

// Drifted assignments, as Azure would return them, are caught.
func TestAzureDriftIsCaught(t *testing.T) {
	ws := []Workspace{
		{Name: "payments-dev", PlanPrincipal: planA, Locations: []Location{{Store: "ststate", Container: "tfstate", Prefix: "payments-dev/"}}},
		{Name: "network-prod", PlanPrincipal: planB, Locations: []Location{{Store: "ststate", Container: "tfstate", Prefix: "network-prod/"}}},
	}
	for _, tc := range []struct {
		name string
		a    armRoleAssignment
		d    armRoleDefinition
		rule string
	}{
		{"contributor on state takes the lock", assignment(planA, stAcct+"/blobServices/default/containers/tfstate", stateCondition), blobContributor, RulePlanLock},
		{"reader without its prefix condition", assignment(planA, stAcct+"/blobServices/default/containers/tfstate", ""), blobReader, RuleCrossWorkspace},
		{"reader on the whole account", assignment(planA, stAcct, ""), blobReader, RuleCrossWorkspace},
		{"runner role without its condition reads everything", assignment(planA, platAcct+"/blobServices/default/containers/platform", ""), runnerBlob, RuleRunnerRecords},
		{"policy reader on another object", assignment(planA, platAcct+"/blobServices/default/containers/platform",
			strings.Replace(policyCondition, "policy/plan-policy.tar.gz", "content/abc", 1)), policyReader, RuleRunnerRecords},
		{"policy reader without its condition", assignment(planA, platAcct+"/blobServices/default/containers/platform", ""), policyReader, RuleRunnerRecords},
		// A prefix on the archive's name also reaches policy/plan-policy.tar.gz.old
		// and anything else that starts with it.
		{"policy reader on a prefix of the archive's name", assignment(planA, platAcct+"/blobServices/default/containers/platform",
			strings.Replace(policyCondition, "StringEquals 'policy/plan-policy.tar.gz'", "StringStartsWith 'policy/plan-policy.tar.gz'", 1)), policyReader, RuleRunnerRecords},
		{"an exact-path condition on a role that can create", assignment(planA, platAcct+"/blobServices/default/containers/platform", policyCondition), runnerBlob, RulePlanWrite},
		{"Contributor on the platform resource group", assignment(planA, "/subscriptions/s/resourceGroups/rg-specplan", ""), contributor, RulePlanWrite},
		// FR-010, FR-012: the read-only rule of extra_read_actions, applied to
		// live roles. A storage key or SAS can write state; the VM write is one
		// the named write actions above don't cover.
		{"plan reader lists storage keys", assignment(planA, "/subscriptions/s/resourceGroups/workload", ""), role("plan reader", []string{"Microsoft.Storage/storageAccounts/listKeys/action"}, nil), RulePlanNotReadOnly},
		{"plan reader lists account SAS", assignment(planA, "/subscriptions/s/resourceGroups/workload", ""), role("plan reader", []string{"Microsoft.Storage/storageAccounts/listAccountSas/action"}, nil), RulePlanNotReadOnly},
		{"plan reader lists service SAS", assignment(planA, "/subscriptions/s/resourceGroups/workload", ""), role("plan reader", []string{"Microsoft.Storage/storageAccounts/listServiceSas/action"}, nil), RulePlanNotReadOnly},
		{"plan reader writes virtual machines", assignment(planA, "/subscriptions/s/resourceGroups/workload", ""), role("plan reader", []string{"Microsoft.Compute/virtualMachines/write"}, nil), RulePlanNotReadOnly},
		{"plan reader with a wildcard", assignment(planA, "/subscriptions/s/resourceGroups/workload", ""), role("plan reader", []string{"Microsoft.Storage/*"}, nil), RulePlanNotReadOnly},
		{"a caller with blob reader on state", assignment(dev, stAcct+"/blobServices/default/containers/tfstate", stateCondition), blobReader, RuleCallerAccess},
		{"a caller as Contributor of the subscription", assignment(dev, "/subscriptions/s", ""), contributor, RuleCallerAccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prot := append([]protected(nil), testProt...)
			inv := Inventory{Workspaces: ws, Callers: []string{dev}, Grants: grantsFor(tc.a, tc.d, lower(prot))}
			found := false
			for _, f := range Check(inv) {
				if f.Rule == tc.rule {
					found = true
				}
			}
			if !found {
				t.Errorf("no %s finding: %v (grants %+v)", tc.rule, Check(inv), inv.Grants)
			}
		})
	}
}

func lower(p []protected) []protected {
	for i := range p {
		p[i].id = strings.ToLower(p[i].id)
	}
	return p
}

// A container app that runs the runner is a warm runner, with every identity
// it can run as; the Plan API's app is not.
func TestWarmRunnerAppsAreRecognised(t *testing.T) {
	app := func(name string, env map[string]string, system string, users ...string) armContainerResource {
		var a armContainerResource
		a.Name = name
		a.Identity.PrincipalID = system
		a.Identity.UserAssignedIdentities = map[string]struct {
			PrincipalID string `json:"principalId"`
			ClientID    string `json:"clientId"`
		}{}
		for i, u := range users {
			a.Identity.UserAssignedIdentities[fmt.Sprintf("/id/%d", i)] = struct {
				PrincipalID string `json:"principalId"`
				ClientID    string `json:"clientId"`
			}{PrincipalID: u}
		}
		a.Properties.Template.Containers = append(a.Properties.Template.Containers, struct {
			Env []armEnv `json:"env"`
		}{})
		for k, v := range env {
			a.Properties.Template.Containers[0].Env = append(a.Properties.Template.Containers[0].Env, armEnv{Name: k, Value: v})
		}
		return a
	}
	wr, ok := warmRunnerOf(app("wr-payments-dev", map[string]string{"SPECPLAN_WORKSPACE": "payments-dev", "SPECPLAN_RUNNER_MODE": "warm"}, "", planA))
	if !ok || wr.Workspace != "payments-dev" || wr.Name != "wr-payments-dev" || fmt.Sprint(wr.Principals) != "[plan-a]" {
		t.Errorf("warm runner: %+v, %v", wr, ok)
	}
	wr, ok = warmRunnerOf(app("wr-x", map[string]string{"SPECPLAN_RUNNER_MODE": "warm"}, apiMI, planB, planA))
	if !ok || fmt.Sprint(wr.Principals) != "[api-identity plan-a plan-b]" {
		t.Errorf("warm runner with three identities: %+v, %v", wr, ok)
	}
	if _, ok := warmRunnerOf(app("ca-api", map[string]string{"SPECPLAN_HOST": "azure", "SPECPLAN_STORES": "{}"}, "", apiMI)); ok {
		t.Error("the API app was taken for a warm runner")
	}
}

func TestWildcard(t *testing.T) {
	for _, tc := range []struct {
		p, s string
		ok   bool
	}{
		{"*", "microsoft.storage/storageaccounts/listkeys/action", true},
		{"*/read", "microsoft.storage/storageaccounts/read", true},
		{"*/read", "microsoft.storage/storageaccounts/write", false},
		{"microsoft.storage/*", "microsoft.storage/storageaccounts/write", true},
		{"microsoft.authorization/*/write", "microsoft.authorization/roleassignments/write", true},
		{"microsoft.authorization/*/write", "microsoft.authorization/roleassignments/read", false},
	} {
		if got := wildcard(tc.p, tc.s); got != tc.ok {
			t.Errorf("wildcard(%q, %q) = %v", tc.p, tc.s, got)
		}
	}
}
