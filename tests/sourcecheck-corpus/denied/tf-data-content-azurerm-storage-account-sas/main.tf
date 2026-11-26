data "azurerm_storage_account_sas" "x" {
}

output "x" {
  value     = data.azurerm_storage_account_sas.x
  sensitive = true
}
