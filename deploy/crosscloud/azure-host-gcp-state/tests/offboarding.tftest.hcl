# Offboarding a workspace with gcs state, offline with mocked providers:
# `tofu test` or `terraform test` in this directory. A workspace removed from
# deploy/azure drops out of its crosscloud_inputs output; applying this root
# with the new output must remove everything it held in GCP and Entra: its
# service account, the one subject allowed to impersonate it, its state grants,
# its plan-reader role, its runner role assignment, and its place in the pool
# provider's condition. The runs apply in order and share state, so the second
# run is an apply over the first one's resources. That Google and Entra then
# refuse the removed identity is proven only against real accounts.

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
    defaults = { id = "projects/example-project/roles/specplan_xc_team" }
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
  read_scopes = { team-a = ["workload-project"], team-b = ["workload-project"] }
}

run "both_workspaces_are_onboarded" {
  command = apply

  assert {
    condition = (keys(google_service_account.plan) == ["team-a", "team-b"] &&
      keys(google_service_account_iam_member.federation) == ["team-a", "team-b"] &&
      keys(azuread_app_role_assignment.runner) == ["team-a", "team-b"] &&
      keys(google_storage_bucket_iam_member.state) == ["team-b|team-b-only/"] &&
    keys(google_project_iam_member.reader) == ["team-a|workload-project", "team-b|workload-project"])
    error_message = "both workspaces have their service account, federation, runner role, state grants, and reader role"
  }
}

# Its read_scopes entry must go with it: a leftover entry for a workspace that
# is no longer in crosscloud_inputs is refused, so no grant is left behind by
# mistake and no role is kept for an identity that no longer exists.
run "a_removed_workspace_with_read_scopes_left_is_refused" {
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
        team-a = {
          principal_id       = "00000000-0000-0000-0000-0000000000a1"
          service_account_id = "specplan-xc-team-a"
          state_locations    = [{ bucket = "shared-state", prefix = "team-a/" }]
        }
      }
    }
  }
  expect_failures = [terraform_data.checks]
}

run "a_removed_workspace_loses_everything_it_held" {
  command = apply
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
      }
    }
    read_scopes = { team-a = ["workload-project"] }
  }

  assert {
    condition     = keys(google_service_account.plan) == ["team-a"] && keys(google_service_account_iam_member.federation) == ["team-a"]
    error_message = "team-b's service account and the binding that let its managed identity impersonate it are destroyed"
  }
  assert {
    condition     = keys(azuread_app_role_assignment.runner) == ["team-a"]
    error_message = "team-b's managed identity no longer holds the audience's runner role, so Entra gives it no token for Google"
  }
  assert {
    condition     = !strcontains(google_iam_workload_identity_pool_provider.entra.attribute_condition, "00000000-0000-0000-0000-0000000000b1")
    error_message = "the pool provider no longer accepts team-b's subject"
  }
  assert {
    condition = (keys(google_storage_managed_folder.state) == ["team-a|shared-state/team-a/"] &&
      keys(google_storage_managed_folder_iam_member.state) == ["team-a|shared-state/team-a/"] &&
    length(google_storage_bucket_iam_member.state) == 0)
    error_message = "team-b's managed folder grant and whole-bucket grant are destroyed"
  }
  assert {
    condition     = keys(google_project_iam_custom_role.reader) == ["team-a|workload-project"] && keys(google_project_iam_member.reader) == ["team-a|workload-project"]
    error_message = "team-b's plan-reader role and its grant in the read scope are destroyed"
  }
}
