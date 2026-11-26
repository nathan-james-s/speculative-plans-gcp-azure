data "azurerm_storage_table_entity" "x" {
}

output "x" {
  value     = data.azurerm_storage_table_entity.x
  sensitive = true
}
