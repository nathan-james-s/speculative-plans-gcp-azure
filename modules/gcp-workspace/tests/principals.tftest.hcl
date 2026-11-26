# Entra agent identities (entra:agent:<client id>, internal/auth/entra.go) are
# principals the Plan API produces, so the module must accept them and escape
# both colons in the record key. Offline, mocked.

mock_provider "google" {
  mock_data "google_storage_bucket" {
    defaults = { uniform_bucket_level_access = true }
  }
  mock_resource "google_service_account" {
    defaults = {
      email  = "sa@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:sa@example-project.iam.gserviceaccount.com"
    }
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
  state_locations       = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
}

run "agent_identity_principal_is_accepted" {
  command = plan
  variables {
    assignments = [
      { principal = "entra:agent:00000000-0000-0000-0000-0000000000aa", caller_type = "cloud_agent", operations = ["plan"] },
    ]
  }
  assert {
    condition     = keys(google_firestore_document.assignment) == ["entra%3Aagent%3A00000000-0000-0000-0000-0000000000aa~ws-a"]
    error_message = "authz.PrincipalKey escapes both colons"
  }
}

run "a_kind_after_agent_is_still_refused" {
  command = plan
  variables {
    assignments = [
      { principal = "entra:agent:x:y", caller_type = "cloud_agent", operations = ["plan"] },
    ]
  }
  expect_failures = [var.assignments]
}

# time_sleep waits for IAM propagation; mocked, it returns at once.
mock_provider "time" {}
