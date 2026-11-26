# Azure state from the GCP host (spec US4), offline with mocked providers:
# `tofu test` or `terraform test` in modules/gcp-workspace.
#
# The module grants nothing in Azure; deploy/crosscloud/gcp-host-azure-state
# does. These tests prove what the runner is told (names only, no credential),
# what the cross-cloud root gets, and that an azurerm location never turns into
# a GCP grant. That Entra then accepts the federation is proven against real
# accounts (docs/spikes/gcp-to-azure.md).

mock_provider "google" {
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }
  mock_resource "google_service_account" {
    defaults = {
      email     = "specplan-ws-mixed@example-project.iam.gserviceaccount.com"
      member    = "serviceAccount:specplan-ws-mixed@example-project.iam.gserviceaccount.com"
      unique_id = "109876543210987654321"
    }
  }
  mock_resource "google_cloud_run_v2_job" {
    defaults = {
      id = "projects/example-project/locations/us-central1/jobs/specplan-ws-mixed"
    }
  }
}

mock_provider "time" {}

variables {
  platform = {
    project_id     = "example-project"
    region         = "us-central1"
    name           = "specplan"
    profile        = "minimal"
    labels         = { app = "specplan" }
    runner_image   = "example.invalid/runner:test"
    catalog        = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [] }
    bucket         = "platform-bucket"
    database       = "specplan"
    network        = "projects/example-project/global/networks/runner"
    subnetwork     = "projects/example-project/regions/us-central1/subnetworks/runner"
    runner_tag     = "specplan-runner"
    api_member     = "serviceAccount:api@example-project.iam.gserviceaccount.com"
    secrets_parent = "projects/example-project"
  }
  workspace             = "mixed"
  base_read_permissions = ["storage.buckets.get"]
  state_locations = [
    { backend = "gcs", bucket = "gcp-state", prefix = "mixed/" },
    { backend = "azurerm", account = "state", container = "tfstate", prefix = "mixed/" },
  ]
  azure_state = {
    tenant_id       = "00000000-0000-0000-0000-00000000000a"
    subscription_id = "00000000-0000-0000-0000-00000000000b"
    client_id       = "00000000-0000-0000-0000-00000000000c"
  }
}

run "runner_gets_its_azure_identity_by_name_only" {
  # Apply against the mocks so the service account's unique ID is known.
  command = apply

  assert {
    condition = jsondecode(output.runner_environment["SPECPLAN_AZURE_FEDERATION"]) == {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      client_id       = "00000000-0000-0000-0000-00000000000c"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
    }
    error_message = "the runner must get its Azure plan identity's tenant, client ID, and subscription"
  }
  assert {
    condition     = length([for k, v in output.runner_environment : k if can(regex("(?i)(secret|password|private_key|access_key|certificate)", k))]) == 0
    error_message = "no key or secret may reach the runner"
  }
  assert {
    condition = output.azure_federation == {
      subject         = "109876543210987654321"
      service_account = "specplan-ws-mixed@example-project.iam.gserviceaccount.com"
      state_locations = [{ account = "state", container = "tfstate", prefix = "mixed/" }]
    }
    error_message = "the cross-cloud root must get the service account's unique ID (the token's sub) and only the azurerm locations"
  }
  assert {
    condition     = keys(google_storage_managed_folder_iam_member.state) == ["gcp-state/mixed/"] && length(google_storage_bucket_iam_member.state) == 0
    error_message = "only the gcs location gets a GCP grant"
  }
  assert {
    condition     = [for l in jsondecode(output.runner_environment["SPECPLAN_STATE_LOCATIONS"]) : l.cloud] == ["gcp", "azure"]
    error_message = "the runner's registered locations must include both clouds"
  }
}

run "no_identity_before_the_crosscloud_root" {
  command = plan
  variables {
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-00000000000a"
      subscription_id = "00000000-0000-0000-0000-00000000000b"
    }
  }
  # A warning in a plan; the runner gets no Azure settings yet.
  expect_failures = [check.azure_state_bound]
}

run "no_azure_settings_without_azurerm_state" {
  command = plan
  variables {
    state_locations = [{ backend = "gcs", bucket = "gcp-state", prefix = "mixed/" }]
  }
  assert {
    condition     = !contains(keys(output.runner_environment), "SPECPLAN_AZURE_FEDERATION") && output.azure_federation == null
    error_message = "a workspace with gcs state only gets no Azure settings"
  }
}

run "azurerm_prefix_with_a_quote_is_refused" {
  command = plan
  variables {
    state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "mixed/' OR 'x/" }]
  }
  expect_failures = [terraform_data.azure_state]
}

# The ABAC condition matches by string prefix, so "mixed" would also cover
# "mixed-old/": a prefix is empty or ends in "/".
run "azurerm_prefix_without_trailing_slash_is_refused" {
  command = plan
  variables {
    state_locations = [{ backend = "azurerm", account = "state", container = "tfstate", prefix = "mixed" }]
  }
  expect_failures = [var.state_locations]
}

run "azure_state_ids_must_be_guids" {
  command = plan
  variables {
    azure_state = { tenant_id = "contoso.onmicrosoft.com", subscription_id = "00000000-0000-0000-0000-00000000000b", client_id = "x" }
  }
  expect_failures = [var.azure_state]
}
