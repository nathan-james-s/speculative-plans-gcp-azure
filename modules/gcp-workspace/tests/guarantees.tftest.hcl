# The plan identity's narrowest grants, and the workspace's labels, offline with
# mocked providers. Each assertion pins one setting, so widening a grant or
# dropping a label in main.tf or warm.tf fails `make tf-test`. The conformance
# suite shows Google enforcing the grants on a real deployment.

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
    labels         = { app = "specplan", managed-by = "terraform" }
    runner_image   = "example.invalid/runner:test"
    catalog        = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [], data_source_allowlist = ["google_kms_secret"] }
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
  state_locations         = [{ backend = "gcs", bucket = "state", prefix = "ws-a/" }]
  third_party_credentials = { DATADOG_API_KEY = "ws-a-datadog", TF_VAR_token = "ws-a-token" }
}

# Secret access is per secret, never on the project: the plan identity reads the
# secrets its own workspace maps, and no other.
run "secret_access_is_each_own_secret_only" {
  command = apply
  assert {
    condition     = toset(keys(google_secret_manager_secret_iam_member.runner)) == toset(["ws-a-datadog", "ws-a-token"])
    error_message = "one grant per secret the workspace maps"
  }
  assert {
    condition = alltrue([for k, m in google_secret_manager_secret_iam_member.runner :
      m.role == "roles/secretmanager.secretAccessor" && m.secret_id == k && m.project == "example-project" &&
    m.member == google_service_account.runner.member])
    error_message = "secretAccessor, on that secret, for this workspace's identity"
  }
  assert {
    condition = alltrue([for m in google_project_iam_member.reader :
    !strcontains(m.role, "secretmanager")])
    error_message = "no project-level Secret Manager role"
  }
}

run "no_credentials_no_secret_access" {
  command = plan
  variables {
    third_party_credentials = {}
  }
  assert {
    condition     = length(google_secret_manager_secret_iam_member.runner) == 0
    error_message = "a workspace without credentials reads no secret"
  }
}

# Output chunks only: create (never replace or delete), and only names under
# ws/<workspace>/runs/<run>/out/ of the platform bucket, <run> being one path
# segment. The whole condition is compared, so widening any part of it fails.
run "runner_output_is_create_only_and_conditioned" {
  command = apply
  assert {
    condition     = google_storage_bucket_iam_member.runner_create_output.role == "roles/storage.objectCreator"
    error_message = "objectCreator: create, never overwrite (overwriting needs storage.objects.delete)"
  }
  assert {
    condition     = google_storage_bucket_iam_member.runner_create_output.bucket == "platform-bucket" && google_storage_bucket_iam_member.runner_create_output.member == google_service_account.runner.member
    error_message = "on the platform bucket, for this workspace's identity"
  }
  assert {
    condition = (one(google_storage_bucket_iam_member.runner_create_output.condition).expression ==
    "resource.name.startsWith(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/\") && resource.name.extract(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/{run}/out/\") != \"\" && resource.name.extract(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/{run}/out/\") == resource.name.extract(\"projects/_/buckets/platform-bucket/objects/ws/ws-a/runs/{run}/\")")
    error_message = "the condition anchors this workspace's runs and requires out/ straight after one run segment: ${one(google_storage_bucket_iam_member.runner_create_output.condition).expression}"
  }
  assert {
    condition     = one(google_storage_bucket_iam_member.runner_create_output.condition).title == "ws-a-output-chunks-only"
    error_message = "the condition's title names the workspace"
  }
}

# The workspace's catalog, data source allowlist included, is the runner's.
run "runner_gets_the_catalog_with_its_data_source_allowlist" {
  command = apply
  assert {
    condition     = jsondecode(output.runner_environment["SPECPLAN_CATALOG"]).data_source_allowlist == ["google_kms_secret"]
    error_message = "SPECPLAN_CATALOG carries data_source_allowlist"
  }
}

# --- Labels (FR-056): every labelled type, with the workspace's name -----------------

run "every_labelled_resource_type_carries_the_labels" {
  command = plan
  variables {
    warm_runner = true
  }
  assert {
    condition = (google_cloud_run_v2_job.runner.labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }) &&
    one(google_cloud_run_v2_job.runner.template).labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }))
    error_message = "google_cloud_run_v2_job and its executions"
  }
  assert {
    condition = (google_cloud_run_v2_worker_pool.warm[0].labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }) &&
    one(google_cloud_run_v2_worker_pool.warm[0].template).labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" }))
    error_message = "google_cloud_run_v2_worker_pool and its revisions"
  }
  assert {
    condition     = google_pubsub_topic.warm[0].labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" })
    error_message = "google_pubsub_topic"
  }
  assert {
    condition     = google_pubsub_subscription.warm[0].labels == tomap({ app = "specplan", managed-by = "terraform", workspace = "ws-a" })
    error_message = "google_pubsub_subscription"
  }
}
