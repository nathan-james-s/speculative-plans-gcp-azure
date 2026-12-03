# The preflight's hardened-profile rights, offline (same mocks as
# preflight.tftest.hcl). `tofu test` or `terraform test` in deploy/azure/preflight.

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

# The hardened profile adds the network and VM actions, and only when it is on.
run "hardened_needs_network_and_vm_rights" {
  command = plan

  variables {
    enforce  = false
    hardened = true
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.Network/*", "Microsoft.Compute/*"] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }
  expect_failures = [check.user_deployer_can_register_apps]

  assert {
    condition = toset(output.missing_actions) == toset([
      "Microsoft.Network/register/action",
      "Microsoft.Network/virtualNetworks/write",
      "Microsoft.Network/virtualNetworks/subnets/write",
      "Microsoft.Network/virtualNetworks/subnets/join/action",
      "Microsoft.Network/routeTables/write",
      "Microsoft.Network/routeTables/join/action",
      "Microsoft.Network/networkSecurityGroups/write",
      "Microsoft.Network/networkSecurityGroups/join/action",
      "Microsoft.Network/networkInterfaces/write",
      "Microsoft.Network/networkInterfaces/join/action",
      "Microsoft.Compute/register/action",
      "Microsoft.Compute/virtualMachines/write",
      "Microsoft.Compute/virtualMachines/delete",
      "Microsoft.Compute/disks/write",
      "Microsoft.Compute/disks/delete",
    ])
    error_message = "missing actions: ${jsonencode(output.missing_actions)}"
  }
}

run "no_network_rights_needed_on_minimal" {
  command = plan

  variables {
    enforce = false
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.Network/*", "Microsoft.Compute/*"] }] } }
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

# The audit data's delete locks: writing and removing them is checked on
# hardened, and only there.
run "hardened_needs_lock_rights" {
  command = plan

  variables {
    enforce  = false
    hardened = true
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.Authorization/locks/*"] }] } }
  }
  override_data {
    target = data.msgraph_resource.deployer
    values = { output = { type = "#microsoft.graph.user" } }
  }
  expect_failures = [check.user_deployer_can_register_apps]

  assert {
    condition = toset(output.missing_actions) == toset([
      "Microsoft.Authorization/locks/write",
      "Microsoft.Authorization/locks/delete",
    ])
    error_message = "missing actions: ${jsonencode(output.missing_actions)}"
  }
}

run "no_lock_rights_needed_on_minimal" {
  command = plan

  variables {
    enforce = false
  }

  override_data {
    target = data.azapi_resource_action.permissions
    values = { output = { value = [{ actions = ["*"], notActions = ["Microsoft.Authorization/locks/*"] }] } }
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
