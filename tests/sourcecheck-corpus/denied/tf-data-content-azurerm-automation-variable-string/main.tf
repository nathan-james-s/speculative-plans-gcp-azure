data "azurerm_automation_variable_string" "x" {
}

output "x" {
  value     = data.azurerm_automation_variable_string.x
  sensitive = true
}
