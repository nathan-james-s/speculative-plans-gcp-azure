data "azuread_client_config" "current" {}

resource "random_string" "suffix" {
  length  = 6
  upper   = false
  special = false
  numeric = true
}

locals {
  suffix = random_string.suffix.result
  # Storage account names: 3-24 lowercase letters and digits, globally unique.
  compact = substr(replace(lower(var.name), "/[^a-z0-9]/", ""), 0, 12)
  # The deploying identity. It gets data-plane roles on the platform's own
  # storage and vault so that Terraform can write registry records and create
  # empty secrets; Owner alone grants no data access.
  deployer_object_id = data.azuread_client_config.current.object_id
}

resource "azurerm_resource_group" "platform" {
  name     = "rg-${var.name}"
  location = var.location
  tags     = var.tags
}
