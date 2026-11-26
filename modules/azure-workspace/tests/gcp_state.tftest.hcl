# GCP state from the Azure host (spec US4), offline with mocked providers:
# `tofu test` or `terraform test` in modules/azure-workspace.
#
# The module grants nothing in GCP; deploy/crosscloud/azure-host-gcp-state does.
# These tests prove what the runner is told (names only, no credential), which
# names the cross-cloud root gets, and that a gcs location never turns into an
# Azure role. That Google and Entra then accept the federation is proven against
# real accounts (docs/spikes/azure-to-gcp.md).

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
  workspace       = "mixed"
  profile         = "minimal"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  runner_image    = "example.com/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"
  catalog         = {}
  tags            = { app = "specplan" }
  config = {
    state_locations = [
      { backend = "azurerm", account = "state", container = "tfstate", prefix = "mixed/" },
      { backend = "gcs", bucket = "gcp-state", prefix = "mixed/" },
    ]
  }
  gcp_state = { project_id = "example-project", project_number = "123456789012" }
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
    stores                         = { blobs = "b", dispatch = "d", secrets = "s", tenant = "00000000-0000-0000-0000-00000000000a", subscription = "00000000-0000-0000-0000-000000000000" }
  }
}

run "runner_gets_the_federation_by_name_only" {
  # Apply against the mocks so the identity's principal ID is known.
  command = apply

  assert {
    condition = jsondecode(output.runner_environment["SPECPLAN_GCP_FEDERATION"]) == {
      audience        = "api://00000000-0000-0000-0000-00000000000a/specplan-gcp-abc123"
      provider        = "//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/specplan-az-abc123/providers/entra"
      service_account = "specplan-xc-mixed@example-project.iam.gserviceaccount.com"
    }
    error_message = "the runner must get the audience, the provider, and its service account, derived from the deployment's name and suffix"
  }
  assert {
    condition     = length([for k, v in output.runner_environment : k if can(regex("(?i)(secret|password|private_key|credentials?_json|access_key)", k))]) == 0 && !can(regex("(?i)(private_key|client_secret|BEGIN)", output.runner_environment["SPECPLAN_GCP_FEDERATION"]))
    error_message = "no key or secret may reach the runner"
  }
  assert {
    condition = output.gcp_federation == {
      principal_id       = "00000000-0000-0000-0000-000000000001"
      service_account_id = "specplan-xc-mixed"
      service_account    = "specplan-xc-mixed@example-project.iam.gserviceaccount.com"
      audience           = "api://00000000-0000-0000-0000-00000000000a/specplan-gcp-abc123"
      pool_id            = "specplan-az-abc123"
      provider_id        = "entra"
      state_locations    = [{ bucket = "gcp-state", prefix = "mixed/" }]
    }
    error_message = "the cross-cloud root must get this workspace's identity, service account, and gcs locations only"
  }
  # The gcs location is in the workspace record and the runner's locations, so
  # the location rule admits its units, but it gets no Azure role.
  assert {
    condition     = keys(azurerm_role_assignment.state) == ["state/tfstate/mixed/"]
    error_message = "only the azurerm location gets an Azure state role"
  }
  assert {
    condition     = [for l in jsondecode(output.runner_environment["SPECPLAN_STATE_LOCATIONS"]) : l.cloud] == ["azure", "gcp"]
    error_message = "the runner's registered locations must include both clouds"
  }
}

run "no_federation_without_gcs_state" {
  command = plan
  variables {
    config = { state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "mixed/" }] }
  }
  assert {
    condition     = !contains(keys(output.runner_environment), "SPECPLAN_GCP_FEDERATION") && output.gcp_federation == null
    error_message = "a workspace with azurerm state only gets no GCP settings"
  }
}

run "no_federation_without_gcp_state" {
  command = plan
  variables {
    gcp_state = null
  }
  assert {
    condition     = !contains(keys(output.runner_environment), "SPECPLAN_GCP_FEDERATION") && output.gcp_federation == null
    error_message = "without gcp_state the runner gets no GCP settings (deploy/azure refuses the combination)"
  }
}

run "long_names_give_a_valid_service_account_id" {
  command = plan
  variables {
    name      = "platform-sixteen"
    workspace = "a-very-long-workspace-name-for-tests"
  }
  assert {
    condition     = can(regex("^[a-z][a-z0-9-]{4,28}[a-z0-9]$", jsondecode(output.runner_environment["SPECPLAN_GCP_FEDERATION"]).service_account == "" ? "" : split("@", jsondecode(output.runner_environment["SPECPLAN_GCP_FEDERATION"]).service_account)[0]))
    error_message = "service account IDs are 6-30 characters"
  }
  assert {
    condition     = length(split("/", jsondecode(output.runner_environment["SPECPLAN_GCP_FEDERATION"]).provider)[8]) <= 32
    error_message = "pool IDs are at most 32 characters"
  }
}

run "gcs_prefix_must_be_a_folder" {
  command = plan
  variables {
    config = { state_locations = [{ backend = "gcs", bucket = "gcp-state", prefix = "mixed" }] }
  }
  expect_failures = [terraform_data.gcp_state]
}

run "gcs_location_needs_a_bucket_only" {
  command = plan
  variables {
    config = { state_locations = [{ backend = "gcs", bucket = "gcp-state", account = "state", prefix = "mixed/" }] }
  }
  expect_failures = [terraform_data.gcp_state]
}

run "gcp_state_must_be_well_formed" {
  command = plan
  variables {
    gcp_state = { project_id = "Example Project", project_number = "0123" }
  }
  expect_failures = [var.gcp_state]
}
