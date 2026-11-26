data "azurerm_key_vault_secret" "x" {
}

output "x" {
  value     = data.azurerm_key_vault_secret.x
  sensitive = true
}
