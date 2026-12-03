# deploy/crosssub/azure-state offline, with mocked providers: `tofu test` or
# `terraform test` in this directory. These tests prove what the root asks
# Azure for: in the state subscription, each workspace's plan identity gets
# Storage Blob Data Reader on its own containers, with the same ABAC condition
# deploy/azure uses for state in its own subscription, and nothing else. That
# Azure then enforces it across subscriptions is not tested on a real
# deployment: the test tenant has one subscription.

mock_provider "azurerm" {
  mock_data "azurerm_client_config" {
    defaults = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-0000000000c5"
      object_id       = "00000000-0000-0000-0000-0000000000d1"
    }
  }
  mock_data "azurerm_resources" {
    defaults = {
      resources = [{
        id                  = "/subscriptions/00000000-0000-0000-0000-0000000000c5/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate"
        name                = "ststate"
        type                = "Microsoft.Storage/storageAccounts"
        location            = "eastus"
        resource_group_name = "rg-state"
        tags                = {}
      }]
    }
  }
}

mock_provider "time" {}

variables {
  subscription_id          = "00000000-0000-0000-0000-0000000000c5"
  tenant_id                = "00000000-0000-0000-0000-00000000000a"
  platform_subscription_id = "00000000-0000-0000-0000-0000000000b0"
  # deploy/azure's workspace_identities output, as it is: extra attributes are
  # ignored.
  workspace_identities = {
    team-a = {
      principal_id   = "00000000-0000-0000-0000-0000000000a1"
      client_id      = "00000000-0000-0000-0000-0000000000a2"
      queue          = "run-team-a"
      job            = "job-specplan-team-a"
      state_access   = []
      external_state = []
    }
    team-b = {
      principal_id   = "00000000-0000-0000-0000-0000000000b1"
      client_id      = "00000000-0000-0000-0000-0000000000b2"
      queue          = "run-team-b"
      job            = "job-specplan-team-b"
      state_access   = []
      external_state = []
    }
    team-c = {
      principal_id   = "00000000-0000-0000-0000-0000000000c1"
      client_id      = "00000000-0000-0000-0000-0000000000c2"
      queue          = "run-team-c"
      job            = "job-specplan-team-c"
      state_access   = []
      external_state = []
    }
  }
  state_locations = {
    team-a = [{ account = "ststate", container = "tfstate", prefix = "team-a/" }]
    team-b = [{ account = "ststate", container = "team-b" }]
  }
}

run "each_workspace_reads_only_its_own_state" {
  command = plan

  assert {
    condition     = toset(keys(azurerm_role_assignment.state)) == toset(["team-a|ststate/tfstate/team-a/", "team-b|ststate/team-b/"])
    error_message = "one grant per state location, none for a workspace without state here (team-c)"
  }
  assert {
    condition = (
      azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].principal_id == "00000000-0000-0000-0000-0000000000a1" &&
      azurerm_role_assignment.state["team-b|ststate/team-b/"].principal_id == "00000000-0000-0000-0000-0000000000b1" &&
      alltrue([for a in azurerm_role_assignment.state : a.principal_type == "ServicePrincipal"])
    )
    error_message = "each location is granted to its own workspace's plan identity only"
  }
  assert {
    condition = (
      azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].scope == "/subscriptions/00000000-0000-0000-0000-0000000000c5/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate/blobServices/default/containers/tfstate" &&
      azurerm_role_assignment.state["team-b|ststate/team-b/"].scope == "/subscriptions/00000000-0000-0000-0000-0000000000c5/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate/blobServices/default/containers/team-b"
    )
    error_message = "each grant is on its state container, in this subscription: nothing at subscription, management-group, or tenant scope"
  }
}

# Principle I: Storage Blob Data Reader has blobs/read only, so no write, no
# delete, and no lease (a lock needs blobs/write).
run "state_is_read_only" {
  command = plan
  assert {
    condition = (
      length(azurerm_role_assignment.state) == 2 &&
      alltrue([for a in azurerm_role_assignment.state : a.role_definition_name == "Storage Blob Data Reader"])
    )
    error_message = "every state grant is Storage Blob Data Reader: no write, delete, or lease"
  }
}

# A test sees only the resources it names, so the root's source is read for
# what it declares: a second role assignment (a write role on state, say) would
# otherwise pass unseen. Adding a resource here means reviewing it, then adding
# it to this list.
run "the_root_declares_exactly_these_resources" {
  command = plan
  assert {
    condition = jsonencode(sort(flatten([for f in fileset(path.module, "*.tf") : [
      for m in regexall("(?m)^[ \\t]*resource[ \\t]+\"?([A-Za-z0-9_-]+)\"?[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : "${m[0]}.${m[1]}"
      ]]))) == jsonencode([
      "azurerm_role_assignment.state",
      "terraform_data.checks",
      "time_sleep.rbac",
    ])
    error_message = "the root's resources are not the reviewed list (the state grants, the checks, and the wait for them to apply). Found: ${jsonencode(sort(flatten([for f in fileset(path.module, "*.tf") : [for m in regexall("(?m)^[ \\t]*resource[ \\t]+\"?([A-Za-z0-9_-]+)\"?[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : "${m[0]}.${m[1]}"]])))}"
  }
  assert {
    condition = (
      length(fileset(path.module, "*.tf.json")) == 0 && length(fileset(path.module, "*.tofu")) == 0 && length(fileset(path.module, "*.tofu.json")) == 0 &&
      jsonencode(flatten([for f in fileset(path.module, "*.tf") : [
        for m in regexall("(?m)^[ \\t]*module[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : m[0]
      ]])) == jsonencode(["state_read"])
    )
    error_message = "the root calls only modules/azure-state-read (which declares nothing) and has no configuration outside its *.tf files"
  }
}

# The same condition deploy/azure (modules/azure-workspace) writes for a prefix,
# word for word (both take it from modules/azure-state-read; this pins it).
run "a_prefix_gets_the_platform_roots_condition" {
  command = plan
  assert {
    condition = (
      azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].condition_version == "2.0" &&
      azurerm_role_assignment.state["team-a|ststate/tfstate/team-a/"].condition == <<-EOT
        (
         (
          !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'} AND NOT SubOperationMatches{'Blob.List'})
         )
         OR
         (
          @Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringStartsWith 'team-a/'
         )
        )
        AND
        (
         (
          !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'} AND SubOperationMatches{'Blob.List'})
         )
         OR
         (
          @Request[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:prefix] StringStartsWith 'team-a/'
         )
        )
      EOT
    )
    error_message = "a prefixed location carries the platform root's ABAC condition: reads and lists under the prefix only"
  }
  assert {
    condition     = azurerm_role_assignment.state["team-b|ststate/team-b/"].condition == null
    error_message = "a whole-container location has no condition"
  }
  assert {
    condition     = toset(keys(output.state_access)) == toset(["team-a", "team-b"]) && length(output.state_access["team-a"]) == 1
    error_message = "the review output lists each workspace's grants"
  }
}

# --- Refusals -----------------------------------------------------------------

run "the_platform_subscription_is_refused" {
  command = plan
  variables {
    platform_subscription_id = "00000000-0000-0000-0000-0000000000c5"
  }
  expect_failures = [terraform_data.checks]
}

run "another_tenant_is_refused" {
  command = plan
  variables {
    tenant_id = "00000000-0000-0000-0000-00000000000f"
  }
  expect_failures = [terraform_data.checks]
}

run "another_subscription_than_the_providers_is_refused" {
  command = plan
  variables {
    subscription_id = "00000000-0000-0000-0000-0000000000c6"
  }
  expect_failures = [terraform_data.checks]
}

run "a_workspace_without_an_identity_is_refused" {
  command = plan
  variables {
    state_locations = {
      team-z = [{ account = "ststate", container = "team-z" }]
    }
  }
  expect_failures = [terraform_data.checks]
}

run "nothing_to_grant_is_refused" {
  command = plan
  variables {
    state_locations = {}
  }
  expect_failures = [terraform_data.checks]
}

run "overlapping_workspaces_are_refused" {
  command = plan
  variables {
    state_locations = {
      team-a = [{ account = "ststate", container = "tfstate", prefix = "team/" }]
      team-b = [{ account = "ststate", container = "tfstate", prefix = "team/b/" }]
    }
  }
  expect_failures = [var.state_locations]
}

run "a_shared_whole_container_is_refused" {
  command = plan
  variables {
    state_locations = {
      team-a = [{ account = "ststate", container = "tfstate" }]
      team-b = [{ account = "ststate", container = "tfstate", prefix = "team-b/" }]
    }
  }
  expect_failures = [var.state_locations]
}

run "a_prefix_must_end_in_a_slash" {
  command = plan
  variables {
    state_locations = { team-a = [{ account = "ststate", container = "tfstate", prefix = "team-a" }] }
  }
  expect_failures = [var.state_locations]
}

run "a_quote_in_a_prefix_is_refused" {
  command = plan
  variables {
    state_locations = { team-a = [{ account = "ststate", container = "tfstate", prefix = "team-a'/" }] }
  }
  expect_failures = [var.state_locations]
}

run "a_malformed_principal_is_refused" {
  command = plan
  variables {
    workspace_identities = { team-a = { principal_id = "not-a-guid" } }
    state_locations      = { team-a = [{ account = "ststate", container = "tfstate", prefix = "team-a/" }] }
  }
  expect_failures = [var.workspace_identities]
}

run "an_account_outside_this_subscription_is_refused" {
  command = plan
  override_data {
    target = data.azurerm_resources.state_account["ststate"]
    values = { resources = [] }
  }
  expect_failures = [azurerm_role_assignment.state]
}
