# Preflight: fail at plan time, naming the missing right, instead of
# failing halfway through an apply. Two checks:
#
# 1. Azure RBAC. The subscription's effective-permissions API lists the actions
#    the deploying identity holds there; every action the deploy performs must
#    be granted. (The API does not show deny assignments or conditions on role
#    assignment delegation; those still fail at apply.)
# 2. Microsoft Graph. A service principal deployer needs the application
#    permission Application.ReadWrite.OwnedBy (or Application.ReadWrite.All) to
#    register the sign-in applications. A user deployer can't be checked
#    reliably (it depends on tenant settings and directory roles), so it gets a
#    warning instead. With agent_id (enable_agent_id), a service principal also
#    needs the Agent ID permissions listed in local.agent_id_needs.

terraform {
  required_version = ">= 1.13"
  required_providers {
    azapi = {
      source  = "azure/azapi"
      version = ">= 2.14, < 3.0"
    }
    msgraph = {
      source  = "microsoft/msgraph"
      version = ">= 0.6, < 1.0"
    }
  }
}

variable "subscription_id" {
  type = string
}

variable "tenant_id" {
  type = string
}

variable "name" {
  type = string
}

variable "enforce" {
  description = "Fail the plan when a right is missing. Only tests turn this off, to inspect what is missing."
  type        = bool
  default     = true
}

variable "budget_enabled" {
  type    = bool
  default = false
}

variable "image_mirror" {
  description = "The deployment creates the image mirror registry."
  type        = bool
  default     = false
}

variable "agent_id" {
  description = "The deployment creates an Entra Agent ID blueprint and agent identities (enable_agent_id)."
  type        = bool
  default     = false
}

variable "hardened" {
  description = "The deployment uses the hardened profile: a virtual network and the egress proxy VM."
  type        = bool
  default     = false
}

variable "location" {
  description = "The deployment's region. With hardened, the proxy VM's size is checked against the VM sizes and vCPU quota there."
  type        = string
  default     = null
}

variable "proxy_vm_size" {
  description = "With hardened: the proxy VM's size (hardened.proxy_vm_size)."
  type        = string
  default     = "Standard_B2pts_v2"
}

data "azapi_client_config" "current" {}

data "azapi_resource_action" "permissions" {
  type                   = "Microsoft.Resources/subscriptions@2022-04-01" # the version the permissions API accepts
  resource_id            = "/subscriptions/${var.subscription_id}"
  action                 = "providers/Microsoft.Authorization/permissions"
  method                 = "GET"
  response_export_values = ["value"]
}

locals {
  required_actions = concat([
    "Microsoft.Resources/subscriptions/resourceGroups/write",
    "Microsoft.Resources/subscriptions/resourceGroups/delete",
    "Microsoft.Authorization/roleAssignments/write",
    "Microsoft.Authorization/roleAssignments/delete",
    "Microsoft.Authorization/roleDefinitions/write",
    "Microsoft.Authorization/roleDefinitions/delete",
    "Microsoft.App/register/action",
    "Microsoft.App/managedEnvironments/write",
    # Creating an app or a job in the environment joins it.
    "Microsoft.App/managedEnvironments/join/action",
    "Microsoft.App/containerApps/write",
    "Microsoft.App/jobs/write",
    "Microsoft.Storage/register/action",
    "Microsoft.Storage/storageAccounts/write",
    "Microsoft.Storage/storageAccounts/managementPolicies/write",
    # The platform container, the records table, and each workspace's dispatch
    # queue, created through Azure Resource Manager (storage_account_id); the
    # sample estate's state container too.
    "Microsoft.Storage/storageAccounts/blobServices/containers/write",
    "Microsoft.Storage/storageAccounts/tableServices/tables/write",
    "Microsoft.Storage/storageAccounts/queueServices/queues/write",
    "Microsoft.KeyVault/register/action",
    "Microsoft.KeyVault/vaults/write",
    "Microsoft.KeyVault/vaults/secrets/write",
    "Microsoft.ManagedIdentity/register/action",
    "Microsoft.ManagedIdentity/userAssignedIdentities/write",
    "Microsoft.ManagedIdentity/userAssignedIdentities/assign/action",
    "Microsoft.OperationalInsights/register/action",
    "Microsoft.OperationalInsights/workspaces/write",
    "Microsoft.OperationalInsights/workspaces/sharedKeys/action",
    "Microsoft.Insights/register/action",
    "Microsoft.Insights/diagnosticSettings/write",
    "Microsoft.Insights/dataCollectionRules/write",
    "Microsoft.Logic/register/action",
    "Microsoft.Logic/workflows/write",
    ],
    var.budget_enabled ? ["Microsoft.Consumption/budgets/write"] : [],
    var.image_mirror ? [
      "Microsoft.ContainerRegistry/register/action",
      "Microsoft.ContainerRegistry/registries/write",
      "Microsoft.ContainerRegistry/registries/delete",
      "Microsoft.ContainerRegistry/registries/cacheRules/write",
      "Microsoft.ContainerRegistry/registries/cacheRules/delete",
    ] : [],
    var.hardened ? [
      "Microsoft.Network/register/action",
      "Microsoft.Network/virtualNetworks/write",
      "Microsoft.Network/virtualNetworks/subnets/write",
      "Microsoft.Network/virtualNetworks/subnets/join/action",
      "Microsoft.Network/routeTables/write",
      "Microsoft.Network/routeTables/join/action",
      "Microsoft.Network/networkSecurityGroups/write",
      "Microsoft.Network/networkSecurityGroups/join/action",
      "Microsoft.Network/networkInterfaces/write",
      "Microsoft.Network/networkInterfaces/join/action",
      "Microsoft.Compute/register/action",
      "Microsoft.Compute/virtualMachines/write",
      "Microsoft.Compute/virtualMachines/delete",
      # The proxy VM's OS disk, which Azure creates with the VM and deletes
      # with it when the VM is replaced.
      "Microsoft.Compute/disks/write",
      "Microsoft.Compute/disks/delete",
      # The proxy VM's OS disk is tagged through the tags API, which the VM
      # resource can't do (modules/azure-hardened).
      "Microsoft.Resources/tags/write",
      # The delete locks on the audit copy and the records table
      # (modules/azure-platform, audit_protection.tf).
      "Microsoft.Authorization/locks/write",
      # Removing a lock deliberately before a destroy (docs/deploy-azure.md,
      # Destroy).
      "Microsoft.Authorization/locks/delete",
    ] : [],
  )

  permission_sets = try(data.azapi_resource_action.permissions.output.value, [])

  # An Azure action pattern ("*", "Microsoft.App/*", "*/read") as a regex.
  action_regex = { for p in distinct(flatten([for s in local.permission_sets : concat(s.actions, try(s.notActions, []))])) :
    p => "^${replace(replace(lower(p), ".", "\\."), "*", ".*")}$"
  }

  missing_actions = [for a in local.required_actions : a if !anytrue([
    for s in local.permission_sets :
    anytrue([for p in s.actions : can(regex(local.action_regex[p], lower(a)))]) &&
    !anytrue([for p in try(s.notActions, []) : can(regex(local.action_regex[p], lower(a)))])
  ])]
}

# Microsoft Graph: what kind of principal is deploying, and, for a service
# principal, which application permissions it holds.
data "msgraph_resource" "deployer" {
  url                    = "directoryObjects/${data.azapi_client_config.current.object_id}"
  response_export_values = { type = "\"@odata.type\"" }
}

data "msgraph_resource" "graph_sp" {
  url                    = "servicePrincipals(appId='00000003-0000-0000-c000-000000000000')"
  response_export_values = { roles = "appRoles[].{id: id, value: value}" }
}

locals {
  deployer_is_sp = try(data.msgraph_resource.deployer.output.type, "") == "#microsoft.graph.servicePrincipal"
  graph_role_ids = { for r in try(data.msgraph_resource.graph_sp.output.roles, []) : r.value => r.id }
}

data "msgraph_resource" "deployer_app_roles" {
  count                  = local.deployer_is_sp ? 1 : 0
  url                    = "servicePrincipals/${data.azapi_client_config.current.object_id}/appRoleAssignments"
  response_export_values = { ids = "value[?resourceId=='${try(data.msgraph_resource.graph_sp.id, "")}'].appRoleId" }
}

locals {
  can_register_apps = !local.deployer_is_sp || anytrue([
    for v in ["Application.ReadWrite.OwnedBy", "Application.ReadWrite.All"] :
    contains(try(data.msgraph_resource.deployer_app_roles[0].output.ids, []), lookup(local.graph_role_ids, v, "-"))
  ])

  # With agent_id, a service principal deployer also needs to create, read, and
  # delete the three Agent ID object types (modules/azure-agent-id). Each need
  # is met by its least-privileged Graph application permission or one of the
  # higher ones Microsoft Graph's reference lists for that call (checked
  # 2026-11-21; docs/spikes/agent-id.md). Agent identities have no higher
  # permission for delete.
  agent_id_needs = {
    "AgentIdentityBlueprint.Create"                     = ["AgentIdentityBlueprint.Create", "AgentIdentityBlueprint.ReadWrite.All"]
    "AgentIdentityBlueprint.Read.All"                   = ["AgentIdentityBlueprint.Read.All", "AgentIdentityBlueprint.ReadWrite.All", "Application.Read.All", "Application.ReadWrite.All"]
    "AgentIdentityBlueprint.DeleteRestore.All"          = ["AgentIdentityBlueprint.DeleteRestore.All", "AgentIdentityBlueprint.ReadWrite.All"]
    "AgentIdentityBlueprintPrincipal.Create"            = ["AgentIdentityBlueprintPrincipal.Create", "AgentIdentityBlueprintPrincipal.ReadWrite.All"]
    "AgentIdentityBlueprintPrincipal.Read.All"          = ["AgentIdentityBlueprintPrincipal.Read.All", "AgentIdentityBlueprintPrincipal.ReadWrite.All", "Application.Read.All", "Application.ReadWrite.All"]
    "AgentIdentityBlueprintPrincipal.DeleteRestore.All" = ["AgentIdentityBlueprintPrincipal.DeleteRestore.All", "AgentIdentityBlueprintPrincipal.ReadWrite.All"]
    "AgentIdentity.Create.All"                          = ["AgentIdentity.Create.All", "AgentIdentity.ReadWrite.All"]
    "AgentIdentity.Read.All"                            = ["AgentIdentity.Read.All", "AgentIdentity.ReadWrite.All", "Application.Read.All", "Application.ReadWrite.All"]
    "AgentIdentity.DeleteRestore.All"                   = ["AgentIdentity.DeleteRestore.All"]
  }
  missing_agent_id_permissions = var.agent_id && local.deployer_is_sp ? [
    for need, any_of in local.agent_id_needs : need if !anytrue([
      for v in any_of : contains(try(data.msgraph_resource.deployer_app_roles[0].output.ids, []), lookup(local.graph_role_ids, v, "-"))
    ])
  ] : []
}

resource "terraform_data" "preflight" {
  input = {
    missing_actions   = local.missing_actions
    can_register_apps = local.can_register_apps
  }

  lifecycle {
    precondition {
      condition     = !var.enforce || length(local.permission_sets) > 0
      error_message = "Preflight: could not read your permissions on subscription ${var.subscription_id}. Check that you are signed in to tenant ${var.tenant_id} and can read the subscription."
    }
    precondition {
      condition     = !var.enforce || length(local.missing_actions) == 0
      error_message = "Preflight: the deploying identity is missing these rights on subscription ${var.subscription_id}: ${join(", ", local.missing_actions)}. Owner on the subscription includes all of them."
    }
    precondition {
      condition     = !var.enforce || local.can_register_apps
      error_message = "Preflight: the deploying service principal needs the Microsoft Graph application permission Application.ReadWrite.OwnedBy (with admin consent) to register the sign-in applications."
    }
    precondition {
      condition     = !var.enforce || length(local.missing_agent_id_permissions) == 0
      error_message = "Preflight: enable_agent_id is on, and the deploying service principal is missing these Microsoft Graph application permissions (each needs admin consent, which a Privileged Role Administrator can grant): ${join(", ", local.missing_agent_id_permissions)}. See docs/deploy-azure.md, The Agent ID switch."
    }
  }
}

check "user_deployer_agent_id" {
  assert {
    condition     = !var.agent_id || local.deployer_is_sp
    error_message = "Preflight: enable_agent_id is on and you are deploying as a user. Creating the blueprint needs the Agent ID Developer or Agent ID Administrator role (or the tenant setting that lets users create agent blueprints), and the Graph token must carry the Agent ID delegated permissions; this was not tested. A service principal deployer is the documented path."
  }
}

check "user_deployer_can_register_apps" {
  assert {
    condition     = local.deployer_is_sp
    error_message = "Preflight: deploying as a user. The apply registers three Entra applications; if your tenant restricts app registration, you need the Application Developer role."
  }
}

# This subscription allows a limited number of Container Apps environments
# (one in a new subscription). Warn early if one already exists.
data "azapi_resource_list" "environments" {
  type                   = "Microsoft.App/managedEnvironments@2024-03-01"
  parent_id              = "/subscriptions/${var.subscription_id}"
  response_export_values = { names = "value[].name" }
}

check "container_apps_environment_quota" {
  assert {
    condition     = length([for n in try(data.azapi_resource_list.environments.output.names, []) : n if n != "cae-${var.name}"]) == 0
    error_message = "Preflight: this subscription already has Container Apps environments (${join(", ", try(data.azapi_resource_list.environments.output.names, []))}). New subscriptions are limited to one; if the apply fails with MaxNumberOfGlobalEnvironmentsInSubExceeded, request a quota increase or use another subscription."
  }
}

# ------------------------------------------------- hardened: the proxy VM's size

# A new subscription may have a vCPU quota of 0 for every burstable family
# (self-service requests for 2 vCPUs of the Bpsv2, Bsv2 and Basv2 families in
# East US were refused on the project's test subscription on 2026-11-22), and
# then the apply fails at the VM, late. So at plan time: is the size offered to
# this subscription in the region, and are its vCPUs free in its family's quota
# and in the region's total? If not, refuse, naming the family, how to ask for
# quota, and the cheapest size below that is offered and has quota, with its
# cost.
#
# Two GET calls, only on the hardened profile: the Resource SKUs list (each VM
# size's family, vCPUs, and any restriction for this subscription) and the
# Compute usages of the region (each family's quota and use). They go through
# azapi_resource_action on the subscription, like the permissions call above,
# with the API versions those two endpoints accept.
locals {
  vm_location = lower(replace(coalesce(var.location, "-"), " ", ""))
}

data "azapi_resource_action" "vm_sizes" {
  count       = var.hardened ? 1 : 0
  type        = "Microsoft.Resources/subscriptions@2021-07-01" # the version the Resource SKUs API accepts
  resource_id = "/subscriptions/${var.subscription_id}"
  action      = "providers/Microsoft.Compute/skus"
  method      = "GET"
  query_parameters = {
    "$filter" = ["location eq '${local.vm_location}'"]
  }
  response_export_values = {
    sizes = "value[?resourceType=='virtualMachines'].{name: name, family: family, vcpus: capabilities[?name=='vCPUs'].value | [0], restriction: restrictions[?type=='Location'].reasonCode | [0]}"
  }
}

data "azapi_resource_action" "vm_usages" {
  count                  = var.hardened ? 1 : 0
  type                   = "Microsoft.Resources/subscriptions@2024-07-01" # a Compute API version
  resource_id            = "/subscriptions/${var.subscription_id}"
  action                 = "providers/Microsoft.Compute/locations/${local.vm_location}/usages"
  method                 = "GET"
  response_export_values = { usages = "value[].{name: name.value, current: currentValue, limit: limit}" }
}

locals {
  # Sizes the proxy runs on, cheapest first, with East US Linux pay-as-you-go
  # list prices (Azure retail prices API, read 2026-11-21 and 2026-11-22; 730
  # hours). The proxy needs 1 GiB; Standard_D1pls_v7 ran it on a real
  # deployment on 2026-11-21. Prices differ by region; docs/cost.md.
  proxy_candidates = [
    { size = "Standard_B2pts_v2", monthly_usd = 6.13 },
    { size = "Standard_B2ats_v2", monthly_usd = 6.86 },
    { size = "Standard_B1s", monthly_usd = 7.59 },
    { size = "Standard_B2ts_v2", monthly_usd = 7.59 },
    { size = "Standard_A1_v2", monthly_usd = 31.39 },
    { size = "Standard_D1pls_v7", monthly_usd = 31.61 },
    { size = "Standard_D2pls_v6", monthly_usd = 45.26 },
    { size = "Standard_D2pls_v5", monthly_usd = 49.64 },
  ]
  # The hardened profile's idle charge without the VM: the environment's load
  # balancer and public IP, the VM's disk, and what minimal has (docs/cost.md).
  hardened_idle_without_vm_usd = 23.67

  vm_sizes  = { for s in try(data.azapi_resource_action.vm_sizes[0].output.sizes, []) : lower(s.name) => s... }
  vm_usages = { for u in try(data.azapi_resource_action.vm_usages[0].output.usages, []) : lower(u.name) => u... }

  # Per size: offered to this subscription here, its family, vCPUs, and the
  # family's and the region's free vCPUs.
  vm_fit = { for n in distinct(concat([var.proxy_vm_size], [for c in local.proxy_candidates : c.size])) : n => {
    offered       = contains(keys(local.vm_sizes), lower(n)) && try(local.vm_sizes[lower(n)][0].restriction, null) == null
    restriction   = try(local.vm_sizes[lower(n)][0].restriction, null)
    family        = try(local.vm_sizes[lower(n)][0].family, null)
    vcpus         = try(tonumber(local.vm_sizes[lower(n)][0].vcpus), 0)
    family_limit  = try(local.vm_usages[lower(local.vm_sizes[lower(n)][0].family)][0].limit, 0)
    family_free   = try(local.vm_usages[lower(local.vm_sizes[lower(n)][0].family)][0].limit - local.vm_usages[lower(local.vm_sizes[lower(n)][0].family)][0].current, 0)
    regional_free = try(local.vm_usages["cores"][0].limit - local.vm_usages["cores"][0].current, 0)
  } }
  vm_fits = { for n, f in local.vm_fit : n => f.offered && f.vcpus > 0 && f.family_free >= f.vcpus && f.regional_free >= f.vcpus }

  proxy_vm         = local.vm_fit[var.proxy_vm_size]
  proxy_vm_fits    = !var.hardened || local.vm_fits[var.proxy_vm_size]
  proxy_suggestion = try([for c in local.proxy_candidates : c if c.size != var.proxy_vm_size && local.vm_fits[c.size]][0], null)

  proxy_problem = !local.proxy_vm.offered ? (
    local.proxy_vm.restriction != null ?
    "hardened.proxy_vm_size = \"${var.proxy_vm_size}\" is not offered to this subscription in ${local.vm_location} (${local.proxy_vm.restriction})." :
    "hardened.proxy_vm_size = \"${var.proxy_vm_size}\" is not a VM size offered in ${local.vm_location}."
    ) : local.proxy_vm.family_free < local.proxy_vm.vcpus ? (
    "hardened.proxy_vm_size = \"${var.proxy_vm_size}\" needs ${local.proxy_vm.vcpus} vCPUs of the VM family ${local.proxy_vm.family} in ${local.vm_location}, and this subscription has ${max(local.proxy_vm.family_free, 0)} free (quota ${local.proxy_vm.family_limit}). Ask for ${local.proxy_vm.vcpus} vCPUs of that family: in the Azure portal, Quotas, Compute, filter on the family and the region, and request a new limit; Azure may refuse a self-service request on a new subscription, and then a support request (quota increase) is the way."
    ) : (
    "hardened.proxy_vm_size = \"${var.proxy_vm_size}\" needs ${local.proxy_vm.vcpus} vCPUs, and this subscription's total regional vCPU quota in ${local.vm_location} has ${max(local.proxy_vm.regional_free, 0)} free. Ask for more Total Regional vCPUs in the Azure portal (Quotas, Compute)."
  )

  proxy_alternative = local.proxy_suggestion == null ? (
    "None of the sizes the preflight knows (${join(", ", [for c in local.proxy_candidates : c.size])}) is offered with free quota here either; request quota for one of them, or use another region."
    ) : (
    "Or set hardened.proxy_vm_size = \"${local.proxy_suggestion.size}\" (family ${local.vm_fit[local.proxy_suggestion.size].family}, which has quota here): about ${format("%.2f", local.proxy_suggestion.monthly_usd)} USD a month at East US list prices, which puts the hardened profile's idle cost at about ${format("%.2f", local.hardened_idle_without_vm_usd + local.proxy_suggestion.monthly_usd)} USD a month${local.hardened_idle_without_vm_usd + local.proxy_suggestion.monthly_usd > 50 ? ", above the 50 USD a month idle target" : ""} (docs/cost.md)."
  )
}

resource "terraform_data" "proxy_vm_quota" {
  count = var.hardened ? 1 : 0
  input = var.proxy_vm_size

  lifecycle {
    precondition {
      condition     = !var.enforce || length(local.vm_sizes) > 0
      error_message = "Preflight: could not read the VM sizes offered in ${local.vm_location}. Check that location is an Azure region name (for example eastus)."
    }
    precondition {
      condition     = !var.enforce || local.proxy_vm_fits
      error_message = "Preflight: ${local.proxy_problem} ${local.proxy_alternative}"
    }
  }
}

output "proxy_vm" {
  description = "With hardened: the proxy VM size's family, vCPUs, and free quota, whether it fits, and the cheapest size that does. Null on minimal."
  value = var.hardened ? merge(local.proxy_vm, {
    size       = var.proxy_vm_size
    fits       = local.proxy_vm_fits
    suggestion = local.proxy_suggestion
    message    = local.proxy_vm_fits ? null : "${local.proxy_problem} ${local.proxy_alternative}"
  }) : null
}

output "passed" {
  description = "Depend on this so nothing is created before the preflight passes."
  value       = terraform_data.preflight.id
}

output "missing_actions" {
  value = local.missing_actions
}

output "can_register_apps" {
  value = local.can_register_apps
}

output "missing_agent_id_permissions" {
  value = local.missing_agent_id_permissions
}
