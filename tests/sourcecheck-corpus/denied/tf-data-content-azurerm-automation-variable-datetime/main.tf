data "azurerm_automation_variable_datetime" "x" {
}

output "x" {
  value     = data.azurerm_automation_variable_datetime.x
  sensitive = true
}
