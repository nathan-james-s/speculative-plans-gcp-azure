# deploy/azure offline, with mocked providers: `tofu test` or `terraform test`
# in deploy/azure. These tests prove the root's validation and what it hands the
# Plan API, the platform module, and the workspace modules. That Azure and Entra
# then behave as asked (ABAC enforcement, token claims, registry caching) is
# proven only against a real deployment.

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
  # deploy_sample_estate is left at its default (false): see the run below.
  admins = ["entra:00000000-0000-0000-0000-000000000001"]

  # Two workspaces under different prefixes of one container.
  workspaces = {
    team-a = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
      developers      = ["entra:00000000-0000-0000-0000-000000000002"]
    }
    team-b = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-b/" }]
    }
  }

  trusted_github_repositories = [
    { owner_id = "1234567", repository_id = "89012345", workspace = "team-a", operations = ["plan", "drift"] },
  ]
  service_callers = [
    { principal = "entra:00000000-0000-0000-0000-000000000003", workspace = "team-b", operations = ["drift"], runs_per_hour = 12, max_concurrent = 2 },
    { principal = "entra:agent:00000000-0000-0000-0000-0000000000aa", workspace = "team-a", operations = ["plan"], runs_per_hour = 6, max_concurrent = 1 },
  ]
}

# Principle I (owner decision): a default deploy creates no identity that can
# write even sample state, so the sample estate is opt-in.
run "sample_estate_is_off_by_default" {
  command = plan
  assert {
    condition     = length(module.sample_estate) == 0 && length(module.sample_workspace) == 0 && output.sample_estate == null
    error_message = "deploy_sample_estate must default to false"
  }
  assert {
    condition     = length(data.azuread_client_config.deployer) == 0
    error_message = "without the sample estate the deployer is not made the sample's apply identity"
  }
}

# --- Callers reach the Plan API in the form it expects --------------------

run "callers_are_written_as_the_plan_api_reads_them" {
  command = plan

  # internal/auth/github.go: github:<repository owner id>/<repository id>.
  assert {
    condition = jsonencode(module.workspace["team-a"].assignments["github:1234567/89012345"]) == jsonencode({
      principal   = "github:1234567/89012345"
      caller_type = "cloud_agent"
      workspace   = "team-a"
      operations  = ["plan", "drift"]
      quota       = null
    })
    error_message = "GitHub repository assignment: ${jsonencode(module.workspace["team-a"].assignments)}"
  }
  # internal/authz/quota.go refuses a service caller without a quota.
  assert {
    condition = jsonencode(module.workspace["team-b"].assignments["entra:00000000-0000-0000-0000-000000000003"]) == jsonencode({
      principal   = "entra:00000000-0000-0000-0000-000000000003"
      caller_type = "service"
      workspace   = "team-b"
      operations  = ["drift"]
      quota       = { runs_per_hour = 12, max_concurrent = 2 }
    })
    error_message = "service caller assignment: ${jsonencode(module.workspace["team-b"].assignments)}"
  }
  # internal/auth/entra.go always types an agent identity's token cloud_agent.
  assert {
    condition = jsonencode(module.workspace["team-a"].assignments["entra:agent:00000000-0000-0000-0000-0000000000aa"]) == jsonencode({
      principal   = "entra:agent:00000000-0000-0000-0000-0000000000aa"
      caller_type = "cloud_agent"
      workspace   = "team-a"
      operations  = ["plan"]
      quota       = { runs_per_hour = 6, max_concurrent = 1 }
    })
    error_message = "agent identity assignment: ${jsonencode(module.workspace["team-a"].assignments)}"
  }
  assert {
    condition     = length(module.workspace["team-b"].assignments) == 1 && !contains(keys(module.workspace["team-b"].assignments), "github:1234567/89012345")
    error_message = "a caller is assigned only to the workspace it names"
  }
  # Who may get a token at all: object IDs, and the agent's service principal.
  assert {
    condition = toset(local.api_callers) == toset([
      "00000000-0000-0000-0000-000000000001",
      "00000000-0000-0000-0000-000000000002",
      "00000000-0000-0000-0000-000000000003",
      "00000000-0000-0000-0000-0000000000a9",
    ])
    error_message = "api_callers: ${jsonencode(local.api_callers)}"
  }
}

run "github_issuer_and_service_cap_reach_the_api" {
  command = apply
  assert {
    condition = contains(jsondecode(module.platform.api_settings.SPECPLAN_ISSUERS), {
      issuer    = "https://token.actions.githubusercontent.com"
      audiences = ["api://00000000-0000-0000-0000-0000000000c1"]
      kind      = "github"
    })
    error_message = "the API must trust GitHub's issuer for the API's audience: ${module.platform.api_settings.SPECPLAN_ISSUERS}"
  }
  assert {
    condition     = module.platform.api_settings.SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE == "3"
    error_message = "the default per-workspace service cap is 3"
  }
}

run "no_github_issuer_without_repositories" {
  command = apply
  variables {
    trusted_github_repositories = []
  }
  assert {
    condition     = length([for i in jsondecode(module.platform.api_settings.SPECPLAN_ISSUERS) : i if i.kind == "github"]) == 0
    error_message = "GitHub's issuer is trusted only when a repository is"
  }
}

run "github_ids_must_be_canonical" {
  command = plan
  variables {
    trusted_github_repositories = [{ owner_id = "01234567", repository_id = "89012345", workspace = "team-a", operations = ["plan"] }]
  }
  expect_failures = [var.trusted_github_repositories]
}

run "generate_is_never_granted_to_cloud_agents" {
  command = plan
  variables {
    trusted_github_repositories = [{ owner_id = "1", repository_id = "2", workspace = "team-a", operations = ["plan", "generate"] }]
  }
  expect_failures = [var.trusted_github_repositories]
}

run "generate_is_never_granted_to_service_callers" {
  command = plan
  variables {
    service_callers = [{ principal = "entra:00000000-0000-0000-0000-000000000003", workspace = "team-b", operations = ["generate"], runs_per_hour = 1, max_concurrent = 1 }]
  }
  expect_failures = [var.service_callers]
}

run "service_callers_need_a_quota" {
  command = plan
  variables {
    service_callers = [{ principal = "entra:00000000-0000-0000-0000-000000000003", workspace = "team-b", operations = ["drift"], runs_per_hour = 0, max_concurrent = 1 }]
  }
  expect_failures = [var.service_callers]
}

run "callers_must_name_a_workspace" {
  command = plan
  variables {
    service_callers = [{ principal = "entra:00000000-0000-0000-0000-000000000003", workspace = "nowhere", operations = ["drift"], runs_per_hour = 1, max_concurrent = 1 }]
  }
  expect_failures = [terraform_data.unsupported]
}

run "one_assignment_per_principal_and_workspace" {
  command = plan
  variables {
    service_callers = [
      { principal = "entra:00000000-0000-0000-0000-000000000002", workspace = "team-a", operations = ["drift"], runs_per_hour = 1, max_concurrent = 1 },
    ]
  }
  expect_failures = [terraform_data.unsupported]
}

# --- 4a: principals --------------------------------------------------------------

run "agent_identities_are_not_developers" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        developers      = ["entra:agent:00000000-0000-0000-0000-0000000000aa"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "agent_identities_and_repositories_are_not_admins" {
  command = plan
  variables {
    admins = ["entra:agent:00000000-0000-0000-0000-0000000000aa", "github:1/2"]
  }
  expect_failures = [var.admins]
}

run "principals_are_lowercase_guids" {
  command = plan
  variables {
    service_callers = [{ principal = "entra:00000000-0000-0000-0000-00000000000A", workspace = "team-b", operations = ["drift"], runs_per_hour = 1, max_concurrent = 1 }]
  }
  expect_failures = [var.service_callers]
}

# --- Shared containers -----------------------------------------------------

run "each_workspace_reads_only_its_own_prefix" {
  command = plan
  assert {
    condition = alltrue([for ws, other in { team-a = "team-b", team-b = "team-a" } :
      length(output.workspace_identities[ws].state_access) == 1 &&
      output.workspace_identities[ws].state_access[0].scope == "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate/blobServices/default/containers/tfstate" &&
      output.workspace_identities[ws].state_access[0].role == "Storage Blob Data Reader" &&
      strcontains(output.workspace_identities[ws].state_access[0].condition, "blobs:path] StringStartsWith '${ws}/'") &&
      strcontains(output.workspace_identities[ws].state_access[0].condition, "blobs:prefix] StringStartsWith '${ws}/'") &&
      !strcontains(output.workspace_identities[ws].state_access[0].condition, other)
    ])
    error_message = "each plan identity must read and list only under its own prefix of the shared container"
  }
}

# State in another subscription: this root has no rights there, so it grants
# nothing for such a location. It reports the role and condition the grant
# must have (workspace_identities.*.external_state, the same as its own), and
# what the state subscription's owner feeds deploy/crosssub/azure-state
# (crosssub_inputs). The runner gets the location as any other.
run "state_in_another_subscription_is_left_to_its_owner" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [
          { backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" },
          { backend = "azurerm", account = "stother", container = "tfstate", prefix = "team-a/", subscription_id = "00000000-0000-0000-0000-0000000000c5" },
        ]
      }
      team-b = {
        state_locations = [{ backend = "azurerm", account = "stother", container = "team-b", subscription_id = "00000000-0000-0000-0000-0000000000c5" }]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition = (
      length(output.workspace_identities["team-a"].state_access) == 1 &&
      endswith(output.workspace_identities["team-a"].state_access[0].scope, "/storageAccounts/ststate/blobServices/default/containers/tfstate") &&
      length(output.workspace_identities["team-b"].state_access) == 0
    )
    error_message = "the platform root grants state in its own subscription only"
  }
  assert {
    condition = (
      length(output.workspace_identities["team-a"].external_state) == 1 &&
      output.workspace_identities["team-a"].external_state[0].subscription_id == "00000000-0000-0000-0000-0000000000c5" &&
      output.workspace_identities["team-a"].external_state[0].account == "stother" &&
      output.workspace_identities["team-a"].external_state[0].role == "Storage Blob Data Reader" &&
      output.workspace_identities["team-b"].external_state[0].condition == null
    )
    error_message = "the location in another subscription is reported with its role, for the cross-subscription root"
  }
  # Word for word what deploy/crosssub/azure-state grants (its tests pin the
  # same text), and what this root grants for a prefix in its own subscription.
  assert {
    condition = (
      output.workspace_identities["team-a"].external_state[0].condition == output.workspace_identities["team-a"].state_access[0].condition &&
      output.workspace_identities["team-a"].external_state[0].condition == <<-EOT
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
    error_message = "the condition reported for another subscription is the one this root uses"
  }
  assert {
    condition = jsonencode(output.crosssub_inputs) == jsonencode({
      "00000000-0000-0000-0000-0000000000c5" = {
        subscription_id          = "00000000-0000-0000-0000-0000000000c5"
        tenant_id                = "00000000-0000-0000-0000-000000000000"
        platform_subscription_id = "00000000-0000-0000-0000-000000000000"
        state_locations = {
          team-a = [{ account = "stother", container = "tfstate", prefix = "team-a/" }]
          team-b = [{ account = "stother", container = "team-b", prefix = "" }]
        }
      }
    })
    error_message = "crosssub_inputs: per state subscription, the tenant, the platform's subscription, and each workspace's locations there"
  }
  # The runner checks a unit's state against every registered location,
  # wherever it is: the location reaches it as any other, with no field the
  # model doesn't have.
  assert {
    condition = (
      contains(jsondecode(module.workspace["team-b"].runner_environment.SPECPLAN_STATE_LOCATIONS), {
        cloud = "azure", backend = "azurerm", account = "stother", container = "team-b", bucket = null, prefix = "", workspace = "team-b"
      }) &&
      !strcontains(module.workspace["team-b"].runner_environment.SPECPLAN_STATE_LOCATIONS, "subscription")
    )
    error_message = "the runner gets the location in the model's form"
  }
}

# Naming the platform's own subscription is the same as naming none.
run "state_in_this_subscription_named_by_id_is_granted_here" {
  command = plan
  variables {
    workspaces = {
      team-a = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/", subscription_id = "00000000-0000-0000-0000-000000000000" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition     = length(output.workspace_identities["team-a"].state_access) == 1 && length(output.workspace_identities["team-a"].external_state) == 0 && output.crosssub_inputs == null
    error_message = "a location in the platform's subscription is granted by this root"
  }
}

run "all_state_here_needs_no_crosssub_root" {
  command = plan
  assert {
    condition     = output.crosssub_inputs == null && alltrue([for w in values(output.workspace_identities) : length(w.external_state) == 0])
    error_message = "by default there is nothing for deploy/crosssub/azure-state"
  }
}

run "a_malformed_state_subscription_is_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = { state_locations = [{ backend = "azurerm", account = "stother", container = "tfstate", prefix = "team-a/", subscription_id = "00000000-0000-0000-0000-0000000000C5" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "a_subscription_on_gcs_state_is_refused" {
  command = plan
  variables {
    gcp_state = { project_id = "example-project", project_number = "123456789012" }
    workspaces = {
      team-a = { state_locations = [{ backend = "gcs", bucket = "example-state", prefix = "team-a/", subscription_id = "00000000-0000-0000-0000-0000000000c5" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "overlapping_prefixes_are_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team/" }] }
      team-b = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team/b/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

# The ABAC condition matches blob names by string prefix, so "team-a" would
# also cover "team-a-old/" (another workspace's state): a prefix is empty or
# ends in "/", as the Plan API's model requires.
run "azurerm_prefix_must_end_in_slash" {
  command = plan
  variables {
    workspaces = {
      team-a = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "a_whole_container_cannot_be_shared" {
  command = plan
  variables {
    workspaces = {
      team-a = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate" }] }
      team-b = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-b/" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

# --- 4b: service-caller run slots -------------------------------------------------

run "service_cap_and_runner_limit_reach_the_api_and_jobs" {
  command = plan
  variables {
    rate_limits = { workspace_max_concurrent_runs = 6, service_max_concurrent_per_workspace = 5 }
  }
  assert {
    condition     = module.platform.api_settings.SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE == "5"
    error_message = "the cap reaches the API"
  }
  assert {
    condition     = module.workspace["team-a"].max_executions == 6 && module.workspace["team-b"].max_executions == 6
    error_message = "workspace_max_concurrent_runs is each runner job's max_executions"
  }
}

run "runner_jobs_default_to_ten_executions" {
  command = plan
  assert {
    condition     = module.workspace["team-a"].max_executions == 10
    error_message = "default runner limit"
  }
}

run "service_cap_must_leave_room_for_interactive_runs" {
  command = plan
  variables {
    rate_limits = { workspace_max_concurrent_runs = 3, service_max_concurrent_per_workspace = 3 }
  }
  expect_failures = [var.rate_limits]
}

run "service_cap_cannot_be_turned_off_from_the_root" {
  command = plan
  variables {
    rate_limits = { service_max_concurrent_per_workspace = 0 }
  }
  expect_failures = [var.rate_limits]
}

# --- 4f: plan policy -----------------------------------------------------------------

run "policy_blocking_reaches_every_runner_job" {
  command = plan
  variables {
    plan_policy_bundle = { blocking = true }
  }
  assert {
    condition     = alltrue([for ws in ["team-a", "team-b"] : module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_BLOCKING == "true"])
    error_message = "blocking must reach the runner (SPECPLAN_PLAN_POLICY_BLOCKING)"
  }
}

run "policy_does_not_block_by_default" {
  command = plan
  assert {
    condition     = module.workspace["team-a"].runner_environment.SPECPLAN_PLAN_POLICY_BLOCKING == "false"
    error_message = "policy failures are advisory by default"
  }
}

# The default (source = "starter") uploads nothing and grants nothing: the
# runners evaluate the policy in their image, as before.
run "starter_policy_uploads_and_grants_nothing" {
  command = plan
  assert {
    condition     = module.platform.plan_policy_archive == null && module.platform.plan_policy_access == null
    error_message = "no archive is uploaded and the deployer gets no blob role by default"
  }
  assert {
    condition = alltrue([for ws in ["team-a", "team-b"] :
      module.workspace[ws].policy_archive_access == null &&
      !contains(keys(module.workspace[ws].runner_environment), "SPECPLAN_PLAN_POLICY_ARCHIVE") &&
      !contains(keys(module.workspace[ws].runner_environment), "SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256")
    ])
    error_message = "by default no runner gets a read on a policy archive or its settings"
  }
}

# source = "archive": the archive is uploaded to the platform container under
# one fixed key, outside ws/ and content/, and every runner gets the key, the
# SHA-256, and a read of exactly that blob.
run "policy_archive_is_uploaded_and_reaches_every_runner" {
  # apply (mocked): Terraform leaves the role and scope IDs unknown at plan.
  command = apply
  variables {
    plan_policy_bundle = {
      source   = "archive"
      archive  = { path = "tests/fixtures/plan-policy.tar.gz", sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" }
      blocking = true
    }
  }
  assert {
    condition = (
      module.platform.plan_policy_access.blob.name == "policy/plan-policy.tar.gz" &&
      endswith(module.platform.plan_policy_access.blob.storage_container_id, "/containers/platform") &&
      module.platform.plan_policy_access.blob.source == "tests/fixtures/plan-policy.tar.gz" &&
      module.platform.plan_policy_access.blob.content_md5 == filemd5("tests/fixtures/plan-policy.tar.gz")
    )
    error_message = "the archive is uploaded to the platform container as policy/plan-policy.tar.gz, replaced when its bytes change"
  }
  assert {
    condition = (
      !startswith(module.platform.plan_policy_access.blob.name, "ws/") &&
      !startswith(module.platform.plan_policy_access.blob.name, "content/")
    )
    error_message = "the archive's key is outside every workspace prefix and the retention rule's prefixes"
  }
  assert {
    condition = (
      toset(module.platform.plan_policy_access.deployer_data_actions) == toset([
        "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read",
        "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/write",
        "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/delete",
      ]) &&
      strcontains(module.platform.plan_policy_access.deployer_condition, "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringEquals 'policy/plan-policy.tar.gz'") &&
      !strcontains(module.platform.plan_policy_access.deployer_condition, "StringStartsWith") &&
      !strcontains(module.platform.plan_policy_access.deployer_condition, "StringLike")
    )
    error_message = "the deployer may read, write, and delete the archive's one blob, and nothing else in platform storage"
  }
  assert {
    condition = alltrue([for ws in ["team-a", "team-b"] :
      module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_ARCHIVE == "policy/plan-policy.tar.gz" &&
      module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256 == "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" &&
      module.workspace[ws].runner_environment.SPECPLAN_PLAN_POLICY_BLOCKING == "true"
    ])
    error_message = "every runner gets the archive's key and SHA-256, and blocking"
  }
  assert {
    condition = (
      tolist(module.platform.plan_policy_access.runner_data_actions) == tolist(["Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"]) &&
      alltrue([for ws in ["team-a", "team-b"] :
        module.workspace[ws].policy_archive_access.role_definition_id == module.platform.plan_policy_archive.reader_role_definition_id &&
        endswith(module.workspace[ws].policy_archive_access.scope, "/blobServices/default/containers/platform") &&
        strcontains(module.workspace[ws].policy_archive_access.condition, "!(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'})") &&
        strcontains(module.workspace[ws].policy_archive_access.condition, "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringEquals 'policy/plan-policy.tar.gz'") &&
        !strcontains(module.workspace[ws].policy_archive_access.condition, "StringStartsWith") &&
        !strcontains(module.workspace[ws].policy_archive_access.condition, "StringLike") &&
        !strcontains(module.workspace[ws].policy_archive_access.condition, "Blob.List")
      ])
    )
    error_message = "each runner's grant is blob read only (no list, write, add, or delete), on exactly the archive's path"
  }
}

run "policy_archive_needs_a_sha256" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive", archive = { path = "tests/fixtures/plan-policy.tar.gz" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_sha256_must_be_lowercase_hex" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive", archive = { path = "tests/fixtures/plan-policy.tar.gz", sha256 = "7BA6A722093C3C75447D647452BD0A601461A84DED7EF94534B8C9A3C0FFA812" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_must_match_its_sha256" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive", archive = { path = "tests/fixtures/plan-policy.tar.gz", sha256 = "0000000000000000000000000000000000000000000000000000000000000000" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_must_exist" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive", archive = { path = "tests/fixtures/no-such-archive.tar.gz", sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_source_needs_an_archive" {
  command = plan
  variables {
    plan_policy_bundle = { source = "archive" }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_source_must_be_known" {
  command = plan
  variables {
    plan_policy_bundle = { source = "registry" }
  }
  expect_failures = [var.plan_policy_bundle]
}

run "policy_archive_is_refused_with_the_starter_source" {
  command = plan
  variables {
    plan_policy_bundle = { archive = { path = "tests/fixtures/plan-policy.tar.gz", sha256 = "7ba6a722093c3c75447d647452bd0a601461a84ded7ef94534b8c9a3c0ffa812" } }
  }
  expect_failures = [var.plan_policy_bundle]
}

# --- Settings that would do nothing are refused ----------------------------------

run "egress_destinations_are_refused" {
  command = plan
  variables {
    catalog = { egress_destinations = ["api.example.com"] }
  }
  expect_failures = [terraform_data.unsupported]
}

# --- Third-party credentials and run time limit -------------------------------------

run "tf_var_names_in_any_case_are_accepted" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { TF_VAR_db_password = "db-password", TF_VAR_Api-Key = "api-key", DATADOG_API_KEY = "dd" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  # Accepted, with the warning below.
  expect_failures = [check.third_party_credentials_as_tf_var]
}

# A credential mapped to TF_VAR_ is an input variable the submitted code can
# copy into output, so the plan warns and names each one.
run "a_tf_var_credential_is_warned_about" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { TF_VAR_db_password = "db-password", DATADOG_API_KEY = "dd" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [check.third_party_credentials_as_tf_var]
  assert {
    condition     = jsonencode(local.tf_var_credentials) == jsonencode(["team-a: TF_VAR_db_password (secret db-password)"])
    error_message = "the warning names the TF_VAR_ credential and only it: ${jsonencode(local.tf_var_credentials)}"
  }
}

# A provider's own environment variable is the recommended form: no warning.
run "a_provider_environment_credential_is_not_warned_about" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { DATADOG_API_KEY = "dd", MONGODB_ATLAS_PRIVATE_KEY = "atlas" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition     = length(local.tf_var_credentials) == 0
    error_message = "no warning without a TF_VAR_ credential"
  }
}

run "variables_that_steer_the_tools_are_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { TF_LOG = "a", HOME = "b", TF_CLI_ARGS_plan = "c", lower_case = "d", TF_VAR_ = "e" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

# A third-party credential is for a third-party provider. A long-lived cloud
# credential under one of the names the cloud providers and SDKs read (ARM_*,
# AZURE_*, GOOGLE_*, CLOUDSDK_*, GCE_*, AWS_*) would let a plan act as something
# other than its workspace's read-only identity. One name per run, so each
# prefix is shown to be refused on its own.
run "cloud_credential_variables_are_refused_arm" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { ARM_CLIENT_SECRET = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_azure" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { AZURE_CLIENT_SECRET = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_google" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { GOOGLE_APPLICATION_CREDENTIALS = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_cloudsdk" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { CLOUDSDK_AUTH_ACCESS_TOKEN = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_gce" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { GCE_METADATA_HOST = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_aws" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { AWS_SECRET_ACCESS_KEY = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

# The rest of the cloud authentication variables the runner refuses
# (internal/runner/lockdown.go ForbiddenCredential): managed identity and
# metadata endpoints, gcloud key files, and CI token-request variables. Each
# would point a tool's cloud authentication somewhere other than the plan
# identity, so each is refused on its own.
run "cloud_credential_variables_are_refused_msi" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { MSI_ENDPOINT = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_imds" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { IMDS_ENDPOINT = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_identity" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { IDENTITY_ENDPOINT = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_gcloud" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { GCLOUD_KEYFILE_JSON = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_actions_id_token" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { ACTIONS_ID_TOKEN_REQUEST_TOKEN = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_system_oidc" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { SYSTEM_OIDCREQUESTURI = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "cloud_credential_variables_are_refused_system_accesstoken" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        third_party_credentials = { SYSTEM_ACCESSTOKEN = "cloud-credential" }
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "run_timeout_is_whole_minutes_from_5_to_120" {
  command = plan
  variables {
    workspaces = {
      team-a = { state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }], run_timeout_minutes = 30.5 }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

# --- extra_read_actions (FR-010, FR-012) --------------------------------------------
#
# The allowlist in modules/read-actions. Each refused action would give the plan
# identity a key or SAS that can write state, or a write outright.

run "extra_read_actions_refuse_key_and_sas_actions" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        read_scopes     = ["00000000-0000-0000-0000-000000000000"]
        extra_read_actions = [
          "Microsoft.Storage/storageAccounts/listKeys/action",
          "Microsoft.Storage/storageAccounts/listAccountSas/action",
          "Microsoft.Storage/storageAccounts/listServiceSas/action",
        ]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.unsupported]
}

run "extra_read_actions_refuse_each_list_action_alone" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations    = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        read_scopes        = ["00000000-0000-0000-0000-000000000000"]
        extra_read_actions = ["Microsoft.Web/sites/config/list/action"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.unsupported]
}

run "extra_read_actions_refuse_wildcards_and_writes" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations    = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        read_scopes        = ["00000000-0000-0000-0000-000000000000"]
        extra_read_actions = ["Microsoft.Storage/*/read", "Microsoft.Storage/storageAccounts/write"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.unsupported]
}

run "extra_read_actions_accept_reads" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations    = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        read_scopes        = ["00000000-0000-0000-0000-000000000000"]
        extra_read_actions = ["Microsoft.Web/sites/read"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition     = module.workspace["team-a"].plan_reader_actions == ["Microsoft.Web/sites/read"]
    error_message = "an accepted read reaches the workspace's plan-reader role"
  }
}

# Granted only in the workspace's read_scopes: with none, the actions would
# grant nothing, so they are refused rather than silently dropped.
run "extra_read_actions_without_read_scopes_are_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations    = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        extra_read_actions = ["Microsoft.Web/sites/read"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.unsupported]
}

# Nothing enforces a per-workspace list, and the workspace record has no such
# field: refused, not dropped (contracts/deploy-variables.md).
run "module_source_allowlist_is_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations         = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        module_source_allowlist = ["git::https://example.com/modules.git"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.unsupported]
}

# The platform storage account (name "specplan": specplan + 6 random [a-z0-9])
# holds every run's inputs and output. A state location in it would give a
# workspace's runner a reader role there, so its name pattern is refused before
# the account exists.
run "the_platform_storage_account_is_never_state" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "specplanx7k2q9", container = "platform", prefix = "ws/" }]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [terraform_data.unsupported]
}

# Names that only look alike are accepted: another length, or another start.
run "accounts_with_similar_names_are_state" {
  command = plan
  variables {
    workspaces = {
      team-a = { state_locations = [{ backend = "azurerm", account = "specplanstate", container = "tfstate", prefix = "" }] }
      team-b = { state_locations = [{ backend = "azurerm", account = "specplanx7k2q90", container = "tfstate", prefix = "" }] }
      team-c = { state_locations = [{ backend = "azurerm", account = "stspecplanx7k2q9", container = "tfstate", prefix = "" }] }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition     = length(local.platform_account_locations) == 0
    error_message = "only the platform account's own form is refused: ${jsonencode(local.platform_account_locations)}"
  }
}

# --- Retention and the audit log copy (FR-021, FR-052, FR-056) ------------------------

run "retention_reaches_the_api_storage_and_audit_logs" {
  command = plan
  variables {
    retention              = { output_days = 7, audit_days = 400 }
    audit_log_daily_cap_gb = 2
  }
  assert {
    condition = (module.platform.api_settings.SPECPLAN_RETENTION_OUTPUT_DAYS == "7" &&
    module.platform.api_settings.SPECPLAN_RETENTION_AUDIT_DAYS == "400")
    error_message = "the API gets both periods, to remove old run and audit records"
  }
  assert {
    condition     = module.platform.logs.audit.retention_days == 400 && module.platform.logs.audit.daily_cap_gb == 2 && module.platform.logs.platform.daily_cap_gb == 1
    error_message = "the audit workspace keeps audit_days under its own cap"
  }
}

run "audit_retention_defaults_to_a_year" {
  command = plan
  assert {
    condition     = module.platform.logs.audit.retention_days == 365
    error_message = "audit logs are kept a year by default"
  }
}

run "audit_days_longer_than_log_analytics_keeps_are_refused" {
  command = plan
  variables {
    retention = { audit_days = 3650 }
  }
  expect_failures = [var.retention]
}

run "placeholder_images_are_reported" {
  command = plan
  assert {
    condition     = output.images_are_placeholders
    error_message = "the default images are placeholders"
  }
}

run "release_images_are_not_placeholders" {
  command = plan
  variables {
    images = {
      planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  assert {
    condition     = !output.images_are_placeholders
    error_message = "release images are not placeholders"
  }
}

# --- login_config -------------------------------------------------------------------

run "login_config_carries_the_catalog" {
  command = plan
  variables {
    catalog = { providers = ["hashicorp/azurerm"], module_sources = ["github.com/example"] }
  }
  assert {
    condition = jsonencode(output.login_config.catalog) == jsonencode({
      data_http_hosts       = []
      data_source_allowlist = []
      env_allowlist         = []
      module_sources        = ["github.com/example"]
      providers             = ["hashicorp/azurerm"]
    })
    error_message = "login_config.catalog is the approved catalog without egress_destinations"
  }
}

# catalog.data_source_allowlist (model.ApprovedCatalog's data_source_allowlist):
# empty by default, and wherever the catalog goes, it goes: the API, every
# runner, and the CLI's local source check.
run "data_source_allowlist_is_empty_by_default" {
  command = plan
  assert {
    condition = (
      length(jsondecode(module.platform.api_settings.SPECPLAN_CATALOG).data_source_allowlist) == 0 &&
      length(jsondecode(module.workspace["team-a"].runner_environment.SPECPLAN_CATALOG).data_source_allowlist) == 0 &&
      length(output.login_config.catalog.data_source_allowlist) == 0
    )
    error_message = "every data source type that returns stored content stays refused by default"
  }
}

run "data_source_allowlist_reaches_the_api_the_runners_and_the_cli" {
  command = plan
  variables {
    catalog = { data_source_allowlist = ["azurerm_key_vault_secret", "google_storage_bucket_object_content"] }
  }
  assert {
    condition = alltrue([for c in [
      jsondecode(module.platform.api_settings.SPECPLAN_CATALOG).data_source_allowlist,
      jsondecode(module.workspace["team-a"].runner_environment.SPECPLAN_CATALOG).data_source_allowlist,
      jsondecode(module.workspace["team-b"].runner_environment.SPECPLAN_CATALOG).data_source_allowlist,
      output.login_config.catalog.data_source_allowlist,
    ] : jsonencode(c) == jsonencode(["azurerm_key_vault_secret", "google_storage_bucket_object_content"])])
    error_message = "the API, both runners, and login_config carry the same allowlist"
  }
}

# The source check keeps its own rules for these two; listing them would be
# ignored, so it is refused.
run "data_source_allowlist_refuses_remote_state" {
  command = plan
  variables {
    catalog = { data_source_allowlist = ["terraform_remote_state"] }
  }
  expect_failures = [var.catalog]
}

run "data_source_allowlist_refuses_what_is_not_a_type_name" {
  command = plan
  variables {
    catalog = { data_source_allowlist = ["data.azurerm_key_vault_secret.x"] }
  }
  expect_failures = [var.catalog]
}

run "policy_sources_other_than_starter_and_archive_are_refused" {
  command = plan
  variables {
    plan_policy_bundle = { source = "oci://example.com/policy:1", blocking = true }
  }
  expect_failures = [var.plan_policy_bundle]
}

# --- Image mirror -------------------------------------------------------------

run "mirror_serves_both_images" {
  command = apply
  variables {
    image_mirror = true
    images = {
      planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  assert {
    condition     = module.platform.images.runner == "crspecplanabc123.azurecr.io/mirror/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    error_message = "the runner image is pulled through the mirror, by the same digest"
  }
  assert {
    condition     = module.platform.image_registry.server == "crspecplanabc123.azurecr.io"
    error_message = "workspace jobs pull from the mirror with their identity"
  }
}

run "mirror_and_image_registry_are_refused_together" {
  command = plan
  variables {
    image_mirror = true
    images = {
      planapi = "mine.azurecr.io/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "mine.azurecr.io/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
    image_registry = {
      server = "mine.azurecr.io"
      id     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/mine"
    }
  }
  expect_failures = [terraform_data.unsupported]
}

# --- Images by digest (FR-054) ---------------------------------------------------------
#
# A tag can be moved to other content after it was reviewed; a digest can't.
# Each image is refused by tag, with or without the other by digest.

run "a_plan_api_image_by_tag_is_refused" {
  command = plan
  variables {
    images = {
      planapi = "ghcr.io/example/specplan/planapi:v1.2.3"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  expect_failures = [var.images]
}

run "a_runner_image_by_tag_is_refused" {
  command = plan
  variables {
    images = {
      planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "ghcr.io/example/specplan/runner:latest"
    }
  }
  expect_failures = [var.images]
}

# A digest that is too short to be one, after a tag.
run "an_image_with_a_truncated_digest_is_refused" {
  command = plan
  variables {
    images = {
      planapi = "ghcr.io/example/specplan/planapi:v1.2.3@sha256:1111"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  expect_failures = [var.images]
}

# --- Subscription and tenant IDs are GUIDs ----------------------------------------------
#
# 36 characters of hexadecimal digits and hyphens are not a GUID: the IDs are
# written into scopes and compared with the platform's own, so their shape is
# checked, not their length.

run "a_subscription_id_that_is_not_a_guid_is_refused" {
  command = plan
  variables {
    subscription_id = "------------------------------------"
  }
  expect_failures = [var.subscription_id]
}

run "a_subscription_id_with_misplaced_hyphens_is_refused" {
  command = plan
  variables {
    subscription_id = "0000000000000000-0000-0000-0000-0000"
  }
  expect_failures = [var.subscription_id]
}

run "a_tenant_id_that_is_not_a_guid_is_refused" {
  command = plan
  variables {
    tenant_id = "0000-00000000-0000-0000-000000000000"
  }
  expect_failures = [var.tenant_id]
}

run "a_read_scope_subscription_that_is_not_a_guid_is_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        read_scopes     = ["11111111111111111111-1111-1111-1111-111"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "a_read_scope_path_whose_subscription_is_not_a_guid_is_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        read_scopes     = ["/subscriptions/------------------------------------/resourceGroups/rg-payments"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

# A management group contains the platform's subscription, and so the
# platform's own resource group and its logs.
run "a_management_group_read_scope_is_refused" {
  command = plan
  variables {
    workspaces = {
      team-a = {
        state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
        read_scopes     = ["/providers/Microsoft.Management/managementGroups/platform"]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  expect_failures = [var.workspaces]
}

run "an_image_registry_whose_subscription_is_not_a_guid_is_refused" {
  command = plan
  variables {
    images = {
      planapi = "mine.azurecr.io/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "mine.azurecr.io/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
    image_registry = {
      server = "mine.azurecr.io"
      id     = "/subscriptions/------------------------------------/resourceGroups/rg/providers/Microsoft.ContainerRegistry/registries/mine"
    }
  }
  expect_failures = [var.image_registry]
}

# --- Budget (optional) ---------------------------------------------------------------------

run "no_budget_by_default" {
  command = plan
  assert {
    condition     = module.platform.budget == null
    error_message = "no budget unless one is configured"
  }
}

run "a_configured_budget_reaches_the_platform" {
  command = plan
  variables {
    budget = { monthly_amount = 40, alert_emails = ["ops@example.com"] }
  }
  assert {
    condition     = jsonencode(module.platform.budget) == jsonencode({ name = "specplan-monthly", monthly_amount = 40, alert_emails = ["ops@example.com"] })
    error_message = "the configured budget must be created by the platform module: ${jsonencode(module.platform.budget)}"
  }
}

# --- The runner's blob role ------------------------------------------------------------------

# Every workspace is handed the platform's custom runner role (blob read and
# add only; modules/azure-platform, roles.tf), which modules/azure-workspace
# assigns with its per-workspace condition. Without a plan policy archive it is
# the only role definition the platform module creates, so the mocked ID can
# come from nowhere else.
run "workspaces_get_the_platforms_custom_runner_blob_role" {
  # Apply against the mocks, so that the role's ID is known.
  command = apply
  assert {
    condition = (
      module.platform.plan_policy_archive == null &&
      module.platform.runner_blob_role_definition_id == "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000f1" &&
      local.workspace_platform.runner_blob_role_definition_id == module.platform.runner_blob_role_definition_id
    )
    error_message = "the workspace modules must be given the platform's custom runner blob role: ${local.workspace_platform.runner_blob_role_definition_id}"
  }
}
