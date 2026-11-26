# The optional warm runner (FR-059, workspaces.<name>.warm_runner, off by
# default): one replica of the runner image that is already running when a run
# is dispatched, so a run starts without the job's container start. It runs in
# warm mode (contracts/runner.md, "Warm mode"): it polls this workspace's
# dispatch queue, takes one message, claims the run, executes it exactly as a
# job would, and exits; Container Apps then restarts its container. The job
# stays the fallback: its scaler sees the same messages, and whichever runner
# creates the run's claim first executes it, so the job's environment gets
# SPECPLAN_RUN_CLAIM as well.
#
# Same identity, image, size, registry, and environment as the job, so its
# access and network path are the job's: no role is added for it. No ingress
# (nothing can connect to it) and no Dapr. The workload profile is
# Consumption: one replica of 1 vCPU and 2 GiB running all month is the fixed
# cost in docs/cost.md.

locals {
  warm_env = merge(local.runner_env, {
    SPECPLAN_RUNNER_MODE        = "warm"
    SPECPLAN_RUN_CLAIM          = "true"
    SPECPLAN_WARM_POLL_INTERVAL = "${var.warm_poll_interval_seconds}s"
  })
}

resource "azurerm_container_app" "warm" {
  count                        = var.warm_runner ? 1 : 0
  name                         = local.warm_name
  resource_group_name          = var.platform.resource_group_name
  container_app_environment_id = var.platform.environment_id
  revision_mode                = "Single"
  workload_profile_name        = "Consumption"
  tags                         = merge(var.tags, { workspace = var.workspace, role = "warm-runner" })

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

  template {
    min_replicas = 1
    max_replicas = 1
    # A new revision (a changed image or setting) stops the old replica: the
    # runner is signalled, stops a run it has claimed, and reports it failed;
    # this is how long it has to do that before it is killed and the API times
    # the run out (docs/decisions.md).
    termination_grace_period_seconds = 600

    container {
      name   = "runner"
      image  = var.runner_image
      cpu    = 1
      memory = "2Gi"

      dynamic "env" {
        for_each = local.warm_env
        content {
          name  = env.key
          value = env.value
        }
      }
    }
  }

  depends_on = [azurerm_role_assignment.dispatch, azurerm_role_assignment.image_pull, azurerm_role_assignment.platform_blobs, azurerm_role_assignment.policy_archive]
}
