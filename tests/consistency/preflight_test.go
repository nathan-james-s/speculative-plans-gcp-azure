package consistency

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

// The Azure root's preflight (deploy/azure/preflight) lists the Azure RBAC
// actions the deployer needs, and refuses the plan when one is not granted.
// The list is kept by hand, so it can fall behind the modules: a resource type
// added to a module, with no action for it in the list, passes the preflight
// and fails halfway through an apply. This test walks every module the root
// calls, and fails for a resource type it has no entry for (add one below),
// and for an action an entry needs that the preflight's list leaves out.

// azureResourceActions are the Azure RBAC actions creating (or, where the
// apply replaces or removes it, deleting) each resource type needs. Reads are
// not listed: the preflight checks writes, deletes, and actions.
var azureResourceActions = map[string][]string{
	"azurerm_resource_group":                  {"Microsoft.Resources/subscriptions/resourceGroups/write"},
	"azurerm_role_assignment":                 {"Microsoft.Authorization/roleAssignments/write", "Microsoft.Authorization/roleAssignments/delete"},
	"azurerm_role_definition":                 {"Microsoft.Authorization/roleDefinitions/write", "Microsoft.Authorization/roleDefinitions/delete"},
	"azurerm_management_lock":                 {"Microsoft.Authorization/locks/write", "Microsoft.Authorization/locks/delete"},
	"azurerm_container_app_environment":       {"Microsoft.App/register/action", "Microsoft.App/managedEnvironments/write", "Microsoft.OperationalInsights/workspaces/sharedKeys/action"},
	"azurerm_container_app":                   {"Microsoft.App/containerApps/write", "Microsoft.App/managedEnvironments/join/action", "Microsoft.ManagedIdentity/userAssignedIdentities/assign/action"},
	"azurerm_container_app_job":               {"Microsoft.App/jobs/write", "Microsoft.App/managedEnvironments/join/action", "Microsoft.ManagedIdentity/userAssignedIdentities/assign/action"},
	"azurerm_storage_account":                 {"Microsoft.Storage/register/action", "Microsoft.Storage/storageAccounts/write"},
	"azurerm_storage_management_policy":       {"Microsoft.Storage/storageAccounts/managementPolicies/write"},
	"azurerm_storage_container":               {"Microsoft.Storage/storageAccounts/blobServices/containers/write"},
	"azurerm_storage_table":                   {"Microsoft.Storage/storageAccounts/tableServices/tables/write"},
	"azurerm_storage_queue":                   {"Microsoft.Storage/storageAccounts/queueServices/queues/write"},
	"azurerm_key_vault":                       {"Microsoft.KeyVault/register/action", "Microsoft.KeyVault/vaults/write"},
	"azurerm_user_assigned_identity":          {"Microsoft.ManagedIdentity/register/action", "Microsoft.ManagedIdentity/userAssignedIdentities/write"},
	"azurerm_log_analytics_workspace":         {"Microsoft.OperationalInsights/register/action", "Microsoft.OperationalInsights/workspaces/write"},
	"azurerm_monitor_diagnostic_setting":      {"Microsoft.Insights/register/action", "Microsoft.Insights/diagnosticSettings/write"},
	"azurerm_monitor_data_collection_rule":    {"Microsoft.Insights/dataCollectionRules/write"},
	"azurerm_logic_app_workflow":              {"Microsoft.Logic/register/action", "Microsoft.Logic/workflows/write", "Microsoft.ManagedIdentity/userAssignedIdentities/assign/action"},
	"azurerm_logic_app_action_custom":         {"Microsoft.Logic/workflows/write"},
	"azurerm_logic_app_trigger_recurrence":    {"Microsoft.Logic/workflows/write"},
	"azurerm_consumption_budget_subscription": {"Microsoft.Consumption/budgets/write"},
	"azurerm_container_registry": {"Microsoft.ContainerRegistry/register/action",
		"Microsoft.ContainerRegistry/registries/write", "Microsoft.ContainerRegistry/registries/delete"},
	"azurerm_container_registry_cache_rule":  {"Microsoft.ContainerRegistry/registries/cacheRules/write", "Microsoft.ContainerRegistry/registries/cacheRules/delete"},
	"azurerm_virtual_network":                {"Microsoft.Network/register/action", "Microsoft.Network/virtualNetworks/write"},
	"azurerm_subnet":                         {"Microsoft.Network/virtualNetworks/subnets/write"},
	"azurerm_route_table":                    {"Microsoft.Network/routeTables/write"},
	"azurerm_subnet_route_table_association": {"Microsoft.Network/virtualNetworks/subnets/write", "Microsoft.Network/routeTables/join/action"},
	"azurerm_network_security_group":         {"Microsoft.Network/networkSecurityGroups/write"},
	"azurerm_subnet_network_security_group_association": {"Microsoft.Network/virtualNetworks/subnets/write",
		"Microsoft.Network/networkSecurityGroups/join/action"},
	"azurerm_network_interface": {"Microsoft.Network/networkInterfaces/write", "Microsoft.Network/virtualNetworks/subnets/join/action"},
	// The VM's OS disk is created with the VM and deleted with it.
	"azurerm_linux_virtual_machine": {"Microsoft.Compute/register/action", "Microsoft.Compute/virtualMachines/write",
		"Microsoft.Compute/virtualMachines/delete", "Microsoft.Network/networkInterfaces/join/action",
		"Microsoft.Compute/disks/write", "Microsoft.Compute/disks/delete"},
}

// azureNoRBACAction are the resource types that need no Azure RBAC action the
// preflight could check, and why.
var azureNoRBACAction = map[string]string{
	"terraform_data":               "no cloud call",
	"time_sleep":                   "no cloud call",
	"random_password":              "no cloud call",
	"random_string":                "no cloud call",
	"random_uuid":                  "no cloud call",
	"random_id":                    "no cloud call",
	"azuread_application":          "Microsoft Graph: the preflight checks Application.ReadWrite.OwnedBy",
	"azuread_service_principal":    "Microsoft Graph: the preflight checks Application.ReadWrite.OwnedBy",
	"azuread_app_role_assignment":  "Microsoft Graph: the preflight checks Application.ReadWrite.OwnedBy",
	"msgraph_resource":             "Microsoft Graph: the preflight checks the Agent ID permissions",
	"msgraph_update_resource":      "Microsoft Graph: the preflight checks the Agent ID permissions",
	"azurerm_storage_blob":         "data plane: the module grants the deployer a data role on the container first",
	"azurerm_storage_table_entity": "data plane: the module grants the deployer a data role on the table first",
	"azurerm_federated_identity_credential": "only with the sample estate's conformance = true, which the root never sets " +
		"(examples/sample-estate/azure applies it, with Owner)",
}

// azapiTypes are the azapi resources, whose Azure resource type is in their
// type attribute: each writes that type.
var azapiTypes = []string{"azapi_resource", "azapi_update_resource", "azapi_resource_action"}

func TestAzurePreflightListsEveryRightTheModulesNeed(t *testing.T) {
	listed := preflightActions(t, "deploy/azure/preflight/main.tf")
	if len(listed) == 0 {
		t.Fatal("found no action in the preflight's required_actions")
	}
	needs := map[string][]string{} // action -> where
	for _, r := range azureRootResources(t, "deploy/azure") {
		var actions []string
		switch {
		case slices.Contains(azapiTypes, r.typ):
			if r.azureType == "" {
				t.Errorf("%s: %s %q has no literal type attribute; give it one or extend this test", r.where, r.typ, r.name)
				continue
			}
			actions = []string{r.azureType + "/write"}
		case azureResourceActions[r.typ] != nil:
			actions = azureResourceActions[r.typ]
		case azureNoRBACAction[r.typ] != "":
			continue
		default:
			t.Errorf("%s: resource type %s is not in this test's table: add the Azure RBAC actions creating it needs to "+
				"azureResourceActions (and to the preflight's required_actions), or say in azureNoRBACAction why it needs none", r.where, r.typ)
			continue
		}
		for _, a := range actions {
			needs[a] = append(needs[a], r.where+" "+r.typ+"."+r.name)
		}
	}
	for _, a := range slices.Sorted(mapKeys(needs)) {
		if !slices.ContainsFunc(listed, func(l string) bool { return strings.EqualFold(l, a) }) {
			t.Errorf("deploy/azure/preflight/main.tf: required_actions does not list %s, which %s needs", a, strings.Join(needs[a], ", "))
		}
	}
}

// The table above is not allowed to fall behind either: an entry for a type no
// module creates any more is removed.
func TestAzurePreflightTableHasNoStaleEntries(t *testing.T) {
	used := map[string]bool{}
	for _, r := range azureRootResources(t, "deploy/azure") {
		used[r.typ] = true
	}
	for typ := range azureResourceActions {
		if !used[typ] {
			t.Errorf("azureResourceActions has %s, which no module of deploy/azure creates", typ)
		}
	}
}

type tfResource struct {
	typ, name, where string
	azureType        string // azapi: the Azure resource type, without its API version
}

// azureRootResources returns the resources of the root at dir (relative to the
// repository) and of every local module it calls, recursively.
func azureRootResources(t *testing.T, dir string) []tfResource {
	t.Helper()
	var out []tfResource
	seen := map[string]bool{}
	var walk func(dir string)
	walk = func(dir string) {
		dir = filepath.Clean(dir)
		if seen[dir] {
			return
		}
		seen[dir] = true
		files, err := filepath.Glob(filepath.Join(repoRoot, dir, "*.tf"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no .tf files (%v)", dir, err)
		}
		for _, f := range files {
			rel := filepath.Join(dir, filepath.Base(f))
			body := parseHCL(t, rel)
			for _, b := range body.Blocks {
				switch {
				case b.Type == "resource" && len(b.Labels) == 2:
					r := tfResource{typ: b.Labels[0], name: b.Labels[1], where: rel}
					if a, ok := b.Body.Attributes["type"]; ok {
						if v, diags := a.Expr.Value(nil); !diags.HasErrors() && v.Type() == cty.String {
							r.azureType = strings.SplitN(v.AsString(), "@", 2)[0]
						}
					}
					out = append(out, r)
				case b.Type == "module":
					a, ok := b.Body.Attributes["source"]
					if !ok {
						continue
					}
					v, diags := a.Expr.Value(nil)
					if diags.HasErrors() || v.Type() != cty.String {
						t.Fatalf("%s: module %v has a source that is not a literal string", rel, b.Labels)
					}
					if src := v.AsString(); strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") {
						walk(filepath.Join(dir, src))
					}
				}
			}
		}
	}
	walk(dir)
	sort.Slice(out, func(i, j int) bool { return out[i].where+out[i].typ+out[i].name < out[j].where+out[j].typ+out[j].name })
	return out
}

// preflightActions returns every string in the preflight's
// local.required_actions, whatever condition adds it.
func preflightActions(t *testing.T, rel string) []string {
	t.Helper()
	var out []string
	for _, b := range parseHCL(t, rel).Blocks {
		if a, ok := b.Body.Attributes["required_actions"]; ok && b.Type == "locals" {
			out = append(out, literalStrings(a.Expr)...)
		}
	}
	return out
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
