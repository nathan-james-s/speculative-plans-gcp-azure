locals {
  state_locations = [for l in var.config.state_locations : {
    cloud     = l.backend == "azurerm" ? "azure" : "gcp"
    backend   = l.backend
    account   = l.account
    container = l.container
    bucket    = l.bucket
    prefix    = l.prefix
    workspace = var.workspace
  }]

  # GCP state (gcp_state.tf): names only, no credential.
  gcp_env = local.gcp_federation == null ? {} : { SPECPLAN_GCP_FEDERATION = jsonencode(local.gcp_federation) }

  # The adopter's policy archive (policy_archive in main.tf): where it is and
  # its SHA-256. Without one, the runner evaluates the policy in its image.
  policy_env = var.plan_policy_archive == null ? {} : {
    SPECPLAN_PLAN_POLICY_ARCHIVE        = var.plan_policy_archive.key
    SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256 = var.plan_policy_archive.sha256
  }

  runner_env = merge(local.gcp_env, local.policy_env, {
    SPECPLAN_HOST      = "azure"
    SPECPLAN_PROFILE   = var.profile
    SPECPLAN_WORKSPACE = var.workspace
    # No records store and no dispatch endpoint for writing: the runner has no
    # access to either. The dispatch URL is only used to claim its own message.
    SPECPLAN_STORES = jsonencode({
      blobs        = var.platform.stores.blobs
      dispatch     = var.platform.stores.dispatch
      secrets      = var.platform.stores.secrets
      tenant       = var.platform.stores.tenant
      subscription = var.platform.stores.subscription
      identity     = azurerm_user_assigned_identity.runner.client_id
    })
    SPECPLAN_CATALOG                 = jsonencode(var.catalog)
    SPECPLAN_STATE_LOCATIONS         = jsonencode(local.state_locations)
    SPECPLAN_THIRD_PARTY_CREDENTIALS = jsonencode(var.config.third_party_credentials)
    SPECPLAN_RUN_TIMEOUT             = "${var.config.run_timeout_minutes}m"
    SPECPLAN_PLAN_POLICY_BLOCKING    = tostring(var.plan_policy_blocking)
    AZURE_CLIENT_ID                  = azurerm_user_assigned_identity.runner.client_id
  })

  # With the warm runner on (warm.tf), the job and the warm instance compete for
  # each run, so the job claims a run before it reads it. Off, nothing changes.
  job_env = merge(local.runner_env, { for k, v in { SPECPLAN_RUN_CLAIM = "true" } : k => v if var.warm_runner })
}

# Event-driven job: the scaler starts one execution per queue message
# (queueLength 1), authenticating to the queue with the workspace identity, and
# a failed execution is never retried (spike T040).
resource "azurerm_container_app_job" "runner" {
  name                         = local.job_name
  resource_group_name          = var.platform.resource_group_name
  location                     = var.platform.location
  container_app_environment_id = var.platform.environment_id
  replica_timeout_in_seconds   = var.config.run_timeout_minutes * 60 + 300
  replica_retry_limit          = 0
  workload_profile_name        = "Consumption"
  tags                         = merge(var.tags, { workspace = var.workspace })

  identity {
    type         = "UserAssigned"
    identity_ids = [azurerm_user_assigned_identity.runner.id]
  }

  dynamic "registry" {
    for_each = var.image_registry == null ? [] : [var.image_registry]
    content {
      server   = registry.value.server
      identity = azurerm_user_assigned_identity.runner.id
    }
  }

  event_trigger_config {
    parallelism              = 1
    replica_completion_count = 1
    scale {
      min_executions              = 0
      max_executions              = var.max_concurrent_runs
      polling_interval_in_seconds = var.polling_interval_seconds
      rules {
        name             = "dispatch"
        custom_rule_type = "azure-queue"
        identity_id      = azurerm_user_assigned_identity.runner.id
        metadata = {
          accountName = var.platform.storage_account_name
          queueName   = azurerm_storage_queue.dispatch.name
          queueLength = "1"
        }
      }
    }
  }

  template {
    container {
      name   = "runner"
      image  = var.runner_image
      cpu    = 1
      memory = "2Gi"

      dynamic "env" {
        for_each = local.job_env
        content {
          name  = env.key
          value = env.value
        }
      }
    }
  }

  # platform_blobs too, as the warm runner has it: an apply that changes the
  # runner's blob condition and its image (which may need the new condition)
  # changes the condition first.
  depends_on = [azurerm_role_assignment.dispatch, azurerm_role_assignment.image_pull, azurerm_role_assignment.platform_blobs, azurerm_role_assignment.policy_archive]
}
