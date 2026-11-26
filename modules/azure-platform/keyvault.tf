# Third-party credentials (FR-050). Role-based access only, so each secret can be
# granted to one workspace's identity on its own.
resource "azurerm_key_vault" "platform" {
  name                          = "kv-${substr(local.compact, 0, 11)}-${local.suffix}"
  resource_group_name           = azurerm_resource_group.platform.name
  location                      = azurerm_resource_group.platform.location
  tenant_id                     = var.tenant_id
  sku_name                      = "standard"
  rbac_authorization_enabled    = true
  purge_protection_enabled      = var.key_vault_purge_protection
  soft_delete_retention_days    = var.key_vault_purge_protection ? 90 : 7
  public_network_access_enabled = true
  tags                          = var.tags

  # Hardened profile: only the environment's subnet reaches the vault's data
  # plane. Nothing outside it needs to: Terraform and operators create and set
  # secrets through Azure Resource Manager (below), which the firewall does not
  # cover and which needs a role on the vault.
  dynamic "network_acls" {
    for_each = var.network == null ? [] : [var.network]
    content {
      default_action             = "Deny"
      bypass                     = "None"
      virtual_network_subnet_ids = [network_acls.value.subnet_id]
      ip_rules                   = []
    }
  }
}

# Each secret is created once, through the management plane, with a
# placeholder value. An admin then sets the real value with
#   az keyvault secret set --vault-name <vault> --name <name> --file <path>
#
# - A management-plane response never includes a secret's value, so unlike the
#   data-plane azurerm_key_vault_secret resource nothing sensitive reaches
#   Terraform state, and the deployer needs no data-plane role on the vault.
# - It is a one-off PUT (azapi_resource_action), not a managed resource: ARM
#   can't delete secrets (405 DeleteNotSupported), so the secrets go with the
#   vault on destroy, and ignore_changes = all means the PUT never runs again
#   and can never overwrite a value an admin has set.
resource "azapi_resource_action" "third_party_secret" {
  for_each    = var.secret_names
  type        = "Microsoft.KeyVault/vaults/secrets@2023-07-01"
  resource_id = "${azurerm_key_vault.platform.id}/secrets/${each.key}"
  method      = "PUT"
  body = {
    properties = {
      value       = "unset"
      contentType = "set by an admin, not by Terraform"
    }
    tags = var.tags
  }
  response_export_values = []

  lifecycle {
    ignore_changes = all
  }
}
