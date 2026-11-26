output "resource_group_name" {
  value = azurerm_resource_group.platform.name
}

output "location" {
  value = azurerm_resource_group.platform.location
}

output "suffix" {
  value = local.suffix
}

output "environment_id" {
  value = azurerm_container_app_environment.platform.id
}

output "logs" {
  description = "Where logs go and for how long: the platform workspace (everything the environment logs, and access logs) and the audit workspace (only the Plan API's audit lines)."
  value = {
    platform = {
      workspace_id   = azurerm_log_analytics_workspace.platform.id
      retention_days = azurerm_log_analytics_workspace.platform.retention_in_days
      daily_cap_gb   = azurerm_log_analytics_workspace.platform.daily_quota_gb
    }
    audit = {
      workspace_id   = azurerm_log_analytics_workspace.audit.id
      retention_days = azurerm_log_analytics_workspace.audit.retention_in_days
      daily_cap_gb   = azurerm_log_analytics_workspace.audit.daily_quota_gb
      transform      = azurerm_monitor_data_collection_rule.audit.data_flow[0].transform_kql
    }
  }
}

output "storage_account_id" {
  value = azurerm_storage_account.platform.id
}

output "storage_account_name" {
  value = azurerm_storage_account.platform.name
}

output "platform_container_name" {
  value = azurerm_storage_container.platform.name
}

output "records_table_id" {
  description = "Resource ID of the records table."
  value       = azurerm_storage_table.records.id
}

output "records_ready" {
  description = "Depend on this before writing records: the deployer's data role has had time to apply."
  value       = time_sleep.deployer_roles.id
}

output "key_vault_id" {
  value = azurerm_key_vault.platform.id
}

output "secret_ids" {
  description = "Management-plane resource ID of each third-party credential secret, for per-secret role assignments."
  value       = { for k, v in azapi_resource_action.third_party_secret : k => v.resource_id }
}

output "runner_blob_role_definition_id" {
  value = azurerm_role_definition.runner_blob.role_definition_resource_id
}

output "plan_policy_archive" {
  description = "For modules/azure-workspace: the uploaded plan policy archive's blob key and SHA-256, and the read-only role each runner gets on it (policy.tf); null without an archive."
  value = var.plan_policy_archive == null ? null : {
    key                       = azurerm_storage_blob.plan_policy[0].name
    sha256                    = var.plan_policy_archive.sha256
    reader_role_definition_id = azurerm_role_definition.policy_reader[0].role_definition_resource_id
  }
}

output "plan_policy_access" {
  description = "For review: what the plan policy archive takes (policy.tf): the blob, the deployer's data actions and the condition that limits them to the blob, and the data actions of the role each runner gets on it; null without an archive."
  value = var.plan_policy_archive == null ? null : {
    blob = {
      name                 = azurerm_storage_blob.plan_policy[0].name
      storage_container_id = azurerm_storage_blob.plan_policy[0].storage_container_id
      source               = azurerm_storage_blob.plan_policy[0].source
      content_md5          = azurerm_storage_blob.plan_policy[0].content_md5
    }
    deployer_data_actions = azurerm_role_definition.policy_writer[0].permissions[0].data_actions
    deployer_condition    = azurerm_role_assignment.deployer_policy[0].condition
    runner_data_actions   = azurerm_role_definition.policy_reader[0].permissions[0].data_actions
  }
}

output "stores" {
  description = "Store endpoints shared by the API and runners (SPECPLAN_STORES, without identity)."
  value       = local.stores
}

output "api_url" {
  value = local.api_url
}

output "api_identity_principal_id" {
  value = azurerm_user_assigned_identity.api.principal_id
}

output "login_config" {
  description = "What `iac login` needs."
  value = {
    host              = "azure"
    api_url           = local.api_url
    tenant_id         = var.tenant_id
    client_id         = azuread_application.client["cli"].client_id
    agent_client_id   = azuread_application.client["agent"].client_id
    scope             = "${local.api_audience}/access_as_user"
    device_code_login = var.enable_device_code_login
  }
}

output "audience" {
  value = local.api_audience
}

output "api_principal" {
  description = "The Plan API's service principal and the ID of its caller app role, for assignments made outside this module (modules/azure-agent-id)."
  value = {
    object_id      = azuread_service_principal.api.object_id
    caller_role_id = random_uuid.role_caller.result
  }
}

output "api_settings" {
  description = "The Plan API's environment (configuration only; it holds no secret)."
  value       = local.api_env
}

output "images" {
  description = "The image references the platform pulls: { planapi, runner }, through the mirror when image_mirror is on."
  value       = local.images
}

output "image_registry" {
  description = "The private registry images are pulled from with managed identities ({ server, id }): the mirror, image_registry, or null for public images."
  value       = local.registry
}

output "image_mirror" {
  description = "The mirror registry's login server and its cache rules (upstream => mirror repository), or null."
  value = var.image_mirror ? {
    server = azurerm_container_registry.mirror[0].login_server
    rules  = { for k, r in azurerm_container_registry_cache_rule.mirror : r.source_repo => r.target_repo }
  } : null
}

output "budget" {
  description = "The subscription budget the platform created (budget.tf): its name, monthly amount, and alert addresses; null when no budget is configured."
  value = one([for b in azurerm_consumption_budget_subscription.platform : {
    name           = b.name
    monthly_amount = b.amount
    alert_emails   = var.budget.alert_emails
  }])
}
