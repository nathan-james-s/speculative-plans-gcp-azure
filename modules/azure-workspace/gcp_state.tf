# GCP state from the Azure host (spec US4, research.md R25,
# docs/spikes/azure-to-gcp.md).
#
# This module grants nothing in GCP. It derives the names the cross-cloud root
# (deploy/crosscloud/azure-host-gcp-state) creates there, and tells the runner
# how to reach them:
#
#   - the audience application, an Entra application whose ID URI is the
#     audience of the token the runner presents to Google. Assignment is
#     required, and only runner identities are assigned its runner role
#     (FR-057);
#   - the workload identity pool and its provider, which trust that tenant and
#     that audience;
#   - the workspace's read-only service account, which only this workspace's
#     managed identity may impersonate.
#
# The names are derived from the deployment's name and random suffix, so the
# runner's settings don't wait for the cross-cloud root, and a redeployment
# never reuses a pool ID or an application ID URI that is still soft-deleted
# (Google keeps a deleted pool's ID for 30 days; Entra keeps a deleted
# application's URIs while it is in deleted items).
#
# The runner gets no key or secret, only names: SPECPLAN_GCP_FEDERATION
# (internal/cloud/azure, GCPFederation).

locals {
  gcs_locations = [for l in var.config.state_locations : l if l.backend == "gcs"]
  gcp_enabled   = var.gcp_state != null && length(local.gcs_locations) > 0

  gcp_pool_id     = "${var.name}-az-${var.platform.suffix}"
  gcp_provider_id = "entra"
  gcp_audience    = "api://${var.platform.stores.tenant}/${var.name}-gcp-${var.platform.suffix}"

  # Service account IDs are 6-30 characters. The same scheme as
  # modules/gcp-workspace, with -xc- instead of -ws-, so a GCP-hosted deployment
  # of the same name in the same project never collides with it.
  gcp_sa_name = "${var.name}-xc-${var.workspace}"
  gcp_sa_id = length(local.gcp_sa_name) <= 30 ? local.gcp_sa_name : format("%s-xc-%s-%s",
  substr(var.name, 0, 8), substr(var.workspace, 0, 12), substr(sha1(var.workspace), 0, 5))

  gcp_federation = local.gcp_enabled ? {
    audience        = local.gcp_audience
    provider        = "//iam.googleapis.com/projects/${var.gcp_state.project_number}/locations/global/workloadIdentityPools/${local.gcp_pool_id}/providers/${local.gcp_provider_id}"
    service_account = "${local.gcp_sa_id}@${var.gcp_state.project_id}.iam.gserviceaccount.com"
  } : null

  # gcs locations the cross-cloud root can scope with managed folders: a
  # bucket name, and a prefix that is empty (the whole bucket) or ends in "/".
  bad_gcs_locations = [for l in local.gcs_locations : "${coalesce(l.bucket, "<no bucket>")}/${l.prefix}" if !(
    can(regex("^[a-z0-9][a-z0-9_.-]{1,220}[a-z0-9]$", l.bucket)) && l.account == null && l.container == null &&
    (l.prefix == "" || (endswith(l.prefix, "/") && !startswith(l.prefix, "/") && !strcontains(l.prefix, "..")))
  )]
}

# Checks only: nothing is created in either cloud.
resource "terraform_data" "gcp_state" {
  count = length(local.gcs_locations) > 0 ? 1 : 0
  input = local.gcp_federation

  lifecycle {
    precondition {
      condition     = length(local.bad_gcs_locations) == 0
      error_message = "Workspace ${var.workspace}: a gcs state location needs a bucket name and no account or container, and its prefix must be empty or end in \"/\" (no leading \"/\" or \"..\"): ${join(", ", local.bad_gcs_locations)}."
    }
  }
}

# deploy/azure refuses gcs locations without gcp_state. Without it the runner
# gets no GCP settings and refuses to plan those units ("Credentials for gcp
# could not be prepared").
