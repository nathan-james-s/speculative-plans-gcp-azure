terraform {
  required_providers {
    azurerm = {
      source                = "hashicorp/azurerm"
      configuration_aliases = [azurerm.hub]
    }
  }
}

variable "address_space" {
  type = list(string)
}

resource "azurerm_virtual_network" "this" {
  name                = "vnet"
  location            = "eastus"
  resource_group_name = "rg"
  address_space       = var.address_space

  dynamic "subnet" {
    for_each = { for i, cidr in cidrsubnets(var.address_space[0], 8, 8) : "snet-${i}" => cidr }
    iterator = s
    content {
      name             = s.key
      address_prefixes = [s.value]
    }
  }
}

resource "terraform_data" "marker" {
  input = sha256(jsonencode(var.address_space))
}

data "azurerm_virtual_network" "hub" {
  provider            = azurerm.hub
  name                = "hub"
  resource_group_name = "rg-hub"
}
