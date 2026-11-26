terraform {
  # Works with Terraform >= 1.13 and OpenTofu >= 1.13 (constitution Principle VI;
  # docs/decisions.md, "One Terraform and OpenTofu floor").
  required_version = ">= 1.13"
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = ">= 5.14, < 6.0"
    }
    azuread = {
      source  = "hashicorp/azuread"
      version = ">= 3.10, < 4.0"
    }
    azapi = {
      source  = "azure/azapi"
      version = ">= 2.14, < 3.0"
    }
    msgraph = {
      source  = "microsoft/msgraph"
      version = ">= 0.6, < 1.0"
    }
    random = {
      source  = "hashicorp/random"
      version = ">= 3.7, < 4.0"
    }
    time = {
      source  = "hashicorp/time"
      version = ">= 0.13, < 1.0"
    }
  }

  # Local state is for trying the platform out. For real use, keep state in a
  # storage account you control, for example:
  #
  #   backend "azurerm" {
  #     resource_group_name  = "rg-tfstate"
  #     storage_account_name = "<account>"
  #     container_name       = "tfstate"
  #     key                  = "specplan.tfstate"
  #     use_azuread_auth     = true
  #   }
  #
  # This deployment's state holds no secret values (secrets are created through
  # the management plane, which never returns them), but it does describe the
  # platform, so keep it private.
}

provider "azurerm" {
  subscription_id = var.subscription_id
  tenant_id       = var.tenant_id
  # Platform storage has account keys turned off, so the provider must use
  # Entra ID for blobs, tables, and queues.
  storage_use_azuread = true
  # Register only what the platform uses, so a fresh subscription works and no
  # unrelated providers are registered.
  resource_provider_registrations = "none"
  resource_providers_to_register = concat([
    "Microsoft.App",
    "Microsoft.Consumption",
    "Microsoft.Insights",
    "Microsoft.KeyVault",
    "Microsoft.Logic",
    "Microsoft.ManagedIdentity",
    "Microsoft.OperationalInsights",
    "Microsoft.Storage",
  ], var.image_mirror ? ["Microsoft.ContainerRegistry"] : [], var.profile == "hardened" ? ["Microsoft.Compute", "Microsoft.Network"] : [])

  features {
    key_vault {
      # With purge protection off (the minimal default) a destroyed vault is
      # purged so that destroy leaves nothing behind.
      purge_soft_delete_on_destroy = true
    }
    log_analytics_workspace {
      # Minimal: a destroyed workspace is deleted at once, so destroy leaves
      # nothing. Hardened: it stays soft-deleted, and recoverable, for 14 days,
      # which keeps the audit copy recoverable after its lock was removed
      # (modules/azure-platform, audit_protection.tf).
      permanently_delete_on_destroy = local.log_analytics_permanently_delete
    }
    resource_group {
      prevent_deletion_if_contains_resources = true
    }
  }
}

provider "azuread" {
  tenant_id = var.tenant_id
}

provider "msgraph" {
  tenant_id = var.tenant_id
}

provider "azapi" {
  subscription_id = var.subscription_id
  tenant_id       = var.tenant_id
}
