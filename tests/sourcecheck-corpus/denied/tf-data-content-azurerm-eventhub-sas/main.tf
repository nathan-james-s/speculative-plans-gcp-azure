data "azurerm_eventhub_sas" "x" {
}

output "x" {
  value     = data.azurerm_eventhub_sas.x
  sensitive = true
}
