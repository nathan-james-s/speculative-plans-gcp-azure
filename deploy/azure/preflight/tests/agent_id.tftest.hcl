# The preflight's Agent ID check (enable_agent_id), offline, with mocked
# permission and Graph responses. `tofu test` or `terraform test` in
# deploy/azure/preflight.

mock_provider "azapi" {
  mock_data "azapi_client_config" {
    defaults = { object_id = "11111111-1111-1111-1111-111111111111" }
  }
  mock_data "azapi_resource_list" {
    defaults = { output = { names = [] } }
  }
  mock_data "azapi_resource_action" {
    defaults = { output = { value = [{ actions = ["*"], notActions = [] }] } }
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

# Graph's application permissions as role value → ID (an ID is the value with
# a "r-" prefix here).
override_data {
  target = data.msgraph_resource.graph_sp
  values = {
    id = "33333333-3333-3333-3333-333333333333"
    output = { roles = [for v in [
      "Application.ReadWrite.OwnedBy",
      "Application.Read.All",
      "AgentIdentityBlueprint.Create",
      "AgentIdentityBlueprint.Read.All",
      "AgentIdentityBlueprint.DeleteRestore.All",
      "AgentIdentityBlueprint.ReadWrite.All",
      "AgentIdentityBlueprintPrincipal.Create",
      "AgentIdentityBlueprintPrincipal.Read.All",
      "AgentIdentityBlueprintPrincipal.DeleteRestore.All",
      "AgentIdentityBlueprintPrincipal.ReadWrite.All",
      "AgentIdentity.Create.All",
      "AgentIdentity.Read.All",
      "AgentIdentity.DeleteRestore.All",
      "AgentIdentity.ReadWrite.All",
    ] : { id = "r-${v}", value = v }] }
  }
}

# What the deployer used for the platform's own spikes holds: OwnedBy only.
# With the switch off that is enough.
run "owned_by_is_enough_without_agent_id" {
  command = plan
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.servicePrincipal" } }
  }
  override_data {
    target = data.msgraph_resource.deployer_app_roles[0]
    values = { output = { ids = ["r-Application.ReadWrite.OwnedBy"] } }
  }
  assert {
    condition     = length(output.missing_agent_id_permissions) == 0
    error_message = "the Agent ID check must not run with the switch off"
  }
}

# With the switch on, the same deployer is refused at plan time and every
# missing permission is named.
run "owned_by_alone_is_refused_with_agent_id" {
  command = plan
  variables {
    agent_id = true
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.servicePrincipal" } }
  }
  override_data {
    target = data.msgraph_resource.deployer_app_roles[0]
    values = { output = { ids = ["r-Application.ReadWrite.OwnedBy"] } }
  }
  expect_failures = [terraform_data.preflight]
}

run "owned_by_alone_misses_every_agent_id_permission" {
  command = plan
  variables {
    agent_id = true
    enforce  = false
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.servicePrincipal" } }
  }
  override_data {
    target = data.msgraph_resource.deployer_app_roles[0]
    values = { output = { ids = ["r-Application.ReadWrite.OwnedBy"] } }
  }
  assert {
    condition = toset(output.missing_agent_id_permissions) == toset([
      "AgentIdentityBlueprint.Create",
      "AgentIdentityBlueprint.Read.All",
      "AgentIdentityBlueprint.DeleteRestore.All",
      "AgentIdentityBlueprintPrincipal.Create",
      "AgentIdentityBlueprintPrincipal.Read.All",
      "AgentIdentityBlueprintPrincipal.DeleteRestore.All",
      "AgentIdentity.Create.All",
      "AgentIdentity.Read.All",
      "AgentIdentity.DeleteRestore.All",
    ])
    error_message = "missing: ${jsonencode(output.missing_agent_id_permissions)}"
  }
}

run "least_privileged_permissions_pass" {
  command = plan
  variables {
    agent_id = true
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.servicePrincipal" } }
  }
  override_data {
    target = data.msgraph_resource.deployer_app_roles[0]
    values = { output = { ids = [for v in [
      "Application.ReadWrite.OwnedBy",
      "AgentIdentityBlueprint.Create",
      "AgentIdentityBlueprint.Read.All",
      "AgentIdentityBlueprint.DeleteRestore.All",
      "AgentIdentityBlueprintPrincipal.Create",
      "AgentIdentityBlueprintPrincipal.Read.All",
      "AgentIdentityBlueprintPrincipal.DeleteRestore.All",
      "AgentIdentity.Create.All",
      "AgentIdentity.Read.All",
      "AgentIdentity.DeleteRestore.All",
    ] : "r-${v}"] } }
  }
  assert {
    condition     = length(output.missing_agent_id_permissions) == 0
    error_message = "missing: ${jsonencode(output.missing_agent_id_permissions)}"
  }
}

# The ReadWrite.All permissions cover everything except deleting agent
# identities, which only AgentIdentity.DeleteRestore.All allows.
run "read_write_all_still_needs_agent_identity_delete" {
  command = plan
  variables {
    agent_id = true
    enforce  = false
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.servicePrincipal" } }
  }
  override_data {
    target = data.msgraph_resource.deployer_app_roles[0]
    values = { output = { ids = [for v in [
      "Application.ReadWrite.OwnedBy",
      "AgentIdentityBlueprint.ReadWrite.All",
      "AgentIdentityBlueprintPrincipal.ReadWrite.All",
      "AgentIdentity.ReadWrite.All",
    ] : "r-${v}"] } }
  }
  assert {
    condition     = jsonencode(output.missing_agent_id_permissions) == jsonencode(["AgentIdentity.DeleteRestore.All"])
    error_message = "missing: ${jsonencode(output.missing_agent_id_permissions)}"
  }
}

# A user deployer can't be checked: a warning, not a refusal.
run "user_deployer_is_warned" {
  command = plan
  variables {
    agent_id = true
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }
  expect_failures = [check.user_deployer_can_register_apps, check.user_deployer_agent_id]
  assert {
    condition     = length(output.missing_agent_id_permissions) == 0
    error_message = "a user deployer is warned, not refused"
  }
}
