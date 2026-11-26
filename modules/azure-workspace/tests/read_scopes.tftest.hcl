# Read scopes and the platform's own resource group, offline with mocked
# providers: `tofu test` or `terraform test` in modules/azure-workspace.
#
# Built-in Reader on a scope that contains the platform's resource group would
# let a plan identity query both Log Analytics workspaces (every workspace's
# runner logs, the audit copy), read their shared keys, and read the sweep's run
# history and the runner jobs' execution history. These runs prove the module
# refuses the platform group itself, grants a custom role without those actions
# on a scope that contains it, and keeps plain Reader elsewhere. That Azure then
# refuses the queries is for the conformance suite, against a real deployment.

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
  mock_resource "azurerm_role_definition" {
    defaults = { role_definition_resource_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000f2" }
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

# Another subscription, and a resource group of the platform's subscription
# other than the platform's: neither holds platform data, so Reader as before.
run "scopes_without_the_platform_group_get_reader" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes = [
        "11111111-1111-1111-1111-111111111111",
        "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-payments",
      ]
    }
  }
  assert {
    condition = toset(keys(azurerm_role_assignment.reader)) == toset([
      "/subscriptions/11111111-1111-1111-1111-111111111111",
      "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-payments",
    ]) && alltrue([for r in azurerm_role_assignment.reader : r.role_definition_name == "Reader"])
    error_message = "Reader on each scope: ${jsonencode(keys(azurerm_role_assignment.reader))}"
  }
  assert {
    condition     = length(azurerm_role_definition.scoped_reader) == 0 && length(azurerm_role_assignment.scoped_reader) == 0
    error_message = "no custom role when no scope contains the platform's resource group"
  }
}

# The ordinary case: the whole platform subscription, written as a GUID in
# upper case. No Reader there; the custom role instead.
run "the_platform_subscription_gets_reader_without_platform_data" {
  # Apply against the mocks, so that the identity's principal ID is known.
  command = apply
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["00000000-0000-0000-0000-00000000000A"]
      extra_read_actions = [
        "Microsoft.Compute/virtualMachines/read",
      ]
    }
    subscription_id = "00000000-0000-0000-0000-00000000000a"
    platform = {
      resource_group_name            = "rg-specplan"
      location                       = "eastus"
      suffix                         = "abc123"
      environment_id                 = "/subscriptions/00000000-0000-0000-0000-00000000000a/resourceGroups/rg-specplan/providers/Microsoft.App/managedEnvironments/cae"
      storage_account_id             = "/subscriptions/00000000-0000-0000-0000-00000000000a/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat"
      storage_account_name           = "plat"
      platform_container_name        = "platform"
      records_table_id               = "/subscriptions/00000000-0000-0000-0000-00000000000a/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/tableServices/default/tables/records"
      records_ready                  = "ready"
      key_vault_id                   = "/subscriptions/00000000-0000-0000-0000-00000000000a/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv"
      secret_ids                     = {}
      runner_blob_role_definition_id = "/subscriptions/00000000-0000-0000-0000-00000000000a/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-000000000000"
      stores                         = { blobs = "b", dispatch = "d", secrets = "s", tenant = "t", subscription = "s" }
    }
  }
  assert {
    condition     = length(azurerm_role_assignment.reader) == 0
    error_message = "built-in Reader must not be granted on a scope that contains the platform's resource group: ${jsonencode(keys(azurerm_role_assignment.reader))}"
  }
  assert {
    condition = (
      jsonencode(keys(azurerm_role_assignment.scoped_reader)) == jsonencode(["/subscriptions/00000000-0000-0000-0000-00000000000a"]) &&
      azurerm_role_assignment.scoped_reader["/subscriptions/00000000-0000-0000-0000-00000000000a"].principal_id == azurerm_user_assigned_identity.runner.principal_id
    )
    error_message = "the custom role is assigned on the subscription, to the workspace's identity"
  }
  assert {
    condition = (
      azurerm_role_definition.scoped_reader[0].scope == "/subscriptions/00000000-0000-0000-0000-00000000000a" &&
      jsonencode(azurerm_role_definition.scoped_reader[0].assignable_scopes) == jsonencode(["/subscriptions/00000000-0000-0000-0000-00000000000a"]) &&
      azurerm_role_definition.scoped_reader[0].name == "specplan-plan-scoped-reader-team-a-abc123"
    )
    error_message = "the role is defined at the subscription (nothing above it) and assignable only on the containing scope"
  }
  assert {
    condition     = jsonencode(azurerm_role_definition.scoped_reader[0].permissions[0].actions) == jsonencode(["*/read"]) && try(length(azurerm_role_definition.scoped_reader[0].permissions[0].data_actions), 0) == 0
    error_message = "Reader's reach (*/read), and no data action"
  }
  assert {
    condition = jsonencode(azurerm_role_definition.scoped_reader[0].permissions[0].not_actions) == jsonencode([
      "Microsoft.OperationalInsights/workspaces/query/*",
      "Microsoft.OperationalInsights/workspaces/search/*",
      "Microsoft.OperationalInsights/workspaces/sharedKeys/*",
      "Microsoft.OperationalInsights/workspaces/listKeys/*",
      "Microsoft.OperationalInsights/workspaces/features/*",
      "Microsoft.Insights/logs/*",
      "Microsoft.Logic/workflows/runs/*",
      "Microsoft.Logic/workflows/triggers/histories/*",
      "Microsoft.App/jobs/execution/*",
      "Microsoft.App/jobs/executions/*",
      "Microsoft.App/jobs/detectors/*",
      "Microsoft.App/containerApps/detectors/*",
      "Microsoft.App/managedEnvironments/detectors/*",
    ])
    error_message = "not_actions: ${jsonencode(azurerm_role_definition.scoped_reader[0].permissions[0].not_actions)}"
  }
  # The same, as Azure matches them: every action that reads platform data is
  # subtracted, and configuration reads a refresh needs are kept.
  assert {
    condition = alltrue([for a in [
      "Microsoft.OperationalInsights/workspaces/query/read",
      "Microsoft.OperationalInsights/workspaces/query/ContainerAppConsoleLogs/read",
      "Microsoft.OperationalInsights/workspaces/search/read",
      "Microsoft.OperationalInsights/workspaces/sharedkeys/read",
      "Microsoft.OperationalInsights/workspaces/listKeys/read",
      "Microsoft.Insights/Logs/Read",
      "Microsoft.Insights/logs/ContainerAppConsoleLogs/read",
      "Microsoft.Logic/workflows/runs/read",
      "Microsoft.Logic/workflows/runs/actions/read",
      "Microsoft.Logic/workflows/runs/actions/requestHistories/read",
      "Microsoft.Logic/workflows/triggers/histories/read",
      "microsoft.app/jobs/executions/read",
      "microsoft.app/jobs/execution/read",
      "microsoft.app/jobs/detectors/read",
      "microsoft.app/containerapps/detectors/read",
      "microsoft.app/managedenvironments/detectors/read",
      ] : anytrue([for p in azurerm_role_definition.scoped_reader[0].permissions[0].not_actions :
        can(regex("^${replace(replace(lower(p), ".", "\\."), "*", ".*")}$", lower(a)))
    ])])
    error_message = "an action that reads platform logs, keys, or run history is left in the role"
  }
  assert {
    condition = !anytrue([for a in [
      "Microsoft.OperationalInsights/workspaces/read",
      "Microsoft.Logic/workflows/read",
      "Microsoft.App/jobs/read",
      "Microsoft.App/containerApps/read",
      "Microsoft.Compute/virtualMachines/read",
      "Microsoft.Storage/storageAccounts/read",
      ] : anytrue([for p in azurerm_role_definition.scoped_reader[0].permissions[0].not_actions :
        can(regex("^${replace(replace(lower(p), ".", "\\."), "*", ".*")}$", lower(a)))
    ])])
    error_message = "a configuration read is subtracted, which would break refresh of an adopter's resources"
  }
  # An extra read action that reads no platform data is still granted.
  assert {
    condition     = jsonencode(azurerm_role_definition.plan_reader[0].permissions[0].actions) == jsonencode(["Microsoft.Compute/virtualMachines/read"])
    error_message = "extra_read_actions outside the platform-data actions are kept"
  }
}

# The scope is written as a path, in another letter case.
run "the_platform_subscription_as_a_path_gets_the_custom_role" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000000"]
    }
  }
  assert {
    condition     = length(azurerm_role_assignment.reader) == 0 && length(azurerm_role_assignment.scoped_reader) == 1
    error_message = "letter case does not hide the platform's subscription"
  }
}

run "the_platform_resource_group_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan"]
    }
  }
  expect_failures = [terraform_data.read_scopes]
}

run "the_platform_resource_group_in_another_case_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/subscriptions/00000000-0000-0000-0000-000000000000/resourcegroups/RG-SPECPLAN"]
    }
  }
  expect_failures = [terraform_data.read_scopes]
}

# NotActions subtract from one role only: an extra read action could give a
# subtracted action back on the same scope.
run "extra_actions_that_read_platform_data_are_refused_on_a_containing_scope" {
  command = plan
  variables {
    config = {
      state_locations    = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes        = ["00000000-0000-0000-0000-000000000000"]
      extra_read_actions = ["Microsoft.OperationalInsights/workspaces/query/read"]
    }
  }
  expect_failures = [terraform_data.read_scopes]
}

# Elsewhere the same action is allowed: Reader already has it there.
run "the_same_extra_action_is_allowed_where_no_scope_contains_the_platform" {
  command = plan
  variables {
    config = {
      state_locations    = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes        = ["11111111-1111-1111-1111-111111111111"]
      extra_read_actions = ["Microsoft.OperationalInsights/workspaces/query/read"]
    }
  }
  assert {
    condition     = length(azurerm_role_definition.plan_reader) == 1 && length(azurerm_role_definition.scoped_reader) == 0
    error_message = "the extra action is granted, and there is no custom reader"
  }
}

# --- The shape of a read scope -------------------------------------------------
#
# The checks above compare a scope with the platform's subscription and resource
# group. Only a subscription or a resource group can be compared that way, so
# the module refuses every other shape itself, whatever its caller checked.

# A management group contains the platform's subscription, and is equal to
# neither it nor the platform's resource group: it would get built-in Reader.
run "a_management_group_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/providers/Microsoft.Management/managementGroups/platform"]
    }
  }
  expect_failures = [var.config]
}

run "the_root_scope_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/"]
    }
  }
  expect_failures = [var.config]
}

# The audit workspace itself: inside the platform's resource group, and not
# equal to it.
run "a_resource_inside_the_platform_resource_group_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.OperationalInsights/workspaces/log-specplan-audit"]
    }
  }
  expect_failures = [var.config]
}

# A trailing slash would make the platform's resource group differ from itself.
run "the_platform_resource_group_with_a_trailing_slash_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/"]
    }
  }
  expect_failures = [var.config]
}

# 36 characters of hexadecimal digits and hyphens that are not a GUID.
run "a_subscription_that_is_not_a_guid_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["------------------------------------"]
    }
  }
  expect_failures = [var.config]
}

run "a_malformed_subscription_path_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
      read_scopes     = ["/subscriptions/0000000000000000000000000000-0000000/resourceGroups/rg-payments"]
    }
  }
  expect_failures = [var.config]
}
