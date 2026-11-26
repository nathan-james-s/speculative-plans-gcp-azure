terraform {
  required_version = ">= 1.8"
  backend "azurerm" {
    resource_group_name  = "rg-tfstate"
    storage_account_name = "sttfstateexample"
    container_name       = "tfstate"
    key                  = "network/terraform.tfstate"
    use_azuread_auth     = true
  }
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "~> 4.0"
    }
  }
}

provider "azurerm" {
  features {
    resource_group {
      prevent_deletion_if_contains_resources = true
    }
  }
  subscription_id     = "00000000-0000-0000-0000-000000000000"
  storage_use_azuread = true
}

provider "azurerm" {
  alias = "hub"
  features {}
  subscription_id = "11111111-1111-1111-1111-111111111111"
}

module "network" {
  source        = "./modules/network"
  address_space = var.address_space
  providers = {
    azurerm     = azurerm
    azurerm.hub = azurerm.hub
  }
}

module "naming" {
  source  = "example-org/naming/azurerm"
  version = "1.2.0"
}

module "shared" {
  source = "git::https://github.com/example-org/terraform-modules.git//shared?ref=v1.4.0"
}

import {
  to = azurerm_resource_group.legacy
  id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/legacy"
}

resource "azurerm_resource_group" "legacy" {
  name     = "legacy"
  location = "eastus"
}

moved {
  from = azurerm_resource_group.old
  to   = azurerm_resource_group.legacy
}

check "rg" {
  data "azurerm_resource_group" "legacy" {
    name = azurerm_resource_group.legacy.name
  }
  assert {
    condition     = data.azurerm_resource_group.legacy.location == "eastus"
    error_message = "unexpected location"
  }
}
