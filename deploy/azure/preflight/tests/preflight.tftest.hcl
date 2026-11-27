# Preflight logic, offline, with mocked permission and Graph responses.
# `tofu test` or `terraform test` in deploy/azure/preflight.

mock_provider "azapi" {
  mock_data "azapi_client_config" {
    defaults = { object_id = "11111111-1111-1111-1111-111111111111" }
  }
  mock_data "azapi_resource_list" {
    defaults = { output = { names = [] } }
  }
}

mock_provider "msgraph" {
  mock_data "msgraph_resource" {
    defaults = {
      id     = "22222222-2222-2222-2222-222222222222"
      output = {}
    }
  }
}

variables {
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tenant_id       = "00000000-0000-0000-0000-000000000000"
  name            = "specplan"
}

# An Owner-like permission set passes; a service principal with OwnedBy passes.
run "owner_with_owned_by_passes" {
  command = plan

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.Authorization/elevateAccess/Action"] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.servicePrincipal" } }
  }
  override_data {
    target = data.msgraph_resource.graph_sp
    values = {
      id     = "33333333-3333-3333-3333-333333333333"
      output = { roles = [{ id = "role-owned-by", value = "Application.ReadWrite.OwnedBy" }, { id = "role-all", value = "Application.ReadWrite.All" }] }
    }
  }
  override_data {
    target = data.msgraph_resource.deployer_app_roles[0]
    values = { output = { ids = ["role-owned-by"] } }
  }

  assert {
    condition     = length(output.missing_actions) == 0 && output.can_register_apps
    error_message = "an Owner with Application.ReadWrite.OwnedBy must pass"
  }
}

# Contributor can't create role assignments or role definitions: preflight
# fails and names them.
run "contributor_is_refused" {
  command = plan

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.Authorization/*/Delete", "Microsoft.Authorization/*/Write", "Microsoft.Authorization/elevateAccess/Action"] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }

  expect_failures = [terraform_data.preflight, check.user_deployer_can_register_apps]
}

run "contributor_misses_exactly_the_authorization_writes" {
  command = plan

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.Authorization/*/Delete", "Microsoft.Authorization/*/Write", "Microsoft.Authorization/elevateAccess/Action"] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }
  expect_failures = [check.user_deployer_can_register_apps]

  variables {
    enforce = false
  }

  assert {
    condition = toset(output.missing_actions) == toset([
      "Microsoft.Authorization/roleAssignments/write",
      "Microsoft.Authorization/roleAssignments/delete",
      "Microsoft.Authorization/roleDefinitions/write",
      "Microsoft.Authorization/roleDefinitions/delete",
    ])
    error_message = "missing actions: ${jsonencode(output.missing_actions)}"
  }
}

# Missing Graph permission: refused.
run "sp_without_graph_permission_is_refused" {
  command = plan

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = [] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.servicePrincipal" } }
  }
  override_data {
    target = data.msgraph_resource.graph_sp
    values = { output = { roles = [{ id = "role-owned-by", value = "Application.ReadWrite.OwnedBy" }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer_app_roles[0]
    values = { output = { ids = [] } }
  }

  expect_failures = [terraform_data.preflight]
}

# Narrow custom roles: the wildcard matcher must not over-match.
run "partial_wildcards_name_what_is_missing" {
  command = plan

  variables {
    enforce = false
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [
      { actions = ["Microsoft.Storage/*", "Microsoft.App/*", "*/read"], notActions = [] },
    ] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }

  expect_failures = [check.user_deployer_can_register_apps]

  assert {
    # Storage and App writes are granted by the wildcards; "*/read" grants no
    # write; nothing else is granted.
    condition = (
      !contains(output.missing_actions, "Microsoft.Storage/storageAccounts/write") &&
      !contains(output.missing_actions, "Microsoft.App/jobs/write") &&
      contains(output.missing_actions, "Microsoft.KeyVault/vaults/write") &&
      contains(output.missing_actions, "Microsoft.Authorization/roleAssignments/write") &&
      contains(output.missing_actions, "Microsoft.Resources/subscriptions/resourceGroups/write")
    )
    error_message = "missing actions: ${jsonencode(output.missing_actions)}"
  }
}

# The image mirror adds the container registry actions, and only when it is on.
run "image_mirror_needs_registry_rights" {
  command = plan

  variables {
    enforce      = false
    image_mirror = true
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.ContainerRegistry/*"] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }
  expect_failures = [check.user_deployer_can_register_apps]

  assert {
    condition = toset(output.missing_actions) == toset([
      "Microsoft.ContainerRegistry/register/action",
      "Microsoft.ContainerRegistry/registries/write",
      "Microsoft.ContainerRegistry/registries/delete",
      "Microsoft.ContainerRegistry/registries/cacheRules/write",
      "Microsoft.ContainerRegistry/registries/cacheRules/delete",
    ])
    error_message = "missing actions: ${jsonencode(output.missing_actions)}"
  }
}

run "no_registry_rights_needed_without_the_mirror" {
  command = plan

  variables {
    enforce = false
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.ContainerRegistry/*"] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }
  expect_failures = [check.user_deployer_can_register_apps]

  assert {
    condition     = length(output.missing_actions) == 0
    error_message = "missing actions: ${jsonencode(output.missing_actions)}"
  }
}

# The platform's container, table, and queues are created through Azure
# Resource Manager, and the apps and jobs join the environment: a role that
# grants storage accounts and Container Apps but not these is refused, naming
# exactly them.
run "storage_children_and_environment_join_are_checked" {
  command = plan

  variables {
    enforce = false
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = [
      "Microsoft.Storage/storageAccounts/blobServices/*",
      "Microsoft.Storage/storageAccounts/tableServices/*",
      "Microsoft.Storage/storageAccounts/queueServices/*",
      "Microsoft.App/managedEnvironments/join/action",
    ] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }
  expect_failures = [check.user_deployer_can_register_apps]

  assert {
    condition = toset(output.missing_actions) == toset([
      "Microsoft.App/managedEnvironments/join/action",
      "Microsoft.Storage/storageAccounts/blobServices/containers/write",
      "Microsoft.Storage/storageAccounts/tableServices/tables/write",
      "Microsoft.Storage/storageAccounts/queueServices/queues/write",
    ])
    error_message = "missing actions: ${jsonencode(output.missing_actions)}"
  }
}
