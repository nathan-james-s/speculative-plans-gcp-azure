# Every role a workspace's plan identity holds, offline with mocked providers:
# `tofu test` or `terraform test` in modules/azure-workspace.
#
# The runner executes untrusted configuration as this identity, so what it may
# do is this list and nothing more (Principles I and IV). The other test files
# check each grant where it is made; this one checks the whole set, so a role
# that is added, widened, or moved to another scope fails here:
#
#   - the first run turns on every optional grant and compares every role
#     assignment (role, scope, principal) with an exact list;
#   - the second reads the module's source and compares the resources it
#     declares with an exact list, because a test can only look at resources it
#     names: a new role assignment (a Table Storage role, say) would otherwise
#     pass unseen. Adding a resource to this module means adding it there, and
#     a role assignment to the first run's list too: that is the review this
#     file is for;
#   - the third compares the platform blob grant's condition whole, so a
#     changed operator or a dropped negation fails.
#
# That Azure enforces the roles and conditions is for the conformance suite,
# against a real deployment.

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

run "the_plan_identity_holds_exactly_these_roles" {
  # Apply against the mocks, so that IDs and the identity's principal ID are known.
  command = apply
  variables {
    config = {
      state_locations = [
        { backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" },
        { backend = "azurerm", account = "state", container = "team-a-only" },
        # In another subscription: nothing is granted for it here.
        { backend = "azurerm", account = "elsewhere", container = "tfstate", subscription_id = "22222222-2222-2222-2222-222222222222" },
      ]
      read_scopes = [
        "00000000-0000-0000-0000-000000000000",
        "11111111-1111-1111-1111-111111111111",
        "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-payments",
      ]
      extra_read_actions      = ["Microsoft.Web/sites/read"]
      third_party_credentials = { DATADOG_API_KEY = "team-a-datadog" }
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
      secret_ids                     = { team-a-datadog = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv/secrets/team-a-datadog" }
      runner_blob_role_definition_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000b1"
      stores                         = { blobs = "b", dispatch = "d", secrets = "s", tenant = "t", subscription = "s" }
    }
    image_registry = {
      server = "example.azurecr.io"
      id     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/example"
    }
    plan_policy_archive = {
      key                       = "policy/plan-policy.tar.gz"
      sha256                    = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
      reader_role_definition_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000b2"
    }
    warm_runner = true
  }
  # The module's two custom roles, told apart.
  override_resource {
    target = azurerm_role_definition.scoped_reader
    values = { role_definition_resource_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000c1" }
  }
  override_resource {
    target = azurerm_role_definition.plan_reader
    values = { role_definition_resource_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000c2" }
  }

  # Every role assignment, as "<resource>: <role> on <scope>". A built-in role
  # is set by name and a custom one by ID, and the line shows whichever the
  # configuration sets (the mock invents the other): swapping a custom role for
  # a built-in one changes the line.
  assert {
    condition = jsonencode(concat(
      [for r in azurerm_role_assignment.dispatch : "dispatch: ${r.role_definition_name} on ${r.scope}"],
      ["platform_blobs: ${azurerm_role_assignment.platform_blobs.role_definition_id} on ${azurerm_role_assignment.platform_blobs.scope}"],
      [for r in azurerm_role_assignment.policy_archive : "policy_archive: ${r.role_definition_id} on ${r.scope}"],
      [for r in azurerm_role_assignment.image_pull : "image_pull: ${r.role_definition_name} on ${r.scope}"],
      [for r in azurerm_role_assignment.secrets : "secrets: ${r.role_definition_name} on ${r.scope}"],
      [for r in azurerm_role_assignment.state : "state: ${r.role_definition_name} on ${r.scope}"],
      [for r in azurerm_role_assignment.reader : "reader: ${r.role_definition_name} on ${r.scope}"],
      [for r in azurerm_role_assignment.scoped_reader : "scoped_reader: ${r.role_definition_id} on ${r.scope}"],
      [for r in azurerm_role_assignment.plan_reader : "plan_reader: ${r.role_definition_id} on ${r.scope}"],
      )) == jsonencode([
      "dispatch: Storage Queue Data Message Processor on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/queueServices/default/queues/q",
      "dispatch: Storage Queue Data Reader on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/queueServices/default/queues/q",
      "platform_blobs: /subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000b1 on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/blobServices/default/containers/platform",
      "policy_archive: /subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000b2 on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/blobServices/default/containers/platform",
      "image_pull: AcrPull on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/example",
      "secrets: Key Vault Secrets User on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv/secrets/team-a-datadog",
      "state: Storage Blob Data Reader on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/state/blobServices/default/containers/team-a-only",
      "state: Storage Blob Data Reader on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/state/blobServices/default/containers/tfstate",
      "reader: Reader on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-payments",
      "reader: Reader on /subscriptions/11111111-1111-1111-1111-111111111111",
      "scoped_reader: /subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000c1 on /subscriptions/00000000-0000-0000-0000-000000000000",
      "plan_reader: /subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000c2 on /subscriptions/00000000-0000-0000-0000-000000000000",
      "plan_reader: /subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000c2 on /subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-payments",
      "plan_reader: /subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000c2 on /subscriptions/11111111-1111-1111-1111-111111111111",
    ])
    error_message = "the plan identity's role assignments are not exactly the reviewed list (queue: receive and read; platform blobs: the custom read-and-create role; the policy archive; image pull; its secrets; state: Storage Blob Data Reader; Reader or the role without platform data on its read scopes; its extra read actions). No Table Storage role, no blob role but the custom one, no other scope."
  }
  # To the workspace's own identity, as a service principal.
  assert {
    condition = alltrue([for r in concat(
      values(azurerm_role_assignment.dispatch), [azurerm_role_assignment.platform_blobs], azurerm_role_assignment.policy_archive,
      azurerm_role_assignment.image_pull, values(azurerm_role_assignment.secrets), values(azurerm_role_assignment.state),
      values(azurerm_role_assignment.reader), values(azurerm_role_assignment.scoped_reader), values(azurerm_role_assignment.plan_reader),
    ) : r.principal_id == azurerm_user_assigned_identity.runner.principal_id && r.principal_type == "ServicePrincipal"])
    error_message = "every role assignment is to the workspace's own identity"
  }
  # Conditions: on the two platform blob grants and on the prefixed state
  # location; a whole container of the workspace's own needs none.
  assert {
    condition = (
      azurerm_role_assignment.platform_blobs.condition_version == "2.0" &&
      azurerm_role_assignment.policy_archive[0].condition_version == "2.0" &&
      azurerm_role_assignment.state["state/tfstate/team-a/"].condition_version == "2.0" &&
      azurerm_role_assignment.state["state/team-a-only/"].condition == null
    )
    error_message = "the platform blob grants and the prefixed state grant carry a condition"
  }
  # The module's two custom roles: control-plane reads only, no data action.
  assert {
    condition = (
      jsonencode(azurerm_role_definition.scoped_reader[0].permissions[0].actions) == jsonencode(["*/read"]) &&
      jsonencode(azurerm_role_definition.plan_reader[0].permissions[0].actions) == jsonencode(["Microsoft.Web/sites/read"]) &&
      try(length(azurerm_role_definition.scoped_reader[0].permissions[0].data_actions), 0) == 0 &&
      try(length(azurerm_role_definition.plan_reader[0].permissions[0].data_actions), 0) == 0
    )
    error_message = "the custom reader roles hold */read (less the platform's data) and the extra read actions, and no data action"
  }
}

# What the module declares, read from its source. Role assignments are listed
# apart: each is one line or more of the list above.
run "the_module_declares_exactly_these_resources" {
  command = plan
  assert {
    condition = jsonencode(sort(flatten([for f in fileset(path.module, "*.tf") : [
      for m in regexall("(?m)^[ \\t]*resource[ \\t]+\"?([A-Za-z0-9_-]+)\"?[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : "${m[0]}.${m[1]}"
      ]]))) == jsonencode([
      "azurerm_container_app.warm",
      "azurerm_container_app_job.runner",
      "azurerm_role_assignment.dispatch",
      "azurerm_role_assignment.image_pull",
      "azurerm_role_assignment.plan_reader",
      "azurerm_role_assignment.platform_blobs",
      "azurerm_role_assignment.policy_archive",
      "azurerm_role_assignment.reader",
      "azurerm_role_assignment.scoped_reader",
      "azurerm_role_assignment.secrets",
      "azurerm_role_assignment.state",
      "azurerm_role_definition.plan_reader",
      "azurerm_role_definition.scoped_reader",
      "azurerm_storage_queue.dispatch",
      "azurerm_storage_table_entity.record",
      "azurerm_user_assigned_identity.runner",
      "terraform_data.gcp_state",
      "terraform_data.read_scopes",
      "terraform_data.records_ready",
    ])
    error_message = "the module's resources are not the reviewed list. A new one may grant the plan identity something: add it here, and a role assignment to the_plan_identity_holds_exactly_these_roles. Found: ${jsonencode(sort(flatten([for f in fileset(path.module, "*.tf") : [for m in regexall("(?m)^[ \\t]*resource[ \\t]+\"?([A-Za-z0-9_-]+)\"?[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : "${m[0]}.${m[1]}"]])))}"
  }
  # Nothing is declared where the list above does not look: no JSON
  # configuration, and no module but the two that create nothing.
  assert {
    condition = (
      length(fileset(path.module, "*.tf.json")) == 0 && length(fileset(path.module, "*.tofu")) == 0 && length(fileset(path.module, "*.tofu.json")) == 0 &&
      jsonencode(sort(flatten([for f in fileset(path.module, "*.tf") : [
        for m in regexall("(?m)^[ \\t]*module[ \\t]+\"?([A-Za-z0-9_-]+)\"?", file("${path.module}/${f}")) : m[0]
      ]]))) == jsonencode(["read_actions", "state_read"]) &&
      length(flatten([for d in ["read-actions", "azure-state-read"] : [for f in fileset("${path.module}/../${d}", "*.{tf,tf.json,tofu,tofu.json}") :
        regexall("(?m)^[ \\t]*(?:resource|module)[ \\t]", file("${path.module}/../${d}/${f}"))
      ]])) == 0
    )
    error_message = "the module calls only modules/read-actions and modules/azure-state-read, which declare no resource and no module, and has no configuration outside its *.tf files"
  }
}

# The platform blob grant's whole condition, whitespace-normalised. Three
# blocks joined by AND, each "the action is not this one, OR ...": a read needs
# a path under the workspace's prefix, a create a path under a run's out/, and
# a create must be the suboperation that Append Block is not. With OR between
# blocks, or without a "!", every read or every create would pass.
run "the_platform_blob_condition_is_exactly_this" {
  command = plan
  assert {
    condition = trimspace(replace(azurerm_role_assignment.platform_blobs.condition, "/\\s+/", " ")) == join(" ", [
      "( ( !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'}) )",
      "OR ( @Resource[Microsoft.Storage/storageAccounts/blobServices/containers:name] StringEquals 'platform'",
      "AND @Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringStartsWith 'ws/team-a/' ) )",
      "AND",
      "( ( !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/add/action'}) )",
      "OR ( @Resource[Microsoft.Storage/storageAccounts/blobServices/containers:name] StringEquals 'platform'",
      "AND @Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringLike 'ws/team-a/runs/*/out/*' ) )",
      "AND",
      "( ( !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/add/action'} AND NOT SubOperationMatches{'Blob.Write.WithTagHeaders'}) ) )",
    ])
    error_message = "the runner's platform blob condition must be exactly: read under ws/team-a/ only, create under ws/team-a/runs/*/out/ only, and no Append Block. Got: ${replace(azurerm_role_assignment.platform_blobs.condition, "/\\s+/", " ")}"
  }
  assert {
    condition     = azurerm_role_assignment.platform_blobs.condition_version == "2.0"
    error_message = "the condition is version 2.0"
  }
  # The custom role (modules/azure-platform, roles.tf: blob read and add only),
  # never a built-in blob role, which would add write and delete.
  assert {
    condition     = azurerm_role_assignment.platform_blobs.role_definition_id == var.platform.runner_blob_role_definition_id
    error_message = "platform blobs are granted with the platform's custom runner role, by its ID"
  }
}

# Images by digest (FR-054): a tag can be moved to other content after review.
run "a_runner_image_by_tag_is_refused" {
  command = plan
  variables {
    runner_image = "example.com/runner:latest"
  }
  expect_failures = [var.runner_image]
}
