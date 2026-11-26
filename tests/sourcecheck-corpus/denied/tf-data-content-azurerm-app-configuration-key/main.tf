data "azurerm_app_configuration_key" "x" {
}

output "x" {
  value     = data.azurerm_app_configuration_key.x
  sensitive = true
}
