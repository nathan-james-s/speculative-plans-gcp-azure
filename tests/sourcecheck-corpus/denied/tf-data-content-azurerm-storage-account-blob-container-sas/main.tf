data "azurerm_storage_account_blob_container_sas" "x" {
}

output "x" {
  value     = data.azurerm_storage_account_blob_container_sas.x
  sensitive = true
}
