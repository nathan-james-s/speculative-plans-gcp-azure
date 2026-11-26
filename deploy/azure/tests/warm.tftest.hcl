# The optional warm runner (FR-059) through deploy/azure, offline with mocked
# providers. Off by default, with no trace in the plan or the outputs; on for
# one workspace, that workspace's module gets it, the warm_runners output names
# its Container App and its fixed cost, and the idle cost note says so. The
# workspace module's own tests (modules/azure-workspace/tests/warm.tftest.hcl)
# check the app itself.

mock_provider "azurerm" {
  mock_data "azurerm_resources" {
    defaults = {
      resources = [{
        id                  = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate"
        name                = "ststate"
        type                = "Microsoft.Storage/storageAccounts"
        location            = "eastus"
        resource_group_name = "rg-state"
        tags                = {}
      }]
    }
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
  mock_resource "azurerm_storage_queue" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/queueServices/default/queues/q" }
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
  mock_resource "azurerm_logic_app_workflow" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Logic/workflows/logic-specplan-sweep" }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"
      principal_id = "00000000-0000-0000-0000-0000000000a1"
      client_id    = "00000000-0000-0000-0000-0000000000a2"
    }
  }
  mock_resource "azurerm_container_registry" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ContainerRegistry/registries/crspecplanabc123"
      login_server = "crspecplanabc123.azurecr.io"
    }
  }
}

mock_provider "azuread" {
  mock_data "azuread_client_config" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  mock_data "azuread_service_principal" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000a9" }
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

# The preflight sees an Owner deploying as a user.
mock_provider "azapi" {
  mock_data "azapi_client_config" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  mock_data "azapi_resource_action" {
    defaults = { output = { value = [{ actions = ["*"], notActions = [] }] } }
  }
  mock_data "azapi_resource_list" {
    defaults = { output = { names = [] } }
  }
}

mock_provider "msgraph" {
  mock_data "msgraph_resource" {
    defaults = {
      id     = "00000000-0000-0000-0000-0000000000b1"
      output = { type = "#microsoft.graph.servicePrincipal", roles = [{ id = "r1", value = "Application.ReadWrite.OwnedBy" }], ids = ["r1"] }
    }
  }
}

mock_provider "random" {
  mock_resource "random_uuid" {
    defaults = { result = "00000000-0000-0000-0000-0000000000e1" }
  }
  mock_resource "random_string" {
    defaults = { result = "abc123" }
  }
}

mock_provider "time" {}


variables {
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tenant_id       = "00000000-0000-0000-0000-000000000000"
  location        = "eastus"
  workspaces = {
    team-a = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
    }
    team-b = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-b/" }]
    }
  }
}

run "warm_runner_is_off_by_default" {
  command = plan
  assert {
    condition     = module.workspace["team-a"].warm_runner == null && module.workspace["team-b"].warm_runner == null
    error_message = "no workspace has a warm runner unless it asks for one"
  }
  assert {
    condition     = output.warm_runners == null
    error_message = "warm_runners is null without a warm runner"
  }
  assert {
    condition     = !strcontains(output.estimated_idle_cost, "warm runner")
    error_message = "the idle cost note mentions no warm runner when there is none"
  }
  assert {
    condition     = !contains(keys(module.workspace["team-a"].runner_environment), "SPECPLAN_RUN_CLAIM")
    error_message = "without a warm runner the job does not claim runs"
  }
}

run "warm_runner_for_one_workspace" {
  command = apply
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        warm_runner     = true
      }
      team-b = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-b/" }]
        warm_runner     = false
      }
    }
  }
  assert {
    condition     = module.workspace["team-a"].warm_runner != null && module.workspace["team-b"].warm_runner == null
    error_message = "only team-a has a warm runner"
  }
  assert {
    condition     = keys(output.warm_runners) == ["team-a"]
    error_message = "warm_runners lists the workspaces that have one"
  }
  assert {
    condition = (
      output.warm_runners["team-a"].kind == "container_app" &&
      output.warm_runners["team-a"].name == "wr-team-a" &&
      strcontains(output.warm_runners["team-a"].fixed_monthly_cost, "USD")
    )
    error_message = "warm_runners gives each warm runner's kind, name, and fixed monthly cost"
  }
  assert {
    condition     = strcontains(output.estimated_idle_cost, "warm runner") && strcontains(output.estimated_idle_cost, "team-a")
    error_message = "the idle cost note counts the warm runner"
  }
  assert {
    condition     = module.workspace["team-a"].runner_environment["SPECPLAN_RUN_CLAIM"] == "true" && !contains(keys(module.workspace["team-b"].runner_environment), "SPECPLAN_RUN_CLAIM")
    error_message = "the job claims runs exactly where a warm runner competes with it"
  }
}

run "sample_estate_warm_runner_needs_the_sample_estate" {
  command = plan
  variables {
    sample_estate_warm_runner = true
  }
  expect_failures = [terraform_data.unsupported]
}
