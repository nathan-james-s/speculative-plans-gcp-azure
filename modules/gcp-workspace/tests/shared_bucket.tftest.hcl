# Mocked tests of state scoping for shared buckets (T076, spec US5 scenario 3):
# a workspace whose state is a prefix of a bucket other workspaces also use gets
# read access to a managed folder for that prefix and nothing on the bucket; a
# whole-bucket location gets the bucket; state buckets must use uniform
# bucket-level access. No credentials needed. Run with `tofu test` or
# `terraform test`. The real-deployment proof is in docs/validation-gcp.md.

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
  base_read_permissions = ["storage.buckets.get"]
  # ws-a keeps state under two prefixes of the shared bucket and owns a second
  # bucket outright.
  state_locations = [
    { backend = "gcs", bucket = "shared-state", prefix = "team-a/dev/" },
    { backend = "gcs", bucket = "shared-state", prefix = "team-a/legacy/" },
    { backend = "gcs", bucket = "ws-a-only", prefix = "" },
  ]
}

run "prefixes_of_a_shared_bucket_are_managed_folders" {
  # Apply against the mocks so the plan identity's member is known.
  command = apply

  assert {
    condition = { for k, f in google_storage_managed_folder.state : k => [f.bucket, f.name] } == {
      "shared-state/team-a/dev/"    = ["shared-state", "team-a/dev/"]
      "shared-state/team-a/legacy/" = ["shared-state", "team-a/legacy/"]
    }
    error_message = "each prefix location must be one managed folder named after the prefix, in its bucket"
  }
  assert {
    condition = alltrue([for k, m in google_storage_managed_folder_iam_member.state :
      m.role == "roles/storage.objectViewer" && m.bucket == "shared-state" &&
    m.member == "serviceAccount:sa-a@example-project.iam.gserviceaccount.com"])
    error_message = "the plan identity gets objectViewer on each of its own folders, and nothing more"
  }
  assert {
    condition     = toset(keys(google_storage_managed_folder_iam_member.state)) == toset(keys(google_storage_managed_folder.state))
    error_message = "every folder, and only those folders, gets a grant"
  }
}

run "no_bucket_level_grant_on_a_shared_bucket" {
  # Apply against the mocks so the plan identity's member is known.
  command = apply

  assert {
    condition     = keys(google_storage_bucket_iam_member.state) == ["ws-a-only"]
    error_message = "a bucket-level grant would read every workspace's prefix; only a whole-bucket location may have one"
  }
  assert {
    condition     = google_storage_bucket_iam_member.state["ws-a-only"].role == "roles/storage.objectViewer"
    error_message = "a whole-bucket location gets objectViewer on the bucket"
  }
  assert {
    condition = alltrue([for m in google_storage_bucket_iam_member.state : !contains(["roles/storage.objectAdmin",
    "roles/storage.objectCreator", "roles/storage.objectUser", "roles/storage.admin", "roles/storage.legacyBucketWriter"], m.role)])
    error_message = "no state grant may write, which would allow a lock or a state write"
  }
}

run "state_access_output_names_exactly_the_granted_scope" {
  # Apply against the mocks so the plan identity's member is known.
  command = apply

  assert {
    condition = toset([for f in output.state_access.folders : "${f.bucket}/${f.prefix}"]) == toset([
      "shared-state/team-a/dev/", "shared-state/team-a/legacy/",
    ])
    error_message = "state_access.folders must list the managed folders"
  }
  assert {
    condition     = output.state_access.buckets == tolist(["ws-a-only"])
    error_message = "state_access.buckets must list only whole-bucket locations"
  }
}

run "a_second_workspace_on_the_same_bucket_gets_only_its_own_folder" {
  # Apply against the mocks so the plan identity's member is known.
  command = apply
  variables {
    workspace       = "ws-b"
    state_locations = [{ backend = "gcs", bucket = "shared-state", prefix = "team-b/" }]
  }

  assert {
    condition     = keys(google_storage_managed_folder.state) == ["shared-state/team-b/"]
    error_message = "ws-b's identity is scoped to team-b/ only"
  }
  assert {
    condition     = length(google_storage_bucket_iam_member.state) == 0
    error_message = "ws-b has no bucket-level grant on the shared bucket"
  }
}

# A prefix is empty or ends in "/": "team-a" is not a managed folder, and as a
# string prefix it would also cover "team-a-old/".
run "a_malformed_prefix_is_refused" {
  command = plan
  variables {
    state_locations = [{ backend = "gcs", bucket = "shared-state", prefix = "team-a" }]
  }
  expect_failures = [var.state_locations]
}

run "state_bucket_without_uniform_access_is_rejected_at_plan" {
  command = plan
  override_data {
    target = data.google_storage_bucket.state["shared-state"]
    values = { uniform_bucket_level_access = false }
  }
  expect_failures = [data.google_storage_bucket.state["shared-state"]]
}

run "gcs_location_needs_a_bucket" {
  command = plan
  variables {
    state_locations = [{ backend = "gcs", prefix = "team-a/" }]
  }
  expect_failures = [var.state_locations]
}

run "azurerm_locations_get_no_gcs_access" {
  command = plan
  variables {
    state_locations = [{ backend = "azurerm", account = "acct", container = "tfstate", prefix = "ws-a/" }]
    azure_state     = { tenant_id = "00000000-0000-0000-0000-00000000000a", subscription_id = "00000000-0000-0000-0000-00000000000b", client_id = "00000000-0000-0000-0000-00000000000c" }
  }

  assert {
    condition     = length(data.google_storage_bucket.state) == 0 && length(google_storage_managed_folder.state) == 0
    error_message = "azurerm locations are bound by the cross-cloud root, not here"
  }
}

# The platform bucket holds every workspace's run inputs and output and every
# upload: no prefix of it, nor the whole bucket, may be a state location.
run "platform_bucket_prefix_is_refused" {
  command = plan
  variables {
    state_locations = [{ backend = "gcs", bucket = "platform-bucket", prefix = "ws/" }]
  }
  expect_failures = [google_storage_managed_folder.state["platform-bucket/ws/"]]
}

run "whole_platform_bucket_is_refused" {
  command = plan
  variables {
    state_locations = [{ backend = "gcs", bucket = "platform-bucket", prefix = "" }]
  }
  expect_failures = [google_storage_bucket_iam_member.state["platform-bucket"]]
}

# time_sleep waits for IAM propagation; mocked, it returns at once.
mock_provider "time" {}
