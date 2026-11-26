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
  # secret: only role assignments.
}

provider "azurerm" {
  subscription_id = var.subscription_id
  tenant_id       = var.tenant_id
  # Role assignments need no resource provider registration.
  resource_provider_registrations = "none"
  features {}
}
