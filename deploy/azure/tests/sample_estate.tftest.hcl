# deploy/azure with deploy_sample_estate = true (opt-in; the default is false),
# offline with mocked providers: `tofu test` or `terraform test` in
# deploy/azure. The root applies modules/sample-estate-azure and adds its two
# workspaces. That Azure then grants and enforces what is asked is proven only
# against a real deployment.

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
  # The sample estate's role assignments are scoped to its workload group.
  mock_resource "azurerm_resource_group" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload" }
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
  mock_data "azuread_service_principal" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000a9" }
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
  mock_data "msgraph_resource" {
    defaults = {
      id     = "00000000-0000-0000-0000-0000000000b1"
      output = { type = "#microsoft.graph.servicePrincipal", roles = [{ id = "r1", value = "Application.ReadWrite.OwnedBy" }], ids = ["r1"] }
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
  # Opt-in (the default is false, tested in root.tftest.hcl); on for every run here.
  deploy_sample_estate = true
  workspaces = {
    team-a = {
      state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
      developers              = ["entra:00000000-0000-0000-0000-000000000002"]
      third_party_credentials = { TEAM_TOKEN = "team-a-token" }
    }
  }
}

# The estate's names, derived from the subscription and the name:
# sha256("00000000-0000-0000-0000-000000000000/specplan") starts with eceb56.
# deploy/azure keys each workspace's state grant by account and its refresh grant
# by scope, so they must be known before anything exists.

run "sample_estate_when_turned_on" {
  command = plan

  assert {
    condition     = length(module.sample_estate) == 1
    error_message = "deploy_sample_estate = true adds the sample estate"
  }
  assert {
    condition     = toset(keys(local.workspaces)) == toset(["team-a", "payments-dev", "network-prod"])
    error_message = "the root adds the two sample workspaces to the adopter's: ${jsonencode(keys(local.workspaces))}"
  }
  assert {
    condition     = toset(keys(module.sample_workspace)) == toset(["payments-dev", "network-prod"]) && keys(module.workspace) == ["team-a"]
    error_message = "the sample workspaces have their own module block; the adopter's stay in module.workspace"
  }
}

run "sample_workspaces_read_only_their_own_prefix_of_the_sample_container" {
  command = plan

  assert {
    condition = jsonencode(local.workspaces["payments-dev"].state_locations) == jsonencode([
      { backend = "azurerm", account = "stspecplanstateeceb56", container = "tfstate", prefix = "payments-dev/" },
    ])
    error_message = "payments-dev: ${jsonencode(local.workspaces["payments-dev"].state_locations)}"
  }
  assert {
    condition = jsonencode(local.workspaces["network-prod"].state_locations) == jsonencode([
      { backend = "azurerm", account = "stspecplanstateeceb56", container = "tfstate", prefix = "network-prod/" },
    ])
    error_message = "network-prod: ${jsonencode(local.workspaces["network-prod"].state_locations)}"
  }
  assert {
    condition     = local.workspaces["payments-dev"].read_scopes == ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload"]
    error_message = "payments-dev refreshes the units' resources in the workload group, and nothing else"
  }
  assert {
    condition     = length(local.workspaces["network-prod"].read_scopes) == 0
    error_message = "network-prod reads no live resources"
  }
  # The guard every workspace module applies to the others' locations (T075)
  # sees the sample's, so an adopter workspace can't claim the sample's state.
  assert {
    condition = (length([for l in local.state_locations : l if l.workspace == "payments-dev" && l.account == "stspecplanstateeceb56" && l.prefix == "payments-dev/"]) == 1 &&
    length([for l in local.state_locations : l if l.workspace == "network-prod" && l.account == "stspecplanstateeceb56" && l.prefix == "network-prod/"]) == 1)
    error_message = "the sample locations are among the locations each workspace module checks for overlap: ${jsonencode(local.state_locations)}"
  }
}

run "admins_are_the_only_developers_of_the_sample_workspaces" {
  command = plan

  assert {
    condition = alltrue([for ws in ["payments-dev", "network-prod"] :
      jsonencode(local.module_assignments[ws]) == jsonencode([{
        principal   = "entra:00000000-0000-0000-0000-000000000001"
        caller_type = "developer"
        operations  = ["plan", "drift", "generate"]
        quota       = null
      }])
    ])
    error_message = "the admins, and only they, are developers of both sample workspaces: ${jsonencode({ for ws in ["payments-dev", "network-prod"] : ws => local.module_assignments[ws] })}"
  }
  assert {
    condition = alltrue([for ws in ["payments-dev", "network-prod"] :
      keys(module.sample_workspace[ws].assignments) == ["entra:00000000-0000-0000-0000-000000000001"] &&
      module.sample_workspace[ws].assignments["entra:00000000-0000-0000-0000-000000000001"].workspace == ws
    ])
    error_message = "each sample workspace module writes the admin's assignment record for its own workspace"
  }
  assert {
    condition     = !contains(keys(module.workspace["team-a"].assignments), "entra:00000000-0000-0000-0000-000000000001")
    error_message = "the sample gives the admins nothing in the adopter's workspaces"
  }
  assert {
    condition = toset(local.api_callers) == toset([
      "00000000-0000-0000-0000-000000000001",
      "00000000-0000-0000-0000-000000000002",
    ])
    error_message = "the sample adds no API caller beyond the admins: ${jsonencode(local.api_callers)}"
  }
}

run "planted_secret_container_is_created_without_a_value" {
  command = plan

  assert {
    condition     = local.secret_names == toset(["payments-db-password", "team-a-token"])
    error_message = "the platform creates the planted secret's container from the sample workspace's mapping: ${jsonencode(local.secret_names)}"
  }
  assert {
    condition = (local.workspaces["payments-dev"].third_party_credentials == { TF_VAR_DB_PASSWORD = "payments-db-password" } &&
    length(local.workspaces["network-prod"].third_party_credentials) == 0)
    error_message = "only payments-dev loads the planted secret, as the app unit's DB_PASSWORD"
  }
  assert {
    condition     = module.sample_estate[0].planted_secret == null
    error_message = "the root generates no secret value, so its state holds none (contracts/deploy-variables.md)"
  }
}

run "deployer_may_apply_the_units" {
  command = plan

  assert {
    condition     = local.sample_apply_principals == ["00000000-0000-0000-0000-0000000000d1"]
    error_message = "the deployer applies the units (writes their state, changes the workload group)"
  }
}

run "sample_estate_output_names_what_the_quickstart_and_suite_use" {
  command = apply

  assert {
    condition = (output.sample_estate.units == "examples/sample-estate/azure/live" &&
      output.sample_estate.state.account == "stspecplanstateeceb56" &&
      output.sample_estate.state.container == "tfstate" &&
    output.sample_estate.state.prefixes == { primary = "payments-dev/", other = "network-prod/" })
    error_message = "units and state: ${jsonencode(output.sample_estate.state)}"
  }
  assert {
    condition = output.sample_estate.substitutions == {
      REPLACE_WITH_STATE_ACCOUNT    = "stspecplanstateeceb56"
      "rg-specplan-estate-workload" = "rg-specplan-estate-workload"
    }
    error_message = "the units' placeholders: ${jsonencode(output.sample_estate.substitutions)}"
  }
  assert {
    condition = (toset(keys(output.sample_estate.workspaces)) == toset(["payments-dev", "network-prod"]) &&
      output.sample_estate.workspaces["payments-dev"].principal_id == "00000000-0000-0000-0000-0000000000a1" &&
    output.sample_estate.workspaces["network-prod"].state_locations[0].prefix == "network-prod/")
    error_message = "both workspaces with their state and plan identities: ${jsonencode(output.sample_estate.workspaces)}"
  }
  assert {
    condition = (output.sample_estate.planted_secret.name == "payments-db-password" &&
      output.sample_estate.planted_secret.key_vault == "kv" &&
      output.sample_estate.planted_secret.variable == "TF_VAR_DB_PASSWORD" &&
    output.sample_estate.planted_secret.unit == "live/payments-dev/app")
    error_message = "where to set the planted secret: ${jsonencode(output.sample_estate.planted_secret)}"
  }
  assert {
    condition     = output.sample_estate.conformance == null && output.sample_estate.apply_identity != null && output.sample_estate.access_logs != null
    error_message = "no conformance fixtures from this root; the apply identity and access logs are named"
  }
  assert {
    condition     = toset(keys(output.workspace_identities)) == toset(["team-a", "payments-dev", "network-prod"])
    error_message = "workspace_identities lists the sample workspaces too"
  }
  assert {
    condition = alltrue([for ws, other in { payments-dev = "network-prod", network-prod = "payments-dev" } :
      length(output.workspace_identities[ws].state_access) == 1 &&
      endswith(output.workspace_identities[ws].state_access[0].scope, "/blobServices/default/containers/tfstate") &&
      output.workspace_identities[ws].state_access[0].role == "Storage Blob Data Reader" &&
      strcontains(output.workspace_identities[ws].state_access[0].condition, "blobs:path] StringStartsWith '${ws}/'") &&
      strcontains(output.workspace_identities[ws].state_access[0].condition, "blobs:prefix] StringStartsWith '${ws}/'") &&
      !strcontains(output.workspace_identities[ws].state_access[0].condition, other)
    ])
    error_message = "each sample plan identity reads and lists only under its own prefix of the sample container"
  }
  assert {
    condition     = strcontains(output.estimated_idle_cost, "the sample estate adds its two workspaces")
    error_message = "the idle cost note covers the sample estate"
  }
}

run "without_the_sample_estate_nothing_is_added" {
  command = apply
  variables {
    deploy_sample_estate = false
  }

  assert {
    condition = (length(module.sample_estate) == 0 && length(module.sample_workspace) == 0 &&
    length(time_sleep.sample_estate_ready) == 0 && length(data.azuread_client_config.deployer) == 0)
    error_message = "nothing of the sample is planned"
  }
  assert {
    condition     = keys(local.workspaces) == ["team-a"] && keys(output.workspace_identities) == ["team-a"]
    error_message = "only the adopter's workspaces"
  }
  assert {
    condition     = output.sample_estate == null && local.secret_names == toset(["team-a-token"])
    error_message = "no sample output and no planted secret container"
  }
  assert {
    condition     = toset(local.api_callers) == toset(["00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"])
    error_message = "callers unchanged"
  }
  assert {
    condition     = !strcontains(output.estimated_idle_cost, "sample estate")
    error_message = "the idle cost note is unchanged without the sample"
  }
}

run "an_adopter_workspace_may_not_take_a_sample_name" {
  command = plan
  variables {
    workspaces = {
      payments-dev = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "pd/" }] }
    }
  }
  expect_failures = [terraform_data.unsupported]
}

run "nor_the_other_sample_name" {
  command = plan
  variables {
    workspaces = {
      network-prod = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "np/" }] }
    }
  }
  expect_failures = [terraform_data.unsupported]
}

run "the_names_are_free_without_the_sample_estate" {
  command = plan
  variables {
    deploy_sample_estate = false
    workspaces = {
      payments-dev = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "pd/" }] }
    }
  }

  assert {
    condition     = keys(module.workspace) == ["payments-dev"] && length(module.sample_workspace) == 0
    error_message = "the adopter's own payments-dev"
  }
}

# The root's own sample estate keeps the module's conformance off, so it never
# adds the read-scope workspace, estate-reader.
run "the_root_sample_estate_has_no_reader_workspace" {
  command = plan

  assert {
    condition     = !contains(keys(local.workspaces), "estate-reader") && toset(keys(module.sample_workspace)) == toset(["payments-dev", "network-prod"])
    error_message = "deploy_sample_estate adds payments-dev and network-prod only: ${jsonencode(keys(local.workspaces))}"
  }
}

# A conformance deployment: deploy_sample_estate = false, and the workspaces
# output of examples/sample-estate/azure (applied with conformance = true)
# passed in as workspaces, which includes estate-reader with the platform's
# subscription as its read scope. The root accepts it and gives it no caller.
run "a_conformance_deployment_takes_the_reader_workspace_from_the_estate_root" {
  command = plan
  variables {
    deploy_sample_estate = false
    workspaces = {
      payments-dev = {
        state_locations         = [{ backend = "azurerm", account = "stspecplanstateeceb56", container = "tfstate", prefix = "payments-dev/" }]
        read_scopes             = ["/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan-estate-workload"]
        developers              = ["entra:00000000-0000-0000-0000-000000000002"]
        third_party_credentials = { TF_VAR_DB_PASSWORD = "payments-db-password" }
        extra_read_actions      = []
        run_timeout_minutes     = 30
        warm_runner             = false
      }
      network-prod = {
        state_locations         = [{ backend = "azurerm", account = "stspecplanstateeceb56", container = "tfstate", prefix = "network-prod/" }]
        read_scopes             = []
        developers              = []
        third_party_credentials = {}
        extra_read_actions      = []
        run_timeout_minutes     = 30
        warm_runner             = false
      }
      estate-reader = {
        state_locations         = [{ backend = "azurerm", account = "stspecplanstateeceb56", container = "tfstate", prefix = "estate-reader/" }]
        read_scopes             = ["/subscriptions/00000000-0000-0000-0000-000000000000"]
        developers              = []
        third_party_credentials = {}
        extra_read_actions      = []
        run_timeout_minutes     = 30
        warm_runner             = false
      }
    }
  }
  # payments-dev's planted secret as TF_VAR_DB_PASSWORD, now an adopter
  # workspace, is warned about as any such mapping is.
  expect_failures = [check.third_party_credentials_as_tf_var]

  assert {
    condition     = toset(keys(module.workspace)) == toset(["payments-dev", "network-prod", "estate-reader"]) && length(module.sample_workspace) == 0
    error_message = "the three estate workspaces are ordinary workspaces here: ${jsonencode(keys(module.workspace))}"
  }
  assert {
    condition     = length(module.workspace["estate-reader"].assignments) == 0 && length(module.workspace["estate-reader"].plan_reader_actions) == 0
    error_message = "estate-reader has no caller and no extra read actions"
  }
}

run "callers_may_be_given_a_sample_workspace" {
  command = plan
  variables {
    service_callers = [
      { principal = "entra:00000000-0000-0000-0000-000000000003", workspace = "network-prod", operations = ["drift"], runs_per_hour = 12, max_concurrent = 2 },
    ]
  }

  assert {
    condition     = module.sample_workspace["network-prod"].assignments["entra:00000000-0000-0000-0000-000000000003"].caller_type == "service"
    error_message = "a service caller can drift-check the sample"
  }
}

# The deployer (mocked as ...d1) is the sample's apply identity. As an admin or
# a developer it would also be a caller that can write state: allowed for
# evaluation, with a warning, since the permission check reports such a caller.
run "a_deployer_who_is_also_an_admin_is_warned" {
  command = plan
  variables {
    admins = ["entra:00000000-0000-0000-0000-0000000000d1"]
  }
  expect_failures = [check.sample_estate_deployer_is_not_a_caller]
}

run "a_deployer_who_is_also_a_developer_is_warned" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        developers      = ["entra:00000000-0000-0000-0000-0000000000d1"]
      }
    }
  }
  expect_failures = [check.sample_estate_deployer_is_not_a_caller]
}

run "no_warning_when_the_deployer_is_not_a_caller" {
  command = plan
  assert {
    condition     = length(local.sample_deployer_callers) == 0
    error_message = "the shared variables keep the deployer out of the callers"
  }
}

run "sample_estate_warm_runner_is_the_primary_workspace_only" {
  command = plan
  variables {
    sample_estate_warm_runner = true
  }
  assert {
    condition     = module.sample_workspace["payments-dev"].warm_runner != null && module.sample_workspace["network-prod"].warm_runner == null
    error_message = "only payments-dev's warm runner is on"
  }
  assert {
    condition     = keys(output.warm_runners) == ["payments-dev"]
    error_message = "warm_runners lists the sample's warm runner"
  }
}
