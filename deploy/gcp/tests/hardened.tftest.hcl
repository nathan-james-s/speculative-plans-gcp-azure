# The profile switch in deploy/gcp, offline with mocked providers. The minimal
# profile (the default) must plan exactly as before; the hardened profile adds
# modules/gcp-hardened and refuses settings that would leave a gap or lock the
# deployer out.

mock_provider "google" {
  mock_data "google_project" {
    defaults = {
      number          = "123456789012"
      billing_account = "000000-000000-000000"
    }
  }
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }
  mock_data "google_client_openid_userinfo" {
    defaults = { email = "deployer@example-project.iam.gserviceaccount.com" }
  }
  mock_data "google_project_iam_policy" {
    defaults = {
      policy_data = "{\"bindings\":[{\"role\":\"roles/owner\",\"members\":[\"serviceAccount:deployer@example-project.iam.gserviceaccount.com\"]}]}"
    }
  }
  mock_data "google_project_service" {
    defaults = { id = "example-project/enabled" }
  }
  mock_resource "google_service_account" {
    defaults = {
      email  = "sa@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_compute_network" {
    defaults = { id = "projects/example-project/global/networks/specplan-vpc" }
  }
}

mock_provider "random" {}
mock_provider "time" {}

variables {
  project_id = "example-project"
  region     = "us-central1"
  workspaces = {
    ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }] }
  }
}

run "minimal_is_the_default_and_adds_nothing" {
  command = plan
  assert {
    condition     = var.profile == "minimal" && length(module.hardened) == 0
    error_message = "minimal is the default and creates no hardened resource"
  }
  assert {
    condition     = jsonencode(local.platform_catalog) == jsonencode(var.catalog)
    error_message = "on minimal the runners and the API get the catalog unchanged"
  }
  assert {
    condition     = module.platform.workspace_inputs.profile == "minimal" && module.platform.api_settings.SPECPLAN_PROFILE == "minimal"
    error_message = "runners and the API are told minimal"
  }
}

run "hardened_adds_the_proxy_with_the_catalog_names" {
  command = plan
  variables {
    profile  = "hardened"
    catalog  = { egress_destinations = ["registry.example.org", "api.example.com"] }
    hardened = { restrict_platform_storage = false }
  }
  assert {
    condition     = length(module.hardened) == 1
    error_message = "hardened adds modules/gcp-hardened"
  }
  assert {
    condition     = module.hardened[0].allowlist.runner == tolist(["api.example.com", "registry.example.org"])
    error_message = "runners get exactly the catalog's names"
  }
  assert {
    condition     = module.hardened[0].allowlist.api == tolist(["accounts.google.com"])
    error_message = "the API gets only its token issuer (no GitHub repositories are trusted)"
  }
  assert {
    condition     = module.platform.workspace_inputs.catalog.egress_destinations == tolist(["api.example.com", "registry.example.org"])
    error_message = "the runners' SPECPLAN_CATALOG lists the effective allowlist"
  }
  assert {
    condition     = module.platform.workspace_inputs.profile == "hardened"
    error_message = "runners are told hardened"
  }
  # The proxy is on the API's way out, never on a request's way in: Cloud
  # Run's front end is still the only hop that appends to X-Forwarded-For.
  assert {
    condition     = module.platform.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS == "1"
    error_message = "the hardened profile adds no proxy in front of the API"
  }
  # One figure everywhere (docs/cost.md): the proxy's 10.16 USD plus the
  # minimal profile's fixed charge, about 10.4 USD a month at list price.
  assert {
    condition     = strcontains(output.estimated_idle_cost, "about 10.4 USD a month at list price") && strcontains(output.estimated_idle_cost, "10.16 USD") && !strcontains(output.estimated_idle_cost, "10.4-11")
    error_message = "estimated_idle_cost: ${output.estimated_idle_cost}"
  }
}

run "github_callers_add_their_issuer_for_the_api_only" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    trusted_github_repositories = [
      { owner_id = "1234567", repository_id = "89012345", workspace = "ws-a", operations = ["plan"] },
    ]
  }
  assert {
    condition     = module.hardened[0].allowlist.api == tolist(["accounts.google.com", "token.actions.githubusercontent.com"])
    error_message = "the API may fetch GitHub's keys"
  }
  assert {
    condition     = length(module.hardened[0].allowlist.runner) == 0
    error_message = "runners get nothing they were not given"
  }
}

run "azure_state_adds_its_names_for_runners" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    workspaces = {
      mixed = { state_locations = [
        { backend = "gcs", bucket = "state", prefix = "mixed/" },
        { backend = "azurerm", account = "stexample", container = "tfstate" },
      ] }
    }
    azure_state = {
      tenant_id       = "00000000-0000-0000-0000-000000000001"
      subscription_id = "00000000-0000-0000-0000-000000000002"
      client_ids      = { mixed = "00000000-0000-0000-0000-000000000003" }
    }
  }
  assert {
    condition     = module.hardened[0].allowlist.runner == tolist(["login.microsoftonline.com", "management.azure.com", "stexample.blob.core.windows.net"])
    error_message = "Entra, Resource Manager, and the state account's blob endpoint, nothing wider"
  }
}

run "egress_destinations_need_hardened" {
  command = plan
  variables {
    catalog = { egress_destinations = ["api.example.com"] }
  }
  expect_failures = [terraform_data.validation]
}

# Each malformed or pointless name is refused on its own.
run "egress_destination_wildcard_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "*.example.com"] }
  }
  expect_failures = [terraform_data.validation]
}

run "egress_destination_ip_address_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "1.1.1.1"] }
  }
  expect_failures = [terraform_data.validation]
}

run "egress_destination_port_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "example.com:443"] }
  }
  expect_failures = [terraform_data.validation]
}

run "egress_destination_google_api_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "storage.googleapis.com"] }
  }
  expect_failures = [terraform_data.validation]
}

run "egress_destination_internal_name_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "metadata.google.internal"] }
  }
  expect_failures = [terraform_data.validation]
}

run "egress_destination_upper_case_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "Example.com"] }
  }
  expect_failures = [terraform_data.validation]
}

run "egress_destination_scheme_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "https://example.com"] }
  }
  expect_failures = [terraform_data.validation]
}

run "egress_destination_single_label_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = false }
    catalog  = { egress_destinations = ["api.example.com", "localhost"] }
  }
  expect_failures = [terraform_data.validation]
}

run "hardened_settings_are_refused_on_minimal" {
  command = plan
  variables {
    hardened = { restrict_platform_storage = true }
  }
  expect_failures = [terraform_data.validation]
}

run "audit_protection_is_refused_off_on_minimal" {
  command = plan
  variables {
    hardened = { protect_audit_data = false }
  }
  expect_failures = [terraform_data.validation]
}

# The bucket's IP filter needs a role Owner lacks and has not run on a real
# deployment, so a default hardened apply by an Owner leaves the bucket
# unfiltered and asks for no extra role.
run "hardened_default_needs_no_role_beyond_owner" {
  command = plan
  variables {
    profile = "hardened"
  }
  assert {
    condition     = var.hardened.restrict_platform_storage == false && module.platform.storage_ip_filter == null
    error_message = "restrict_platform_storage is an opt-in: off by default, and the bucket gets no IP filter"
  }
  assert {
    condition     = length(module.hardened) == 1
    error_message = "the rest of the hardened profile still applies"
  }
}

run "storage_ranges_without_the_restriction_are_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { storage_allowed_cidrs = ["203.0.113.7/32"] }
  }
  expect_failures = [terraform_data.validation]
}

# The bucket's IP filter would lock out the deployer's next plan unless it
# reaches Cloud Storage from a listed range.
run "storage_restriction_needs_the_deployers_ranges" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = true }
  }
  expect_failures = [terraform_data.validation]
}

run "the_whole_internet_is_not_a_range" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = true, storage_allowed_cidrs = ["0.0.0.0/0"] }
  }
  expect_failures = [terraform_data.validation]
}

# Owner lacks storage.buckets.setIpFilter (measured): the preflight names the
# missing role before anything is created.
run "storage_restriction_needs_storage_admin" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = true, storage_allowed_cidrs = ["203.0.113.7/32"] }
  }
  expect_failures = [terraform_data.validation]
}

run "storage_restriction_with_storage_admin_plans" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { restrict_platform_storage = true, storage_allowed_cidrs = ["203.0.113.7/32"] }
  }
  override_data {
    target = data.google_project_iam_policy.this
    values = {
      policy_data = "{\"bindings\":[{\"role\":\"roles/owner\",\"members\":[\"serviceAccount:deployer@example-project.iam.gserviceaccount.com\"]},{\"role\":\"roles/storage.admin\",\"members\":[\"serviceAccount:deployer@example-project.iam.gserviceaccount.com\"]}]}"
    }
  }
  assert {
    condition     = length(module.hardened) == 1
    error_message = "with roles/storage.admin the restricted profile plans"
  }
  assert {
    condition     = module.platform.storage_ip_filter.public_cidrs == tolist(["203.0.113.7/32"]) && length(module.platform.storage_ip_filter.vpc_ranges) == 2
    error_message = "the opt-in filters the bucket to the runner and API subnets and the listed range"
  }
}

# --- Audit data and destroy ----------------------------------------------------------
#
# Hardened: a plan that would delete the records, the platform bucket, or the
# audit log copy is refused at plan time (a prevent_destroy marker in
# modules/gcp-platform), and each of the three also refuses its own delete,
# until the marker is removed from state and hardened.protect_audit_data is
# turned off and applied. Minimal: one destroy removes everything.

run "minimal_is_destroyable" {
  command = plan
  assert {
    condition = jsonencode(module.platform.destroy_protection) == jsonencode({
      audit_log_deletion_policy     = "DELETE"
      platform_bucket_force_destroy = true
      records_delete_protection     = "DELETE_PROTECTION_DISABLED"
      refused_at_plan_time          = false
    })
    error_message = "minimal: ${jsonencode(module.platform.destroy_protection)}"
  }
}

run "hardened_protects_audit_data_from_destroy" {
  command = plan
  variables {
    profile = "hardened"
  }
  assert {
    condition = jsonencode(module.platform.destroy_protection) == jsonencode({
      audit_log_deletion_policy     = "PREVENT"
      platform_bucket_force_destroy = false
      records_delete_protection     = "DELETE_PROTECTION_ENABLED"
      refused_at_plan_time          = true
    })
    error_message = "hardened: ${jsonencode(module.platform.destroy_protection)}"
  }
}

run "hardened_protection_can_be_turned_off_before_a_destroy" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { protect_audit_data = false }
  }
  assert {
    condition = jsonencode(module.platform.destroy_protection) == jsonencode({
      audit_log_deletion_policy     = "DELETE"
      platform_bucket_force_destroy = true
      records_delete_protection     = "DELETE_PROTECTION_DISABLED"
      refused_at_plan_time          = false
    })
    error_message = "protect_audit_data = false: ${jsonencode(module.platform.destroy_protection)}"
  }
}
