# Queue and job names derived from workspace names. The queue names must match
# internal/cloud/azure.QueueName (TestQueueNameMatchesTerraform has the same
# table). Runs offline with mocked providers: `tofu test` or `terraform test`.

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
  profile         = "minimal"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  runner_image    = "example.com/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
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

run "plain_name" {
  command = plan
  variables {
    workspace = "payments-dev"
  }
  assert {
    condition     = azurerm_storage_queue.dispatch.name == "run-payments-dev"
    error_message = "queue name"
  }
  assert {
    condition     = azurerm_container_app_job.runner.name == "job-payments-dev"
    error_message = "job name"
  }
}

run "double_hyphen" {
  command = plan
  variables {
    workspace = "a--b"
  }
  assert {
    condition     = azurerm_storage_queue.dispatch.name == "run-a-b-90827a2e"
    error_message = "queue name"
  }
  assert {
    condition     = azurerm_container_app_job.runner.name == "job-a-b-90827a2e"
    error_message = "job name"
  }
}

run "longest_name" {
  command = plan
  variables {
    workspace = "abcdefghijklmnopqrstuvwxyz01234567890123"
  }
  assert {
    condition     = azurerm_storage_queue.dispatch.name == "run-abcdefghijklmnopqrstuvwxyz01234567890123"
    error_message = "queue name"
  }
  assert {
    condition     = azurerm_container_app_job.runner.name == "job-abcdefghijklmnopqrs-2fa2c189"
    error_message = "job name: at most 32 characters"
  }
}

run "many_hyphens" {
  command = plan
  variables {
    workspace = "x--y--z"
  }
  assert {
    condition     = azurerm_storage_queue.dispatch.name == "run-x-y-z-cf6e5bc4"
    error_message = "queue name"
  }
}

run "prefixed_state_location_allows_list_under_prefix" {
  command = plan
  variables {
    workspace = "payments-dev"
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "payments/" }]
    }
  }
  assert {
    condition = (
      strcontains(azurerm_role_assignment.state["state/tfstate/payments/"].condition, "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringStartsWith 'payments/'") &&
      strcontains(azurerm_role_assignment.state["state/tfstate/payments/"].condition, "@Request[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:prefix] StringStartsWith 'payments/'")
    )
    error_message = "a prefixed state location must limit both reads and lists to the prefix"
  }
}

# The condition matches by string prefix, so "payments" would also cover
# "payments-old/": a prefix is empty or ends in "/".
run "prefix_without_trailing_slash_is_refused" {
  command = plan
  variables {
    workspace = "payments-dev"
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "payments" }]
    }
  }
  expect_failures = [var.config]
}

run "assignment_row_keys_match_the_go_store" {
  command = plan
  variables {
    workspace = "ws-a"
    assignments = [
      { principal = "github:12/34", caller_type = "cloud_agent", operations = ["plan"] },
      { principal = "entra:00000000-0000-0000-0000-000000000001", caller_type = "developer", operations = ["plan"] },
    ]
  }
  # internal/cloud/azure TestEncodedKeysAreSafeForTerraform checks the same key.
  assert {
    condition     = azurerm_storage_table_entity.record["assignments|github%3A12%2F34~ws-a"].row_key == "github!253A12!252F34~ws-a"
    error_message = "row key must match internal/cloud/azure.encodeKey"
  }
  assert {
    condition     = azurerm_storage_table_entity.record["workspaces|ws-a"].row_key == "ws-a"
    error_message = "workspace row key"
  }
}

# The module refuses what deploy/azure refuses (modules/read-actions), so a
# caller that skips the root's check still can't grant a key or SAS.
run "module_refuses_key_listing_actions" {
  command = plan
  variables {
    workspace = "payments-dev"
    config = {
      state_locations    = [{ backend = "azurerm", account = "state", container = "tfstate" }]
      read_scopes        = ["00000000-0000-0000-0000-000000000000"]
      extra_read_actions = ["Microsoft.Storage/storageAccounts/listKeys/action"]
    }
  }
  expect_failures = [azurerm_user_assigned_identity.runner]
}

run "module_grants_accepted_reads" {
  command = plan
  variables {
    workspace = "payments-dev"
    config = {
      state_locations    = [{ backend = "azurerm", account = "state", container = "tfstate" }]
      read_scopes        = ["00000000-0000-0000-0000-000000000000"]
      extra_read_actions = ["Microsoft.Web/sites/read"]
    }
  }
  assert {
    condition     = jsonencode(azurerm_role_definition.plan_reader[0].permissions[0].actions) == jsonencode(["Microsoft.Web/sites/read"])
    error_message = "the plan-reader role holds exactly the accepted actions"
  }
}

# The whole set of the identity's roles (no Table Storage role among them) and
# the whole blob condition are in runner_roles.tftest.hcl; this run checks the
# parts that carry the workspace's name.
run "runner_blob_access_is_scoped_to_its_own_workspace" {
  command = plan
  variables {
    workspace = "payments-dev"
  }
  assert {
    condition     = strcontains(azurerm_role_assignment.platform_blobs.condition, "StringStartsWith 'ws/payments-dev/'") && strcontains(azurerm_role_assignment.platform_blobs.condition, "StringLike 'ws/payments-dev/runs/*/out/*'")
    error_message = "runner blob access must be limited to its own prefix, create-only under out/"
  }
  # Append Block is authorized by the create action too: the create action is
  # allowed only as the suboperation of Put Blob, Put Block List, and Copy
  # Blob, so an append blob a runner creates can't be appended to.
  assert {
    condition = strcontains(
      replace(azurerm_role_assignment.platform_blobs.condition, "/\\s+/", " "),
      "( !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/add/action'} AND NOT SubOperationMatches{'Blob.Write.WithTagHeaders'}) )"
    )
    error_message = "the runner's create action must exclude Append Block: ${azurerm_role_assignment.platform_blobs.condition}"
  }
  assert {
    condition     = azurerm_role_assignment.state["state/tfstate/"].role_definition_name == "Storage Blob Data Reader"
    error_message = "state access must be Storage Blob Data Reader"
  }
}
