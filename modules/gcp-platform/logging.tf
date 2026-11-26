# Logs (FR-021, FR-056).
#
# Audit copy: the Plan API writes one JSON line with "audit": true for every
# request (internal/api/audit.go), and Cloud Run turns it into jsonPayload. A
# sink routes those lines, and nothing else, to a log bucket of their own kept
# retention.audit_days (365 by default); _Default keeps its copy 30 days. No
# platform identity holds a Logging role, so the API can't alter either copy.
#
# Destroy: on minimal, destroy deletes the bucket (Cloud Logging keeps a
# deleted bucket restorable for 7 days). With protect_audit_data (hardened),
# deletion_policy = "PREVENT" makes the provider refuse to delete it until the
# setting is turned off and applied. The bucket is not locked on either
# profile: a lock can never be undone, keeps the bucket until its last entry
# expires (up to retention.audit_days, 730 at most) and forbids shortening the
# retention, yet does not hold against the project's Owner, who can still stop
# the sink or delete the project. An adopter who wants it can lock the bucket
# once by hand (docs/decisions.md).
#
# Cloud Logging has no ingestion cap a project can set (a budget needs the
# billing account). What a project can do is not ingest what it doesn't need:
# exclusions on _Default drop logs before they are stored or billed. They never
# touch the audit sink, which has its own filter.
#
# Cost (Google's list prices, November 2026): ingestion is free for the first 50
# GiB a project a month, then 0.50 USD per GiB; retention past 30 days is about
# 0.01 USD per GiB a month. A year of audit lines at a few MB a day is well
# under a cent a month. Buckets, sinks, and exclusions have no charge of their
# own.

locals {
  audit_log_filter = "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"${local.api_name}\" AND jsonPayload.audit=true"
  # Cloud Run's own request log for the API, one entry per HTTP request,
  # including every refused request from anyone on the internet. The API writes
  # its own request line and an audit line for each, so the platform loses
  # nothing by not storing this one; server errors are kept.
  api_request_log_filter = "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"${local.api_name}\" AND log_id(\"run.googleapis.com/requests\") AND httpRequest.status<500"
}

resource "google_logging_project_bucket_config" "audit" {
  project = var.project_id
  # Global, like _Default. A deleted bucket's name stays taken for 7 days, so
  # the name carries the platform bucket's random suffix: destroy and apply
  # again works at once.
  location        = "global"
  bucket_id       = "${var.name}-audit-${random_id.bucket.hex}"
  retention_days  = var.retention.audit_days
  description     = "${var.name}: the Plan API's audit lines, kept ${var.retention.audit_days} days."
  deletion_policy = var.protect_audit_data ? "PREVENT" : "DELETE"
  depends_on      = [google_project_service.this]
}

resource "google_logging_project_sink" "audit" {
  project     = var.project_id
  name        = "${var.name}-audit"
  description = "The Plan API's audit lines, to their own bucket."
  destination = "logging.googleapis.com/${google_logging_project_bucket_config.audit.id}"
  filter      = local.audit_log_filter
  # A log bucket in the same project needs no grant to the writer identity.
  unique_writer_identity = true
}

resource "google_logging_project_exclusion" "api_requests" {
  count       = var.exclude_api_request_logs ? 1 : 0
  project     = var.project_id
  name        = "${var.name}-api-requests"
  description = "Cloud Run request logs of the Plan API below 500: the API logs each request itself."
  filter      = local.api_request_log_filter
  depends_on  = [google_project_service.this]
}
