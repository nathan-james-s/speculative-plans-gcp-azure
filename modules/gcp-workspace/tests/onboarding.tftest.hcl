# Onboarding, changing, and offboarding a workspace (spec US5 scenarios 1 and
# 5), offline with mocked providers: `tofu test` or `terraform test` in
# modules/gcp-workspace.
#
# One apply of this module is a workspace: one service account, one runner job,
# its grants, and the records the Plan API reads (the workspace and its
# assignments). Every grant goes to that one service account, except the API's
# right to start the job, and every record names this workspace only, so
# removing the module instance removes all of it and nothing of any other
# workspace. The runs below share one state: the first onboards, the second
# changes the workspace, and the test's own destroy at the end is the
# offboarding. tests/e2e/workspace_test.go shows what the Plan API does with
# these records; the conformance suite shows Google enforcing the grants.

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "sa-team-a@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa-team-a@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_cloud_run_v2_job" {
    defaults = {
      id = "projects/example-project/locations/us-central1/jobs/specplan-ws-team-a"
    }
  }
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }
}

# time_sleep waits for IAM propagation; mocked, it returns at once.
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
  workspace               = "team-a"
  base_read_permissions   = ["compute.instances.get"]
  read_scopes             = ["example-project"]
  state_locations         = [{ backend = "gcs", bucket = "shared-state", prefix = "team-a/" }]
  third_party_credentials = { DATADOG_API_KEY = "team-a-datadog" }
  assignments = [
    { principal = "google:dev@example.com", caller_type = "developer", operations = ["plan", "drift"] },
    { principal = "github:12/34", caller_type = "cloud_agent", operations = ["plan"] },
  ]
}

# Scenario 1: one apply registers the workspace for the Plan API.
run "onboarding_registers_the_workspace_and_its_callers" {
  # Apply against the mocks so the service account and job are known.
  command = apply

  # The records are exactly this workspace's: nothing that names another.
  assert {
    condition = google_firestore_document.workspace.document_id == "team-a" && sort(keys(google_firestore_document.assignment)) == tolist([
      "github%3A12%2F34~team-a",
      "google%3Adev@example.com~team-a",
    ])
    error_message = "one workspace record and one record per assignment, all of team-a"
  }
  assert {
    condition = jsondecode(base64decode(jsondecode(google_firestore_document.workspace.fields).data.bytesValue)).state_locations == [{
      cloud = "gcp", backend = "gcs", bucket = "shared-state", prefix = "team-a/", workspace = "team-a"
    }]
    error_message = "the record registers the workspace's state location, by prefix, to team-a"
  }
  assert {
    condition = (
      jsondecode(base64decode(jsondecode(google_firestore_document.workspace.fields).data.bytesValue)).identity_ref == google_service_account.runner.email &&
      jsondecode(base64decode(jsondecode(google_firestore_document.workspace.fields).data.bytesValue)).runner_ref == google_cloud_run_v2_job.runner.id
    )
    error_message = "the record names the workspace's own identity and runner job"
  }
  assert {
    condition = jsondecode(base64decode(jsondecode(google_firestore_document.assignment["github%3A12%2F34~team-a"].fields).data.bytesValue)) == {
      principal = "github:12/34", caller_type = "cloud_agent", workspace = "team-a", operations = ["plan"]
    }
    error_message = "the cloud agent's assignment record is model.Assignment"
  }
  # One workspace, one identity: every grant to a workload is to its service
  # account, and the job runs as it.
  assert {
    condition = alltrue(concat(
      [for m in google_storage_managed_folder_iam_member.state : m.member == google_service_account.runner.member],
      [for m in google_storage_bucket_iam_member.state : m.member == google_service_account.runner.member],
      [for m in google_project_iam_member.reader : m.member == google_service_account.runner.member],
      [for m in google_secret_manager_secret_iam_member.runner : m.member == google_service_account.runner.member],
      [google_storage_managed_folder_iam_member.runner_read.member == google_service_account.runner.member],
      [google_storage_bucket_iam_member.runner_create_output.member == google_service_account.runner.member],
    ))
    error_message = "every grant of the workspace is to its own service account"
  }
  assert {
    condition     = google_cloud_run_v2_job.runner.template[0].template[0].service_account == google_service_account.runner.email
    error_message = "the runner job runs as the workspace's service account and no other"
  }
  assert {
    condition     = google_cloud_run_v2_job_iam_member.api_executes.member == var.platform.api_member && google_cloud_run_v2_job_iam_member.api_executes.role == "roles/run.jobsExecutorWithOverrides"
    error_message = "the API may only start the job"
  }
  # The shared bucket: a folder for the prefix, nothing on the bucket.
  assert {
    condition     = keys(google_storage_managed_folder.state) == ["shared-state/team-a/"] && length(google_storage_bucket_iam_member.state) == 0
    error_message = "the identity is scoped to its prefix of the shared bucket"
  }
}

# A change, applied over the first run's state: the cloud agent's assignment is
# removed and the developer's operations change. The removed assignment's
# record goes; the workspace record and the identity stay.
run "a_removed_assignment_removes_its_record" {
  command = apply
  variables {
    assignments = [
      { principal = "google:dev@example.com", caller_type = "developer", operations = ["plan"] },
    ]
  }

  assert {
    condition     = keys(google_firestore_document.assignment) == ["google%3Adev@example.com~team-a"]
    error_message = "the cloud agent's record is gone"
  }
  assert {
    condition     = jsondecode(base64decode(jsondecode(google_firestore_document.assignment["google%3Adev@example.com~team-a"].fields).data.bytesValue)).operations == ["plan"]
    error_message = "the developer's record has the new operations"
  }
  assert {
    condition     = google_firestore_document.workspace.document_id == "team-a"
    error_message = "the workspace record stays"
  }
}
