# The sample estate, offline with mocked providers: what it hands deploy/azure
# and what it must never do (public state, keys, a test issuer when not asked).

mock_provider "azurerm" {
  mock_resource "azurerm_storage_account" {
    defaults = {
      id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate/providers/Microsoft.Storage/storageAccounts/st"
    }
  }
  mock_resource "azurerm_resource_group" {
    defaults = {
      id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload"
    }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"
      principal_id = "00000000-0000-0000-0000-0000000000a1"
      client_id    = "00000000-0000-0000-0000-0000000000c1"
    }
  }
  mock_resource "azurerm_log_analytics_workspace" {
    defaults = {
      id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate/providers/Microsoft.OperationalInsights/workspaces/log"
    }
  }
}

mock_provider "azuread" {
  mock_data "azuread_client_config" {
    defaults = {
      object_id = "00000000-0000-0000-0000-0000000000d1"
    }
  }
}

mock_provider "random" {}

variables {
  subscription_id = "00000000-0000-0000-0000-000000000000"
  location        = "eastus"
}

# deploy/azure keys each workspace's state grant by account name and its refresh
# grant by scope before anything exists, so the names are derived, not random:
# sha256("00000000-0000-0000-0000-000000000000/specplan") starts with eceb56.
run "names_are_known_at_plan_time" {
  command = plan

  assert {
    condition     = azurerm_storage_account.state.name == "stspecplanstateeceb56"
    error_message = "the state account's name is derived from the subscription and the name: ${azurerm_storage_account.state.name}"
  }
  assert {
    condition = (output.workspaces["payments-dev"].state_locations[0].account == "stspecplanstateeceb56" &&
    output.workspaces["payments-dev"].read_scopes == ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload"])
    error_message = "the workspaces output names the account and the workload group's ID without reading them: ${jsonencode(output.workspaces["payments-dev"])}"
  }
  assert {
    condition = output.substitutions == {
      REPLACE_WITH_STATE_ACCOUNT    = "stspecplanstateeceb56"
      "rg-specplan-estate-workload" = "rg-specplan-estate-workload"
    }
    error_message = "the units' placeholders and their values"
  }
}

run "another_subscription_or_name_gets_other_names" {
  command = plan
  variables {
    subscription_id = "11111111-1111-1111-1111-111111111111"
    name            = "acme-plans"
  }

  assert {
    condition = (azurerm_storage_account.state.name != "stspecplanstateeceb56" &&
      can(regex("^stacmeplansstate[0-9a-f]{6}$", azurerm_storage_account.state.name)) &&
    length(azurerm_storage_account.state.name) <= 24)
    error_message = "a global storage account name per subscription and name, 24 characters at most: ${azurerm_storage_account.state.name}"
  }
  assert {
    condition     = output.substitutions["rg-specplan-estate-workload"] == "rg-acme-plans-estate-workload"
    error_message = "with another name the units' workload group must be replaced too"
  }
}

run "uppercase_subscription_ids_give_the_same_names" {
  command = plan
  variables {
    subscription_id = "AAAAAAAA-0000-0000-0000-000000000000"
  }

  assert {
    condition     = output.workspaces["payments-dev"].read_scopes == ["/subscriptions/aaaaaaaa-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload"]
    error_message = "scopes use the lowercase subscription ID, as Azure returns it"
  }
}

run "planted_secret_is_generated_by_default" {
  command = apply

  assert {
    condition     = length(random_password.planted) == 1 && output.planted_secret != null
    error_message = "the standalone estate root generates the planted secret"
  }
}

run "no_planted_secret_without_generate_planted_secret" {
  command = apply
  variables {
    generate_planted_secret = false
  }

  assert {
    condition     = length(random_password.planted) == 0 && output.planted_secret == null
    error_message = "with generate_planted_secret = false no secret value is generated, so the caller's state holds none"
  }
  assert {
    condition     = output.planted_secret_name == "payments-db-password" && output.workspaces["payments-dev"].third_party_credentials == { TF_VAR_DB_PASSWORD = "payments-db-password" }
    error_message = "the Key Vault secret is still mapped; its value is set by whoever applies the units"
  }
}

run "developers_of_each_workspace" {
  command = plan
  variables {
    developers       = ["entra:00000000-0000-0000-0000-000000000001"]
    other_developers = ["entra:00000000-0000-0000-0000-000000000002"]
  }

  assert {
    condition = (output.workspaces["payments-dev"].developers == ["entra:00000000-0000-0000-0000-000000000001"] &&
    output.workspaces["network-prod"].developers == ["entra:00000000-0000-0000-0000-000000000002"])
    error_message = "developers plan payments-dev and other_developers plan network-prod, nothing more: ${jsonencode(output.workspaces)}"
  }
}

run "default_has_no_test_issuer" {
  command = apply

  assert {
    condition     = length(azurerm_storage_account.issuer) == 0 && length(azurerm_user_assigned_identity.test) == 0 && length(azurerm_federated_identity_credential.apply) == 0
    error_message = "Without conformance the estate must create no test issuer, no test identities, and no federated credentials."
  }
  assert {
    condition     = output.conformance == null
    error_message = "The conformance output must be null when conformance is off."
  }
  assert {
    condition     = length(output.workspaces["payments-dev"].developers) == 0 && length(output.workspaces["network-prod"].developers) == 0
    error_message = "Without conformance, developers come only from var.developers."
  }
}

run "state_storage_is_private_and_keyless" {
  command = plan

  assert {
    condition = (
      !azurerm_storage_account.state.shared_access_key_enabled &&
      !azurerm_storage_account.state.allow_nested_items_to_be_public &&
      azurerm_storage_account.state.min_tls_version == "TLS1_2" &&
      azurerm_storage_container.state.container_access_type == "private"
    )
    error_message = "State storage must accept Entra ID only, never public access, TLS 1.2 or later."
  }
  assert {
    condition     = length(azurerm_monitor_diagnostic_setting.state.enabled_log) == 3
    error_message = "Reads, writes, and deletes of state must be logged (FR-051)."
  }
  assert {
    condition     = azurerm_log_analytics_workspace.estate.local_authentication_enabled == false
    error_message = "The access-log workspace accepts Entra ID only: its shared keys must grant nothing (FR-053)."
  }
}

run "workspaces_use_disjoint_prefixes_of_one_container" {
  command = apply

  assert {
    condition = (
      output.workspaces["payments-dev"].state_locations[0].prefix == "payments-dev/" &&
      output.workspaces["network-prod"].state_locations[0].prefix == "network-prod/" &&
      output.workspaces["payments-dev"].state_locations[0].container == output.workspaces["network-prod"].state_locations[0].container
    )
    error_message = "The two workspaces must share one container under disjoint prefixes (US5 scenario 3)."
  }
  assert {
    condition     = output.workspaces["payments-dev"].third_party_credentials == { TF_VAR_DB_PASSWORD = "payments-db-password" }
    error_message = "The primary workspace maps the planted secret to TF_VAR_DB_PASSWORD."
  }
  assert {
    condition     = output.workspaces["network-prod"].read_scopes == []
    error_message = "The other workspace reads no live resources."
  }
}

run "apply_identity_writes_only_the_estate" {
  command = apply

  variables {
    apply_principals = ["00000000-0000-0000-0000-0000000000e1"]
  }

  assert {
    condition     = length(azurerm_role_assignment.apply_state) == 2 && length(azurerm_role_assignment.apply_workload) == 2
    error_message = "The apply identity and each extra principal get exactly one state role and one workload role."
  }
  assert {
    condition     = alltrue([for r in azurerm_role_assignment.apply_state : endswith(r.scope, "/blobServices/default/containers/tfstate") && r.role_definition_name == "Storage Blob Data Contributor"])
    error_message = "State write is scoped to the estate's container."
  }
  assert {
    condition     = alltrue([for r in azurerm_role_assignment.apply_workload : r.scope == azurerm_resource_group.workload.id])
    error_message = "Resource changes are scoped to the workload resource group."
  }
}

run "conformance_fixtures" {
  command = apply

  variables {
    conformance = true
  }

  assert {
    condition     = azurerm_storage_container.issuer[0].container_access_type == "blob" && !azurerm_storage_account.issuer[0].shared_access_key_enabled
    error_message = "The test issuer is a public-read container on a keyless account."
  }
  assert {
    condition     = length(azurerm_user_assigned_identity.test) == 3 && length(azurerm_federated_identity_credential.test) == 3
    error_message = "Three test callers, each trusting the test issuer."
  }
  assert {
    condition     = alltrue([for f in azurerm_federated_identity_credential.test : startswith(f.subject, "specplan-conformance:") && length(f.audience) == 1 && contains(f.audience, "api://AzureADTokenExchange")])
    error_message = "Test credentials use the token-exchange audience and conformance subjects."
  }
  assert {
    condition     = length(output.workspaces["payments-dev"].developers) == 2 && length(output.workspaces["network-prod"].developers) == 1
    error_message = "Caller and other caller plan payments-dev; only the other caller plans network-prod; the unassigned caller is in neither."
  }
  assert {
    condition     = length(azurerm_role_assignment.issuer_writer) == 1
    error_message = "The deployer may publish the issuer's documents."
  }
}

# The read-scope attacks' subject (conformance.tf): with conformance on, a third
# workspace whose read scope is the subscription, its own prefix, and nothing
# else; without it, no such workspace. The two sample workspaces are the same
# either way, apart from the test callers among their developers.
run "no_reader_workspace_without_conformance" {
  command = plan

  assert {
    condition     = toset(keys(output.workspaces)) == toset(["payments-dev", "network-prod"])
    error_message = "without conformance the estate has its two workspaces only: ${jsonencode(keys(output.workspaces))}"
  }
  assert {
    condition     = jsonencode(output.state.prefixes) == jsonencode({ other = "network-prod/", primary = "payments-dev/" })
    error_message = "without conformance no reader prefix: ${jsonencode(output.state.prefixes)}"
  }
  assert {
    condition = jsonencode(output.workspaces["payments-dev"]) == jsonencode({
      developers              = []
      extra_read_actions      = []
      read_scopes             = ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload"]
      run_timeout_minutes     = 30
      state_locations         = [{ account = "stspecplanstateeceb56", backend = "azurerm", container = "tfstate", prefix = "payments-dev/" }]
      third_party_credentials = { TF_VAR_DB_PASSWORD = "payments-db-password" }
      warm_runner             = false
    })
    error_message = "payments-dev: ${jsonencode(output.workspaces["payments-dev"])}"
  }
  assert {
    condition = jsonencode(output.workspaces["network-prod"]) == jsonencode({
      developers              = []
      extra_read_actions      = []
      read_scopes             = []
      run_timeout_minutes     = 30
      state_locations         = [{ account = "stspecplanstateeceb56", backend = "azurerm", container = "tfstate", prefix = "network-prod/" }]
      third_party_credentials = {}
      warm_runner             = false
    })
    error_message = "network-prod: ${jsonencode(output.workspaces["network-prod"])}"
  }
}

run "reader_workspace_with_conformance" {
  command = apply
  variables {
    conformance = true
    # A subscription ID in upper case: the scope is still the lowercase one
    # deploy/azure compares with the platform's subscription.
    subscription_id = "AAAAAAAA-0000-0000-0000-000000000000"
    developers      = ["entra:00000000-0000-0000-0000-000000000001"]
    warm_runner     = true
  }

  assert {
    condition     = toset(keys(output.workspaces)) == toset(["payments-dev", "network-prod", "estate-reader"])
    error_message = "with conformance the estate adds estate-reader: ${jsonencode(keys(output.workspaces))}"
  }
  assert {
    condition = jsonencode(output.workspaces["estate-reader"]) == jsonencode({
      developers              = []
      extra_read_actions      = []
      read_scopes             = ["/subscriptions/aaaaaaaa-0000-0000-0000-000000000000"]
      run_timeout_minutes     = 30
      state_locations         = [{ account = azurerm_storage_account.state.name, backend = "azurerm", container = "tfstate", prefix = "estate-reader/" }]
      third_party_credentials = {}
      warm_runner             = false
    })
    error_message = "estate-reader reads the whole subscription and has its own prefix and nothing else (no developers, credentials, extra actions, or warm runner, whatever the primary has): ${jsonencode(output.workspaces["estate-reader"])}"
  }
  assert {
    condition     = output.state.prefixes.reader == "estate-reader/" && length(distinct(values(output.state.prefixes))) == 3
    error_message = "the reader's prefix is its own: ${jsonencode(output.state.prefixes)}"
  }
  # No prefix starts with another, so no workspace's state grant covers
  # another's keys.
  assert {
    condition = alltrue(flatten([for a, pa in output.state.prefixes : [
      for b, pb in output.state.prefixes : a == b || !startswith(pa, pb)
    ]]))
    error_message = "the three prefixes overlap: ${jsonencode(output.state.prefixes)}"
  }
  # The two sample workspaces as without conformance, apart from the test
  # callers among the developers.
  assert {
    condition = jsonencode(output.workspaces["payments-dev"]) == jsonencode({
      developers              = ["entra:00000000-0000-0000-0000-000000000001", "entra:00000000-0000-0000-0000-0000000000a1", "entra:00000000-0000-0000-0000-0000000000a1"]
      extra_read_actions      = []
      read_scopes             = ["/subscriptions/aaaaaaaa-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload"]
      run_timeout_minutes     = 30
      state_locations         = [{ account = azurerm_storage_account.state.name, backend = "azurerm", container = "tfstate", prefix = "payments-dev/" }]
      third_party_credentials = { TF_VAR_DB_PASSWORD = "payments-db-password" }
      warm_runner             = true
    })
    error_message = "payments-dev: ${jsonencode(output.workspaces["payments-dev"])}"
  }
  assert {
    condition = jsonencode(output.workspaces["network-prod"]) == jsonencode({
      developers              = ["entra:00000000-0000-0000-0000-0000000000a1"]
      extra_read_actions      = []
      read_scopes             = []
      run_timeout_minutes     = 30
      state_locations         = [{ account = azurerm_storage_account.state.name, backend = "azurerm", container = "tfstate", prefix = "network-prod/" }]
      third_party_credentials = {}
      warm_runner             = false
    })
    error_message = "network-prod: ${jsonencode(output.workspaces["network-prod"])}"
  }
}

run "reader_workspace_name_is_configurable_and_distinct" {
  command = plan
  variables {
    conformance = true
    workspaces  = { reader = "scoped" }
  }
  assert {
    condition     = toset(keys(output.workspaces)) == toset(["payments-dev", "network-prod", "scoped"]) && output.workspaces["scoped"].state_locations[0].prefix == "scoped/"
    error_message = "workspaces.reader names the reader workspace and its prefix: ${jsonencode(keys(output.workspaces))}"
  }
}

run "reader_workspace_may_not_reuse_a_sample_name" {
  command = plan
  variables {
    conformance = true
    workspaces  = { reader = "payments-dev" }
  }
  expect_failures = [var.workspaces]
}

# The warm runner (FR-059) is off unless asked for, and then only for the
# primary workspace.
run "warm_runner_off_by_default" {
  command = plan
  assert {
    condition     = !output.workspaces["payments-dev"].warm_runner && !output.workspaces["network-prod"].warm_runner
    error_message = "neither sample workspace has a warm runner by default"
  }
}

run "warm_runner_for_the_primary_workspace" {
  command = plan
  variables {
    warm_runner = true
  }
  assert {
    condition     = output.workspaces["payments-dev"].warm_runner && !output.workspaces["network-prod"].warm_runner
    error_message = "warm_runner turns on the primary workspace's warm runner only"
  }
}

# FR-056: every resource of the estate that can carry tags does, with the
# deployment's tags and the estate's purpose. Containers, role assignments,
# federated credentials, diagnostic settings, and random values can't (README).
run "every_taggable_resource_carries_the_tags" {
  command = plan
  variables {
    tags        = { "managed-by" = "terraform", team = "platform" }
    conformance = true
  }
  assert {
    condition = alltrue([for t in [
      azurerm_resource_group.estate.tags,
      azurerm_resource_group.workload.tags,
      azurerm_storage_account.state.tags,
      azurerm_log_analytics_workspace.estate.tags,
      azurerm_user_assigned_identity.apply.tags,
      ] : jsonencode(t) == jsonencode({ app = "specplan", "managed-by" = "terraform", purpose = "sample-estate", team = "platform" })
    ])
    error_message = "an estate resource is missing the tags"
  }
  assert {
    condition = alltrue(concat(
      [for t in concat([azurerm_storage_account.issuer[0].tags], [for i in azurerm_user_assigned_identity.test : i.tags]) :
      t["app"] == "specplan" && t["managed-by"] == "terraform" && t["team"] == "platform" && startswith(t["purpose"], "conformance-test-")],
    ))
    error_message = "the conformance fixtures carry the tags, with their own purpose"
  }
}
