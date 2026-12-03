# A workspace whose state storage account can't be found, offline with mocked
# providers: `tofu test` or `terraform test` in modules/azure-workspace.
#
# The account is looked up by name (data.azurerm_resources.state_account). On a
# normal plan, an account that does not exist is refused by the state grant's
# precondition, with a message that says what to do. On a destroy, Terraform and
# OpenTofu first refresh with every precondition turned into a warning, so the
# grant's configuration is evaluated with no account ID; that must still work,
# or a platform whose state account was deleted first can't be destroyed.
#
# What this file proves, and what it does not. Neither tool's test command can
# run a destroy plan (`plan_options { mode }` takes normal or refresh-only
# only, checked with the OpenTofu and Terraform versions in versions.env), and
# the destroy each tool runs at the end of a test file uses the variables and
# overrides of the run that applied, where the account is still found. So:
#
#   - proven here: the refresh-only plan that a destroy starts with evaluates
#     the grant's scope with the account gone and gets a string, not an error
#     (with "${null}/..." that run fails), and a normal plan still refuses the
#     missing account;
#   - not proven here: a whole `destroy` of a platform whose state account was
#     deleted first. That needs a real state and a real destroy, against a real
#     deployment.
#
# The file's mock finds no account. The first run finds it (override_data) and
# applies, as a deploy would; the later runs plan after the account is gone.

mock_provider "azurerm" {
  mock_data "azurerm_resources" {
    defaults = {
      resources = []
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
  workspace       = "team-a"
  profile         = "minimal"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  runner_image    = "example.com/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  catalog         = {}
  tags            = { app = "specplan" }
  config = {
    state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
  }
  assignments = [
    { principal = "entra:00000000-0000-0000-0000-0000000000a1", caller_type = "developer", operations = ["plan"] },
  ]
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

# The deploy: the account exists, and the grant is scoped to its container.
run "deploy_with_the_account" {
  command = apply

  override_data {
    target = data.azurerm_resources.state_account
    values = {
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

  assert {
    condition     = azurerm_role_assignment.state["state/tfstate/team-a/"].scope == "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/state/blobServices/default/containers/tfstate"
    error_message = "the grant is scoped to the state container of the account that was found"
  }
}

# The account is gone. The refresh a destroy starts with (where preconditions
# are warnings) works out the grant's scope, which must still be a string: with
# "${null}/..." it failed with "Invalid template interpolation value". This is
# that refresh, as a refresh-only plan, and it checks the value it works out.
run "refresh_after_the_account_is_gone" {
  command = plan
  plan_options {
    mode = refresh-only
  }

  assert {
    condition     = local.state_account_ids == { state = null }
    error_message = "the lookup finds no account"
  }
  assert {
    condition     = local.state_scopes == { "state/tfstate/team-a/" = "state-account-not-found/state/blobServices/default/containers/tfstate" }
    error_message = "the grant's scope is a stand-in string, not an error"
  }
}

# A normal plan still refuses a state account that can't be found, with the
# precondition's message, before anything would be granted.
run "a_missing_account_is_still_refused_on_a_normal_plan" {
  command         = plan
  expect_failures = [azurerm_role_assignment.state]
}

# The destroy the test command runs after this file is not the destroy of a
# platform whose account is gone: it uses the first run's variables and
# overrides, where the account is found (see the top of the file).
