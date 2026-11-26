data "azurerm_key_vault_certificate_data" "x" {
}

output "x" {
  value     = data.azurerm_key_vault_certificate_data.x
  sensitive = true
}
