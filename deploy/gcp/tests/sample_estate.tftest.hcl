# deploy/gcp with deploy_sample_estate = true (opt-in; the default is false),
# offline with mocked providers: `tofu test` or `terraform test` in
# deploy/gcp. The root adds the sample estate and its two workspaces. The real
# deployment is in docs/validation-gcp.md.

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
      email  = "specplan-sa@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-sa@example-project.iam.gserviceaccount.com"
      name   = "projects/example-project/serviceAccounts/specplan-sa@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_project_iam_custom_role" {
    defaults = { id = "projects/example-project/roles/specplan_sample_apply" }
  }
}

mock_provider "random" {}

mock_provider "time" {}

variables {
  project_id = "example-project"
  region     = "us-central1"
  admins     = ["google:admin@example.com"]
  # Opt-in (the default is false, tested in root.tftest.hcl); on for every run here.
  deploy_sample_estate = true
  workspaces = {
    ws-a = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }] }
  }
}

run "sample_estate_when_turned_on" {
  command = plan

  assert {
    condition     = length(module.sample_estate) == 1
    error_message = "deploy_sample_estate = true adds the sample estate"
  }
  assert {
    condition     = toset(keys(local.workspaces)) == toset(["ws-a", "payments-dev", "network-prod"])
    error_message = "the root adds the two sample workspaces to the adopter's: ${jsonencode(keys(local.workspaces))}"
  }
}

run "sample_workspaces_read_only_their_own_prefix_of_the_sample_bucket" {
  command = plan

  assert {
    condition = (local.workspaces["payments-dev"].state_locations[0].bucket == "example-project-specplan-sample-state" &&
      local.workspaces["payments-dev"].state_locations[0].prefix == "payments-dev/" &&
      local.workspaces["network-prod"].state_locations[0].bucket == "example-project-specplan-sample-state" &&
    local.workspaces["network-prod"].state_locations[0].prefix == "network-prod/")
    error_message = "each sample workspace's state location is its own prefix of the shared bucket"
  }
  assert {
    condition     = local.workspaces["payments-dev"].read_scopes == ["example-project"]
    error_message = "the sample plan identity refreshes the units' service account in the project"
  }
}

run "planted_secret_container_is_created_without_a_value" {
  command = plan

  assert {
    condition     = keys(google_secret_manager_secret.third_party) == ["specplan-sample-db-password"]
    error_message = "the root creates the planted secret's container from the sample workspace's mapping"
  }
  assert {
    condition     = local.workspaces["payments-dev"].third_party_credentials["TF_VAR_DB_PASSWORD"] == "specplan-sample-db-password"
    error_message = "the runner loads it into the app unit's DB_PASSWORD"
  }
}

run "admins_and_test_callers_are_assigned" {
  command = plan

  assert {
    condition = [for a in local.module_assignments["payments-dev"] : a.principal] == [
      "google:admin@example.com",
      "google:specplan-cf-caller@example-project.iam.gserviceaccount.com",
      "google:specplan-cf-other@example-project.iam.gserviceaccount.com",
    ]
    error_message = "payments-dev: the admins and two test callers are developers: ${jsonencode(local.module_assignments["payments-dev"])}"
  }
  assert {
    condition = [for a in local.module_assignments["network-prod"] : a.principal] == [
      "google:admin@example.com",
      "google:specplan-cf-other@example-project.iam.gserviceaccount.com",
    ]
    error_message = "network-prod: the admins and the other test caller: ${jsonencode(local.module_assignments["network-prod"])}"
  }
  assert {
    condition     = alltrue([for a in concat(local.module_assignments["payments-dev"], local.module_assignments["network-prod"]) : a.caller_type == "developer"])
    error_message = "every sample assignment is a developer's"
  }
  assert {
    condition     = length([for a in flatten(values(local.module_assignments)) : a if strcontains(a.principal, "cf-unassigned")]) == 0
    error_message = "the unassigned test caller has no assignment"
  }
}

run "deployer_may_act_as_the_apply_identity_and_test_callers" {
  command = plan

  assert {
    condition     = one(local.sample_impersonators) == "serviceAccount:deployer@example-project.iam.gserviceaccount.com"
    error_message = "the deployer (a service account here) applies the units as the apply identity and signs in as the test callers"
  }
}

run "a_user_deployer_is_a_user_member" {
  command = plan
  override_data {
    target = data.google_client_openid_userinfo.deployer
    values = { email = "owner@example.com" }
  }
  override_data {
    target = data.google_project_iam_policy.this
    values = { policy_data = "{\"bindings\":[{\"role\":\"roles/owner\",\"members\":[\"user:owner@example.com\"]}]}" }
  }
  assert {
    condition     = one(local.sample_impersonators) == "user:owner@example.com"
    error_message = "a person deploying is a user: member"
  }
}

run "sample_estate_output_names_what_the_quickstart_and_suite_use" {
  command = apply

  assert {
    condition     = output.sample_estate.units == "examples/sample-estate/gcp/live" && output.sample_estate.bucket == "example-project-specplan-sample-state"
    error_message = "units and bucket"
  }
  assert {
    condition     = toset(keys(output.sample_estate.workspaces)) == toset(["payments-dev", "network-prod"])
    error_message = "both workspaces with their plan identities"
  }
  assert {
    condition     = output.sample_estate.planted_secret.secret_id == "specplan-sample-db-password" && output.sample_estate.test_callers != null
    error_message = "the planted secret and the test callers"
  }
  assert {
    condition     = output.sample_estate.substitutions.SAMPLE_STATE_BUCKET == output.sample_estate.bucket
    error_message = "the example's placeholders"
  }
}

run "without_the_sample_estate_nothing_is_added" {
  command = apply
  variables {
    deploy_sample_estate = false
  }

  assert {
    condition     = length(module.sample_estate) == 0 && one(keys(local.workspaces)) == "ws-a"
    error_message = "only the adopter's workspaces"
  }
  assert {
    condition     = output.sample_estate == null && length(google_secret_manager_secret.third_party) == 0
    error_message = "no sample output and no planted secret container"
  }
}

run "an_adopter_workspace_may_not_take_a_sample_name" {
  command = plan
  variables {
    workspaces = {
      payments-dev = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "pd/" }] }
    }
  }
  expect_failures = [terraform_data.validation]
}

run "the_name_is_free_without_the_sample_estate" {
  command = plan
  variables {
    deploy_sample_estate = false
    workspaces = {
      payments-dev = { state_locations = [{ backend = "gcs", bucket = "state", prefix = "pd/" }] }
    }
  }
}
