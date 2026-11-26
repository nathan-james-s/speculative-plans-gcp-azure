# deploy/azure's Agent ID switch (enable_agent_id, agent_sponsors), offline with
# mocked providers: `tofu test` or `terraform test` in deploy/azure. The mocks
# are root.tftest.hcl's, plus the Graph objects and permissions the switch
# needs. That Microsoft Graph creates the objects and Entra issues their tokens
# is not proven here (docs/spikes/agent-id.md).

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
  # Service principals the root looks up (entra:agent: service callers);
  # modules/azure-agent-id takes the Plan API's from modules/azure-platform.
  mock_data "azuread_service_principal" {
    defaults = {
      object_id    = "00000000-0000-0000-0000-0000000000a9"
      app_role_ids = { caller = "00000000-0000-0000-0000-0000000000e1" }
    }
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
  # The agent identity blueprint, its principal, and the agent identities.
  mock_resource "msgraph_resource" {
    defaults = {
      id     = "00000000-0000-0000-0000-0000000000b1"
      output = { client_id = "00000000-0000-0000-0000-0000000000bc" }
    }
  }
  # The preflight sees a service principal deployer that holds OwnedBy and
  # every Agent ID permission enable_agent_id needs.
  mock_data "msgraph_resource" {
    defaults = {
      id = "00000000-0000-0000-0000-0000000000b1"
      output = {
        type = "#microsoft.graph.servicePrincipal"
        roles = [for v in [
          "Application.ReadWrite.OwnedBy",
          "AgentIdentityBlueprint.ReadWrite.All",
          "AgentIdentityBlueprintPrincipal.ReadWrite.All",
          "AgentIdentity.ReadWrite.All",
          "AgentIdentity.DeleteRestore.All",
        ] : { id = "r-${v}", value = v }]
        ids = [
          "r-Application.ReadWrite.OwnedBy",
          "r-AgentIdentityBlueprint.ReadWrite.All",
          "r-AgentIdentityBlueprintPrincipal.ReadWrite.All",
          "r-AgentIdentity.ReadWrite.All",
          "r-AgentIdentity.DeleteRestore.All",
        ]
      }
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
  admins          = ["entra:00000000-0000-0000-0000-000000000001"]
  workspaces = {
    team-a = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
      developers      = ["entra:00000000-0000-0000-0000-000000000002"]
    }
    team-b = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-b/" }]
    }
  }
}

# Principle VI: the default deploy needs no Agent ID rights and creates nothing.
run "agent_id_is_off_by_default" {
  command = plan
  assert {
    condition     = length(module.agent_id) == 0 && output.agent_identities == null
    error_message = "enable_agent_id must default to false and create nothing"
  }
}

# A setting the deployment would ignore is refused.
run "sponsors_without_the_switch_are_refused" {
  command = plan
  variables {
    agent_sponsors = { team-a = "entra:00000000-0000-0000-0000-000000000011" }
  }
  expect_failures = [terraform_data.unsupported]
}

# US9 scenario 3: every agent identity has a named human sponsor.
run "a_workspace_without_a_sponsor_is_refused" {
  command = plan
  variables {
    enable_agent_id = true
    agent_sponsors  = { team-a = "entra:00000000-0000-0000-0000-000000000011" }
  }
  expect_failures = [terraform_data.unsupported]
}

run "a_sponsor_for_an_unknown_workspace_is_refused" {
  command = plan
  variables {
    enable_agent_id = true
    agent_sponsors = {
      team-a = "entra:00000000-0000-0000-0000-000000000011"
      team-b = "entra:00000000-0000-0000-0000-000000000012"
      team-z = "entra:00000000-0000-0000-0000-000000000013"
    }
  }
  expect_failures = [terraform_data.unsupported]
}

run "a_sponsor_must_be_a_user_or_group_object_id" {
  command = plan
  variables {
    enable_agent_id = true
    agent_sponsors = {
      team-a = "entra:00000000-0000-0000-0000-000000000011"
      team-b = "entra:agent:00000000-0000-0000-0000-000000000012"
    }
  }
  expect_failures = [var.agent_sponsors]
}

run "the_switch_needs_a_workspace" {
  command = plan
  variables {
    enable_agent_id = true
    workspaces      = {}
  }
  expect_failures = [terraform_data.unsupported]
}

# US9 scenario 3 and FR-025: one agent identity per workspace, each assigned as a
# cloud agent of its own workspace only, in the form the Plan API gives its
# tokens (internal/auth/entra.go: entra:agent:<azp>).
run "on_creates_one_identity_per_workspace" {
  command = apply
  variables {
    enable_agent_id = true
    agent_sponsors = {
      team-a = "entra:00000000-0000-0000-0000-000000000011"
      team-b = "entra:00000000-0000-0000-0000-000000000012"
    }
  }

  assert {
    condition     = toset(keys(output.agent_identities)) == toset(["team-a", "team-b"])
    error_message = "one agent identity per workspace: ${jsonencode(output.agent_identities)}"
  }
  assert {
    condition = alltrue([for ws, s in { team-a = "11", team-b = "12" } :
      output.agent_identities[ws].sponsor == "entra:00000000-0000-0000-0000-0000000000${s}"
    ])
    error_message = "each identity has its workspace's sponsor"
  }
  assert {
    condition = jsonencode(module.agent_id[0].assignments["team-a"]) == jsonencode({
      caller_type = "cloud_agent"
      operations  = ["plan", "drift"]
      principal   = "entra:agent:00000000-0000-0000-0000-0000000000bc"
      quota       = null
      workspace   = "team-a"
    })
    error_message = "assignment: ${jsonencode(module.agent_id[0].assignments["team-a"])}"
  }
  assert {
    condition = alltrue([for ws, a in module.agent_id[0].assignments :
      a.workspace == ws && a.caller_type == "cloud_agent" && !contains(a.operations, "generate") &&
      can(regex("^entra:agent:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$", a.principal))
    ])
    error_message = "every agent identity is a cloud agent of its own workspace, without generate"
  }
  # The identities are not added to the workspace modules' assignments, which
  # stay as declared.
  assert {
    condition     = length([for p in keys(module.workspace["team-a"].assignments) : p if startswith(p, "entra:agent:")]) == 0
    error_message = "agent identity assignments are written by modules/azure-agent-id only"
  }
}
