# Azure state for a GCP-hosted platform (spec US4, research.md R26,
# docs/spikes/gcp-to-azure.md). Applied in the Azure subscription that holds the
# state, by someone with Owner there; it needs nothing in GCP.
#
# Per workspace with azurerm state, one user-assigned managed identity: the
# workspace's Azure plan identity. It has no key or secret. Its one federated
# credential trusts exactly one Google identity, the workspace's service account
# (issuer https://accounts.google.com, subject the account's unique ID, audience
# api://AzureADTokenExchange), so only that workspace's runner can act as it.
#
# Every permission an Azure plan identity of a GCP-hosted deployment holds is
# granted in this file:
#   - Storage Blob Data Reader on its state containers, with an ABAC condition
#     for a prefix. No write, delete, or lease, so no state write and no lock
#     (Principle I);
#   - Reader on its read scopes, and an optional custom role with admin-chosen
#     extra read actions (modules/read-actions).

locals {
  name = var.crosscloud_inputs.name
  ws   = var.crosscloud_inputs.workspaces
  tags = merge(var.tags, { app = "specplan", "managed-by" = "terraform" })
  c    = "Microsoft.Storage/storageAccounts/blobServices/containers"

  locations = { for x in flatten([for ws, w in local.ws : [for l in w.state_locations : merge(l, { ws = ws })]]) :
  "${x.ws}|${x.account}/${x.container}/${x.prefix}" => x }
  state_accounts = toset([for l in values(local.locations) : l.account])

  read_scopes = { for ws in keys(local.ws) : ws => [for s in lookup(var.read_scopes, ws, []) :
    can(regex("^[0-9a-fA-F-]{36}$", s)) ? "/subscriptions/${lower(s)}" : s
  ] }
  readers = { for x in flatten([for ws, scopes in local.read_scopes : [for s in scopes : { ws = ws, scope = s }]]) :
  "${x.ws}|${x.scope}" => x }

  extra_actions = { for ws in keys(local.ws) : ws => lookup(var.extra_read_actions, ws, []) if length(lookup(var.extra_read_actions, ws, [])) > 0 && length(local.read_scopes[ws]) > 0 }
  plan_readers = { for x in flatten([for ws, _ in local.extra_actions : [for s in local.read_scopes[ws] : { ws = ws, scope = s }]]) :
  "${x.ws}|${x.scope}" => x }

  unknown_workspaces = setsubtract(concat(keys(var.read_scopes), keys(var.extra_read_actions)), keys(local.ws))
  # extra_read_actions go into a role assigned only in a workspace's read
  # scopes: with none they would grant nothing, so they are refused rather than
  # dropped.
  actions_without_a_scope = sort([for ws, a in var.extra_read_actions : ws if length(a) > 0 && length(lookup(var.read_scopes, ws, [])) == 0])
}

data "azurerm_client_config" "current" {}

# The same rule as the host roots and the permission drift check.
module "read_actions" {
  source  = "../../../modules/read-actions"
  host    = "azure"
  actions = distinct(flatten(values(var.extra_read_actions)))
}

# Checks only: nothing is created.
resource "terraform_data" "checks" {
  lifecycle {
    precondition {
      condition     = data.azurerm_client_config.current.tenant_id == var.crosscloud_inputs.azure_state.tenant_id
      error_message = "The provider signed in to another tenant than crosscloud_inputs.azure_state.tenant_id: the federated credentials must be in the tenant the GCP host's runners exchange their tokens with."
    }
    precondition {
      condition     = length(module.read_actions.refused) == 0
      error_message = "extra_read_actions may only be ${module.read_actions.message}. Refused: ${join(", ", module.read_actions.refused)}."
    }
    precondition {
      condition     = length(local.unknown_workspaces) == 0
      error_message = "read_scopes and extra_read_actions may only name workspaces with azurerm state in crosscloud_inputs: ${join(", ", local.unknown_workspaces)}."
    }
    precondition {
      condition     = length(local.actions_without_a_scope) == 0
      error_message = "extra_read_actions are granted only in the workspace's read_scopes, and these workspaces have none, so the actions would grant nothing: ${join(", ", local.actions_without_a_scope)}. Add read_scopes or remove extra_read_actions."
    }
  }
}

resource "azurerm_resource_group" "xc" {
  name     = "rg-${local.name}-xc"
  location = var.location
  tags     = local.tags
}

resource "azurerm_user_assigned_identity" "plan" {
  for_each            = local.ws
  name                = "id-${local.name}-xc-${each.key}"
  resource_group_name = azurerm_resource_group.xc.name
  location            = azurerm_resource_group.xc.location
  tags                = merge(local.tags, { workspace = each.key })

  depends_on = [terraform_data.checks]
}

# One Google identity, and only it: the workspace's service account.
resource "azurerm_federated_identity_credential" "google" {
  for_each                  = local.ws
  name                      = "google-${local.name}-${each.key}"
  user_assigned_identity_id = azurerm_user_assigned_identity.plan[each.key].id
  issuer                    = "https://accounts.google.com"
  subject                   = each.value.subject
  audience                  = ["api://AzureADTokenExchange"]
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

# Storage Blob Data Reader has blobs/read only: no lease (blobs/write), no
# write, no delete. A prefix adds the same ABAC condition as
# modules/azure-workspace: blob reads under the prefix, and list requests whose
# prefix is under it (`tofu init` lists blobs).
resource "azurerm_role_assignment" "state" {
  for_each = local.locations

  # An account that can't be found has no ID. A normal plan refuses it (the
  # precondition below); `destroy` refreshes with preconditions as warnings and
  # still works this out, so it must stay a string or a destroy after the
  # account is gone can't finish. The stand-in is never sent to Azure.
  scope = (local.state_account_ids[each.value.account] == null
    ? "state-account-not-found/${each.value.account}/blobServices/default/containers/${each.value.container}"
  : "${local.state_account_ids[each.value.account]}/blobServices/default/containers/${each.value.container}")
  role_definition_name = "Storage Blob Data Reader"
  principal_id         = azurerm_user_assigned_identity.plan[each.value.ws].principal_id
  principal_type       = "ServicePrincipal"
  description          = "GCP-hosted ${local.name} plan identity for ${each.value.ws}: state, read only"
  condition_version    = each.value.prefix == "" ? null : "2.0"
  condition            = each.value.prefix == "" ? null : <<-EOT
    (
     (
      !(ActionMatches{'${local.c}/blobs/read'} AND NOT SubOperationMatches{'Blob.List'})
     )
     OR
     (
      @Resource[${local.c}/blobs:path] StringStartsWith '${each.value.prefix}'
     )
    )
    AND
    (
     (
      !(ActionMatches{'${local.c}/blobs/read'} AND SubOperationMatches{'Blob.List'})
     )
     OR
     (
      @Request[${local.c}/blobs:prefix] StringStartsWith '${each.value.prefix}'
     )
    )
  EOT

  lifecycle {
    precondition {
      condition     = local.state_account_ids[each.value.account] != null
      error_message = "State storage account ${each.value.account} was not found in subscription ${var.subscription_id}."
    }
  }
}

# --- Refresh access (read only) ---------------------------------------------

resource "azurerm_role_assignment" "reader" {
  for_each             = local.readers
  scope                = each.value.scope
  role_definition_name = "Reader"
  principal_id         = azurerm_user_assigned_identity.plan[each.value.ws].principal_id
  principal_type       = "ServicePrincipal"
}

resource "azurerm_role_definition" "plan_reader" {
  for_each          = local.extra_actions
  name              = "${local.name}-xc-plan-reader-${each.key}"
  scope             = "/subscriptions/${var.subscription_id}"
  description       = "Extra read actions for the ${each.key} plan identity of the GCP-hosted ${local.name}, chosen by an admin."
  assignable_scopes = local.read_scopes[each.key]
  permissions {
    actions = each.value
  }
  depends_on = [terraform_data.checks]
}

resource "azurerm_role_assignment" "plan_reader" {
  for_each           = local.plan_readers
  scope              = each.value.scope
  role_definition_id = azurerm_role_definition.plan_reader[each.value.ws].role_definition_resource_id
  principal_id       = azurerm_user_assigned_identity.plan[each.value.ws].principal_id
  principal_type     = "ServicePrincipal"
}

# Role assignments take a minute to apply everywhere.
resource "time_sleep" "rbac" {
  create_duration = "${var.rbac_propagation_seconds}s"
  triggers = {
    state       = jsonencode([for a in azurerm_role_assignment.state : a.id])
    readers     = jsonencode([for a in azurerm_role_assignment.reader : a.id])
    credentials = jsonencode([for f in azurerm_federated_identity_credential.google : f.id])
  }
}
