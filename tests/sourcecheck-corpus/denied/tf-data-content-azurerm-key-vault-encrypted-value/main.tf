data "azurerm_key_vault_encrypted_value" "x" {
}

output "x" {
  value     = data.azurerm_key_vault_encrypted_value.x
  sensitive = true
}
