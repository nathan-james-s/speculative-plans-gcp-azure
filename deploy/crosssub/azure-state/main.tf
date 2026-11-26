# Azure state in another subscription than the platform's. Applied in the
# subscription that holds the state, by someone with Owner (or User Access
# Administrator) there; it needs no right in the platform's subscription, and
# the platform's deployer needs none here.
#
# deploy/azure creates each workspace's plan identity (a user-assigned managed
# identity, in the platform's subscription) and grants it read on state in its
# own subscription. For a state location that names another subscription it
# grants nothing: it has no rights there. This root grants each of those
# identities, in this subscription, exactly what deploy/azure would have:
#
#   - Storage Blob Data Reader on each of its state containers, with the same
#     ABAC condition for a prefix (modules/azure-state-read). No write, no
#     delete, no lease, so no state write and no lock (Principle I).
#
# Nothing else: no identity, no resource group, no role definition, and no
# role at management-group or tenant scope. Refresh reads in this subscription
# stay with the platform root's read_scopes, granted by whoever owns them.

locals {
  # A workspace missing from workspace_identities is refused below; its
  # locations are left out here so that the refusal is the one error shown.
  unknown_workspaces = sort(setsubtract(keys(var.state_locations), keys(var.workspace_identities)))

  locations = { for x in flatten([for ws, locs in var.state_locations : [for l in locs : merge(l, { ws = ws })] if contains(keys(var.workspace_identities), ws)]) :
  "${x.ws}|${x.account}/${x.container}/${x.prefix}" => x }
  state_accounts = toset([for l in values(local.locations) : l.account])
}

data "azurerm_client_config" "current" {}

# The role and condition deploy/azure uses for state in its own subscription.
module "state_read" {
  source   = "../../../modules/azure-state-read"
  prefixes = [for l in values(local.locations) : l.prefix]
}

# Checks only: nothing is created.
resource "terraform_data" "checks" {
  lifecycle {
    precondition {
      condition     = lower(data.azurerm_client_config.current.tenant_id) == var.tenant_id
      error_message = "The provider signed in to another tenant than tenant_id (${var.tenant_id}): the plan identities are in the platform's tenant, and this subscription must be in it too."
    }
    precondition {
      condition     = lower(data.azurerm_client_config.current.subscription_id) == var.subscription_id
      error_message = "The provider is working in another subscription than subscription_id (${var.subscription_id})."
    }
    precondition {
      condition     = var.subscription_id != var.platform_subscription_id
      error_message = "subscription_id is the platform's own subscription: deploy/azure grants state there itself. Apply this root in the subscription that holds the state, and set that subscription_id on the state locations in deploy/azure."
    }
    precondition {
      condition     = length(local.unknown_workspaces) == 0
      error_message = "state_locations names workspaces that are not in workspace_identities (pass deploy/azure's workspace_identities output): ${join(", ", local.unknown_workspaces)}."
    }
    precondition {
      condition     = length(flatten(values(var.state_locations))) > 0
      error_message = "state_locations is empty: there is nothing to grant. Use deploy/azure's crosssub_inputs.<this subscription>.state_locations."
    }
  }
}

# --- State access (read only) ------------------------------------------------

# State accounts must be in this subscription.
data "azurerm_resources" "state_account" {
  for_each = local.state_accounts
  type     = "Microsoft.Storage/storageAccounts"
  name     = each.key
}

locals {
  state_account_ids = { for a, d in data.azurerm_resources.state_account : a => try(d.resources[0].id, null) }
}

resource "azurerm_role_assignment" "state" {
  for_each = local.locations

  # An account that can't be found has no ID. A normal plan refuses it (the
  # precondition below); `destroy` refreshes with preconditions as warnings and
  # still works this out, so it must stay a string or a destroy after the
  # account is gone can't finish. The stand-in is never sent to Azure.
  scope = (local.state_account_ids[each.value.account] == null
    ? "state-account-not-found/${each.value.account}/blobServices/default/containers/${each.value.container}"
  : "${local.state_account_ids[each.value.account]}/blobServices/default/containers/${each.value.container}")
  role_definition_name = module.state_read.role
  principal_id         = var.workspace_identities[each.value.ws].principal_id
  principal_type       = "ServicePrincipal"
  description          = "Speculative plan identity for ${each.value.ws}: state, read only"
  condition_version    = each.value.prefix == "" ? null : "2.0"
  condition            = module.state_read.conditions[each.value.prefix]

  depends_on = [terraform_data.checks]

  lifecycle {
    precondition {
      condition     = local.state_account_ids[each.value.account] != null
      error_message = "State storage account ${each.value.account} was not found in subscription ${var.subscription_id}."
    }
  }
}

# Role assignments take a minute to apply everywhere.
resource "time_sleep" "rbac" {
  create_duration = "${var.rbac_propagation_seconds}s"
  triggers = {
    state = jsonencode([for a in azurerm_role_assignment.state : a.id])
  }
}
