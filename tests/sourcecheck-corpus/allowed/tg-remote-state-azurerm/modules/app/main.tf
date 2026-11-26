locals {
  tags = merge(var.tags, { managed_by = "opentofu" })
  name = "${var.prefix}-${var.environment}"
}

resource "random_string" "suffix" {
  length  = 6
  special = false
  upper   = false
}

resource "azurerm_resource_group" "this" {
  name     = "rg-${local.name}"
  location = var.location
  tags     = local.tags

  lifecycle {
    prevent_destroy = false
    ignore_changes  = [tags["created_on"]]
    precondition {
      condition     = length(var.location) > 0
      error_message = "location is required"
    }
  }
}

resource "azurerm_storage_account" "this" {
  name                     = "st${replace(local.name, "-", "")}${random_string.suffix.result}"
  resource_group_name      = azurerm_resource_group.this.name
  location                 = azurerm_resource_group.this.location
  account_tier             = "Standard"
  account_replication_type = "LRS"

  dynamic "network_rules" {
    for_each = var.allowed_ips == null ? [] : [1]
    content {
      default_action = "Deny"
      ip_rules       = var.allowed_ips
    }
  }
}

data "azurerm_client_config" "current" {}
