# The optional warm runner (warm.tf, FR-059). Offline, mocked providers. Off,
# the module plans exactly what it did before the switch existed: no Container
# App, and the job's environment has no SPECPLAN_RUN_CLAIM. On, exactly one
# Container App: the job's identity, image, size, registry, and environment,
# one replica, no ingress, and the job also claims runs.

mock_provider "azurerm" {
  mock_data "azurerm_resources" {
    defaults = {
      resources = [{
        id                  = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/state"
        name                = "state"
        type                = "Microsoft.Storage/storageAccounts"
        location            = "eastus"
        resource_group_name = "rg"
        tags                = {}
      }]
    }
  }
  mock_resource "azurerm_storage_queue" {
    defaults = {
      id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/queueServices/default/queues/q"
    }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"
      principal_id = "00000000-0000-0000-0000-000000000001"
      client_id    = "00000000-0000-0000-0000-000000000002"
    }
  }
  mock_resource "azurerm_container_app" {
    defaults = {
      id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.App/containerApps/wr"
    }
  }
}

variables {
  name            = "specplan"
  workspace       = "payments-dev"
  profile         = "minimal"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  runner_image    = "example.azurecr.io/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  catalog         = {}
  tags            = { app = "specplan", "managed-by" = "terraform" }
  image_registry = {
    server = "example.azurecr.io"
    id     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/example"
  }
  config = {
    state_locations         = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "payments-dev/" }]
    third_party_credentials = { TF_VAR_DB_PASSWORD = "payments-db-password" }
    run_timeout_minutes     = 45
  }
  platform = {
    resource_group_name            = "rg-specplan"
    location                       = "eastus"
    suffix                         = "abc123"
    environment_id                 = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.App/managedEnvironments/cae"
    storage_account_id             = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat"
    storage_account_name           = "plat"
    platform_container_name        = "platform"
    records_table_id               = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/tableServices/default/tables/records"
    records_ready                  = "ready"
    key_vault_id                   = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv"
    secret_ids                     = { payments-db-password = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv/secrets/payments-db-password" }
    runner_blob_role_definition_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-000000000000"
    stores                         = { blobs = "https://plat.blob.core.windows.net/platform", dispatch = "https://plat.queue.core.windows.net", secrets = "https://kv.vault.azure.net", tenant = "t", subscription = "s" }
  }
}

# Off (the default): no warm runner, and the job's environment is exactly the
# runner environment it always had, with no claim.
run "off_is_unchanged" {
  command = apply
  assert {
    condition     = length(azurerm_container_app.warm) == 0
    error_message = "no warm runner with the switch off"
  }
  assert {
    condition     = output.warm_runner == null
    error_message = "the warm_runner output is null with the switch off"
  }
  assert {
    condition = (
      !contains([for e in azurerm_container_app_job.runner.template[0].container[0].env : e.name], "SPECPLAN_RUN_CLAIM") &&
      !contains([for e in azurerm_container_app_job.runner.template[0].container[0].env : e.name], "SPECPLAN_RUNNER_MODE") &&
      length(azurerm_container_app_job.runner.template[0].container[0].env) == length(output.runner_environment) &&
      !contains(keys(output.runner_environment), "SPECPLAN_RUN_CLAIM")
    )
    error_message = "with the switch off the job's environment has no claim or mode setting"
  }
  # Every role is the one the module always granted: nothing for a warm runner.
  assert {
    condition     = length(azurerm_role_assignment.dispatch) == 2 && length(azurerm_role_assignment.image_pull) == 1 && length(azurerm_role_assignment.secrets) == 1
    error_message = "the switch adds no role"
  }
}

run "on_adds_exactly_one_app" {
  command = apply
  variables {
    warm_runner = true
  }
  assert {
    condition     = length(azurerm_container_app.warm) == 1
    error_message = "one warm runner"
  }
  assert {
    condition     = azurerm_container_app.warm[0].name == "wr-payments-dev" && length(azurerm_container_app.warm[0].name) <= 32
    error_message = "the warm runner is named wr-<workspace>"
  }
  # The same identity as the job, and only that one.
  assert {
    condition = (
      azurerm_container_app.warm[0].identity[0].type == "UserAssigned" &&
      tolist(azurerm_container_app.warm[0].identity[0].identity_ids) == tolist(azurerm_container_app_job.runner.identity[0].identity_ids) &&
      tolist(azurerm_container_app.warm[0].identity[0].identity_ids) == tolist([azurerm_user_assigned_identity.runner.id])
    )
    error_message = "the warm runner runs as the workspace's identity, the job's, and no other"
  }
  assert {
    condition = (
      azurerm_container_app.warm[0].registry[0].server == azurerm_container_app_job.runner.registry[0].server &&
      azurerm_container_app.warm[0].registry[0].identity == azurerm_user_assigned_identity.runner.id
    )
    error_message = "the warm runner pulls from the job's registry as the workspace's identity"
  }
  # No ingress, no Dapr: nothing can connect to it.
  assert {
    condition     = length(azurerm_container_app.warm[0].ingress) == 0 && length(azurerm_container_app.warm[0].dapr) == 0
    error_message = "the warm runner has no ingress and no Dapr"
  }
  # The job's environment, Consumption, one replica, a single revision.
  assert {
    condition = (
      azurerm_container_app.warm[0].container_app_environment_id == azurerm_container_app_job.runner.container_app_environment_id &&
      azurerm_container_app.warm[0].workload_profile_name == "Consumption" &&
      azurerm_container_app.warm[0].revision_mode == "Single" &&
      azurerm_container_app.warm[0].template[0].min_replicas == 1 &&
      azurerm_container_app.warm[0].template[0].max_replicas == 1 &&
      azurerm_container_app.warm[0].template[0].termination_grace_period_seconds == 600
    )
    error_message = "the warm runner is one Consumption replica in the job's environment"
  }
  assert {
    condition = (
      length(azurerm_container_app.warm[0].template[0].container) == 1 &&
      azurerm_container_app.warm[0].template[0].container[0].image == azurerm_container_app_job.runner.template[0].container[0].image &&
      azurerm_container_app.warm[0].template[0].container[0].cpu == azurerm_container_app_job.runner.template[0].container[0].cpu &&
      azurerm_container_app.warm[0].template[0].container[0].memory == azurerm_container_app_job.runner.template[0].container[0].memory
    )
    error_message = "the warm runner has the job's one container: image, cpu, and memory"
  }
  # Its environment is the job's plus warm mode and the poll interval; both
  # claim.
  assert {
    condition = (
      { for e in azurerm_container_app.warm[0].template[0].container[0].env : e.name => e.value } ==
      merge({ for e in azurerm_container_app_job.runner.template[0].container[0].env : e.name => e.value }, {
        SPECPLAN_RUNNER_MODE        = "warm"
        SPECPLAN_WARM_POLL_INTERVAL = "3s"
      })
    )
    error_message = "the warm runner's environment is the job's plus SPECPLAN_RUNNER_MODE and SPECPLAN_WARM_POLL_INTERVAL"
  }
  assert {
    condition     = { for e in azurerm_container_app_job.runner.template[0].container[0].env : e.name => e.value }["SPECPLAN_RUN_CLAIM"] == "true"
    error_message = "with the switch on the job claims runs"
  }
  assert {
    condition     = { for e in azurerm_container_app.warm[0].template[0].container[0].env : e.name => e.value }["SPECPLAN_RUN_CLAIM"] == "true"
    error_message = "the warm runner claims runs"
  }
  assert {
    condition     = azurerm_container_app.warm[0].tags == tomap({ app = "specplan", "managed-by" = "terraform", workspace = "payments-dev", role = "warm-runner" })
    error_message = "the warm runner carries the deployment's tags"
  }
  # No role for it: it uses the workspace identity's own.
  assert {
    condition     = length(azurerm_role_assignment.dispatch) == 2 && length(azurerm_role_assignment.image_pull) == 1 && length(azurerm_role_assignment.secrets) == 1
    error_message = "the switch adds no role"
  }
  assert {
    condition     = output.warm_runner.kind == "container_app" && output.warm_runner.name == "wr-payments-dev" && output.warm_runner.id == azurerm_container_app.warm[0].id
    error_message = "the warm_runner output names the app"
  }
}

run "poll_interval" {
  command = plan
  variables {
    warm_runner                = true
    warm_poll_interval_seconds = 10
  }
  assert {
    condition     = { for e in azurerm_container_app.warm[0].template[0].container[0].env : e.name => e.value }["SPECPLAN_WARM_POLL_INTERVAL"] == "10s"
    error_message = "the poll interval reaches the warm runner"
  }
}

run "poll_interval_out_of_range" {
  command = plan
  variables {
    warm_runner                = true
    warm_poll_interval_seconds = 0
  }
  expect_failures = [var.warm_poll_interval_seconds]
}

run "poll_interval_fraction" {
  command = plan
  variables {
    warm_runner                = true
    warm_poll_interval_seconds = 2.5
  }
  expect_failures = [var.warm_poll_interval_seconds]
}

# Names that don't fit get the job name's shortened, hashed form: 32
# characters at most, single hyphens only.
run "long_name" {
  command = plan
  variables {
    warm_runner = true
    workspace   = "abcdefghijklmnopqrstuvwxyz0123456789abcd"
  }
  assert {
    condition     = azurerm_container_app.warm[0].name == "wr-abcdefghijklmnopqrst-${substr(sha256("abcdefghijklmnopqrstuvwxyz0123456789abcd"), 0, 8)}" && length(azurerm_container_app.warm[0].name) == 32
    error_message = "a long workspace name is shortened and hashed to 32 characters"
  }
}

run "longest_plain_name" {
  command = plan
  variables {
    warm_runner = true
    workspace   = "abcdefghijklmnopqrstuvwxyz012"
  }
  assert {
    condition     = azurerm_container_app.warm[0].name == "wr-abcdefghijklmnopqrstuvwxyz012" && length(azurerm_container_app.warm[0].name) == 32
    error_message = "a 29-character workspace name is used as it is"
  }
}

run "double_hyphen" {
  command = plan
  variables {
    warm_runner = true
    workspace   = "a--b"
  }
  assert {
    condition     = azurerm_container_app.warm[0].name == "wr-a-b-90827a2e"
    error_message = "consecutive hyphens are collapsed and the name hashed"
  }
}
