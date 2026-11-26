data "azurerm_app_configuration_keys" "x" {
}

output "x" {
  value     = data.azurerm_app_configuration_keys.x
  sensitive = true
}
