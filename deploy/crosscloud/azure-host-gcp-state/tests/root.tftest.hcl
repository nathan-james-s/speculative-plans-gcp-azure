# deploy/crosscloud/azure-host-gcp-state offline, with mocked providers:
# `tofu test` or `terraform test` in this directory. These tests prove what the
# root asks Entra and Google for: an audience only assigned runner identities can
# get a token for, a pool that trusts that tenant and audience only, one subject
# per service account, and read-only state and refresh grants. That Entra and
# Google then behave as asked is proven against real accounts
# (docs/spikes/azure-to-gcp.md).

mock_provider "google" {
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }
  mock_resource "google_service_account" {
    defaults = {
      name   = "projects/example-project/serviceAccounts/specplan-xc-team@example-project.iam.gserviceaccount.com"
      email  = "specplan-xc-team@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-xc-team@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_project_iam_custom_role" {
    defaults = { id = "projects/example-project/roles/specplan_xc_team_a" }
  }
}

mock_provider "azuread" {
  mock_data "azuread_client_config" {
    defaults = {
      tenant_id = "00000000-0000-0000-0000-00000000000a"
      object_id = "00000000-0000-0000-0000-0000000000d1"
    }
  }
  mock_resource "azuread_application" {
    defaults = { client_id = "00000000-0000-0000-0000-0000000000c1" }
  }
  mock_resource "azuread_service_principal" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000c2" }
  }
}

mock_provider "random" {
  mock_resource "random_uuid" {
    defaults = { result = "00000000-0000-0000-0000-0000000000e1" }
  }
}
mock_provider "time" {}

variables {
  crosscloud_inputs = {
    name           = "specplan"
    tenant_id      = "00000000-0000-0000-0000-00000000000a"
    project_id     = "example-project"
    project_number = "123456789012"
    audience       = "api://00000000-0000-0000-0000-00000000000a/specplan-gcp-abc123"
    pool_id        = "specplan-az-abc123"
    provider_id    = "entra"
    workspaces = {
      team-a = {
        principal_id       = "00000000-0000-0000-0000-0000000000a1"
        service_account_id = "specplan-xc-team-a"
        state_locations    = [{ bucket = "shared-state", prefix = "team-a/" }]
      }
      team-b = {
        principal_id       = "00000000-0000-0000-0000-0000000000b1"
        service_account_id = "specplan-xc-team-b"
        state_locations    = [{ bucket = "shared-state", prefix = "team-b/" }, { bucket = "team-b-only", prefix = "" }]
      }
    }
  }
  read_scopes = { team-a = ["workload-project"] }
}

run "only_assigned_runner_identities_get_the_audience" {
  command = plan

  assert {
    condition     = azuread_application.audience.identifier_uris == toset(["api://00000000-0000-0000-0000-00000000000a/specplan-gcp-abc123"])
    error_message = "the application's ID URI must be the audience the runners request"
  }
  assert {
    condition     = azuread_service_principal.audience.app_role_assignment_required == true
    error_message = "assignment must be required, so unassigned identities get no token (FR-057)"
  }
  assert {
    condition     = [for r in azuread_application.audience.app_role : r.allowed_member_types] == [toset(["Application"])]
    error_message = "the runner role is for applications (managed identities) only"
  }
  assert {
    condition     = { for k, a in azuread_app_role_assignment.runner : k => a.principal_object_id } == { team-a = "00000000-0000-0000-0000-0000000000a1", team-b = "00000000-0000-0000-0000-0000000000b1" }
    error_message = "exactly the workspaces' managed identities are assigned"
  }
  assert {
    condition     = length(azuread_application.audience.password) == 0
    error_message = "the audience application has no secret"
  }
}

run "the_pool_trusts_one_tenant_and_one_audience" {
  command = plan

  assert {
    condition     = google_iam_workload_identity_pool_provider.entra.oidc[0].issuer_uri == "https://sts.windows.net/00000000-0000-0000-0000-00000000000a/"
    error_message = "the provider must trust the tenant's v1 issuer, exactly as in the tokens"
  }
  assert {
    condition     = tolist(google_iam_workload_identity_pool_provider.entra.oidc[0].allowed_audiences) == tolist(["api://00000000-0000-0000-0000-00000000000a/specplan-gcp-abc123"])
    error_message = "the provider must accept the audience application only"
  }
  assert {
    condition     = length(google_iam_workload_identity_pool_provider.entra.attribute_mapping) == 1 && google_iam_workload_identity_pool_provider.entra.attribute_mapping["google.subject"] == "assertion.sub"
    error_message = "the subject is the managed identity's object ID"
  }
  assert {
    condition = (
      strcontains(google_iam_workload_identity_pool_provider.entra.attribute_condition, "'runner' in assertion.roles") &&
      strcontains(google_iam_workload_identity_pool_provider.entra.attribute_condition, "'00000000-0000-0000-0000-0000000000a1'") &&
      strcontains(google_iam_workload_identity_pool_provider.entra.attribute_condition, "'00000000-0000-0000-0000-0000000000b1'")
    )
    error_message = "the provider must also require the runner role and a known runner identity"
  }
  assert {
    condition     = google_iam_workload_identity_pool.entra.workload_identity_pool_id == "specplan-az-abc123" && google_iam_workload_identity_pool_provider.entra.workload_identity_pool_provider_id == "entra"
    error_message = "the pool and provider IDs must be the ones the runners use"
  }
}

run "one_subject_per_service_account" {
  command = plan

  assert {
    condition = { for k, m in google_service_account_iam_member.federation : k => [m.role, m.member] } == {
      team-a = ["roles/iam.workloadIdentityUser", "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/specplan-az-abc123/subject/00000000-0000-0000-0000-0000000000a1"]
      team-b = ["roles/iam.workloadIdentityUser", "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/specplan-az-abc123/subject/00000000-0000-0000-0000-0000000000b1"]
    }
    error_message = "each service account trusts exactly its workspace's managed identity, never the whole pool"
  }
  assert {
    condition     = { for k, s in google_service_account.plan : k => s.account_id } == { team-a = "specplan-xc-team-a", team-b = "specplan-xc-team-b" }
    error_message = "the service account IDs must be the ones the runners use"
  }
}

run "state_is_read_only_and_scoped" {
  command = plan

  assert {
    condition = { for k, f in google_storage_managed_folder.state : k => [f.bucket, f.name] } == {
      "team-a|shared-state/team-a/" = ["shared-state", "team-a/"]
      "team-b|shared-state/team-b/" = ["shared-state", "team-b/"]
    }
    error_message = "each prefix is a managed folder"
  }
  assert {
    condition     = alltrue([for m in google_storage_managed_folder_iam_member.state : m.role == "roles/storage.objectViewer"]) && alltrue([for m in google_storage_bucket_iam_member.state : m.role == "roles/storage.objectViewer"])
    error_message = "object viewer only: no create, so no state write and no lock (Principle I)"
  }
  assert {
    condition     = keys(google_storage_bucket_iam_member.state) == ["team-b|team-b-only/"]
    error_message = "only a whole-bucket location gets a bucket grant"
  }
}

run "refresh_reads_come_from_the_allowlist" {
  command = plan
  variables {
    extra_read_actions = { team-a = ["compute.instances.list"] }
  }
  assert {
    condition     = keys(google_project_iam_custom_role.reader) == ["team-a|workload-project"] && contains(google_project_iam_custom_role.reader["team-a|workload-project"].permissions, "compute.instances.list")
    error_message = "team-a's plan-reader role in its read scope holds the base list and its extra action"
  }
  assert {
    condition     = !contains(google_project_iam_custom_role.reader["team-a|workload-project"].permissions, "storage.objects.get")
    error_message = "no object reads in the plan-reader role"
  }
}

run "write_permission_is_refused" {
  command = plan
  variables {
    extra_read_actions = { team-a = ["storage.objects.create"] }
  }
  expect_failures = [terraform_data.checks]
}

run "object_reads_are_refused_as_extra_actions" {
  command = plan
  variables {
    extra_read_actions = { team-a = ["storage.objects.get"] }
  }
  expect_failures = [terraform_data.checks]
}

run "base_list_must_pass_the_allowlist" {
  command = plan
  variables {
    base_read_permissions = ["resourcemanager.projects.get", "iam.serviceAccounts.getAccessToken"]
  }
  expect_failures = [terraform_data.checks]
}

run "another_tenant_is_refused" {
  command = plan
  override_data {
    target = data.azuread_client_config.current
    values = { tenant_id = "00000000-0000-0000-0000-0000000000ff", object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  expect_failures = [terraform_data.checks]
}

# team-b has no read scope, so there is no plan-reader role to put the actions
# in: refused rather than dropped.
run "extra_read_actions_without_read_scopes_are_refused" {
  command = plan
  variables {
    extra_read_actions = { team-b = ["compute.instances.list"] }
  }
  expect_failures = [terraform_data.checks]
}

run "unknown_workspace_in_read_scopes_is_refused" {
  command = plan
  variables {
    read_scopes = { team-z = ["workload-project"] }
  }
  expect_failures = [terraform_data.checks]
}

run "overlapping_locations_are_refused" {
  command = plan
  variables {
    crosscloud_inputs = {
      name           = "specplan"
      tenant_id      = "00000000-0000-0000-0000-00000000000a"
      project_id     = "example-project"
      project_number = "123456789012"
      audience       = "api://00000000-0000-0000-0000-00000000000a/specplan-gcp-abc123"
      pool_id        = "specplan-az-abc123"
      provider_id    = "entra"
      workspaces = {
        team-a = { principal_id = "00000000-0000-0000-0000-0000000000a1", service_account_id = "specplan-xc-team-a", state_locations = [{ bucket = "shared-state", prefix = "team/" }] }
        team-b = { principal_id = "00000000-0000-0000-0000-0000000000b1", service_account_id = "specplan-xc-team-b", state_locations = [{ bucket = "shared-state", prefix = "team/b/" }] }
      }
    }
    read_scopes = {}
  }
  expect_failures = [var.crosscloud_inputs]
}

run "one_identity_per_workspace" {
  command = plan
  variables {
    crosscloud_inputs = {
      name           = "specplan"
      tenant_id      = "00000000-0000-0000-0000-00000000000a"
      project_id     = "example-project"
      project_number = "123456789012"
      audience       = "api://00000000-0000-0000-0000-00000000000a/specplan-gcp-abc123"
      pool_id        = "specplan-az-abc123"
      provider_id    = "entra"
      workspaces = {
        team-a = { principal_id = "00000000-0000-0000-0000-0000000000a1", service_account_id = "specplan-xc-team-a", state_locations = [{ bucket = "shared-state", prefix = "team-a/" }] }
        team-b = { principal_id = "00000000-0000-0000-0000-0000000000a1", service_account_id = "specplan-xc-team-b", state_locations = [{ bucket = "shared-state", prefix = "team-b/" }] }
      }
    }
    read_scopes = {}
  }
  expect_failures = [var.crosscloud_inputs]
}

run "audience_must_be_tenant_scoped" {
  command = plan
  variables {
    crosscloud_inputs = {
      name           = "specplan"
      tenant_id      = "00000000-0000-0000-0000-00000000000a"
      project_id     = "example-project"
      project_number = "123456789012"
      audience       = "api://AzureADTokenExchange"
      pool_id        = "specplan-az-abc123"
      provider_id    = "entra"
      workspaces     = {}
    }
    read_scopes = {}
  }
  expect_failures = [var.crosscloud_inputs]
}

run "bucket_without_uniform_access_is_refused" {
  command = plan
  override_data {
    target = data.google_storage_bucket.state["team-b-only"]
    values = { uniform_bucket_level_access = false }
  }
  expect_failures = [data.google_storage_bucket.state["team-b-only"]]
}

# --- Labels ----------------------------------------------------------------------
#
# One resource type here takes labels or tags: the Entra application, whose tags
# are strings, so each label is written key=value. The types that cannot carry
# either are listed in ../README.md.

run "every_taggable_resource_type_carries_the_labels" {
  command = plan
  variables {
    # app and managed-by are the root's: a caller's value for either is replaced.
    labels = { team = "platform", app = "something-else" }
  }
  assert {
    condition     = azuread_application.audience.tags == toset(["app=specplan", "managed-by=terraform", "team=platform"])
    error_message = "azuread_application: app=specplan, managed-by=terraform, and the caller's labels, as key=value tags"
  }
}
