# Fixture for the Azure integration test (internal/cloud/azure/integration_test.go).
# It creates a storage account and a Key Vault, and gives the identity running
# the test the data roles it needs. Apply it, run the test, then destroy it.
#
#   tofu init && tofu apply
#   export SPECPLAN_AZURE_IT_ACCOUNT=$(tofu output -raw account)
#   export SPECPLAN_AZURE_IT_VAULT=$(tofu output -raw vault_url)
#   go test -race -run Integration ./internal/cloud/azure/
#   tofu destroy
terraform {
  required_version = ">= 1.13"
  required_providers {
    azurerm = { source = "hashicorp/azurerm", version = "~> 5.14" }
    random  = { source = "hashicorp/random", version = "~> 3.7" }
  }
}

provider "azurerm" {
  features {
    key_vault {
      purge_soft_delete_on_destroy = true
    }
  }
  storage_use_azuread             = true
  resource_provider_registrations = "none"
}

variable "location" {
  type    = string
  default = "eastus"
}

locals { tags = { app = "specplan", purpose = "integration-test" } }

data "azurerm_client_config" "current" {}

resource "random_string" "suffix" {
  length  = 8
  upper   = false
  special = false
}

resource "azurerm_resource_group" "it" {
  name     = "specplan-it-${random_string.suffix.result}"
  location = var.location
  tags     = local.tags
}

resource "azurerm_storage_account" "it" {
  name                            = "spit${random_string.suffix.result}"
  resource_group_name             = azurerm_resource_group.it.name
  location                        = azurerm_resource_group.it.location
  account_tier                    = "Standard"
  account_replication_type        = "LRS"
  shared_access_key_enabled       = false
  allow_nested_items_to_be_public = false
  min_tls_version                 = "TLS1_2"
  tags                            = local.tags
}

resource "azurerm_key_vault" "it" {
  name                       = "kvit${random_string.suffix.result}"
  resource_group_name        = azurerm_resource_group.it.name
  location                   = azurerm_resource_group.it.location
  tenant_id                  = data.azurerm_client_config.current.tenant_id
  sku_name                   = "standard"
  rbac_authorization_enabled = true
  purge_protection_enabled   = false
  soft_delete_retention_days = 7
  tags                       = local.tags
}

resource "azurerm_role_assignment" "data" {
  for_each = {
    blob  = [azurerm_storage_account.it.id, "Storage Blob Data Contributor"]
    table = [azurerm_storage_account.it.id, "Storage Table Data Contributor"]
    queue = [azurerm_storage_account.it.id, "Storage Queue Data Contributor"]
    vault = [azurerm_key_vault.it.id, "Key Vault Secrets Officer"]
  }
  scope                = each.value[0]
  role_definition_name = each.value[1]
  principal_id         = data.azurerm_client_config.current.object_id
}

output "account" { value = azurerm_storage_account.it.name }
output "vault_url" { value = azurerm_key_vault.it.vault_uri }
