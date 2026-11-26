# Azure state from the GCP host (spec US4, research.md R26,
# docs/spikes/gcp-to-azure.md).
#
# This module grants nothing in Azure. The workspace's Azure plan identity, a
# user-assigned managed identity whose federated credential trusts only this
# workspace's service account (issuer https://accounts.google.com, subject the
# service account's unique ID, audience api://AzureADTokenExchange), and its
# read-only roles are created by deploy/crosscloud/gcp-host-azure-state, which
# reads this module's azure_federation output. That root's client ID comes back
# through azure_state.client_id, and the runner gets names only, no key or
# secret: SPECPLAN_AZURE_FEDERATION (internal/cloud/gcp, AzureFederation).
#
# Egress: on the minimal profile a runner reaches Google APIs only
# (modules/gcp-platform/network.tf), so Entra and Blob Storage are out of its
# reach; deploy/gcp accepts azure_state on the hardened profile only, whose
# proxy allows those names. See docs/spikes/gcp-to-azure.md.

locals {
  azurerm_locations = [for l in var.state_locations : l if l.backend == "azurerm"]

  azure_federation = (var.azure_state != null && length(local.azurerm_locations) > 0 ? (
    try(var.azure_state.client_id, null) == null ? null : {
      tenant_id       = var.azure_state.tenant_id
      client_id       = var.azure_state.client_id
      subscription_id = var.azure_state.subscription_id
    }
  ) : null)
}

# Checks only: nothing is created in either cloud.
resource "terraform_data" "azure_state" {
  count = length(local.azurerm_locations) > 0 ? 1 : 0
  input = local.azure_federation

  lifecycle {
    precondition {
      # The prefix goes into an ABAC condition between single quotes.
      condition     = alltrue([for l in local.azurerm_locations : !can(regex("['\\\\]", l.prefix))])
      error_message = "Workspace ${local.ws}: an azurerm state location prefix may not contain quotes or backslashes."
    }
  }
}

# Until the cross-cloud root has been applied and its client ID passed back, the
# runner has no Azure identity and plans of this workspace's azurerm units fail
# with "Credentials for azure could not be prepared". A warning, not an error:
# the first apply must create the service account the cross-cloud root binds.
# deploy/gcp refuses azurerm locations without azure_state outright.
check "azure_state_bound" {
  assert {
    condition     = length(local.azurerm_locations) == 0 || var.azure_state == null || local.azure_federation != null
    error_message = "Workspace ${local.ws} has azurerm state but no Azure plan identity yet: set azure_state, apply deploy/crosscloud/gcp-host-azure-state with this root's crosscloud_inputs, then set azure_state.client_ids from its azure_state output and apply this root again."
  }
}
