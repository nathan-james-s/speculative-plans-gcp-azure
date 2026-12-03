data "azurerm_automation_variable_object" "x" {
}

output "x" {
  value     = data.azurerm_automation_variable_object.x
  sensitive = true
}
