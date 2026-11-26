data "azurerm_source_control_token" "x" {
}

output "x" {
  value     = data.azurerm_source_control_token.x
  sensitive = true
}
