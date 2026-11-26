# Logs go to two Log Analytics workspaces, each with its own daily ingestion
# cap (FR-021, FR-051, FR-056, R30):
#
#   - log-<name> (log_daily_cap_gb, 30 days): every console and system log of
#     the Container Apps environment (the API and the runner jobs), and the
#     platform storage and Key Vault access logs.
#   - log-<name>-audit (audit_log_daily_cap_gb, retention.audit_days): only the
#     Plan API's audit lines. The API's identity has no role on it, so it is the
#     copy the API can't alter.
#
# Why two: a daily cap stops ingestion for a whole workspace for the rest of the
# day, so with one workspace a flood of runner, API, or access logs would also
# have stopped the audit copy. The environment sends its console logs to both
# workspaces through diagnostic settings, and the audit workspace's
# transformation (a WorkspaceTransforms data collection rule) keeps only the
# API's lines with "audit":true. The daily cap counts data after the
# transformation, so nothing but audit lines can fill the audit cap. (A second
# environment for the API would have split them too, but a new subscription
# allows only one Container Apps environment.)
#
# Cost (East US retail prices, November 2026): ingestion 2.30 USD per GB after
# 5 GB a month per billing account, as before, since the audit lines are a small
# copy. Retention past the included 31 days: 0.10 USD per GB a month, for the
# audit workspace only; a year of audit lines at a few MB a day is cents a
# month. The transformation drops most of what reaches the audit workspace, and
# Azure bills "Logs Processed" (0.10 USD per GB) on data filtered beyond 50%:
# near zero idle, since an idle environment writes little to the console, and
# 0.10 USD per GB of console output under load. Diagnostic settings, data
# collection rules, and workspaces have no fixed charge.
#
# Both workspaces refuse shared-key (local) authentication: nothing here uses
# a key. The environment, storage, and Key Vault send their logs through
# diagnostic settings (logs_destination = "azure-monitor" in api.tf), which
# need no key, and logs are read with Entra ID. The provider may still record
# the workspace's shared keys in state when it refreshes, since Azure keeps
# them; with local authentication off they are refused for ingestion, so they
# grant nothing (FR-053).
resource "azurerm_log_analytics_workspace" "platform" {
  name                = "log-${var.name}"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  sku                 = "PerGB2018"
  # Entra ID only: the workspace refuses its shared keys (see above).
  local_authentication_enabled = false
  # Reading through a resource's own scope (resource-context queries of the
  # environment's logs) needs workspace permissions too: a role on the
  # environment alone shows no log line (modules/azure-workspace, read scopes).
  allow_resource_only_permissions = false
  retention_in_days               = 30
  daily_quota_gb                  = var.log_daily_cap_gb
  tags                            = var.tags
}

resource "azurerm_log_analytics_workspace" "audit" {
  name                = "log-${var.name}-audit"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  sku                 = "PerGB2018"
  # Entra ID only: the workspace refuses its shared keys (see above).
  local_authentication_enabled = false
  # As above: no resource-context reads without workspace permissions.
  allow_resource_only_permissions = false
  retention_in_days               = var.retention.audit_days
  daily_quota_gb                  = var.audit_log_daily_cap_gb
  tags                            = var.tags

  # The transformation is attached by azapi_update_resource.audit_transform:
  # the rule names this workspace as its destination, so the workspace can't
  # name the rule without a cycle.
  lifecycle {
    ignore_changes = [data_collection_rule_id]
  }
}

locals {
  # Keep the Plan API's audit lines (internal/api/audit.go writes "audit":true
  # on each) and drop everything else: runner jobs and the API's other lines.
  audit_transform_kql = "source | where ContainerAppName == '${local.api_app_name}' and Log has '\"audit\":true'"
}

resource "azurerm_monitor_data_collection_rule" "audit" {
  name                = "dcr-${var.name}-audit"
  resource_group_name = azurerm_resource_group.platform.name
  location            = azurerm_resource_group.platform.location
  kind                = "WorkspaceTransforms"
  description         = "Keeps only the Plan API's audit lines in the audit workspace."
  tags                = var.tags

  destinations {
    log_analytics {
      name                  = "audit"
      workspace_resource_id = azurerm_log_analytics_workspace.audit.id
    }
  }

  data_flow {
    streams       = ["Microsoft-Table-ContainerAppConsoleLogs"]
    destinations  = ["audit"]
    transform_kql = local.audit_transform_kql
  }
}

# The workspace's transformation rule (defaultDataCollectionRuleResourceId).
resource "azapi_update_resource" "audit_transform" {
  type        = "Microsoft.OperationalInsights/workspaces@2023-09-01"
  resource_id = azurerm_log_analytics_workspace.audit.id
  body = {
    properties = {
      defaultDataCollectionRuleResourceId = azurerm_monitor_data_collection_rule.audit.id
    }
  }
}

# Everything the environment logs, to the capped platform workspace.
#
# No log_analytics_destination_type on either environment setting: Container
# Apps logs always go to their own tables (ContainerAppConsoleLogs,
# ContainerAppSystemLogs), and Azure does not store "Dedicated" on the setting,
# so setting it made every plan after the apply show both settings as changed.
resource "azurerm_monitor_diagnostic_setting" "environment" {
  name                       = "logs"
  target_resource_id         = azurerm_container_app_environment.platform.id
  log_analytics_workspace_id = azurerm_log_analytics_workspace.platform.id

  enabled_log {
    category = "ContainerAppConsoleLogs"
  }
  enabled_log {
    category = "ContainerAppSystemLogs"
  }
}

# Console logs to the audit workspace, whose transformation keeps only audit
# lines. Created after the transformation is attached, so nothing unfiltered
# lands there.
resource "azurerm_monitor_diagnostic_setting" "audit" {
  name                       = "audit"
  target_resource_id         = azurerm_container_app_environment.platform.id
  log_analytics_workspace_id = azurerm_log_analytics_workspace.audit.id

  enabled_log {
    category = "ContainerAppConsoleLogs"
  }

  depends_on = [azapi_update_resource.audit_transform]
}

resource "azurerm_monitor_diagnostic_setting" "storage" {
  for_each                   = toset(["blobServices", "tableServices", "queueServices"])
  name                       = "access-logs"
  target_resource_id         = "${azurerm_storage_account.platform.id}/${each.key}/default"
  log_analytics_workspace_id = azurerm_log_analytics_workspace.platform.id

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

resource "azurerm_monitor_diagnostic_setting" "key_vault" {
  name                       = "access-logs"
  target_resource_id         = azurerm_key_vault.platform.id
  log_analytics_workspace_id = azurerm_log_analytics_workspace.platform.id

  enabled_log {
    category_group = "audit"
  }
}
