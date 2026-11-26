# The sweep trigger. The Plan API finalizes runs nobody read and prunes old
# records in a sweep (internal/api/sweep.go). It sweeps every minute while an
# instance is alive, but Cloud Run scales it to zero, so a Cloud Scheduler job
# calls POST <api_url>/internal/sweep every sweep_interval_minutes.
#
# The job signs its request with an OIDC token for a service account of its
# own, whose audience is the API URL (a service caller's audience, which the
# API already trusts). The account holds no role anywhere and has no key; the
# API lets it call the sweep and nothing else (SPECPLAN_SWEEP_PRINCIPALS), and
# it has no assignment, so every other request is refused. Cloud Scheduler's
# service agent mints its tokens; the deployer, as project owner, may let the
# job use it.
#
# Cost: Cloud Scheduler is 0.10 USD a job a month, with 3 jobs free per billing
# account (Google's list price, November 2026); each run is one short request
# to the API.

resource "google_service_account" "sweeper" {
  project      = var.project_id
  account_id   = "${var.name}-sweep"
  display_name = "${var.name} sweep trigger"
  description  = "Cloud Scheduler calls the Plan API's sweep as this account. No role, no key."
  depends_on   = [google_project_service.this]
}

resource "google_cloud_scheduler_job" "sweep" {
  project          = var.project_id
  region           = var.region
  name             = "${var.name}-sweep"
  description      = "Calls the Plan API's sweep: finalize unread runs, prune old records."
  schedule         = "*/${var.sweep_interval_minutes} * * * *"
  time_zone        = "Etc/UTC"
  attempt_deadline = "180s"

  retry_config {
    retry_count = 0
  }

  http_target {
    http_method = "POST"
    uri         = "${local.api_url}/internal/sweep"
    oidc_token {
      service_account_email = google_service_account.sweeper.email
      audience              = local.api_url
    }
  }

  depends_on = [google_project_service.this, google_cloud_run_v2_service.api]
}
