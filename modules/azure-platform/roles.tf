# The runner's access to platform blobs (FR-049, R29). Defined once here and
# assigned per workspace in modules/azure-workspace with an ABAC condition that
# limits reads to ws/<workspace>/ and creates to ws/<workspace>/runs/*/out/*.
# The role has no blobs/write and no blobs/delete, so a runner can create a
# chunk but can never overwrite or delete one; blobs/add/action only creates.
resource "azurerm_role_definition" "runner_blob" {
  # Custom role names are unique in the tenant.
  name        = "${var.name}-runner-blob-${local.suffix}"
  scope       = azurerm_storage_account.platform.id
  description = "Speculative plan runner: read its run inputs and create output chunks in platform storage. Assigned only with a per-workspace ABAC condition."

  permissions {
    data_actions = [
      "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read",
      "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/add/action",
    ]
  }

  assignable_scopes = [azurerm_storage_account.platform.id]
}
