# The adopter's plan policy archive (plan_policy_bundle.source = "archive"):
# a gzip-compressed tar of Rego files, uploaded to the platform bucket under
# one fixed name outside ws/ and content/, so no workspace's managed folder
# and no lifecycle rule reaches it. Each workspace's runner may read that one
# object (modules/gcp-workspace, runner_policy_archive); the runner checks its
# SHA-256 before unpacking it (internal/runner/policyarchive.go). The deployer
# uploads it with the project rights it already holds (Owner). Nothing is
# created without an archive.
#
# No Content-Encoding is set: with "gzip" Cloud Storage could decompress the
# object on download, and the bytes the runner hashes would not be the
# archive's.

locals {
  plan_policy_key = "policy/plan-policy.tar.gz"
}

resource "google_storage_bucket_object" "plan_policy" {
  count        = var.plan_policy_archive == null ? 0 : 1
  bucket       = google_storage_bucket.platform.name
  name         = local.plan_policy_key
  source       = var.plan_policy_archive.path
  content_type = "application/gzip"
  metadata     = { sha256 = var.plan_policy_archive.sha256 }
}
