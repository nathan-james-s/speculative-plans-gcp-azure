# Audit data with protect_audit_data (the hardened profile): a plan that would
# delete it is refused before anything is deleted.
#
# The three settings on the resources themselves (Firestore delete protection,
# no force_destroy on the platform bucket, deletion_policy PREVENT on the audit
# log bucket) only refuse each delete when its turn comes. A plain `destroy`
# deletes everything else first, in dependency order, and stops there: on a
# real deployment it deleted 87 of 106 resources (the API, the jobs, the worker
# pool, the identities and their grants, the proxy, the firewall rules, the
# workspace and assignment records in the store, the Data Access audit
# settings) before the three refused, and left a platform that no longer works
# and that `apply` had to rebuild.
#
# This marker holds no data and costs nothing. prevent_destroy makes OpenTofu
# and Terraform refuse, at plan time, any plan that would delete it: `destroy`,
# switching to minimal or turning protect_audit_data off, and any change that
# would replace one of the three resources (triggers_replace names them). The
# whole plan is refused, so nothing is deleted. The deliberate path (docs/
# deploy-gcp.md, "Destroy") removes the marker from state first:
#
#   tofu state rm 'module.platform.terraform_data.audit_protection[0]'
#   (hardened.protect_audit_data = false) tofu apply, then tofu destroy
resource "terraform_data" "audit_protection" {
  count = var.protect_audit_data ? 1 : 0
  triggers_replace = {
    records    = google_firestore_database.records.id
    bucket     = google_storage_bucket.platform.id
    audit_logs = google_logging_project_bucket_config.audit.id
  }

  lifecycle {
    prevent_destroy = true
  }
}
