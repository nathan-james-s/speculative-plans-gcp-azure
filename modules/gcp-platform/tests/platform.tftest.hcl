# modules/gcp-platform offline, with mocked providers: `tofu test` or
# `terraform test` in modules/gcp-platform. They prove what the module asks
# Google Cloud for; that a remote repository really serves the images to Cloud
# Run needs a real deployment.

mock_provider "google" {
  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
  mock_resource "google_service_account" {
    defaults = {
      email  = "specplan-api@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-api@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_artifact_registry_repository" {
    defaults = { registry_uri = "us-central1-docker.pkg.dev/example-project/specplan-mirror-ghcr-io" }
  }
}

mock_provider "random" {}

variables {
  project_id = "example-project"
  region     = "us-central1"
  name       = "specplan"
  profile    = "minimal"
  labels     = { app = "specplan", managed-by = "terraform" }
  images = {
    planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
    runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  }
  admins  = []
  issuers = [{ issuer = "https://accounts.google.com", audiences = ["x"], kind = "google" }]
  catalog = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [] }
  rate_limits = {
    requests_per_minute                  = 120
    max_concurrent_runs                  = 10
    service_max_concurrent_per_workspace = 3
  }
  retention         = { output_days = 30, audit_days = 365 }
  api_max_instances = 5
}

run "service_cap_reaches_the_api" {
  command = plan
  variables {
    rate_limits = {
      requests_per_minute                  = 60
      max_concurrent_runs                  = 4
      service_max_concurrent_per_workspace = 2
    }
  }
  assert {
    condition     = output.api_settings.SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE == "2"
    error_message = "internal/config reads SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE"
  }
}

# Runners use Direct VPC egress, which firewall rules logging does not support:
# the deny rule carries no log_config that would claim otherwise, and the
# runner subnet's VPC Flow Logs, at full sampling, record connections.
run "runner_egress_is_denied_and_recorded_by_flow_logs" {
  command = plan
  assert {
    condition     = one(google_compute_firewall.deny_all_egress.deny).protocol == "all" && google_compute_firewall.deny_all_egress.destination_ranges == toset(["0.0.0.0/0"])
    error_message = "runners' other egress is denied"
  }
  assert {
    condition     = length(google_compute_firewall.deny_all_egress.log_config) == 0
    error_message = "the deny rule must not claim firewall logging, which Direct VPC egress does not support"
  }
  assert {
    condition     = google_compute_subnetwork.runner.log_config[0].flow_sampling == 1 && google_compute_subnetwork.runner.log_config[0].metadata == "INCLUDE_ALL_METADATA"
    error_message = "the runner subnet keeps VPC Flow Logs at full sampling"
  }
}

run "public_images_by_default" {
  command = plan
  assert {
    condition     = length(google_artifact_registry_repository.mirror) == 0 && length(google_project_service.artifactregistry) == 0
    error_message = "no repository and no Artifact Registry API without image_mirror"
  }
  assert {
    condition     = output.images.planapi == var.images.planapi && output.workspace_inputs.runner_image == var.images.runner
    error_message = "images are pulled as given"
  }
}

run "mirror_is_a_remote_repository_per_upstream" {
  command = apply
  variables {
    image_mirror = true
  }
  assert {
    condition     = keys(google_artifact_registry_repository.mirror) == ["ghcr.io"]
    error_message = "one remote repository for the one upstream registry"
  }
  assert {
    condition = (
      google_artifact_registry_repository.mirror["ghcr.io"].mode == "REMOTE_REPOSITORY" &&
      google_artifact_registry_repository.mirror["ghcr.io"].format == "DOCKER" &&
      google_artifact_registry_repository.mirror["ghcr.io"].location == "us-central1" &&
      google_artifact_registry_repository.mirror["ghcr.io"].repository_id == "specplan-mirror-ghcr-io" &&
      one(one(google_artifact_registry_repository.mirror["ghcr.io"].remote_repository_config).docker_repository).custom_repository[0].uri == "https://ghcr.io"
    )
    error_message = "a regional Docker remote repository whose upstream is https://ghcr.io"
  }
  assert {
    condition     = length(one(google_artifact_registry_repository.mirror["ghcr.io"].remote_repository_config).upstream_credentials) == 0
    error_message = "no upstream credentials are stored"
  }
  assert {
    condition = (
      output.images.planapi == "us-central1-docker.pkg.dev/example-project/specplan-mirror-ghcr-io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111" &&
      output.workspace_inputs.runner_image == "us-central1-docker.pkg.dev/example-project/specplan-mirror-ghcr-io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    )
    error_message = "the same digests, pulled through the mirror, for the API and the jobs"
  }
  assert {
    condition     = google_cloud_run_v2_service.api.template[0].containers[0].image == output.images.planapi
    error_message = "the API runs the mirrored image"
  }
}

run "docker_hub_uses_the_preset_upstream" {
  command = plan
  variables {
    image_mirror = true
    images = {
      planapi = "docker.io/example/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "docker.io/example/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  assert {
    condition = (
      one(one(google_artifact_registry_repository.mirror["docker.io"].remote_repository_config).docker_repository).public_repository == "DOCKER_HUB" &&
      length(one(one(google_artifact_registry_repository.mirror["docker.io"].remote_repository_config).docker_repository).custom_repository) == 0
    )
    error_message = "Docker Hub is Artifact Registry's DOCKER_HUB preset"
  }
}

# Images already in Google's registries need no mirror; refusing says so
# instead of creating a repository that mirrors Google from Google.
run "mirror_refuses_images_already_in_artifact_registry" {
  command = plan
  variables {
    image_mirror = true
    images = {
      planapi = "us-docker.pkg.dev/cloudrun/container/hello@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  expect_failures = [google_artifact_registry_repository.mirror["us-docker.pkg.dev"]]
}

# The API starts only after its grants have had time to apply everywhere, so it
# never answers 500 for missing permissions after a fresh apply. That two
# minutes is long enough was checked on a real deployment
# (docs/validation-gcp.md, "IAM propagation after a fresh apply").
run "api_starts_after_its_grants_propagate" {
  command = apply
  assert {
    condition     = time_sleep.api_grants.create_duration == "120s"
    error_message = "the default wait is two minutes: ${time_sleep.api_grants.create_duration}"
  }
  assert {
    condition = (time_sleep.api_grants.triggers.records == google_project_iam_member.api_records.id &&
      time_sleep.api_grants.triggers.objects == google_storage_bucket_iam_member.api_objects.id &&
      time_sleep.api_grants.triggers.bucket_reader == google_storage_bucket_iam_binding.legacy_bucket_reader.id &&
    time_sleep.api_grants.triggers.object_reader == google_storage_bucket_iam_binding.legacy_object_reader.id)
    error_message = "every grant the API uses is a trigger, so the wait follows it and a replaced grant waits again"
  }
}

run "api_wait_is_whole_seconds" {
  command = plan
  variables {
    iam_propagation_seconds = -1
  }
  expect_failures = [var.iam_propagation_seconds]
}

# --- Retention and logs (FR-021, FR-052, FR-056) -----------------------------------

run "audit_lines_go_to_a_bucket_kept_audit_days" {
  command = apply
  variables {
    retention = { output_days = 14, audit_days = 400 }
  }
  override_resource {
    target = random_id.bucket
    values = { hex = "a1b2c3d4" }
  }
  assert {
    condition     = google_logging_project_bucket_config.audit.retention_days == 400 && google_logging_project_bucket_config.audit.bucket_id == "specplan-audit-${random_id.bucket.hex}"
    error_message = "the audit bucket keeps audit_days, under a name that can be reused at once after destroy"
  }
  assert {
    condition     = google_logging_project_bucket_config.audit.locked != true
    error_message = "the bucket is not locked, so destroy can remove it"
  }
  assert {
    condition     = google_logging_project_sink.audit.destination == "logging.googleapis.com/${google_logging_project_bucket_config.audit.id}"
    error_message = "the sink writes to the audit bucket"
  }
  assert {
    condition     = google_logging_project_sink.audit.filter == "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"specplan-api\" AND jsonPayload.audit=true"
    error_message = "the sink takes the API's audit lines and nothing else"
  }
  assert {
    condition = (output.api_settings.SPECPLAN_RETENTION_OUTPUT_DAYS == "14" &&
    output.api_settings.SPECPLAN_RETENTION_AUDIT_DAYS == "400")
    error_message = "both periods reach the API, which removes old run and audit records (internal/config)"
  }
  assert {
    condition = (one(one(google_storage_bucket.platform.lifecycle_rule).condition).age == 14 &&
      toset(one(one(google_storage_bucket.platform.lifecycle_rule).condition).matches_prefix) == toset(["ws/", "content/"]) &&
    one(one(google_storage_bucket.platform.lifecycle_rule).action).type == "Delete")
    error_message = "bundles, run inputs, and output are deleted after output_days"
  }
}

# The exclusion keeps out of _Default what anyone on the internet can make the
# platform log, and never matches an audit line.
run "api_request_logs_are_excluded_but_never_audit_lines" {
  command = plan
  assert {
    condition     = google_logging_project_exclusion.api_requests[0].filter == "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"specplan-api\" AND log_id(\"run.googleapis.com/requests\") AND httpRequest.status<500"
    error_message = "only Cloud Run's request log of the API, below 500"
  }
  assert {
    condition     = !strcontains(google_logging_project_exclusion.api_requests[0].filter, "jsonPayload")
    error_message = "the exclusion can't match the API's own lines, audit lines among them"
  }
}

run "api_request_logs_can_be_kept" {
  command = plan
  variables {
    exclude_api_request_logs = false
  }
  assert {
    condition     = length(google_logging_project_exclusion.api_requests) == 0
    error_message = "the exclusion is optional"
  }
}

run "gcloud_sign_in_setting_reaches_the_api" {
  command = plan
  variables {
    allow_gcloud_sign_in = false
  }
  assert {
    condition     = output.api_settings.SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN == "false"
    error_message = "the API reads SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN"
  }
}

# --- Sweep trigger --------------------------------------------------------------------
#
# The API scales to zero, so a scheduler calls its sweep. The trigger's
# identity holds nothing and is named to the API as the only non-admin that may
# sweep.

run "a_scheduler_calls_the_sweep_as_an_identity_with_no_role" {
  command = apply
  override_resource {
    target = google_service_account.sweeper
    values = {
      email  = "specplan-sweep@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-sweep@example-project.iam.gserviceaccount.com"
    }
  }
  assert {
    condition = (google_cloud_scheduler_job.sweep.schedule == "*/15 * * * *" &&
      one(google_cloud_scheduler_job.sweep.http_target).http_method == "POST" &&
    one(google_cloud_scheduler_job.sweep.http_target).uri == "https://specplan-api-123456789012.us-central1.run.app/internal/sweep")
    error_message = "every 15 minutes, POST <api_url>/internal/sweep"
  }
  assert {
    condition = (one(one(google_cloud_scheduler_job.sweep.http_target).oidc_token).service_account_email == google_service_account.sweeper.email &&
    one(one(google_cloud_scheduler_job.sweep.http_target).oidc_token).audience == "https://specplan-api-123456789012.us-central1.run.app")
    error_message = "signed as the sweep identity, for the API URL as audience (which the API trusts for service identities)"
  }
  assert {
    condition     = output.api_settings.SPECPLAN_SWEEP_PRINCIPALS == "google:${lower(google_service_account.sweeper.email)}"
    error_message = "the API lets that identity, and only it besides admins, sweep"
  }
  assert {
    condition     = google_project_service.this["cloudscheduler.googleapis.com"].service == "cloudscheduler.googleapis.com"
    error_message = "the root enables Cloud Scheduler itself"
  }
}

run "sweep_interval_divides_the_hour" {
  command = plan
  variables {
    sweep_interval_minutes = 7
  }
  expect_failures = [var.sweep_interval_minutes]
}

run "gcloud_sign_in_is_allowed_by_default" {
  command = plan
  assert {
    condition     = output.api_settings.SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN == "true"
    error_message = "allow_gcloud_sign_in defaults to true"
  }
}

# time_sleep waits for IAM propagation; mocked, it returns at once.
mock_provider "time" {}
