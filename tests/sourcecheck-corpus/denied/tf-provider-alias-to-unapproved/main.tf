terraform {
  required_providers {
    azurerm = {
      source = "evil-org/azurerm"
    }
  }
}
resource "azurerm_resource_group" "x" {
  name     = "x"
  location = "eastus"
}
