# The Azure sample estate (FR-006): what an adopter's infrastructure looks like
# to the platform. State storage the platform plans against, a stand-in for the
# adopter's apply identity (their CI/CD), a resource group the units manage, and
# a planted secret the units' state holds. The units themselves are in
# examples/sample-estate/azure/live and are applied by the apply identity, the
# way the adopter's CI/CD would.

data "azuread_client_config" "current" {}

locals {
  tags = merge(var.tags, { app = "specplan", purpose = "sample-estate" })
  # Storage account names are global. The suffix is derived from the
  # subscription and the name, not drawn at random, so every name below is
  # known at plan time: deploy/azure keys each workspace's state grant by
  # account name and its refresh grant by scope before anything exists.
  suffix  = substr(sha256("${lower(var.subscription_id)}/${var.name}"), 0, 6)
  compact = substr(replace(lower(var.name), "/[^a-z0-9]/", ""), 0, 10)
  # The workload resource group's ID, built rather than read for the same reason.
  workload_id = "/subscriptions/${lower(var.subscription_id)}/resourceGroups/${azurerm_resource_group.workload.name}"
  # The workspace prefixes inside the one state container: a workspace may own
  # a path prefix of a shared container (US5 scenario 3). The reader workspace
  # (conformance.tf) has one only with conformance on.
  prefixes = merge(
    {
      primary = "${var.workspaces.primary}/"
      other   = "${var.workspaces.other}/"
    },
    var.conformance ? { reader = "${var.workspaces.reader}/" } : {},
  )
  # What can apply the units: the stand-in apply identity and any extra principals.
  appliers = merge(
    { apply = azurerm_user_assigned_identity.apply.principal_id },
    { for i, p in var.apply_principals : "extra-${i}" => p },
  )
}

resource "azurerm_resource_group" "estate" {
  name     = "rg-${var.name}-estate"
  location = var.location
  tags     = local.tags
}

# The resource group the units manage resources in. Plan identities get Reader
# on it (through the workspaces output) so that plans refresh real resources.
resource "azurerm_resource_group" "workload" {
  name     = "rg-${var.name}-estate-workload"
  location = var.location
  tags     = local.tags
}

# --- State storage -----------------------------------------------------------

# Entra ID only (no account keys, no shared access signatures), no public
# access, TLS 1.2: what the platform recommends for state.
resource "azurerm_storage_account" "state" {
  name                             = "st${local.compact}state${local.suffix}"
  resource_group_name              = azurerm_resource_group.estate.name
  location                         = azurerm_resource_group.estate.location
  account_tier                     = "Standard"
  account_replication_type         = "LRS"
  account_kind                     = "StorageV2"
  shared_access_key_enabled        = false
  default_to_oauth_authentication  = true
  allow_nested_items_to_be_public  = false
  cross_tenant_replication_enabled = false
  https_traffic_only_enabled       = true
  min_tls_version                  = "TLS1_2"
  local_user_enabled               = false
  sftp_enabled                     = false
  tags                             = local.tags
}

locals {
  state_container_id = "${azurerm_storage_account.state.id}/blobServices/default/containers/${azurerm_storage_container.state.name}"
}

resource "azurerm_storage_container" "state" {
  name                  = "tfstate"
  storage_account_id    = azurerm_storage_account.state.id
  container_access_type = "private"
}

# Access logging for state (FR-051): every read of the state blobs, including
# the plan identities' reads, lands in this workspace. An adopter does the same
# for their own state accounts.
resource "azurerm_log_analytics_workspace" "estate" {
  name                = "log-${var.name}-estate"
  resource_group_name = azurerm_resource_group.estate.name
  location            = azurerm_resource_group.estate.location
  sku                 = "PerGB2018"
  # Entra ID only: the diagnostic setting below needs no key, and the
  # workspace refuses its shared keys.
  local_authentication_enabled = false
  retention_in_days            = 30
  daily_quota_gb               = var.log_daily_cap_gb
  tags                         = local.tags
}

resource "azurerm_monitor_diagnostic_setting" "state" {
  name                       = "state-access"
  target_resource_id         = "${azurerm_storage_account.state.id}/blobServices/default"
  log_analytics_workspace_id = azurerm_log_analytics_workspace.estate.id

  enabled_log {
    category = "StorageRead"
  }
  enabled_log {
    category = "StorageWrite"
  }
  enabled_log {
    category = "StorageDelete"
  }
}

# --- The stand-in apply identity ---------------------------------------------

# Stands in for the adopter's CI/CD: it writes state (and takes the state lock,
# a blob lease) and changes the workload's resources. Nothing in the platform
# ever holds or uses it (Principle I).
resource "azurerm_user_assigned_identity" "apply" {
  name                = "id-${var.name}-estate-apply"
  resource_group_name = azurerm_resource_group.estate.name
  location            = azurerm_resource_group.estate.location
  tags                = local.tags
}

resource "azurerm_role_assignment" "apply_state" {
  for_each             = local.appliers
  scope                = local.state_container_id
  role_definition_name = "Storage Blob Data Contributor"
  principal_id         = each.value
  description          = "Sample estate: apply (write state, take the state lease)"
}

resource "azurerm_role_assignment" "apply_workload" {
  for_each             = local.appliers
  scope                = azurerm_resource_group.workload.id
  role_definition_name = "Contributor"
  principal_id         = each.value
  description          = "Sample estate: apply (change the workload)"
}

# --- The planted secret --------------------------------------------------------

# The units' apply writes this into state: under a sensitivity mask in
# payments-dev/app, and base64-encoded without one in a resource that unit's
# configuration no longer declares. The platform must never return it in any
# form (FR-018, SC-004). Generated, so no secret value is committed. With
# generate_planted_secret = false (deploy/azure) nothing is generated and
# whoever applies the units picks the value, so the deployment's own state holds
# no secret.
resource "random_password" "planted" {
  count   = var.generate_planted_secret ? 1 : 0
  length  = 28
  special = false
}

moved {
  from = random_password.planted
  to   = random_password.planted[0]
}
