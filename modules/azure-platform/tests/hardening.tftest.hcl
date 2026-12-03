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

# --- Audit data: kept from deletion on hardened, destroyable on minimal ----------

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

# --- Retention, access logs, credentials, budget -----------------------------------------
#
# Settings a deployment relies on without ever seeing them fail: each run below
# fails when its setting is turned off, pointed elsewhere, or left out.

# FR-052: run inputs and output are deleted after retention.output_days. A rule
# that is present and disabled deletes nothing.
run "the_retention_rule_is_on" {
  command = plan
  assert {
    condition     = length(azurerm_storage_management_policy.retention.rule) == 1 && one(azurerm_storage_management_policy.retention.rule).enabled == true
    error_message = "the retention rule must be enabled, or nothing in platform storage is ever deleted"
  }
  assert {
    condition = (
      one(azurerm_storage_management_policy.retention.rule).name == "run-output" &&
      jsonencode(one(azurerm_storage_management_policy.retention.rule).filters[0].blob_types) == jsonencode(["blockBlob"]) &&
      toset(one(azurerm_storage_management_policy.retention.rule).filters[0].prefix_match) == toset(["platform/ws/", "platform/content/"]) &&
      one(azurerm_storage_management_policy.retention.rule).actions[0].base_blob[0].delete_after_days_since_modification_greater_than == 30 &&
      one(azurerm_storage_management_policy.retention.rule).actions[0].snapshot[0].delete_after_days_since_creation_greater_than == 30
    )
    error_message = "the rule deletes block blobs and their snapshots under ws/ and content/ after output_days"
  }
}

# FR-051: every read, write, and delete of platform storage, and every Key
# Vault operation, is logged. Distinct IDs, so each setting is checked to be on
# the resource it logs.
run "access_logs_cover_every_storage_service_and_the_vault" {
  # Apply against the mocks, so that the account's and the vault's IDs are known.
  command = apply
  override_resource {
    target = azurerm_log_analytics_workspace.platform
    values = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.OperationalInsights/workspaces/log-specplan" }
  }
  assert {
    condition     = toset(keys(azurerm_monitor_diagnostic_setting.storage)) == toset(["blobServices", "tableServices", "queueServices"])
    error_message = "blobs, tables, and queues each have an access log setting"
  }
  assert {
    condition = alltrue([for k, d in azurerm_monitor_diagnostic_setting.storage :
      d.target_resource_id == "${azurerm_storage_account.platform.id}/${k}/default" &&
      d.log_analytics_workspace_id == azurerm_log_analytics_workspace.platform.id
    ])
    error_message = "each storage setting is on its own service of the platform account, and goes to the platform workspace"
  }
  assert {
    condition = alltrue([for d in azurerm_monitor_diagnostic_setting.storage :
      toset([for l in d.enabled_log : l.category]) == toset(["StorageRead", "StorageWrite", "StorageDelete"])
    ])
    error_message = "each storage service logs reads, writes, and deletes: ${jsonencode({ for k, d in azurerm_monitor_diagnostic_setting.storage : k => [for l in d.enabled_log : l.category] })}"
  }
  assert {
    condition = (
      azurerm_monitor_diagnostic_setting.key_vault.target_resource_id == azurerm_key_vault.platform.id &&
      azurerm_monitor_diagnostic_setting.key_vault.log_analytics_workspace_id == azurerm_log_analytics_workspace.platform.id
    )
    error_message = "the Key Vault access log setting must be on the platform's vault: ${azurerm_monitor_diagnostic_setting.key_vault.target_resource_id}"
  }
  assert {
    condition     = jsonencode([for l in azurerm_monitor_diagnostic_setting.key_vault.enabled_log : l.category_group]) == jsonencode(["audit"])
    error_message = "the vault logs its audit category group (every secret operation)"
  }
}

# The API's identity: platform blobs, the records table, and sending to the
# dispatch queues. Nothing on the vault, because the API never reads a
# third-party credential (FR-050); nothing anywhere else.
run "the_api_identity_has_no_key_vault_role" {
  # Apply against the mocks, so that scopes and the identity's principal ID are known.
  command = apply
  assert {
    condition = jsonencode({ for k, r in azurerm_role_assignment.api : k => "${r.role_definition_name} on ${r.scope}" }) == jsonencode({
      blobs   = "Storage Blob Data Contributor on ${azurerm_storage_container.platform.id}"
      queues  = "Storage Queue Data Message Sender on ${azurerm_storage_account.platform.id}"
      records = "Storage Table Data Contributor on ${azurerm_storage_table.records.id}"
    })
    error_message = "the API's roles are exactly: blobs of the platform container, the records table, and sending to queues. Got ${jsonencode({ for k, r in azurerm_role_assignment.api : k => "${r.role_definition_name} on ${r.scope}" })}"
  }
  assert {
    condition = !anytrue([for r in azurerm_role_assignment.api :
      startswith(lower(r.scope), lower(azurerm_key_vault.platform.id)) || strcontains(lower(r.role_definition_name), "key vault") ||
      contains(["owner", "contributor", "user access administrator", "role based access control administrator"], lower(r.role_definition_name))
    ])
    error_message = "the API's identity must hold no role on the Key Vault, and no role that could grant itself one"
  }
  assert {
    condition = (
      alltrue([for r in azurerm_role_assignment.api : r.principal_id == azurerm_user_assigned_identity.api.principal_id && r.principal_type == "ServicePrincipal"]) &&
      length(azurerm_role_assignment.api_image_pull) == 0
    )
    error_message = "those roles are the API identity's, and it has no registry role without a private registry"
  }
  # The API is not told where the vault is either.
  assert {
    condition     = !contains(keys(jsondecode(output.api_settings.SPECPLAN_STORES)), "secrets")
    error_message = "the API's settings must not name the vault"
  }
  # A test sees only the resources it names, so the module's source is read for
  # the role assignments it declares: a new one (a Key Vault role for the API,
  # say) is not in this list. The vault is role-based (the_vault_is_role_based),
  # so there are no access policies to look for.
  assert {
    condition = jsonencode([for r in sort(flatten([for f in fileset(path.module, "*.tf") : [
      for m in regexall("(?m)^[ \\t]*resource[ \\t]+\"?([A-Za-z0-9_-]+)\"?[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : "${m[0]}.${m[1]}"
      ]])) : r if startswith(r, "azurerm_role_assignment.") || startswith(r, "azurerm_key_vault_access_policy.")]) == jsonencode([
      "azurerm_role_assignment.api",
      "azurerm_role_assignment.api_image_pull",
      "azurerm_role_assignment.deployer_policy",
      "azurerm_role_assignment.deployer_records",
    ])
    error_message = "the module's role assignments are not the reviewed list (the API's three roles, its image pull, and the deployer's two): review the new one, then add it here"
  }
}

# R12: no client secret and no certificate, on any application or service
# principal. Callers sign in as themselves; nothing holds a credential that
# could be copied. A credential would be its own resource (or a block of the
# application), which a test can't see unless it names it, so the module's
# source is read for the Entra and Graph resources it declares.
run "no_application_has_a_secret_or_certificate" {
  command = plan
  assert {
    condition = jsonencode([for r in sort(flatten([for f in fileset(path.module, "*.tf") : [
      for m in regexall("(?m)^[ \\t]*resource[ \\t]+\"?([A-Za-z0-9_-]+)\"?[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : "${m[0]}.${m[1]}"
      ]])) : r if startswith(r, "azuread_") || startswith(r, "msgraph_")]) == jsonencode([
      "azuread_app_role_assignment.callers",
      "azuread_app_role_assignment.sweep",
      "azuread_application.api",
      "azuread_application.client",
      "azuread_service_principal.api",
      "azuread_service_principal.client",
      "msgraph_update_resource.api",
    ])
    error_message = "the module's Entra resources are not the reviewed list. No azuread_application_password, azuread_application_certificate, azuread_service_principal_password, or federated credential may be added to the platform's applications; anything else new: review it, then add it here."
  }
  assert {
    condition = (
      length(azuread_application.api.password) == 0 &&
      alltrue([for c in azuread_application.client : length(c.password) == 0])
    )
    error_message = "no application sets a password block"
  }
  # The one Graph write sets the identifier URI and the pre-authorized clients,
  # and no credential (passwordCredentials, keyCredentials).
  assert {
    condition     = jsonencode(sort(keys(local.api_settings))) == jsonencode(["api", "identifierUris"]) && jsonencode(keys(local.api_settings.api)) == jsonencode(["preAuthorizedApplications"])
    error_message = "the Graph write on the API application sets only identifierUris and api.preAuthorizedApplications"
  }
  assert {
    condition     = length(fileset(path.module, "*.tf.json")) == 0 && length(fileset(path.module, "*.tofu")) == 0 && length(fileset(path.module, "*.tofu.json")) == 0
    error_message = "the module has no configuration outside its *.tf files, where the lists above look"
  }
}

# R33: the budget is optional; when it is configured it is created, for the
# platform's subscription, and it alerts.
run "no_budget_by_default" {
  command = plan
  assert {
    condition     = length(azurerm_consumption_budget_subscription.platform) == 0 && output.budget == null
    error_message = "no budget unless one is configured"
  }
}

run "a_configured_budget_is_created_and_alerts" {
  command = plan
  variables {
    budget = { monthly_amount = 50, alert_emails = ["ops@example.com"] }
  }
  assert {
    condition     = length(azurerm_consumption_budget_subscription.platform) == 1
    error_message = "a configured budget must be created"
  }
  assert {
    condition = (
      azurerm_consumption_budget_subscription.platform[0].amount == 50 &&
      azurerm_consumption_budget_subscription.platform[0].time_grain == "Monthly" &&
      azurerm_consumption_budget_subscription.platform[0].subscription_id == "/subscriptions/00000000-0000-0000-0000-000000000000" &&
      azurerm_consumption_budget_subscription.platform[0].name == "specplan-monthly"
    )
    error_message = "a monthly budget of the configured amount, on the platform's subscription"
  }
  assert {
    condition = (
      toset([for n in azurerm_consumption_budget_subscription.platform[0].notification : "${n.operator} ${n.threshold} ${n.threshold_type}"]) == toset(["GreaterThan 80 Actual", "GreaterThan 100 Forecasted"]) &&
      alltrue([for n in azurerm_consumption_budget_subscription.platform[0].notification : n.enabled == true && jsonencode(n.contact_emails) == jsonencode(["ops@example.com"])])
    )
    error_message = "it alerts the configured addresses at 80% spent and at 100% forecast, and both alerts are on"
  }
  assert {
    condition     = jsonencode(output.budget) == jsonencode({ name = "specplan-monthly", monthly_amount = 50, alert_emails = ["ops@example.com"] })
    error_message = "the budget output says what was created: ${jsonencode(output.budget)}"
  }
}

# Images by digest (FR-054): a tag can be moved to other content after review.
run "a_plan_api_image_by_tag_is_refused" {
  command = plan
  variables {
    planapi_image = "ghcr.io/example/specplan/planapi:v1.2.3"
  }
  expect_failures = [var.planapi_image]
}

run "a_runner_image_by_tag_is_refused" {
  command = plan
  variables {
    runner_image = "ghcr.io/example/specplan/runner:latest"
  }
  expect_failures = [var.runner_image]
}
