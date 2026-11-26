output "bucket" {
  description = "The sample state bucket."
  value       = google_storage_bucket.state.name
}

output "apply_service_account" {
  description = "The stand-in apply identity. Apply the sample units as it (GOOGLE_IMPERSONATE_SERVICE_ACCOUNT)."
  value       = google_service_account.apply.email
}

output "state_locations" {
  description = "State locations of the two workspaces sharing the bucket, payments-dev (examples/sample-estate/gcp/live/payments-dev) and network-prod (live/network-prod). Use them as workspaces[*].state_locations."
  value       = { for k, p in local.prefixes : k => [{ backend = "gcs", bucket = google_storage_bucket.state.name, prefix = p }] }
}

output "workspaces" {
  description = "The two sample workspaces in the shape of deploy/gcp's workspaces variable. deploy/gcp adds them itself when deploy_sample_estate is true."
  value = { for k, p in local.prefixes : k => {
    state_locations         = [{ backend = "gcs", bucket = google_storage_bucket.state.name, prefix = p, account = "", container = "" }]
    read_scopes             = [var.project_id]
    developers              = local.developers[k]
    third_party_credentials = k == "payments-dev" ? { TF_VAR_DB_PASSWORD = local.planted_secret_id } : {}
    extra_read_actions      = []
    module_source_allowlist = []
    run_timeout_minutes     = 30
    warm_runner             = var.warm_runner && k == "payments-dev"
  } }
}

output "substitutions" {
  description = "Placeholders in examples/sample-estate/gcp and their values for this deployment. Replace them in a copy of the example before applying or planning it."
  value = {
    SAMPLE_STATE_BUCKET = google_storage_bucket.state.name
    SAMPLE_PROJECT_ID   = var.project_id
  }
}

output "planted_secret" {
  description = "Where the planted secret is: the Secret Manager secret the runner loads into DB_PASSWORD for unit live/payments-dev/app, whose state then holds the value (masked, and base64-encoded without a mask). The module creates no value."
  value = {
    secret_id = local.planted_secret_id
    variable  = "TF_VAR_DB_PASSWORD"
    unit      = "live/payments-dev/app"
    object    = "${local.prefixes.payments-dev}app/default.tfstate"
  }
}

output "conformance" {
  description = "The conformance suite's test callers (service account emails), or null without conformance."
  value = var.conformance ? {
    caller            = google_service_account.test_caller["caller"].email
    other_caller      = google_service_account.test_caller["other"].email
    unassigned_caller = google_service_account.test_caller["unassigned"].email
    apply             = google_service_account.apply.email
  } : null
}
