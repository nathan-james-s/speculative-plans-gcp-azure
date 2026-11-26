output "api_url" {
  description = "The Plan API's URL: the deterministic Cloud Run URL the API is configured with (SPECPLAN_PUBLIC_URL) and that service callers use as their token audience."
  value       = local.api_url
  depends_on  = [google_cloud_run_v2_service.api]
}

output "project_ready" {
  description = "The project ID, available once the project is prepared: every API the platform needs enabled, the default compute service account's Editor role removed, and the Data Access audit logs on. Callers that must wait for that reference this output instead of depending on the whole module: a module-wide depends_on would make the workspaces' create-before-destroy grants force create-before-destroy on everything here, and a plan policy archive replaced that way, under its one fixed name, is deleted right after it is written."
  value       = var.project_id
  depends_on  = [google_project_service.this, google_project_iam_member_remove.default_compute_editor, google_project_iam_audit_config.data_access]
}

output "project_with_apis" {
  description = "The project ID, unknown until the platform's APIs are enabled (it is computed from their IDs): a data source that reads through one of those APIs takes its project from here, so on a first apply it is read during the apply, after the APIs are on, rather than at plan time. Like project_ready, a reference to it never reaches the rest of the module."
  value       = alltrue([for s in google_project_service.this : s.id != ""]) ? var.project_id : var.project_id
}

output "api_settings" {
  description = "The Plan API's environment (configuration only; it holds no secret)."
  value       = local.api_env
}

output "images" {
  description = "The image references the platform runs: { planapi, runner }, through the mirror when image_mirror is on."
  value       = local.images
}

output "image_mirror" {
  description = "Per upstream registry, the Artifact Registry remote repository that caches it, or null."
  value       = var.image_mirror ? { for h, r in google_artifact_registry_repository.mirror : h => r.registry_uri } : null
}

output "logs" {
  description = "The audit log bucket and its sink, and the exclusions on _Default (logging.tf)."
  value = {
    audit = {
      bucket         = google_logging_project_bucket_config.audit.id
      retention_days = google_logging_project_bucket_config.audit.retention_days
      sink           = google_logging_project_sink.audit.name
      filter         = google_logging_project_sink.audit.filter
    }
    exclusions = { for e in google_logging_project_exclusion.api_requests : e.name => e.filter }
  }
}

output "data_access_logs" {
  description = "Services whose Data Access audit logs are on (FR-051), and the log types."
  value       = { for s, c in google_project_iam_audit_config.data_access : s => [for l in c.audit_log_config : l.log_type] }
}

output "services" {
  description = "The APIs the platform enables."
  value       = sort(keys(google_project_service.this))
}

output "api_max_instances" {
  description = "The API service's upper bound on instances, as set on the service."
  value       = one(one(google_cloud_run_v2_service.api.template).scaling).max_instance_count
}

output "storage_ip_filter" {
  description = "The platform bucket's IP filter (vpc_ranges, public_cidrs), or null when the bucket is not filtered."
  value       = local.storage_ip_filter
}

output "destroy_protection" {
  description = "What keeps audit data from destroy (protect_audit_data): whether a plan that would delete it is refused at plan time (audit_protection.tf), the record store's delete protection, whether destroy empties the platform bucket, and the audit log bucket's deletion policy."
  value = {
    refused_at_plan_time          = length(terraform_data.audit_protection) == 1
    records_delete_protection     = google_firestore_database.records.delete_protection_state
    platform_bucket_force_destroy = google_storage_bucket.platform.force_destroy
    audit_log_deletion_policy     = google_logging_project_bucket_config.audit.deletion_policy
  }
}

output "api_service_account" {
  description = "The Plan API's service account email."
  value       = google_service_account.api.email
}

output "bucket" {
  description = "Platform bucket for uploads, run inputs, and output chunks."
  value       = google_storage_bucket.platform.name
}

output "plan_policy_archive" {
  description = "For modules/gcp-workspace: the uploaded plan policy archive's object name and SHA-256 (policy.tf); null without an archive."
  value = var.plan_policy_archive == null ? null : {
    key    = google_storage_bucket_object.plan_policy[0].name
    sha256 = var.plan_policy_archive.sha256
  }
}

output "plan_policy_object" {
  description = "For review: the uploaded plan policy archive object (policy.tf): bucket, name, source, content type, and content encoding (never gzip, which Cloud Storage could undo on download); null without an archive."
  value = var.plan_policy_archive == null ? null : {
    bucket           = google_storage_bucket_object.plan_policy[0].bucket
    name             = google_storage_bucket_object.plan_policy[0].name
    source           = google_storage_bucket_object.plan_policy[0].source
    content_type     = google_storage_bucket_object.plan_policy[0].content_type
    content_encoding = google_storage_bucket_object.plan_policy[0].content_encoding
  }
}

output "database" {
  description = "Firestore database ID."
  value       = google_firestore_database.records.name
}

output "stores" {
  description = "Store configuration given to the API (SPECPLAN_STORES)."
  value       = local.stores_api
}

output "network" {
  description = "The runner network for modules/gcp-hardened: its ID, the runner subnet's range, and the runners' network tag. Kept apart from workspace_inputs, which depends on the bucket that the hardened profile filters by network."
  value = {
    id          = google_compute_network.runner.id
    runner_cidr = google_compute_subnetwork.runner.ip_cidr_range
    runner_tag  = local.runner_tag
  }
}

# Everything a workspace module needs from the platform.
output "workspace_inputs" {
  description = "Inputs for modules/gcp-workspace."
  value = {
    project_id     = var.project_id
    region         = var.region
    name           = var.name
    profile        = var.profile
    labels         = var.labels
    runner_image   = local.images.runner
    catalog        = var.catalog
    bucket         = google_storage_bucket.platform.name
    database       = google_firestore_database.records.name
    network        = google_compute_network.runner.id
    subnetwork     = google_compute_subnetwork.runner.id
    runner_tag     = local.runner_tag
    api_member     = google_service_account.api.member
    secrets_parent = "projects/${var.project_id}"
  }
}
