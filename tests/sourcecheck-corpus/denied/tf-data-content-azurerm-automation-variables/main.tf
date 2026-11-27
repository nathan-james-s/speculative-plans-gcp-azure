data "azurerm_automation_variables" "x" {
}

output "x" {
  value     = data.azurerm_automation_variables.x
  sensitive = true
}
