output "provider" {
  description = "The pool provider's full resource name: the audience of the STS exchange. deploy/azure gives the runners the same value."
  value       = "//iam.googleapis.com/${local.pool_name}/providers/${google_iam_workload_identity_pool_provider.entra.workload_identity_pool_provider_id}"
  depends_on  = [time_sleep.grants]
}

output "audience_application" {
  description = "The audience application: its client ID and ID URI, whether assignment is required, and the identities assigned its runner role."
  value = {
    client_id                    = azuread_application.audience.client_id
    identifier_uri               = local.in.audience
    app_role_assignment_required = azuread_service_principal.audience.app_role_assignment_required
    assigned                     = sort([for a in azuread_app_role_assignment.runner : a.principal_object_id])
  }
}

output "identities" {
  description = "Per workspace: the service account, the one subject that may impersonate it, and every grant it holds, for review."
  value = { for ws, sa in google_service_account.plan : ws => {
    service_account = sa.email
    impersonator    = google_service_account_iam_member.federation[ws].member
    state_access = concat(
      [for k, m in google_storage_managed_folder_iam_member.state : { bucket = m.bucket, prefix = m.managed_folder, role = m.role } if local.locations[k].ws == ws],
      [for k, m in google_storage_bucket_iam_member.state : { bucket = m.bucket, prefix = "", role = m.role } if local.locations[k].ws == ws],
    )
    read_scopes = [for k, r in local.readers : r.project if r.ws == ws]
  } }
}
