# Onboarding, changing, and offboarding a workspace (spec US5 scenarios 1 and
# 5), offline with mocked providers: `tofu test` or `terraform test` in
# modules/azure-workspace.
#
# One apply of this module is a workspace: one identity, one runner job, one
# queue, and the records the Plan API reads (the workspace and its assignments).
# Every grant goes to that one identity, and every record names this workspace
# only, so removing the module instance removes all of it and nothing of any
# other workspace. The runs below share one state: the first onboards, the
# second changes the workspace, and the test's own destroy at the end is the
# offboarding. tests/e2e/workspace_test.go shows what the Plan API does with
# these records; the conformance suite shows Azure enforcing the grants.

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
  workspace       = "team-a"
  profile         = "minimal"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  runner_image    = "example.com/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  catalog         = {}
  tags            = { app = "specplan" }
  config = {
    state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
  }
  other_state_locations = [
    { workspace = "team-b", account = "state", container = "tfstate", prefix = "team-b/" },
  ]
  assignments = [
    { principal = "entra:00000000-0000-0000-0000-0000000000a1", caller_type = "developer", operations = ["plan", "drift"] },
    { principal = "github:12/34", caller_type = "cloud_agent", operations = ["plan"] },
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

# Scenario 1: one apply registers the workspace for the Plan API.
run "onboarding_registers_the_workspace_and_its_callers" {
  # Apply against the mocks so the identity's IDs are known.
  command = apply

  # The records are exactly this workspace's: nothing that names another.
  assert {
    condition = sort(keys(azurerm_storage_table_entity.record)) == tolist([
      "assignments|entra%3A00000000-0000-0000-0000-0000000000a1~team-a",
      "assignments|github%3A12%2F34~team-a",
      "workspaces|team-a",
    ])
    error_message = "one workspace record and one record per assignment, all of team-a"
  }
  # The workspace record, decoded as the Plan API reads it (D0..Dn of base64 JSON).
  assert {
    condition = jsondecode(base64decode(join("", [
      for i in range(length(azurerm_storage_table_entity.record["workspaces|team-a"].entity)) :
      azurerm_storage_table_entity.record["workspaces|team-a"].entity["D${i}"]
      ]))).state_locations == [{
      cloud = "azure", backend = "azurerm", account = "state", container = "tfstate", bucket = null, prefix = "team-a/", workspace = "team-a"
    }]
    error_message = "the record registers the workspace's state location, by prefix, to team-a"
  }
  assert {
    condition = jsondecode(base64decode(join("", [
      for i in range(length(azurerm_storage_table_entity.record["workspaces|team-a"].entity)) :
      azurerm_storage_table_entity.record["workspaces|team-a"].entity["D${i}"]
      ]))).identity_ref == azurerm_user_assigned_identity.runner.principal_id && jsondecode(base64decode(join("", [
      for i in range(length(azurerm_storage_table_entity.record["workspaces|team-a"].entity)) :
      azurerm_storage_table_entity.record["workspaces|team-a"].entity["D${i}"]
    ]))).runner_ref == azurerm_container_app_job.runner.name
    error_message = "the record names the workspace's own identity and runner job"
  }
  # What the API registers is what the runner checks units against.
  assert {
    condition = jsonencode(jsondecode(base64decode(join("", [
      for i in range(length(azurerm_storage_table_entity.record["workspaces|team-a"].entity)) :
      azurerm_storage_table_entity.record["workspaces|team-a"].entity["D${i}"]
    ]))).state_locations) == output.runner_environment.SPECPLAN_STATE_LOCATIONS
    error_message = "the record and the runner must name the same state locations"
  }
  assert {
    condition = jsondecode(base64decode(azurerm_storage_table_entity.record["assignments|github%3A12%2F34~team-a"].entity["D0"])) == {
      principal = "github:12/34", caller_type = "cloud_agent", workspace = "team-a", operations = ["plan"], quota = null
    }
    error_message = "the cloud agent's assignment record is model.Assignment"
  }
  # One workspace, one identity: every grant the module makes is to it.
  assert {
    condition = alltrue(concat(
      [for r in azurerm_role_assignment.state : r.principal_id == azurerm_user_assigned_identity.runner.principal_id],
      [for r in azurerm_role_assignment.dispatch : r.principal_id == azurerm_user_assigned_identity.runner.principal_id],
      [azurerm_role_assignment.platform_blobs.principal_id == azurerm_user_assigned_identity.runner.principal_id],
    ))
    error_message = "every role assignment of the workspace is to its own identity"
  }
  assert {
    condition     = toset(one(azurerm_container_app_job.runner.identity).identity_ids) == toset([azurerm_user_assigned_identity.runner.id])
    error_message = "the runner job runs as the workspace's identity and no other"
  }
}

# A change, applied over the first run's state: the cloud agent's assignment is
# removed and the developer's operations change. The removed assignment's
# record goes; the workspace record and the identity stay.
run "a_removed_assignment_removes_its_record" {
  command = apply
  variables {
    assignments = [
      { principal = "entra:00000000-0000-0000-0000-0000000000a1", caller_type = "developer", operations = ["plan"] },
    ]
  }

  assert {
    condition = sort(keys(azurerm_storage_table_entity.record)) == tolist([
      "assignments|entra%3A00000000-0000-0000-0000-0000000000a1~team-a",
      "workspaces|team-a",
    ])
    error_message = "the cloud agent's record is gone, and nothing else changed"
  }
  assert {
    condition     = jsondecode(base64decode(azurerm_storage_table_entity.record["assignments|entra%3A00000000-0000-0000-0000-0000000000a1~team-a"].entity["D0"])).operations == ["plan"]
    error_message = "the developer's record has the new operations"
  }
}

# Onboarding a workspace that would read another's state fails before anything
# is created.
run "onboarding_over_another_workspaces_prefix_creates_nothing" {
  command = plan
  variables {
    workspace = "team-c"
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-b/archive/" }]
    }
  }
  expect_failures = [azurerm_user_assigned_identity.runner]
}
