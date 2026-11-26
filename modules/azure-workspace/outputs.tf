output "identity" {
  description = "The workspace's read-only plan identity."
  value = {
    principal_id = azurerm_user_assigned_identity.runner.principal_id
    client_id    = azurerm_user_assigned_identity.runner.client_id
    id           = azurerm_user_assigned_identity.runner.id
  }
}

output "queue_name" {
  value = azurerm_storage_queue.dispatch.name
}

output "job_name" {
  value = azurerm_container_app_job.runner.name
}

output "max_executions" {
  description = "Most executions of the runner job at once (its scaler's max_executions)."
  value       = one(one(azurerm_container_app_job.runner.event_trigger_config).scale).max_executions
}

output "runner_environment" {
  description = "The runner job's environment (configuration only; it holds no secret)."
  value       = local.job_env
}

output "state_access" {
  description = "Every state role this plan identity holds: scope, role, and ABAC condition (null for a whole container)."
  value = [for k, r in azurerm_role_assignment.state : {
    scope     = r.scope
    role      = r.role_definition_name
    condition = r.condition
  }]
}

output "external_state" {
  description = "For deploy/crosssub/azure-state: this workspace's azurerm state locations in subscriptions other than the platform's, for which this module grants nothing, each with the role and ABAC condition (null for a whole container) the grant must have. [] when all its state is in the platform's subscription."
  value = [for l in local.external_azurerm_locations : {
    subscription_id = lower(l.subscription_id)
    account         = l.account
    container       = l.container
    prefix          = l.prefix
    role            = module.state_read.role
    condition       = module.state_read.conditions[l.prefix]
  }]
}

output "plan_reader_actions" {
  description = "The actions of the workspace's custom plan-reader role (its extra_read_actions), or [] when it has none."
  value       = flatten([for d in azurerm_role_definition.plan_reader : d.permissions[0].actions])
}

output "gcp_federation" {
  description = "For deploy/crosscloud/azure-host-gcp-state: this workspace's managed identity, the service account it may impersonate, and its gcs state locations; null when the workspace has no gcs state or the deployment no gcp_state."
  value = local.gcp_enabled ? {
    principal_id       = azurerm_user_assigned_identity.runner.principal_id
    service_account_id = local.gcp_sa_id
    service_account    = local.gcp_federation.service_account
    audience           = local.gcp_audience
    pool_id            = local.gcp_pool_id
    provider_id        = local.gcp_provider_id
    state_locations    = [for l in local.gcs_locations : { bucket = l.bucket, prefix = l.prefix }]
  } : null
}

output "warm_runner" {
  description = "The workspace's warm runner (warm.tf): its kind, name, and resource ID; null when warm_runner is off."
  value = var.warm_runner ? {
    kind = "container_app"
    name = azurerm_container_app.warm[0].name
    id   = azurerm_container_app.warm[0].id
  } : null
}

output "assignments" {
  description = "The assignment records written to the registry, by principal (model.Assignment)."
  value       = { for k, v in local.records : v.principal => v if startswith(k, "assignments|") }
}

output "policy_archive_access" {
  description = "The read this plan identity holds on the adopter's plan policy archive in platform storage (main.tf, policy_archive): scope, role, and ABAC condition; null without an archive."
  value = length(azurerm_role_assignment.policy_archive) == 0 ? null : {
    scope              = azurerm_role_assignment.policy_archive[0].scope
    role_definition_id = azurerm_role_assignment.policy_archive[0].role_definition_id
    condition          = azurerm_role_assignment.policy_archive[0].condition
  }
}
