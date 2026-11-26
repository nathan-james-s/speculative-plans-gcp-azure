# Shared state containers (T075) and assignment validation, offline with mocked
# providers: `tofu test` or `terraform test` in modules/azure-workspace.
#
# Two workspaces may share one container under different prefixes. Each plan
# identity's Storage Blob Data Reader assignment carries an ABAC condition that
# limits reads to blob paths under its own prefix and List Blobs to request
# prefixes under it (a path-only condition breaks `tofu init`, which lists blobs:
# docs/spikes/azure-readonly-plan.md). Overlapping locations are refused at plan
# time. Whether Azure enforces the condition is proven only against a real
# deployment (conformance suite); these tests prove what the module asks for.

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

# --- Prefix-scoped state access ----------------------------------------------

run "own_prefix_only_in_a_shared_container" {
  command = plan

  assert {
    condition     = keys(azurerm_role_assignment.state) == ["state/tfstate/team-a/"]
    error_message = "one state role assignment, for the workspace's own location"
  }
  assert {
    condition     = azurerm_role_assignment.state["state/tfstate/team-a/"].scope == "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/state/blobServices/default/containers/tfstate"
    error_message = "scoped to the shared container"
  }
  assert {
    condition     = azurerm_role_assignment.state["state/tfstate/team-a/"].role_definition_name == "Storage Blob Data Reader"
    error_message = "read only: Storage Blob Data Reader has no lease, write, or delete"
  }
  assert {
    condition     = azurerm_role_assignment.state["state/tfstate/team-a/"].condition_version == "2.0"
    error_message = "a prefixed location must carry an ABAC condition"
  }
  # The whole condition, whitespace-normalised: every read other than a list
  # needs a blob path under the prefix, and a list needs a request prefix under it.
  assert {
    condition = trimspace(replace(azurerm_role_assignment.state["state/tfstate/team-a/"].condition, "/\\s+/", " ")) == join(" ", [
      "( ( !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'} AND NOT SubOperationMatches{'Blob.List'}) )",
      "OR ( @Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringStartsWith 'team-a/' ) )",
      "AND",
      "( ( !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'} AND SubOperationMatches{'Blob.List'}) )",
      "OR ( @Request[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:prefix] StringStartsWith 'team-a/' ) )",
    ])
    error_message = "the condition must limit reads to blob paths, and lists to request prefixes, under team-a/ only"
  }
  assert {
    condition     = !strcontains(azurerm_role_assignment.state["state/tfstate/team-a/"].condition, "team-b")
    error_message = "the other workspace's prefix must not appear in this identity's condition"
  }
}

# The other workspace of the same container, from its own side.
run "the_neighbour_gets_its_own_prefix" {
  command = plan
  variables {
    workspace = "team-b"
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-b/" }]
    }
    other_state_locations = [
      { workspace = "team-a", account = "state", container = "tfstate", prefix = "team-a/" },
    ]
  }
  assert {
    condition = (
      strcontains(azurerm_role_assignment.state["state/tfstate/team-b/"].condition, "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringStartsWith 'team-b/'") &&
      strcontains(azurerm_role_assignment.state["state/tfstate/team-b/"].condition, "@Request[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:prefix] StringStartsWith 'team-b/'") &&
      !strcontains(azurerm_role_assignment.state["state/tfstate/team-b/"].condition, "team-a")
    )
    error_message = "team-b reads and lists under team-b/ only"
  }
}

run "whole_container_location_has_no_condition" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "team-a-only" }]
    }
  }
  assert {
    condition     = azurerm_role_assignment.state["state/team-a-only/"].condition == null
    error_message = "a container owned by one workspace needs no condition"
  }
}

# --- Overlaps are refused at plan time ---------------------------------------

run "prefix_inside_another_workspaces_prefix_is_refused" {
  command = plan
  variables {
    other_state_locations = [
      { workspace = "team-b", account = "state", container = "tfstate", prefix = "team-a/sub/" },
    ]
  }
  expect_failures = [azurerm_user_assigned_identity.runner]
}

run "prefix_that_contains_another_workspaces_prefix_is_refused" {
  command = plan
  variables {
    other_state_locations = [
      { workspace = "team-b", account = "state", container = "tfstate", prefix = "team" },
    ]
  }
  expect_failures = [azurerm_user_assigned_identity.runner]
}

run "another_workspace_owning_the_whole_container_is_refused" {
  command = plan
  variables {
    other_state_locations = [
      { workspace = "team-b", account = "state", container = "tfstate", prefix = "" },
    ]
  }
  expect_failures = [azurerm_user_assigned_identity.runner]
}

run "this_workspace_taking_the_whole_shared_container_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate" }]
    }
  }
  expect_failures = [azurerm_user_assigned_identity.runner]
}

run "same_prefix_in_another_container_is_allowed" {
  command = plan
  variables {
    other_state_locations = [
      { workspace = "team-b", account = "state", container = "other", prefix = "team-a/" },
      { workspace = "team-c", account = "state2", container = "tfstate", prefix = "team-a/" },
    ]
  }
}

run "own_locations_may_not_overlap" {
  command = plan
  variables {
    config = {
      state_locations = [
        { backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" },
        { backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/app/" },
      ]
    }
  }
  expect_failures = [var.config]
}

run "a_quote_in_a_prefix_cannot_rewrite_the_condition" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "x' OR '' StringStartsWith 'y/" }]
    }
  }
  expect_failures = [var.config]
}

# --- Assignments ---------------------------------------------------------------

run "agent_identity_is_a_cloud_agent" {
  command = plan
  variables {
    assignments = [
      { principal = "entra:agent:00000000-0000-0000-0000-0000000000aa", caller_type = "cloud_agent", operations = ["plan", "drift"] },
      { principal = "entra:00000000-0000-0000-0000-0000000000bb", caller_type = "service", operations = ["drift"], quota = { runs_per_hour = 4, max_concurrent = 1 } },
    ]
  }
  # internal/authz.PrincipalKey writes ':' as %3A; the table store writes '%' as !25.
  assert {
    condition     = azurerm_storage_table_entity.record["assignments|entra%3Aagent%3A00000000-0000-0000-0000-0000000000aa~team-a"].row_key == "entra!253Aagent!253A00000000-0000-0000-0000-0000000000aa~team-a"
    error_message = "agent principal row key"
  }
}

run "agent_identity_as_developer_is_refused" {
  command = plan
  variables {
    assignments = [{ principal = "entra:agent:00000000-0000-0000-0000-0000000000aa", caller_type = "developer", operations = ["plan"] }]
  }
  expect_failures = [var.assignments]
}

run "github_as_service_is_refused" {
  command = plan
  variables {
    assignments = [{ principal = "github:1/2", caller_type = "service", operations = ["plan"], quota = { runs_per_hour = 1, max_concurrent = 1 } }]
  }
  expect_failures = [var.assignments]
}

run "generate_for_a_cloud_agent_is_refused" {
  command = plan
  variables {
    assignments = [{ principal = "github:1/2", caller_type = "cloud_agent", operations = ["plan", "generate"] }]
  }
  expect_failures = [var.assignments]
}

run "service_without_quota_is_refused" {
  command = plan
  variables {
    assignments = [{ principal = "entra:00000000-0000-0000-0000-0000000000bb", caller_type = "service", operations = ["drift"] }]
  }
  expect_failures = [var.assignments]
}

run "duplicate_principal_is_refused" {
  command = plan
  variables {
    assignments = [
      { principal = "entra:00000000-0000-0000-0000-0000000000bb", caller_type = "developer", operations = ["plan"] },
      { principal = "entra:00000000-0000-0000-0000-0000000000bb", caller_type = "service", operations = ["drift"], quota = { runs_per_hour = 1, max_concurrent = 1 } },
    ]
  }
  expect_failures = [var.assignments]
}

# The Plan API builds principals from lowercase object IDs and canonical
# decimal GitHub IDs, so any other spelling could never match a token.
run "principals_the_api_never_produces_are_refused" {
  command = plan
  variables {
    assignments = [
      { principal = "entra:00000000-0000-0000-0000-0000000000BB", caller_type = "developer", operations = ["plan"] },
      { principal = "github:01/2", caller_type = "cloud_agent", operations = ["plan"] },
      { principal = "google:dev@example.com", caller_type = "developer", operations = ["plan"] },
    ]
  }
  expect_failures = [var.assignments]
}

# The platform's own storage account holds every run's inputs and output: a
# reader role on its platform container would let this workspace read other
# runs. Refused by its real name, in any case.
run "the_platform_storage_account_is_never_state" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "plat", container = "platform", prefix = "ws/" }]
    }
    other_state_locations = []
  }
  expect_failures = [azurerm_user_assigned_identity.runner]
}

# --- State in another subscription ---------------------------------------------

# The module has no rights in another subscription: it neither looks the
# account up nor grants anything there, and reports the grant that
# deploy/crosssub/azure-state must make. The workspace record and the runner
# get the location as any other.
run "state_in_another_subscription_is_not_granted_here" {
  command = plan
  variables {
    config = {
      state_locations = [
        { backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" },
        { backend = "azurerm", account = "elsewhere", container = "tfstate", prefix = "team-a/", subscription_id = "00000000-0000-0000-0000-0000000000c5" },
      ]
    }
  }
  assert {
    condition     = keys(azurerm_role_assignment.state) == ["state/tfstate/team-a/"]
    error_message = "only the location in this subscription is granted here"
  }
  assert {
    condition     = keys(data.azurerm_resources.state_account) == ["state"]
    error_message = "the account in another subscription is not looked up here"
  }
  assert {
    condition = (
      length(output.external_state) == 1 &&
      output.external_state[0].subscription_id == "00000000-0000-0000-0000-0000000000c5" &&
      output.external_state[0].account == "elsewhere" &&
      output.external_state[0].role == azurerm_role_assignment.state["state/tfstate/team-a/"].role_definition_name &&
      output.external_state[0].condition == azurerm_role_assignment.state["state/tfstate/team-a/"].condition
    )
    error_message = "the grant reported for another subscription has the role and condition this module uses"
  }
  assert {
    condition     = length([for l in local.state_locations : l if l.account == "elsewhere" && l.cloud == "azure" && l.backend == "azurerm"]) == 1
    error_message = "the record and the runner get the location"
  }
}

run "a_subscription_id_on_gcs_state_is_refused" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "gcs", bucket = "example-state", prefix = "team-a/", subscription_id = "00000000-0000-0000-0000-0000000000c5" }]
    }
  }
  expect_failures = [var.config]
}

run "an_account_with_a_similar_name_is_state" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "plats", container = "platform", prefix = "" }]
    }
    other_state_locations = []
  }
  assert {
    condition     = keys(azurerm_role_assignment.state) == ["plats/platform/"]
    error_message = "only the platform's own account is refused, not one whose name merely starts the same"
  }
}
