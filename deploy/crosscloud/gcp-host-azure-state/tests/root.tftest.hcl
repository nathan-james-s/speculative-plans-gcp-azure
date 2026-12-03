# deploy/crosscloud/gcp-host-azure-state offline, with mocked providers:
# `tofu test` or `terraform test` in this directory. These tests prove what the
# root asks Azure for: one managed identity per workspace, trusting exactly its
# workspace's Google service account, with read-only state and refresh roles.
# That Entra and Blob Storage then behave as asked is proven against real
# accounts (docs/spikes/gcp-to-azure.md).

mock_provider "azurerm" {
  mock_data "azurerm_client_config" {
    defaults = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      object_id       = "00000000-0000-0000-0000-0000000000d1"
    }
  }
  mock_data "azurerm_resources" {
    defaults = {
      resources = [{
        id                  = "/subscriptions/00000000-0000-0000-0000-00000000000b/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate"
        name                = "ststate"
        type                = "Microsoft.Storage/storageAccounts"
        location            = "eastus"
        resource_group_name = "rg-state"
        tags                = {}
      }]
    }
  }
  mock_resource "azurerm_resource_group" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-00000000000b/resourceGroups/rg-specplan-xc" }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-00000000000b/resourceGroups/rg-specplan-xc/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"
      principal_id = "00000000-0000-0000-0000-0000000000a1"
      client_id    = "00000000-0000-0000-0000-0000000000a2"
    }
  }
  mock_resource "azurerm_role_definition" {
    defaults = { role_definition_resource_id = "/subscriptions/00000000-0000-0000-0000-00000000000b/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000f1" }
  }
}

mock_provider "time" {}

variables {
  subscription_id = "00000000-0000-0000-0000-00000000000b"
  location        = "eastus"
  crosscloud_inputs = {
    name           = "specplan"
    project_id     = "example-project"
    project_number = "123456789012"
    azure_state    = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b" }
    workspace_subjects = {
      team-a   = "111111111111111111111"
      team-b   = "222222222222222222222"
      gcs-only = "333333333333333333333"
    }
    workspaces = {
      team-a = {
        subject         = "111111111111111111111"
        service_account = "specplan-ws-team-a@example-project.iam.gserviceaccount.com"
        state_locations = [{ account = "ststate", container = "tfstate", prefix = "team-a/" }]
      }
      team-b = {
        subject         = "222222222222222222222"
        service_account = "specplan-ws-team-b@example-project.iam.gserviceaccount.com"
        state_locations = [{ account = "ststate", container = "team-b", prefix = "" }]
      }
    }
  }
  read_scopes = { team-a = ["00000000-0000-0000-0000-00000000000b"] }
}

run "each_identity_trusts_one_google_service_account" {
  command = plan

  assert {
    condition     = keys(azurerm_user_assigned_identity.plan) == ["team-a", "team-b"]
    error_message = "one Azure plan identity per workspace with azurerm state, none for others"
  }
  assert {
    condition = length(azurerm_federated_identity_credential.google) == 2 && alltrue([for k, sub in { team-a = "111111111111111111111", team-b = "222222222222222222222" } :
      azurerm_federated_identity_credential.google[k].issuer == "https://accounts.google.com" &&
      azurerm_federated_identity_credential.google[k].subject == sub &&
      tolist(azurerm_federated_identity_credential.google[k].audience) == tolist(["api://AzureADTokenExchange"])
    ])
    error_message = "each federated credential trusts Google, the workspace's service account's unique ID, and Entra's exchange audience only"
  }
}

run "state_is_read_only_and_scoped" {
  command = plan

  assert {
    condition     = alltrue([for a in azurerm_role_assignment.state : a.role_definition_name == "Storage Blob Data Reader"])
    error_message = "Storage Blob Data Reader only: no write, delete, or lease, so no state write and no lock (Principle I)"
  }
  assert {
    condition     = azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].scope == "/subscriptions/00000000-0000-0000-0000-00000000000b/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate/blobServices/default/containers/tfstate"
    error_message = "scoped to the state container"
  }
  assert {
    condition = (
      azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].condition_version == "2.0" &&
      strcontains(azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].condition, "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringStartsWith 'team-a/'") &&
      strcontains(azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].condition, "@Request[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:prefix] StringStartsWith 'team-a/'")
    )
    error_message = "a prefixed location carries the ABAC condition for reads and lists under the prefix"
  }
  assert {
    condition     = azurerm_role_assignment.state["team-b|ststate/team-b/"].condition == null
    error_message = "a whole-container location has no condition"
  }
}

run "refresh_reads_come_from_the_allowlist" {
  command = plan
  variables {
    extra_read_actions = { team-a = ["Microsoft.Network/virtualNetworks/read"] }
  }
  assert {
    condition     = keys(azurerm_role_assignment.reader) == ["team-a|/subscriptions/00000000-0000-0000-0000-00000000000b"] && azurerm_role_assignment.reader["team-a|/subscriptions/00000000-0000-0000-0000-00000000000b"].role_definition_name == "Reader"
    error_message = "Reader on the workspace's read scopes only"
  }
  assert {
    condition     = tolist(azurerm_role_definition.plan_reader["team-a"].permissions[0].actions) == tolist(["Microsoft.Network/virtualNetworks/read"])
    error_message = "the extra read action is in a role of its own"
  }
}

# team-b has no read_scopes, so its extra read actions would grant nothing:
# refused rather than silently dropped.
run "extra_read_actions_without_read_scopes_are_refused" {
  command = plan
  variables {
    extra_read_actions = { team-b = ["Microsoft.Network/virtualNetworks/read"] }
  }
  expect_failures = [terraform_data.checks]
}

run "key_listing_is_refused" {
  command = plan
  variables {
    extra_read_actions = { team-a = ["Microsoft.Storage/storageAccounts/listKeys/action"] }
  }
  expect_failures = [terraform_data.checks]
}

run "another_tenant_is_refused" {
  command = plan
  override_data {
    target = data.azurerm_client_config.current
    values = { tenant_id = "00000000-0000-0000-0000-0000000000ff", subscription_id = "00000000-0000-0000-0000-00000000000b", object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  expect_failures = [terraform_data.checks]
}

run "state_account_must_exist_here" {
  command = plan
  override_data {
    target = data.azurerm_resources.state_account["ststate"]
    values = { resources = [] }
  }
  expect_failures = [azurerm_role_assignment.state]
}

run "subject_must_be_a_unique_id" {
  command = plan
  variables {
    crosscloud_inputs = {
      name        = "specplan"
      azure_state = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b" }
      workspaces = {
        team-a = {
          subject         = "specplan-ws-team-a@example-project.iam.gserviceaccount.com"
          service_account = "specplan-ws-team-a@example-project.iam.gserviceaccount.com"
          state_locations = [{ account = "ststate", container = "tfstate", prefix = "team-a/" }]
        }
      }
    }
  }
  expect_failures = [var.crosscloud_inputs]
}

run "quotes_in_a_prefix_are_refused" {
  command = plan
  variables {
    crosscloud_inputs = {
      name        = "specplan"
      azure_state = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b" }
      workspaces = {
        team-a = {
          subject         = "111111111111111111111"
          service_account = "specplan-ws-team-a@example-project.iam.gserviceaccount.com"
          state_locations = [{ account = "ststate", container = "tfstate", prefix = "team-a/' OR 'x/" }]
        }
      }
    }
  }
  expect_failures = [var.crosscloud_inputs]
}

# The ABAC condition matches by string prefix, so "team-a" would also cover
# "team-a-old/": a prefix is empty or ends in "/".
run "prefix_without_trailing_slash_is_refused" {
  command = plan
  variables {
    crosscloud_inputs = {
      name        = "specplan"
      azure_state = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b" }
      workspaces = {
        team-a = {
          subject         = "111111111111111111111"
          service_account = "specplan-ws-team-a@example-project.iam.gserviceaccount.com"
          state_locations = [{ account = "ststate", container = "tfstate", prefix = "team-a" }]
        }
      }
    }
  }
  expect_failures = [var.crosscloud_inputs]
}

run "overlapping_locations_are_refused" {
  command = plan
  variables {
    crosscloud_inputs = {
      name        = "specplan"
      azure_state = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b" }
      workspaces = {
        team-a = { subject = "111111111111111111111", service_account = "a@example-project.iam.gserviceaccount.com", state_locations = [{ account = "ststate", container = "tfstate", prefix = "team" }] }
        team-b = { subject = "222222222222222222222", service_account = "b@example-project.iam.gserviceaccount.com", state_locations = [{ account = "ststate", container = "tfstate", prefix = "team-b/" }] }
      }
    }
    read_scopes = {}
  }
  expect_failures = [var.crosscloud_inputs]
}

run "output_feeds_deploy_gcp" {
  command = apply
  assert {
    condition = output.azure_state == {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
      client_ids      = { team-a = "00000000-0000-0000-0000-0000000000a2", team-b = "00000000-0000-0000-0000-0000000000a2" }
    }
    error_message = "azure_state is what deploy/gcp takes back: the tenant, subscription, and each workspace's client ID"
  }
}

# Offboarding: a workspace removed from deploy/gcp drops out of its
# crosscloud_inputs. Applying this root with the new inputs must remove the
# workspace's managed identity, its federated credential, and every role
# assignment and role it held, and leave the other workspace untouched.
run "onboard_two_workspaces_with_every_kind_of_grant" {
  command = apply
  variables {
    read_scopes        = { team-a = ["00000000-0000-0000-0000-00000000000b"], team-b = ["/subscriptions/00000000-0000-0000-0000-00000000000b/resourceGroups/rg-b"] }
    extra_read_actions = { team-a = ["Microsoft.Network/virtualNetworks/read"] }
  }
  assert {
    condition = (
      keys(azurerm_user_assigned_identity.plan) == ["team-a", "team-b"] &&
      keys(azurerm_federated_identity_credential.google) == ["team-a", "team-b"] &&
      length([for k in keys(azurerm_role_assignment.state) : k if startswith(k, "team-a|")]) == 1 &&
      length([for k in keys(azurerm_role_assignment.reader) : k if startswith(k, "team-a|")]) == 1 &&
      keys(azurerm_role_definition.plan_reader) == ["team-a"] &&
      length(azurerm_role_assignment.plan_reader) == 1
    )
    error_message = "both workspaces start with an identity, a credential, and their grants"
  }
}

run "removing_a_workspace_removes_its_identity_and_grants" {
  command = apply
  variables {
    crosscloud_inputs = {
      name        = "specplan"
      azure_state = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b" }
      workspaces = {
        team-b = {
          subject         = "222222222222222222222"
          service_account = "specplan-ws-team-b@example-project.iam.gserviceaccount.com"
          state_locations = [{ account = "ststate", container = "team-b", prefix = "" }]
        }
      }
    }
    read_scopes        = { team-b = ["/subscriptions/00000000-0000-0000-0000-00000000000b/resourceGroups/rg-b"] }
    extra_read_actions = {}
  }
  assert {
    condition     = keys(azurerm_user_assigned_identity.plan) == ["team-b"] && keys(azurerm_federated_identity_credential.google) == ["team-b"]
    error_message = "team-a's managed identity and federated credential are gone"
  }
  assert {
    condition = (
      length([for k in keys(azurerm_role_assignment.state) : k if !startswith(k, "team-b|")]) == 0 &&
      length([for k in keys(azurerm_role_assignment.reader) : k if !startswith(k, "team-b|")]) == 0 &&
      length(azurerm_role_definition.plan_reader) == 0 &&
      length(azurerm_role_assignment.plan_reader) == 0
    )
    error_message = "every role assignment and role of team-a is gone"
  }
  assert {
    condition     = keys(azurerm_role_assignment.state) == ["team-b|ststate/team-b/"] && keys(azurerm_role_assignment.reader) == ["team-b|/subscriptions/00000000-0000-0000-0000-00000000000b/resourceGroups/rg-b"]
    error_message = "team-b keeps its state and refresh grants"
  }
  assert {
    condition     = keys(output.azure_state.client_ids) == ["team-b"]
    error_message = "deploy/gcp gets back a client ID for team-b only"
  }
}

# Removing a workspace while read_scopes or extra_read_actions still name it is
# refused, so a leftover setting can't outlive the workspace unnoticed.
run "settings_for_a_removed_workspace_are_refused" {
  command = plan
  variables {
    crosscloud_inputs = {
      name        = "specplan"
      azure_state = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b" }
      workspaces = {
        team-b = {
          subject         = "222222222222222222222"
          service_account = "specplan-ws-team-b@example-project.iam.gserviceaccount.com"
          state_locations = [{ account = "ststate", container = "team-b", prefix = "" }]
        }
      }
    }
    read_scopes = { team-a = ["00000000-0000-0000-0000-00000000000b"] }
  }
  expect_failures = [terraform_data.checks]
}

# --- Tags ------------------------------------------------------------------------
#
# Every resource type here that takes tags carries them: the resource group and
# the managed identities. The types that cannot are listed in ../README.md.

run "every_taggable_resource_type_carries_the_tags" {
  command = plan
  variables {
    # app and managed-by are the root's: a caller's value for either is replaced.
    tags = { team = "platform", app = "something-else" }
  }
  assert {
    condition     = azurerm_resource_group.xc.tags == tomap({ app = "specplan", "managed-by" = "terraform", team = "platform" })
    error_message = "azurerm_resource_group: app = specplan, managed-by = terraform, and the caller's tags"
  }
  assert {
    condition = (toset(keys(azurerm_user_assigned_identity.plan)) == toset(["team-a", "team-b"]) &&
      alltrue([for ws, i in azurerm_user_assigned_identity.plan :
    i.tags == tomap({ app = "specplan", "managed-by" = "terraform", team = "platform", workspace = ws })]))
    error_message = "azurerm_user_assigned_identity: the same tags, plus its workspace"
  }
}
