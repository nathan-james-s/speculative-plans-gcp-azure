# Pulling the runner image from a private registry. Offline, mocked providers.
# With image_registry set the workspace identity gets AcrPull on that registry
# and the job pulls as that identity; without it neither exists.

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
}

variables {
  name            = "specplan"
  workspace       = "payments-dev"
  profile         = "minimal"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  runner_image    = "example.azurecr.io/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  catalog         = {}
  tags            = { app = "specplan" }
  config = {
    state_locations = [{ backend = "azurerm", account = "state", container = "tfstate" }]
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
    secret_ids                     = {}
    runner_blob_role_definition_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-000000000000"
    stores                         = { blobs = "b", dispatch = "d", secrets = "s", tenant = "t", subscription = "s" }
  }
}

run "public_image_no_registry_access" {
  command = plan
  assert {
    condition     = length(azurerm_role_assignment.image_pull) == 0
    error_message = "no registry role without image_registry"
  }
  assert {
    condition     = length(azurerm_container_app_job.runner.registry) == 0
    error_message = "no registry block without image_registry"
  }
}

# apply (still offline, mocked): identity IDs are only known after apply.
run "private_registry_pull_only" {
  command = apply
  variables {
    image_registry = {
      server = "example.azurecr.io"
      id     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/example"
    }
  }
  assert {
    condition     = azurerm_role_assignment.image_pull[0].role_definition_name == "AcrPull"
    error_message = "the plan identity may only pull"
  }
  assert {
    condition     = azurerm_role_assignment.image_pull[0].scope == var.image_registry.id
    error_message = "scoped to the one registry"
  }
  assert {
    condition     = azurerm_role_assignment.image_pull[0].principal_id == azurerm_user_assigned_identity.runner.principal_id
    error_message = "granted to the workspace identity"
  }
  assert {
    condition     = one(azurerm_container_app_job.runner.registry).server == "example.azurecr.io"
    error_message = "the job pulls from the registry"
  }
  assert {
    condition     = one(azurerm_container_app_job.runner.registry).identity == azurerm_user_assigned_identity.runner.id
    error_message = "the job pulls as the workspace identity, with no password"
  }
}
