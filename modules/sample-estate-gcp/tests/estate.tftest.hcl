# Mocked tests of the GCP sample estate. No credentials needed. Run with
# `tofu test` or `terraform test`.

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "specplan-sample-apply@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-sample-apply@example-project.iam.gserviceaccount.com"
      name   = "projects/example-project/serviceAccounts/specplan-sample-apply@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_project_iam_custom_role" {
    defaults = { id = "projects/example-project/roles/specplan_sample_apply" }
  }
}

variables {
  project_id          = "example-project"
  region              = "us-central1"
  labels              = { app = "specplan", team = "platform" }
  apply_impersonators = ["serviceAccount:deployer@example-project.iam.gserviceaccount.com"]
}

run "state_bucket_is_hardened_and_versioned" {
  command = apply

  assert {
    condition     = google_storage_bucket.state.uniform_bucket_level_access && google_storage_bucket.state.public_access_prevention == "enforced"
    error_message = "the state bucket needs uniform access (managed folders) and no public access"
  }
  assert {
    condition     = google_storage_bucket.state.versioning[0].enabled
    error_message = "versioning shows that a plan wrote nothing"
  }
  assert {
    condition     = google_storage_bucket.state.labels.app == "specplan" && google_storage_bucket.state.labels.team == "platform"
    error_message = "the bucket carries the root's labels and app=specplan"
  }
}

run "project_viewers_cannot_read_state" {
  command = apply

  assert {
    condition = (google_storage_bucket_iam_binding.legacy_object_reader.members == toset([google_service_account.apply.member]) &&
    google_storage_bucket_iam_binding.legacy_bucket_reader.members == toset([google_service_account.apply.member]))
    error_message = "the legacy reader roles are authoritative without projectViewer"
  }
}

run "apply_identity_writes_state_and_manages_only_service_accounts" {
  command = apply

  assert {
    condition     = google_storage_bucket_iam_member.apply_state.role == "roles/storage.objectAdmin"
    error_message = "the apply identity writes state and takes the lock"
  }
  assert {
    condition = alltrue([for p in google_project_iam_custom_role.apply.permissions : startswith(p, "iam.serviceAccounts.") &&
    !contains(["iam.serviceAccounts.setIamPolicy", "iam.serviceAccounts.getAccessToken", "iam.serviceAccounts.actAs"], p)])
    error_message = "the apply identity's project role covers the sample units' service accounts and nothing that grants access"
  }
  # The role is granted on the whole project, which also holds the platform's
  # own service accounts (the API's and every plan identity): it may create a
  # service account and read them, and change or remove none.
  assert {
    condition     = toset(google_project_iam_custom_role.apply.permissions) == toset(["iam.serviceAccounts.create", "iam.serviceAccounts.get", "iam.serviceAccounts.list"])
    error_message = "the apply identity may not delete, update, disable, or key any service account in the project: ${jsonencode(google_project_iam_custom_role.apply.permissions)}"
  }
  assert {
    condition     = keys(google_service_account_iam_member.impersonate) == ["serviceAccount:deployer@example-project.iam.gserviceaccount.com"]
    error_message = "only the named members may act as the apply identity"
  }
}

run "two_workspaces_share_the_bucket_under_their_own_prefixes" {
  command = apply

  assert {
    condition = (output.state_locations.payments-dev[0].prefix == "payments-dev/" && output.state_locations.network-prod[0].prefix == "network-prod/" &&
    output.state_locations.payments-dev[0].bucket == output.state_locations.network-prod[0].bucket)
    error_message = "payments-dev/ and network-prod/ are two workspaces' prefixes of one bucket"
  }
  assert {
    condition     = output.substitutions.SAMPLE_STATE_BUCKET == google_storage_bucket.state.name && output.substitutions.SAMPLE_PROJECT_ID == "example-project"
    error_message = "the substitutions name the example's placeholders"
  }
  assert {
    condition     = startswith(output.planted_secret.object, output.state_locations.payments-dev[0].prefix) && output.planted_secret.unit == "live/payments-dev/app"
    error_message = "the planted secret is in payments-dev's state"
  }
}

run "workspaces_are_ready_for_the_platform_root" {
  command = apply

  variables {
    developers = ["google:dev@example.com"]
  }

  assert {
    condition     = keys(output.workspaces) == ["network-prod", "payments-dev"]
    error_message = "two workspaces"
  }
  assert {
    condition     = output.workspaces.payments-dev.state_locations[0].prefix == "payments-dev/" && output.workspaces.network-prod.state_locations[0].prefix == "network-prod/"
    error_message = "each workspace reads only its own prefix"
  }
  assert {
    condition = (length(output.workspaces.payments-dev.third_party_credentials) == 1 &&
      output.workspaces.payments-dev.third_party_credentials.TF_VAR_DB_PASSWORD == "specplan-sample-db-password" &&
    length(output.workspaces.network-prod.third_party_credentials) == 0)
    error_message = "only payments-dev loads the planted secret, as TF_VAR_DB_PASSWORD"
  }
  assert {
    condition     = output.workspaces.payments-dev.read_scopes == ["example-project"]
    error_message = "the plan identity refreshes the units' service account in the project"
  }
  assert {
    condition     = output.workspaces.payments-dev.developers == ["google:dev@example.com"] && output.workspaces.network-prod.developers == ["google:dev@example.com"]
    error_message = "without conformance, only the named developers are assigned"
  }
  assert {
    condition     = output.conformance == null && length(google_service_account.test_caller) == 0
    error_message = "no test callers without conformance"
  }
}

run "conformance_callers_have_nothing_but_assignments" {
  command = apply

  variables {
    conformance = true
  }

  assert {
    condition     = length(google_service_account.test_caller) == 3
    error_message = "three test callers"
  }
  assert {
    condition = (length(output.workspaces.payments-dev.developers) == 2 && length(output.workspaces.network-prod.developers) == 1 &&
    output.workspaces.network-prod.developers[0] == output.workspaces.payments-dev.developers[1])
    error_message = "caller is assigned to payments-dev, other to both, unassigned to nothing: ${jsonencode(output.workspaces)}"
  }
  assert {
    condition     = alltrue([for d in concat(output.workspaces.payments-dev.developers, output.workspaces.network-prod.developers) : startswith(d, "google:")])
    error_message = "callers are google: principals"
  }
  assert {
    condition = (length(google_service_account_iam_member.impersonate_test_caller) == 3 &&
    alltrue([for m in google_service_account_iam_member.impersonate_test_caller : m.role == "roles/iam.serviceAccountTokenCreator" && m.member == "serviceAccount:deployer@example-project.iam.gserviceaccount.com"]))
    error_message = "only apply_impersonators may act as the test callers"
  }
  assert {
    condition = (output.conformance != null &&
      output.workspaces.payments-dev.developers == ["google:specplan-cf-caller@example-project.iam.gserviceaccount.com", "google:specplan-cf-other@example-project.iam.gserviceaccount.com"] &&
    output.workspaces.network-prod.developers == ["google:specplan-cf-other@example-project.iam.gserviceaccount.com"])
    error_message = "the assignments name the test callers' emails, known at plan time: ${jsonencode(output.workspaces)}"
  }
}

run "names_are_known_at_plan_time" {
  command = plan
  variables {
    conformance = true
  }
  # deploy/gcp keys state grants by bucket and assignments by principal, which
  # must be known before anything exists.
  assert {
    condition     = google_storage_bucket.state.name == "example-project-specplan-sample-state"
    error_message = "the bucket name is derived from the project and name"
  }
  assert {
    condition     = length(output.workspaces.payments-dev.developers) == 2
    error_message = "the test callers' principals are derived"
  }
}

# FR-056: the state bucket is the module's only type that takes labels; the
# README lists the rest.
run "every_labelled_resource_type_carries_the_labels" {
  command = plan
  assert {
    condition     = google_storage_bucket.state.labels == tomap({ app = "specplan", team = "platform", component = "sample-estate" })
    error_message = "google_storage_bucket: the root's labels, app=specplan, and component=sample-estate"
  }
}

run "impersonators_must_be_members" {
  command = plan
  variables {
    apply_impersonators = ["deployer@example-project.iam.gserviceaccount.com"]
  }
  expect_failures = [var.apply_impersonators]
}
