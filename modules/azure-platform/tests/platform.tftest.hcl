# modules/azure-platform offline, with mocked providers: `tofu test` or
# `terraform test` in modules/azure-platform. They prove what the module asks
# Azure and Entra for; that Entra issues the claims and accepts the redirect, and
# that the registry's cache really serves the images, needs a real deployment.

mock_provider "azurerm" {
  # What Azure reports for a setting the configuration gives no destination
  # type: the run "audit_logs_cannot_be_starved_by_runner_or_access_logs"
  # checks the environment's settings keep it.
  mock_resource "azurerm_monitor_diagnostic_setting" {
    defaults = { log_analytics_destination_type = "not-set-by-the-module" }
  }
  mock_resource "azurerm_log_analytics_workspace" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.OperationalInsights/workspaces/log" }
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
  # The Logic Apps outbound addresses of the region, as Azure reports them: an
  # address, or a range.
  mock_resource "azurerm_logic_app_workflow" {
    defaults = {
      id                             = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Logic/workflows/logic-specplan-sweep"
      workflow_outbound_ip_addresses = ["198.51.100.10", "198.51.100.11", "192.0.2.0/28"]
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
  tags            = { app = "specplan", "managed-by" = "terraform" }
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
  api_max_instances          = 5
  key_vault_purge_protection = false
  enable_device_code_login   = false
}

# --- Sign-in applications (4c, 4d) ---------------------------------------------

run "access_tokens_carry_the_agent_claims" {
  command = plan
  assert {
    condition     = toset([for c in one(azuread_application.api.optional_claims).access_token : c.name]) == toset(["idtyp", "xms_act_fct", "xms_sub_fct"])
    error_message = "the API's access tokens must carry idtyp, xms_act_fct and xms_sub_fct, or agent tokens look like a developer's (internal/auth/entra.go)"
  }
}

run "public_clients_accept_both_loopback_forms" {
  command = plan
  assert {
    condition = alltrue([for k in ["cli", "agent"] :
      toset(one(azuread_application.client[k].public_client).redirect_uris) == toset(["http://127.0.0.1", "http://localhost"])
    ])
    error_message = "the CLI and agent clients must register http://127.0.0.1 (what the CLI sends) and http://localhost"
  }
  assert {
    condition     = !azuread_application.client["cli"].fallback_public_client_enabled
    error_message = "device-code sign-in stays off by default"
  }
}

# The identifier URI and both pre-authorized clients are set in one write of the
# API application, which destroy leaves to the application's own deletion.
# Separate resources for them PATCHed the application again on destroy, failed a
# real destroy with a 404, and left the applications behind.
run "api_settings_are_one_write" {
  command = apply
  assert {
    condition     = msgraph_update_resource.api.url == "applications/${azuread_application.api.object_id}"
    error_message = "the settings are written on the API application"
  }
  assert {
    condition     = jsonencode(msgraph_update_resource.api.body.identifierUris) == jsonencode(["api://${azuread_application.api.client_id}"])
    error_message = "the API's identifier URI is api://<client id>, which login_config's scope names"
  }
  assert {
    condition     = jsonencode(terraform_data.api_settings.input) == jsonencode(msgraph_update_resource.api.body)
    error_message = "the record that replaces the write when its inputs change holds exactly what is written"
  }
  assert {
    condition     = output.login_config.scope == "api://${azuread_application.api.client_id}/access_as_user"
    error_message = "the CLI asks for the scope under the identifier URI the write sets"
  }
  assert {
    condition = (
      length(msgraph_update_resource.api.body.api.preAuthorizedApplications) == 2 &&
      toset([for p in msgraph_update_resource.api.body.api.preAuthorizedApplications : p.appId]) == toset([for c in azuread_application.client : c.client_id]) &&
      alltrue([for p in msgraph_update_resource.api.body.api.preAuthorizedApplications : jsonencode(p.delegatedPermissionIds) == jsonencode([random_uuid.scope_access.result])])
    )
    error_message = "the CLI and the agent client are both pre-authorized for access_as_user, and nothing else"
  }
}

# --- Service-caller cap (4b) ----------------------------------------------------

run "service_cap_reaches_the_api" {
  command = plan
  variables {
    rate_limits = {
      requests_per_minute                  = 60
      max_concurrent_runs                  = 4
      service_max_concurrent_per_workspace = 2
    }
  }
  assert {
    condition     = output.api_settings.SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE == "2"
    error_message = "internal/config reads SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE"
  }
  assert {
    condition     = output.api_settings.SPECPLAN_RATE_MAX_CONCURRENT_RUNS == "4" && output.api_settings.SPECPLAN_RATE_REQUESTS_PER_MINUTE == "60"
    error_message = "per-caller limits"
  }
}

# --- Image mirror (T117) --------------------------------------------------------

run "public_images_by_default" {
  command = plan
  assert {
    condition     = length(azurerm_container_registry.mirror) == 0 && length(azurerm_role_assignment.api_image_pull) == 0
    error_message = "no registry and no pull role without image_mirror or image_registry"
  }
  assert {
    condition     = output.images.planapi == var.planapi_image && output.images.runner == var.runner_image && output.image_registry == null
    error_message = "images are pulled as given"
  }
}

run "mirror_creates_a_pull_through_registry" {
  command = apply
  variables {
    image_mirror = true
  }
  assert {
    condition = (
      azurerm_container_registry.mirror[0].sku == "Basic" &&
      !azurerm_container_registry.mirror[0].admin_enabled &&
      azurerm_container_registry.mirror[0].tags["app"] == "specplan"
    )
    error_message = "a Basic registry with no admin user (no password), tagged"
  }
  assert {
    condition = (
      azurerm_container_registry_cache_rule.mirror["planapi"].source_repo == "ghcr.io/example/specplan/planapi" &&
      azurerm_container_registry_cache_rule.mirror["runner"].source_repo == "ghcr.io/example/specplan/runner"
    )
    error_message = "one cache rule per upstream repository"
  }
  assert {
    condition = (
      output.images.planapi == "crspecplanabc123.azurecr.io/mirror/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111" &&
      output.images.runner == "crspecplanabc123.azurecr.io/mirror/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    )
    error_message = "the same digests, pulled through the mirror"
  }
  assert {
    condition     = azurerm_container_app.api.template[0].container[0].image == output.images.planapi
    error_message = "the API runs the mirrored image"
  }
  assert {
    condition = (
      azurerm_role_assignment.api_image_pull[0].role_definition_name == "AcrPull" &&
      azurerm_role_assignment.api_image_pull[0].scope == azurerm_container_registry.mirror[0].id &&
      one(azurerm_container_app.api.registry).identity == azurerm_user_assigned_identity.api.id
    )
    error_message = "the API pulls from the mirror with its identity, pull only"
  }
  assert {
    condition     = output.image_registry.server == "crspecplanabc123.azurecr.io"
    error_message = "workspaces get the mirror as their registry"
  }
}

run "mirror_and_own_registry_are_refused_together" {
  command = plan
  variables {
    image_mirror = true
    image_registry = {
      server = "mine.azurecr.io"
      id     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/mine"
    }
  }
  expect_failures = [azurerm_container_registry.mirror[0]]
}

# Docker Hub needs a credential set, which the platform never stores.
run "mirror_refuses_an_upstream_that_needs_credentials" {
  command = plan
  variables {
    image_mirror = true
    runner_image = "docker.io/example/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  }
  expect_failures = [azurerm_container_registry.mirror[0]]
}

run "own_registry_without_mirror" {
  command = plan
  variables {
    planapi_image = "mine.azurecr.io/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
    runner_image  = "mine.azurecr.io/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    image_registry = {
      server = "mine.azurecr.io"
      id     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/mine"
    }
  }
  assert {
    condition     = length(azurerm_container_registry.mirror) == 0 && output.image_registry.server == "mine.azurecr.io" && output.images.runner == var.runner_image
    error_message = "image_registry is used as given and no registry is created"
  }
}

# --- Audit log copy and retention (FR-021, FR-052, FR-056) -------------------------
#
# A daily cap stops a whole workspace. The audit copy must not stop because
# runners, the API's other lines, or access logs filled a cap: the audit
# workspace keeps only audit lines (a transformation, which the cap counts
# after), and access logs go elsewhere. Distinct IDs, so that each wire is
# checked to go where it should.

run "audit_logs_cannot_be_starved_by_runner_or_access_logs" {
  command = apply
  variables {
    log_daily_cap_gb       = 2
    audit_log_daily_cap_gb = 3
  }
  override_resource {
    target = azurerm_log_analytics_workspace.platform
    values = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.OperationalInsights/workspaces/log-specplan" }
  }
  override_resource {
    target = azurerm_log_analytics_workspace.audit
    values = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.OperationalInsights/workspaces/log-specplan-audit" }
  }
  override_resource {
    target = azurerm_monitor_data_collection_rule.audit
    values = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Insights/dataCollectionRules/dcr-specplan-audit" }
  }
  assert {
    condition = (azurerm_container_app_environment.platform.logs_destination == "azure-monitor" &&
      azurerm_monitor_diagnostic_setting.environment.target_resource_id == azurerm_container_app_environment.platform.id &&
      azurerm_monitor_diagnostic_setting.environment.log_analytics_workspace_id == azurerm_log_analytics_workspace.platform.id &&
    toset([for l in azurerm_monitor_diagnostic_setting.environment.enabled_log : l.category]) == toset(["ContainerAppConsoleLogs", "ContainerAppSystemLogs"]))
    error_message = "everything the environment logs goes to the capped platform workspace"
  }
  # Logs arrive through diagnostic settings, which need no key, so both
  # workspaces refuse their shared keys: a key in state grants nothing (FR-053).
  assert {
    condition     = azurerm_log_analytics_workspace.platform.local_authentication_enabled == false && azurerm_log_analytics_workspace.audit.local_authentication_enabled == false
    error_message = "both Log Analytics workspaces must refuse shared-key authentication"
  }
  assert {
    condition = (azurerm_monitor_diagnostic_setting.audit.target_resource_id == azurerm_container_app_environment.platform.id &&
      azurerm_monitor_diagnostic_setting.audit.log_analytics_workspace_id == azurerm_log_analytics_workspace.audit.id &&
    jsonencode([for l in azurerm_monitor_diagnostic_setting.audit.enabled_log : l.category]) == jsonencode(["ContainerAppConsoleLogs"]))
    error_message = "console logs also go to the audit workspace"
  }
  assert {
    # Azure keeps no destination type on a Container Apps environment's setting
    # (its logs have their own tables); one in the configuration is a change in
    # every plan after the apply (found on a live deployment).
    condition = (azurerm_monitor_diagnostic_setting.environment.log_analytics_destination_type == "not-set-by-the-module" &&
    azurerm_monitor_diagnostic_setting.audit.log_analytics_destination_type == "not-set-by-the-module")
    error_message = "the environment's diagnostic settings set no log_analytics_destination_type, which Azure does not store for Container Apps"
  }
  assert {
    condition = (azurerm_monitor_data_collection_rule.audit.kind == "WorkspaceTransforms" &&
      one(one(azurerm_monitor_data_collection_rule.audit.destinations).log_analytics).workspace_resource_id == azurerm_log_analytics_workspace.audit.id &&
      azapi_update_resource.audit_transform.resource_id == azurerm_log_analytics_workspace.audit.id &&
    azapi_update_resource.audit_transform.body.properties.defaultDataCollectionRuleResourceId == azurerm_monitor_data_collection_rule.audit.id)
    error_message = "the audit workspace's transformation rule is attached to it"
  }
  assert {
    condition = (jsonencode(one(azurerm_monitor_data_collection_rule.audit.data_flow).streams) == jsonencode(["Microsoft-Table-ContainerAppConsoleLogs"]) &&
    one(azurerm_monitor_data_collection_rule.audit.data_flow).transform_kql == "source | where ContainerAppName == 'ca-specplan-api' and Log has '\"audit\":true'")
    error_message = "the transformation keeps only the API's audit lines"
  }
  assert {
    condition = alltrue(concat(
      [for d in azurerm_monitor_diagnostic_setting.storage : d.log_analytics_workspace_id == azurerm_log_analytics_workspace.platform.id],
      [azurerm_monitor_diagnostic_setting.key_vault.log_analytics_workspace_id == azurerm_log_analytics_workspace.platform.id],
    ))
    error_message = "storage and Key Vault access logs never count against the audit workspace's cap"
  }
  assert {
    condition     = azurerm_log_analytics_workspace.platform.daily_quota_gb == 2 && azurerm_log_analytics_workspace.audit.daily_quota_gb == 3
    error_message = "each workspace has its own cap"
  }
}

# --- Sweep trigger --------------------------------------------------------------------

run "a_logic_app_calls_the_sweep_as_an_identity_with_only_the_caller_role" {
  command = apply
  override_resource {
    target = azurerm_user_assigned_identity.sweep
    values = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id-specplan-sweep"
      principal_id = "00000000-0000-0000-0000-0000000000b5"
    }
  }
  assert {
    condition     = azurerm_logic_app_trigger_recurrence.sweep.frequency == "Minute" && azurerm_logic_app_trigger_recurrence.sweep.interval == 15
    error_message = "every 15 minutes"
  }
  assert {
    condition = jsonencode(jsondecode(azurerm_logic_app_action_custom.sweep.body)) == jsonencode({
      type = "Http"
      inputs = {
        authentication = { audience = "api://${azuread_application.api.client_id}", identity = azurerm_user_assigned_identity.sweep.id, type = "ManagedServiceIdentity" }
        method         = "POST"
        uri            = "${output.api_url}/internal/sweep"
      }
      runAfter = {}
    })
    error_message = "POST <api_url>/internal/sweep with a managed identity token for the API"
  }
  assert {
    condition = (azuread_app_role_assignment.sweep.principal_object_id == azurerm_user_assigned_identity.sweep.principal_id &&
      azuread_app_role_assignment.sweep.app_role_id == random_uuid.role_caller.result &&
    azuread_app_role_assignment.sweep.resource_object_id == azuread_service_principal.api.object_id)
    error_message = "the identity holds the API's caller role, so Entra gives it a token"
  }
  assert {
    condition     = output.api_settings.SPECPLAN_SWEEP_PRINCIPALS == "entra:${lower(azurerm_user_assigned_identity.sweep.principal_id)}"
    error_message = "the API lets that identity, and only it besides admins, sweep"
  }
  assert {
    condition = (one(azurerm_logic_app_workflow.sweep.identity).type == "UserAssigned" &&
    jsonencode(one(azurerm_logic_app_workflow.sweep.identity).identity_ids) == jsonencode([azurerm_user_assigned_identity.sweep.id]))
    error_message = "the Logic App runs as the sweep identity, not as the API's"
  }
}

# api_allowed_cidrs makes the ingress refuse every other address. The sweep's
# Logic App calls the API over that ingress, so its outbound addresses must be
# allowed too, or unread runs are never finished and retention stops.
run "api_allowed_cidrs_still_let_the_sweep_in" {
  command = apply
  variables {
    api_allowed_cidrs = ["203.0.113.0/24"]
  }
  assert {
    condition = { for r in one(azurerm_container_app.api.ingress).ip_security_restriction : r.name => [r.action, r.ip_address_range] } == {
      allow-0 = ["Allow", "203.0.113.0/24"]
      sweep-0 = ["Allow", "198.51.100.10/32"]
      sweep-1 = ["Allow", "198.51.100.11/32"]
      sweep-2 = ["Allow", "192.0.2.0/28"]
    }
    error_message = "the ingress allows the given ranges and the sweep Logic App's outbound addresses (the mock's), and nothing else"
  }
}

run "no_ingress_restriction_without_api_allowed_cidrs" {
  command = apply
  assert {
    condition     = length(one(azurerm_container_app.api.ingress).ip_security_restriction) == 0
    error_message = "with no api_allowed_cidrs the ingress has no rule: an allow rule for the sweep alone would refuse every client"
  }
}

run "sweep_interval_is_whole_minutes" {
  command = plan
  variables {
    sweep_interval_minutes = 0
  }
  expect_failures = [var.sweep_interval_minutes]
}

run "audit_logs_are_kept_a_year_by_default" {
  command = plan
  assert {
    condition     = azurerm_log_analytics_workspace.audit.retention_in_days == 365 && azurerm_log_analytics_workspace.platform.retention_in_days == 30
    error_message = "the audit workspace keeps retention.audit_days; the platform workspace 30 days"
  }
}

run "audit_log_retention_follows_audit_days" {
  command = plan
  variables {
    retention = { output_days = 14, audit_days = 730 }
  }
  assert {
    condition     = azurerm_log_analytics_workspace.audit.retention_in_days == 730
    error_message = "the audit workspace keeps retention.audit_days"
  }
  assert {
    condition = (output.api_settings.SPECPLAN_RETENTION_OUTPUT_DAYS == "14" &&
    output.api_settings.SPECPLAN_RETENTION_AUDIT_DAYS == "730")
    error_message = "both periods reach the API, which removes old run and audit records (internal/config)"
  }
  assert {
    condition = (
      one(azurerm_storage_management_policy.retention.rule).actions[0].base_blob[0].delete_after_days_since_modification_greater_than == 14 &&
      toset(one(azurerm_storage_management_policy.retention.rule).filters[0].prefix_match) == toset(["platform/ws/", "platform/content/"])
    )
    error_message = "bundles, run inputs, and output are deleted after output_days"
  }
}

run "audit_days_beyond_log_analytics_retention_are_refused" {
  command = plan
  variables {
    retention = { output_days = 30, audit_days = 731 }
  }
  expect_failures = [var.retention]
}

run "audit_days_below_log_analytics_retention_are_refused" {
  command = plan
  variables {
    retention = { output_days = 30, audit_days = 29 }
  }
  expect_failures = [var.retention]
}
