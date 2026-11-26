# Mocked tests of the wait for IAM propagation: the apply of a workspace ends
# only after its grants have had time to apply everywhere, so a run started
# right after a fresh apply finds them. Run with `tofu test` or `terraform test`.
# That the wait is long enough was checked on a real deployment
# (docs/validation-gcp.md, "IAM propagation after a fresh apply").

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "sa-a@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa-a@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_cloud_run_v2_job" {
    defaults = {
      id = "projects/example-project/locations/us-central1/jobs/specplan-ws-ws-a"
    }
  }
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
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
  workspace               = "ws-a"
  base_read_permissions   = ["compute.instances.get"]
  read_scopes             = ["example-project"]
  state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
  third_party_credentials = { DB_PASSWORD = "ws-a-db" }
}

run "apply_waits_for_every_grant_a_run_needs" {
  command = apply

  assert {
    condition     = time_sleep.grants.create_duration == "120s"
    error_message = "the default wait is two minutes: ${time_sleep.grants.create_duration}"
  }
  # Each grant a run depends on is a trigger: the wait comes after it, and a
  # replaced grant waits again.
  assert {
    condition     = time_sleep.grants.triggers.api_executes == google_cloud_run_v2_job_iam_member.api_executes.id
    error_message = "the API's right to start the job"
  }
  assert {
    condition = (time_sleep.grants.triggers.runner_read == google_storage_managed_folder_iam_member.runner_read.id &&
    time_sleep.grants.triggers.runner_create == google_storage_bucket_iam_member.runner_create_output.id)
    error_message = "the runner's reads of its inputs and creates of its output"
  }
  assert {
    condition     = jsondecode(time_sleep.grants.triggers.state) == [google_storage_managed_folder_iam_member.state["state/ws-a/"].id]
    error_message = "the runner's read of state"
  }
  assert {
    condition = (jsondecode(time_sleep.grants.triggers.readers) == [google_project_iam_member.reader["example-project"].id] &&
    jsondecode(time_sleep.grants.triggers.secrets) == [google_secret_manager_secret_iam_member.runner["ws-a-db"].id])
    error_message = "the runner's refresh reads and its secrets"
  }
  assert {
    condition     = output.job == google_cloud_run_v2_job.runner.id
    error_message = "the job output is the job"
  }
}

run "wait_can_be_shortened" {
  command = plan
  variables {
    iam_propagation_seconds = 0
  }
  assert {
    condition     = time_sleep.grants.create_duration == "0s"
    error_message = "iam_propagation_seconds sets the wait"
  }
}

run "wait_is_whole_seconds" {
  command = plan
  variables {
    iam_propagation_seconds = 1.5
  }
  expect_failures = [var.iam_propagation_seconds]
}
