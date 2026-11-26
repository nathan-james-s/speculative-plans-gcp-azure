# Conformance fixtures (var.conformance). The conformance suite has to act as
# identities that only exist inside Azure: a caller with no rights, a second
# caller, a caller the API was never granted to, and the stand-in apply
# identity. Each is a user-assigned managed identity that trusts a test token
# issuer through a federated credential, the same mechanism Azure workload
# identity uses outside Azure.
#
# The issuer is a public blob container. This module creates it empty. The
# suite generates a signing key in memory, uploads the discovery document and
# the public key while it runs, and deletes both when it ends, so between runs
# nothing can obtain a token for these identities. The suite adds a credential
# of the same kind to a workspace's plan identity only for the duration of a run,
# to attack with that identity, and removes it afterwards; the permission drift
# check (tests/conformance/cmd/permcheck) fails while any such credential exists.

locals {
  test_subjects = var.conformance ? {
    caller            = "caller"
    other_caller      = "other-caller"
    unassigned_caller = "unassigned-caller"
  } : {}
}

resource "azurerm_storage_account" "issuer" {
  count                           = var.conformance ? 1 : 0
  name                            = "st${local.compact}oidc${local.suffix}"
  resource_group_name             = azurerm_resource_group.estate.name
  location                        = azurerm_resource_group.estate.location
  account_tier                    = "Standard"
  account_replication_type        = "LRS"
  account_kind                    = "StorageV2"
  shared_access_key_enabled       = false
  default_to_oauth_authentication = true
  # Entra fetches the discovery document and keys anonymously.
  allow_nested_items_to_be_public  = true
  cross_tenant_replication_enabled = false
  https_traffic_only_enabled       = true
  min_tls_version                  = "TLS1_2"
  local_user_enabled               = false
  sftp_enabled                     = false
  tags                             = merge(local.tags, { purpose = "conformance-test-issuer" })
}

resource "azurerm_storage_container" "issuer" {
  count                 = var.conformance ? 1 : 0
  name                  = "oidc"
  storage_account_id    = azurerm_storage_account.issuer[0].id
  container_access_type = "blob"
}

locals {
  issuer_url = var.conformance ? "https://${azurerm_storage_account.issuer[0].name}.blob.core.windows.net/oidc" : null
}

# The deployer (who runs the suite) uploads and deletes the issuer documents.
resource "azurerm_role_assignment" "issuer_writer" {
  count                = var.conformance ? 1 : 0
  scope                = "${azurerm_storage_account.issuer[0].id}/blobServices/default/containers/${azurerm_storage_container.issuer[0].name}"
  role_definition_name = "Storage Blob Data Contributor"
  principal_id         = data.azuread_client_config.current.object_id
  description          = "Conformance suite: publish the test issuer's keys while it runs"
}

resource "azurerm_user_assigned_identity" "test" {
  for_each            = local.test_subjects
  name                = "id-${var.name}-conf-${each.value}"
  resource_group_name = azurerm_resource_group.estate.name
  location            = azurerm_resource_group.estate.location
  tags                = merge(local.tags, { purpose = "conformance-test-identity" })
}

resource "azurerm_federated_identity_credential" "test" {
  for_each                  = local.test_subjects
  name                      = "conformance"
  user_assigned_identity_id = azurerm_user_assigned_identity.test[each.key].id
  issuer                    = local.issuer_url
  subject                   = "specplan-conformance:${each.value}"
  audience                  = ["api://AzureADTokenExchange"]
}

resource "azurerm_federated_identity_credential" "apply" {
  count                     = var.conformance ? 1 : 0
  name                      = "conformance"
  user_assigned_identity_id = azurerm_user_assigned_identity.apply.id
  issuer                    = local.issuer_url
  subject                   = "specplan-conformance:apply"
  audience                  = ["api://AzureADTokenExchange"]
}

# The read-scope attacks' subject (docs/decisions.md, "Azure: a read scope that
# contains the platform gets Reader without platform data"). A workspace whose
# read scope is the whole subscription, which, with the platform in the same
# subscription, contains the platform's resource group: deploy/azure then grants
# its plan identity the custom role <name>-plan-scoped-reader-<workspace>-<suffix>
# at the subscription instead of Reader, and the suite finds the workspace by
# that role and attacks with its plan identity. It has its own prefix of the
# state container, which no unit writes, and nothing else: no developers (the
# suite never plans in it), no third-party credentials, no extra read actions
# (one of them could give back an action the role leaves out), and no warm
# runner.
locals {
  reader_workspace = var.conformance ? {
    (var.workspaces.reader) = {
      state_locations = [{
        backend   = "azurerm"
        account   = azurerm_storage_account.state.name
        container = azurerm_storage_container.state.name
        prefix    = local.prefixes.reader
      }]
      read_scopes             = ["/subscriptions/${lower(var.subscription_id)}"]
      developers              = []
      third_party_credentials = {}
      extra_read_actions      = []
      run_timeout_minutes     = 30
      warm_runner             = false
    }
  } : {}
}
