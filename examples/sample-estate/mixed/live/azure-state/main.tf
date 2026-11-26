# A unit whose state is in Azure Blob Storage. On a GCP-hosted platform the
# runner reaches it with the workspace's Azure plan identity through workload
# identity federation (deploy/crosscloud/gcp-host-azure-state); on an
# Azure-hosted one, with the workspace's managed identity.
#
# MIXED_STATE_ACCOUNT, MIXED_PREFIX, and MIXED_RESOURCE_GROUP are placeholders:
# replace them in a copy (README.md). Backend settings must be literals.
terraform {
  backend "azurerm" {
    storage_account_name = "MIXED_STATE_ACCOUNT"
    container_name       = "tfstate"
    key                  = "MIXED_PREFIX/azure-state/terraform.tfstate"
    use_azuread_auth     = true
  }
  # Exactly the version in the runner image's provider mirror
  # (images/runner/providers.hcl); runners can't download any other.
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "5.14.0"
    }
  }
}

provider "azurerm" {
  features {}
}

# marker_id is random at apply and recorded only in this unit's state: a plan
# that shows "No changes" for it read the state for real.
resource "terraform_data" "marker" {
  input = "azure"
}

# A real Azure read during refresh: proves the provider, not only the backend,
# uses the federated identity (Reader on the resource group).
data "azurerm_resource_group" "state" {
  name = "MIXED_RESOURCE_GROUP"
}

output "marker_id" {
  value = terraform_data.marker.id
}

output "state_resource_group_location" {
  value = data.azurerm_resource_group.state.location
}
