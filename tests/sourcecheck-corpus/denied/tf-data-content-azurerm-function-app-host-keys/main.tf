data "azurerm_function_app_host_keys" "x" {
}

output "x" {
  value     = data.azurerm_function_app_host_keys.x
  sensitive = true
}
