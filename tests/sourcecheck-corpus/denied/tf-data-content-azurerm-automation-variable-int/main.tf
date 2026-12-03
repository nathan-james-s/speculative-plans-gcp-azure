data "azurerm_automation_variable_int" "x" {
}

output "x" {
  value     = data.azurerm_automation_variable_int.x
  sensitive = true
}
