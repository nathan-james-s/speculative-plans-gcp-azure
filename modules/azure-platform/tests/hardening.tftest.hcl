# The platform's hardening settings, tags, and audit protection, offline with
# mocked providers: `tofu test` or `terraform test` in modules/azure-platform.
# Each assertion names one setting, so turning any of them off fails here.
# That Azure then enforces them is for the conformance suite and the permission
# check against a real deployment.

mock_provider "azurerm" {
  mock_resource "azurerm_log_analytics_workspace" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.OperationalInsights/workspaces/log-specplan-audit" }
  }
  mock_resource "azurerm_storage_account" {
    defaults = {
      id                     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat"
      primary_blob_endpoint  = "https://plat.blob.core.windows.net/"
      primary_table_endpoint = "https://plat.table.core.windows.net/"
      primary_queue_endpoint = "https://plat.queue.core.windows.net/"
    }
  }
  mock_resource "azurerm_storage_container" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/blobServices/default/containers/platform" }
  }
  mock_resource "azurerm_storage_table" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/tableServices/default/tables/records" }
  }
  mock_resource "azurerm_key_vault" {
    defaults = {
      id        = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv"
      vault_uri = "https://kv.vault.azure.net/"
    }
  }
  mock_resource "azurerm_container_app_environment" {
    defaults = {
      id             = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.App/managedEnvironments/cae"
      default_domain = "example.eastus.azurecontainerapps.io"
    }
  }
  mock_resource "azurerm_role_definition" {
    defaults = { role_definition_resource_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000f1" }
  }
  mock_resource "azurerm_container_registry" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ContainerRegistry/registries/crspecplanabc123"
      login_server = "crspecplanabc123.azurecr.io"
    }
  }
  mock_resource "azurerm_logic_app_workflow" {
    defaults = {
      id                             = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Logic/workflows/logic-specplan-sweep"
      workflow_outbound_ip_addresses = []
    }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ManagedIdentity/userAssignedIdentities/api"
      principal_id = "00000000-0000-0000-0000-0000000000a1"
      client_id    = "00000000-0000-0000-0000-0000000000a2"
    }
  }
}
mock_provider "azuread" {
  mock_data "azuread_client_config" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  mock_resource "azuread_application" {
    defaults = {
      id        = "/applications/00000000-0000-0000-0000-0000000000c0"
      client_id = "00000000-0000-0000-0000-0000000000c1"
    }
  }
  mock_resource "azuread_service_principal" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000c2" }
  }
}
mock_provider "azapi" {}
mock_provider "random" {
  mock_resource "random_uuid" {
    defaults = { result = "00000000-0000-0000-0000-0000000000e1" }
  }
  mock_resource "random_string" {
    defaults = { result = "abc123" }
  }
}
mock_provider "time" {}
mock_provider "msgraph" {}

variables {
  name            = "specplan"
  location        = "eastus"
  tenant_id       = "00000000-0000-0000-0000-000000000000"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tags            = { app = "specplan", "managed-by" = "terraform", team = "platform" }
  planapi_image   = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
  runner_image    = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  rate_limits = {
    requests_per_minute                  = 120
    max_concurrent_runs                  = 10
    service_max_concurrent_per_workspace = 3
  }
  catalog                    = {}
  retention                  = { output_days = 30, audit_days = 365 }
  log_daily_cap_gb           = 1
  api_max_instances          = 7
  key_vault_purge_protection = false
  enable_device_code_login   = false
  secret_names               = ["team-a-token"]
}

# --- Hardening settings (FR-052, FR-053, R12) -----------------------------------------

run "platform_storage_accepts_identities_only_over_tls_1_2" {
  command = plan
  assert {
    condition     = azurerm_storage_account.platform.shared_access_key_enabled == false
    error_message = "shared keys must be off: a key or SAS can write state and read every run"
  }
  assert {
    condition     = azurerm_storage_account.platform.default_to_oauth_authentication == true && azurerm_storage_account.platform.local_user_enabled == false && azurerm_storage_account.platform.sftp_enabled == false
    error_message = "Entra ID by default, and no local users or SFTP, which have their own credentials"
  }
  assert {
    condition     = azurerm_storage_account.platform.allow_nested_items_to_be_public == false && azurerm_storage_container.platform.container_access_type == "private"
    error_message = "no public blob access, on the account or the container"
  }
  assert {
    condition     = azurerm_storage_account.platform.min_tls_version == "TLS1_2" && azurerm_storage_account.platform.https_traffic_only_enabled == true
    error_message = "TLS 1.2 or later, HTTPS only"
  }
  assert {
    condition     = azurerm_storage_account.platform.cross_tenant_replication_enabled == false && azurerm_storage_account.platform.infrastructure_encryption_enabled == true
    error_message = "no replication to another tenant; infrastructure encryption on"
  }
}

run "the_vault_is_role_based" {
  command = plan
  assert {
    condition     = azurerm_key_vault.platform.rbac_authorization_enabled == true
    error_message = "the vault must use Azure RBAC, so that each secret is granted to one workspace's identity on its own"
  }
  assert {
    condition     = azurerm_key_vault.platform.soft_delete_retention_days == 7 && azurerm_key_vault.platform.purge_protection_enabled == false
    error_message = "minimal: 7 days of soft delete, no purge protection (the root turns it on for hardened)"
  }
}

run "purge_protection_keeps_a_deleted_vault_90_days" {
  command = plan
  variables {
    key_vault_purge_protection = true
  }
  assert {
    condition     = azurerm_key_vault.platform.purge_protection_enabled == true && azurerm_key_vault.platform.soft_delete_retention_days == 90
    error_message = "with purge protection the vault stays soft-deleted 90 days"
  }
}

run "only_assigned_principals_get_a_token_from_this_tenant" {
  command = plan
  assert {
    condition     = azuread_service_principal.api.app_role_assignment_required == true
    error_message = "the API requires assignment: only principals holding the caller role get a token for it"
  }
  assert {
    condition = alltrue(concat(
      [azuread_application.api.sign_in_audience == "AzureADMyOrg"],
      [for c in azuread_application.client : c.sign_in_audience == "AzureADMyOrg"],
    ))
    error_message = "the API and both clients are single-tenant (AzureADMyOrg)"
  }
  assert {
    condition     = one(azuread_application.api.api).requested_access_token_version == 2
    error_message = "v2 access tokens only, so the API trusts one issuer"
  }
}

run "api_replicas_are_bounded" {
  command = plan
  assert {
    condition     = azurerm_container_app.api.template[0].max_replicas == 7 && azurerm_container_app.api.template[0].min_replicas == 0
    error_message = "the API scales from 0 to api_max_instances, which bounds cost and the effective request limit"
  }
}

# The runner's custom role: read and create blobs, nothing else. No write and
# no delete (an existing chunk can't be changed), no control-plane action. The
# per-workspace ABAC condition is in modules/azure-workspace.
run "the_runner_role_reads_and_creates_blobs_only" {
  # Apply against the mocks, so that the account's ID is known.
  command = apply
  assert {
    condition = azurerm_role_definition.runner_blob.permissions[0].data_actions == toset([
      "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read",
      "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/add/action",
    ])
    error_message = "runner role data actions: ${jsonencode(azurerm_role_definition.runner_blob.permissions[0].data_actions)}"
  }
  assert {
    condition = (
      try(length(azurerm_role_definition.runner_blob.permissions[0].actions), 0) == 0 &&
      try(length(azurerm_role_definition.runner_blob.permissions[0].not_data_actions), 0) == 0 &&
      azurerm_role_definition.runner_blob.scope == azurerm_storage_account.platform.id &&
      jsonencode(azurerm_role_definition.runner_blob.assignable_scopes) == jsonencode([azurerm_storage_account.platform.id])
    )
    error_message = "the runner role has no control-plane action and is assignable on the platform account only"
  }
}

run "logs_are_read_with_workspace_permissions_only" {
  command = plan
  assert {
    condition = (
      azurerm_log_analytics_workspace.platform.allow_resource_only_permissions == false &&
      azurerm_log_analytics_workspace.audit.allow_resource_only_permissions == false
    )
    error_message = "a role on the environment alone must not read its logs (resource-context queries)"
  }
  assert {
    condition     = azurerm_log_analytics_workspace.platform.local_authentication_enabled == false && azurerm_log_analytics_workspace.audit.local_authentication_enabled == false
    error_message = "both workspaces refuse shared-key authentication"
  }
}

# The Container Apps ingress is the one proxy that appends to X-Forwarded-For
# (variables.tf, trusted_proxy_hops).
run "the_api_trusts_one_proxy_hop" {
  command = plan
  assert {
    condition     = output.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS == "1"
    error_message = "SPECPLAN_TRUSTED_PROXY_HOPS: ${output.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS}"
  }
}

run "proxy_hops_beyond_what_the_api_accepts_are_refused" {
  command = plan
  variables {
    trusted_proxy_hops = 6
  }
  expect_failures = [var.trusted_proxy_hops]
}

# --- Tags (FR-056): every resource that can carry one ----------------------------------
#
# Azure resources carry the deployment's tags as a map; Entra applications and
# service principals as key=value strings; Key Vault secrets in their
# management-plane body. What can't be tagged is listed in the README.

run "every_taggable_resource_carries_the_tags" {
  command = plan
  variables {
    image_mirror = true
    budget       = { monthly_amount = 50, alert_emails = ["ops@example.com"] }
  }
  assert {
    condition = alltrue([for t in [
      azurerm_resource_group.platform.tags,
      azurerm_storage_account.platform.tags,
      azurerm_key_vault.platform.tags,
      azurerm_log_analytics_workspace.platform.tags,
      azurerm_log_analytics_workspace.audit.tags,
      azurerm_monitor_data_collection_rule.audit.tags,
      azurerm_container_app_environment.platform.tags,
      azurerm_user_assigned_identity.api.tags,
      azurerm_user_assigned_identity.sweep.tags,
      azurerm_container_app.api.tags,
      azurerm_logic_app_workflow.sweep.tags,
      azurerm_container_registry.mirror[0].tags,
    ] : jsonencode(t) == jsonencode(var.tags)])
    error_message = "an Azure resource of the platform is missing the deployment's tags"
  }
  assert {
    condition = alltrue([for t in concat(
      [azuread_application.api.tags, azuread_service_principal.api.tags],
      [for a in azuread_application.client : a.tags],
      [for s in azuread_service_principal.client : s.tags],
    ) : toset(t) == toset(["app=specplan", "managed-by=terraform", "team=platform"])])
    error_message = "an Entra application or service principal is missing the deployment's tags"
  }
  assert {
    condition     = alltrue([for s in azapi_resource_action.third_party_secret : jsonencode(s.body.tags) == jsonencode(var.tags)])
    error_message = "the third-party credential secrets carry the tags"
  }
}

# --- Audit data (T172): kept from deletion on hardened, destroyable on minimal ----------

run "minimal_audit_data_is_destroyable" {
  command = plan
  assert {
    condition     = length(azurerm_management_lock.audit) == 0
    error_message = "minimal: no lock, so destroy removes everything"
  }
}

# Plan only: the locks have prevent_destroy, which also refuses the test's
# own clean-up of an applied run. A plan doesn't know resource IDs under
# Terraform, so each lock's target is checked by the name that sits beside its
# scope in local.audit_locks.
run "hardened_locks_the_audit_copy_and_the_records" {
  command = plan
  variables {
    profile = "hardened"
    network = {
      subnet_id      = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/virtualNetworks/vnet-specplan/subnets/snet-specplan-env"
      operator_cidrs = ["203.0.113.7/32"]
    }
  }
  assert {
    condition = (
      toset(keys(azurerm_management_lock.audit)) == toset(["audit-logs", "audit-records"]) &&
      alltrue([for l in azurerm_management_lock.audit : l.lock_level == "CanNotDelete"])
    )
    error_message = "hardened: a delete lock on the audit workspace and on the records table"
  }
  assert {
    condition = (
      local.audit_lock_targets["audit-logs"] == "log-specplan-audit" &&
      local.audit_lock_targets["audit-records"] == "records"
    )
    error_message = "each lock is on what its name says: ${jsonencode(local.audit_lock_targets)}"
  }
  assert {
    condition     = azurerm_management_lock.audit["audit-logs"].name == "specplan-keep-audit-logs" && azurerm_management_lock.audit["audit-records"].name == "specplan-keep-audit-records"
    error_message = "the locks' names say what they keep"
  }
}
