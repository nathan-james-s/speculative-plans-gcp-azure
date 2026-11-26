output "service_account" {
  description = "The workspace's read-only plan identity."
  value       = google_service_account.runner.email
}

output "service_account_unique_id" {
  description = "Unique ID of the plan identity; the subject for Azure federation (research.md R26)."
  value       = google_service_account.runner.unique_id
}

output "azure_federation" {
  description = "For deploy/crosscloud/gcp-host-azure-state: the federation subject (this service account's unique ID) and the workspace's azurerm state locations; null when the workspace has no azurerm state."
  value = length(local.azurerm_locations) == 0 ? null : {
    subject         = google_service_account.runner.unique_id
    service_account = google_service_account.runner.email
    state_locations = [for l in local.azurerm_locations : { account = l.account, container = l.container, prefix = l.prefix }]
  }
}

output "state_access" {
  description = "Where the plan identity may read state: managed folders (bucket and prefix) and whole buckets."
  value = {
    folders = [for k, f in google_storage_managed_folder.state : { bucket = f.bucket, prefix = f.name }]
    buckets = sort(tolist(local.state_buckets))
  }
}

output "job" {
  description = "The workspace's Cloud Run job, once its grants are in effect."
  value       = google_cloud_run_v2_job.runner.id
  depends_on  = [time_sleep.grants]
}

output "warm_runner" {
  description = "The workspace's warm runner (warm.tf): the worker pool, its topic and subscription; null when warm_runner is off."
  value = !var.warm_runner ? null : {
    kind         = "cloud_run_worker_pool"
    name         = google_cloud_run_v2_worker_pool.warm[0].name
    id           = google_cloud_run_v2_worker_pool.warm[0].id
    topic        = google_pubsub_topic.warm[0].id
    subscription = google_pubsub_subscription.warm[0].id
    cpu          = local.warm_limits.cpu
    memory       = local.warm_limits.memory
    memory_gib   = local.warm_memory_gib
  }
}

output "runner_environment" {
  description = "The runner job's environment (configuration only; it holds no secret)."
  value       = { for e in google_cloud_run_v2_job.runner.template[0].template[0].containers[0].env : e.name => e.value }
}

output "policy_archive_access" {
  description = "The read this plan identity holds on the adopter's plan policy archive in the platform bucket (main.tf, runner_policy_archive): bucket, role, and IAM condition; null without an archive."
  value = length(google_storage_bucket_iam_member.runner_policy_archive) == 0 ? null : {
    bucket    = google_storage_bucket_iam_member.runner_policy_archive[0].bucket
    role      = google_storage_bucket_iam_member.runner_policy_archive[0].role
    condition = google_storage_bucket_iam_member.runner_policy_archive[0].condition[0].expression
  }
}
