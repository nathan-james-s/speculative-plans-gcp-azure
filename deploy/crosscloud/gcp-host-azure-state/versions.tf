terraform {
  # Works with Terraform >= 1.13 and OpenTofu >= 1.13 (constitution Principle VI;
  # docs/decisions.md, "One Terraform and OpenTofu floor").
  required_version = ">= 1.13"
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = ">= 5.14, < 6.0"
    }
    time = {
      source  = "hashicorp/time"
      version = ">= 0.13, < 1.0"
    }
  }

  # Local state is for trying it out. For real use, keep state in a storage
  # account you control (see deploy/azure/versions.tf). The state holds no
  # secret: managed identities have none, and federated credentials are trust
  # rules, not keys.
}

provider "azurerm" {
  subscription_id = var.subscription_id
  tenant_id       = var.crosscloud_inputs.azure_state.tenant_id
  # Register nothing beyond what this root uses.
  resource_provider_registrations = "none"
  resource_providers_to_register  = ["Microsoft.ManagedIdentity"]
  features {
    resource_group {
      prevent_deletion_if_contains_resources = true
    }
  }
}
