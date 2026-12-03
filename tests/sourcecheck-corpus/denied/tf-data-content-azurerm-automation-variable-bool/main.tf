data "azurerm_automation_variable_bool" "x" {
}

output "x" {
  value     = data.azurerm_automation_variable_bool.x
  sensitive = true
}
