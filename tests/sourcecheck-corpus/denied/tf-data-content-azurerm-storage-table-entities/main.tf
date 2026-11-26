data "azurerm_storage_table_entities" "x" {
}

output "x" {
  value     = data.azurerm_storage_table_entities.x
  sensitive = true
}
