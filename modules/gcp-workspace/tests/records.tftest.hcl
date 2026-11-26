# Mocked tests of what the module writes for the Plan API and the runner to read:
# record keys, Firestore document IDs, the workspace record, and the job's
# environment. No credentials needed. Run with `tofu test` or `terraform test`.
#
# internal/cloud/gcp/terraform_test.go holds the same literals and checks them
# against the Go code (authz.AssignmentKey, EncodeDocID, runner.LoadSettings,
# model.Workspace). It also reads this file, so change both together.

mock_provider "google" {
  mock_resource "google_service_account" {
    defaults = {
      email  = "sa@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa@example-project.iam.gserviceaccount.com"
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
  workspace             = "ws-a"
  base_read_permissions = ["compute.instances.get"]
  state_locations = [
    { backend = "gcs", bucket = "state", prefix = "ws-a/" },
    { backend = "azurerm", account = "acct", container = "tfstate", prefix = "ws-a/" },
  ]
  third_party_credentials = { DATADOG_SITE_TOKEN = "ws-a-dd" }
  run_timeout_minutes     = 45
  plan_policy_blocking    = true
  assignments = [
    { principal = "entra:00000000-0000-0000-0000-000000000001", caller_type = "developer", operations = ["plan"] },
    { principal = "google:first.last+plan@example.com", caller_type = "developer", operations = ["plan"] },
    { principal = "github:12/34", caller_type = "cloud_agent", operations = ["plan"] },
  ]
}

run "assignment_keys_and_document_ids_match_the_plan_api" {
  command = plan

  assert {
    condition = toset(keys(google_firestore_document.assignment)) == toset([
      "entra%3A00000000-0000-0000-0000-000000000001~ws-a",
      "google%3Afirst.last%2Bplan@example.com~ws-a",
      "github%3A12%2F34~ws-a",
    ])
    error_message = "assignment keys must be authz.AssignmentKey(principal, workspace)"
  }
  assert {
    condition     = alltrue([for k, d in google_firestore_document.assignment : jsondecode(d.fields).key.stringValue == k])
    error_message = "the key field must hold the real record key"
  }
  assert {
    condition     = google_firestore_document.assignment["entra%3A00000000-0000-0000-0000-000000000001~ws-a"].document_id == "~ZW50cmElM0EwMDAwMDAwMC0wMDAwLTAwMDAtMDAwMC0wMDAwMDAwMDAwMDF-d3MtYQ"
    error_message = "document ID must be EncodeDocID(key) for an entra principal"
  }
  assert {
    condition     = google_firestore_document.assignment["google%3Afirst.last%2Bplan@example.com~ws-a"].document_id == "~Z29vZ2xlJTNBZmlyc3QubGFzdCUyQnBsYW5AZXhhbXBsZS5jb21-d3MtYQ"
    error_message = "document ID must be EncodeDocID(key) for a google principal"
  }
  assert {
    condition     = google_firestore_document.assignment["github%3A12%2F34~ws-a"].document_id == "~Z2l0aHViJTNBMTIlMkYzNH53cy1h"
    error_message = "document ID must be EncodeDocID(key) for a github principal"
  }
  assert {
    condition = jsondecode(base64decode(jsondecode(google_firestore_document.assignment["github%3A12%2F34~ws-a"].fields).data.bytesValue)) == {
      principal = "github:12/34", caller_type = "cloud_agent", workspace = "ws-a", operations = ["plan"]
    }
    error_message = "assignment data must be model.Assignment with the unescaped principal"
  }
  assert {
    condition     = google_firestore_document.assignment["github%3A12%2F34~ws-a"].collection == "assignments"
    error_message = "assignments go in the assignments collection"
  }
}

run "principals_the_escaping_does_not_cover_are_rejected" {
  command = plan
  variables {
    assignments = [{ principal = "google:First.Last@example.com", caller_type = "developer", operations = ["plan"] }]
  }
  expect_failures = [var.assignments]
}

run "principals_with_other_special_characters_are_rejected" {
  command = plan
  variables {
    assignments = [{ principal = "google:a%b~c@example.com", caller_type = "developer", operations = ["plan"] }]
  }
  expect_failures = [var.assignments]
}

run "principals_without_a_known_kind_are_rejected" {
  command = plan
  variables {
    assignments = [{ principal = "okta:someone", caller_type = "developer", operations = ["plan"] }]
  }
  expect_failures = [var.assignments]
}

run "runner_job_environment_is_what_the_runner_loads" {
  command = plan

  assert {
    condition = { for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name => e.value } == {
      SPECPLAN_HOST                    = "gcp"
      SPECPLAN_PROFILE                 = "minimal"
      SPECPLAN_WORKSPACE               = "ws-a"
      SPECPLAN_STORES                  = "{\"blobs\":\"platform-bucket\",\"secrets\":\"projects/example-project\"}"
      SPECPLAN_CATALOG                 = "{\"data_http_hosts\":[],\"egress_destinations\":[],\"env_allowlist\":[],\"module_sources\":[],\"providers\":[]}"
      SPECPLAN_STATE_LOCATIONS         = "[{\"backend\":\"gcs\",\"bucket\":\"state\",\"cloud\":\"gcp\",\"prefix\":\"ws-a/\",\"workspace\":\"ws-a\"},{\"account\":\"acct\",\"backend\":\"azurerm\",\"cloud\":\"azure\",\"container\":\"tfstate\",\"prefix\":\"ws-a/\",\"workspace\":\"ws-a\"}]"
      SPECPLAN_THIRD_PARTY_CREDENTIALS = "{\"DATADOG_SITE_TOKEN\":\"ws-a-dd\"}"
      SPECPLAN_RUN_TIMEOUT             = "45m"
      SPECPLAN_PLAN_POLICY_BLOCKING    = "true"
    }
    error_message = "the job must set exactly the environment internal/config LoadRunner and internal/runner LoadSettings read"
  }
}

run "runner_job_defaults" {
  command = plan
  variables {
    third_party_credentials = {}
    run_timeout_minutes     = 30
    plan_policy_blocking    = false
  }
  assert {
    condition = { for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name => e.value
      if contains(["SPECPLAN_THIRD_PARTY_CREDENTIALS", "SPECPLAN_RUN_TIMEOUT", "SPECPLAN_PLAN_POLICY_BLOCKING"], e.name) } == {
      SPECPLAN_THIRD_PARTY_CREDENTIALS = "{}"
      SPECPLAN_RUN_TIMEOUT             = "30m"
      SPECPLAN_PLAN_POLICY_BLOCKING    = "false"
    }
    error_message = "defaults must still parse: an empty JSON object, 30m, false"
  }
}

run "one_task_no_retries" {
  command = plan
  assert {
    condition     = google_cloud_run_v2_job.runner.template[0].task_count == 1
    error_message = "a run is exactly one task"
  }
  assert {
    condition     = google_cloud_run_v2_job.runner.template[0].template[0].max_retries == 0
    error_message = "a failed run must not be retried by the job"
  }
  assert {
    condition     = google_cloud_run_v2_job.runner.template[0].template[0].timeout == "3000s"
    error_message = "the job timeout is the run timeout plus a 300 second backstop margin"
  }
}

run "workspace_record_is_model_workspace" {
  # Apply against the mock so the job ID in runner_ref is known.
  command = apply

  assert {
    condition     = google_firestore_document.workspace.document_id == "ws-a" && jsondecode(google_firestore_document.workspace.fields).key.stringValue == "ws-a"
    error_message = "the workspace record's key and document ID are the workspace name"
  }
  assert {
    condition = sort(keys(jsondecode(base64decode(jsondecode(google_firestore_document.workspace.fields).data.bytesValue)))) == tolist([
      "extra_read_actions", "identity_ref", "name", "run_timeout", "runner_ref", "state_locations", "third_party_credentials",
    ])
    error_message = "workspace record fields must be model.Workspace JSON names"
  }
  assert {
    condition     = jsondecode(base64decode(jsondecode(google_firestore_document.workspace.fields).data.bytesValue)).run_timeout == 2700000000000
    error_message = "run_timeout is a time.Duration in nanoseconds"
  }
  assert {
    condition     = jsonencode(jsondecode(base64decode(jsondecode(google_firestore_document.workspace.fields).data.bytesValue)).state_locations) == { for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name => e.value }["SPECPLAN_STATE_LOCATIONS"]
    error_message = "the record and the runner must name the same state locations"
  }
}

# time_sleep waits for IAM propagation; mocked, it returns at once.
mock_provider "time" {}
