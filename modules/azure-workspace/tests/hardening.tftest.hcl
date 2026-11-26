# A workspace's secret access and tags, offline with mocked providers:
# `tofu test` or `terraform test` in modules/azure-workspace. Each assertion
# names one setting, so changing it fails here.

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
  tags            = { app = "specplan", "managed-by" = "terraform" }
  config = {
    state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
    third_party_credentials = {
      DATADOG_API_KEY = "team-a-datadog"
      DATADOG_APP_KEY = "team-a-datadog-app"
    }
  }
  platform = {
    resource_group_name     = "rg-specplan"
    location                = "eastus"
    suffix                  = "abc123"
    environment_id          = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.App/managedEnvironments/cae"
    storage_account_id      = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat"
    storage_account_name    = "plat"
    platform_container_name = "platform"
    records_table_id        = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/tableServices/default/tables/records"
    records_ready           = "ready"
    key_vault_id            = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv"
    secret_ids = {
      team-a-datadog     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv/secrets/team-a-datadog"
      team-a-datadog-app = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv/secrets/team-a-datadog-app"
      team-b-token       = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv/secrets/team-b-token"
    }
    runner_blob_role_definition_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-000000000000"
    stores                         = { blobs = "b", dispatch = "d", secrets = "s", tenant = "t", subscription = "s" }
  }
}

# FR-050: Key Vault Secrets User on each secret the workspace maps, and on
# nothing else: not the vault, not another workspace's secret.
run "secrets_user_on_each_mapped_secret_only" {
  # Apply against the mocks, so that the identity's principal ID is known.
  command = apply
  assert {
    condition = (
      toset(keys(azurerm_role_assignment.secrets)) == toset(["team-a-datadog", "team-a-datadog-app"]) &&
      azurerm_role_assignment.secrets["team-a-datadog"].scope == var.platform.secret_ids["team-a-datadog"] &&
      azurerm_role_assignment.secrets["team-a-datadog-app"].scope == var.platform.secret_ids["team-a-datadog-app"]
    )
    error_message = "one grant per mapped secret, scoped to that secret: ${jsonencode({ for k, r in azurerm_role_assignment.secrets : k => r.scope })}"
  }
  assert {
    condition = alltrue([for r in azurerm_role_assignment.secrets :
      r.role_definition_name == "Key Vault Secrets User" && r.principal_id == azurerm_user_assigned_identity.runner.principal_id
    ])
    error_message = "Key Vault Secrets User (read a secret's value, nothing else), to the workspace's identity"
  }
  assert {
    condition = !anytrue([for r in azurerm_role_assignment.secrets :
      r.scope == var.platform.key_vault_id || !startswith(r.scope, "${var.platform.key_vault_id}/secrets/")
    ])
    error_message = "no grant on the whole vault"
  }
}

run "no_secret_no_grant" {
  command = plan
  variables {
    config = {
      state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "team-a/" }]
    }
  }
  assert {
    condition     = length(azurerm_role_assignment.secrets) == 0
    error_message = "a workspace without third-party credentials has no Key Vault role"
  }
}

# The adopter's plan policy archive: one role assignment, the platform's
# read-only policy role, with a condition naming the one blob; the job and the
# warm runner get its key and SHA-256. Without an archive, none of it.
run "policy_archive_is_one_blob_read_only" {
  command = plan
  variables {
    warm_runner = true
    plan_policy_archive = {
      key                       = "policy/plan-policy.tar.gz"
      sha256                    = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
      reader_role_definition_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000f2"
    }
  }
  assert {
    condition = (
      length(azurerm_role_assignment.policy_archive) == 1 &&
      azurerm_role_assignment.policy_archive[0].role_definition_id == "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000f2" &&
      azurerm_role_assignment.policy_archive[0].scope == "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/blobServices/default/containers/platform" &&
      azurerm_role_assignment.policy_archive[0].condition_version == "2.0"
    )
    error_message = "one assignment of the policy reader role, on the platform container, with a condition"
  }
  assert {
    condition = (
      length(regexall("ActionMatches", azurerm_role_assignment.policy_archive[0].condition)) == 1 &&
      strcontains(azurerm_role_assignment.policy_archive[0].condition, "!(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'})") &&
      strcontains(azurerm_role_assignment.policy_archive[0].condition, "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers:name] StringEquals 'platform'") &&
      strcontains(azurerm_role_assignment.policy_archive[0].condition, "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringEquals 'policy/plan-policy.tar.gz'") &&
      length(regexall("StringEquals", azurerm_role_assignment.policy_archive[0].condition)) == 2
    )
    error_message = "the condition allows a read of exactly the archive's path, in the platform container, and nothing else"
  }
  assert {
    condition = alltrue([for env in [local.job_env, local.warm_env] :
      env.SPECPLAN_PLAN_POLICY_ARCHIVE == "policy/plan-policy.tar.gz" &&
      env.SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256 == "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
    ])
    error_message = "the job and the warm runner get the archive's key and SHA-256"
  }
  # The workspace's own grant is unchanged: its condition still names only
  # ws/team-a/ for reads.
  assert {
    condition     = !strcontains(azurerm_role_assignment.platform_blobs.condition, "policy/")
    error_message = "the archive is not added to the workspace's run-data grant"
  }
}

run "no_policy_archive_no_grant" {
  command = plan
  assert {
    condition     = length(azurerm_role_assignment.policy_archive) == 0 && !contains(keys(local.job_env), "SPECPLAN_PLAN_POLICY_ARCHIVE")
    error_message = "without an archive the runner gets no read on it and no setting"
  }
}

# The key is written into the ABAC condition between quotes: only
# policy/<name>.tar.gz is accepted.
run "policy_archive_key_outside_policy_is_refused" {
  command = plan
  variables {
    plan_policy_archive = {
      key                       = "ws/team-b/runs/x/request.json"
      sha256                    = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
      reader_role_definition_id = "r"
    }
  }
  expect_failures = [var.plan_policy_archive]
}

run "policy_archive_key_with_a_quote_is_refused" {
  command = plan
  variables {
    plan_policy_archive = {
      key                       = "policy/x' OR 'a.tar.gz"
      sha256                    = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812"
      reader_role_definition_id = "r"
    }
  }
  expect_failures = [var.plan_policy_archive]
}

# FR-056: every resource that can carry tags does, with the workspace's name.
# Queues, role assignments, role definitions, and table entities can't carry
# tags (README).
run "every_taggable_resource_carries_the_tags" {
  command = plan
  variables {
    warm_runner = true
  }
  assert {
    condition = alltrue([for t in [
      azurerm_user_assigned_identity.runner.tags,
      azurerm_container_app_job.runner.tags,
      ] : jsonencode(t) == jsonencode({ app = "specplan", "managed-by" = "terraform", workspace = "team-a" })
    ])
    error_message = "the identity and the job carry the deployment's tags and the workspace's name"
  }
  assert {
    condition     = jsonencode(azurerm_container_app.warm[0].tags) == jsonencode({ app = "specplan", "managed-by" = "terraform", role = "warm-runner", workspace = "team-a" })
    error_message = "the warm runner carries them too, with its role"
  }
}
