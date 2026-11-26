# modules/azure-platform's hardened-profile settings, offline with mocked
# providers (the same mocks as platform.tftest.hcl). That Azure then refuses
# other networks is proven against a real deployment (tests/conformance,
# TestPlatformStoresRefuseOtherNetworks).

mock_provider "azurerm" {
  # What Azure reports for a setting the configuration gives no destination
  # type: the run "audit_logs_cannot_be_starved_by_runner_or_access_logs"
  # checks the environment's settings keep it.
  mock_resource "azurerm_monitor_diagnostic_setting" {
    defaults = { log_analytics_destination_type = "not-set-by-the-module" }
  }
  mock_resource "azurerm_log_analytics_workspace" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.OperationalInsights/workspaces/log" }
  }
  mock_resource "azurerm_storage_account" {
    defaults = {
      id                     = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat"
      primary_blob_endpoint  = "https://plat.blob.core.windows.net/"
      primary_table_endpoint = "https://plat.table.core.windows.net/"
      primary_queue_endpoint = "https://plat.queue.core.windows.net/"
    }
  }
  mock_resource "azurerm_storage_container" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/blobServices/default/containers/platform" }
  }
  mock_resource "azurerm_storage_table" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/tableServices/default/tables/records" }
  }
  mock_resource "azurerm_key_vault" {
    defaults = {
      id        = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.KeyVault/vaults/kv"
      vault_uri = "https://kv.vault.azure.net/"
    }
  }
  mock_resource "azurerm_container_app_environment" {
    defaults = {
      id             = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.App/managedEnvironments/cae"
      default_domain = "example.eastus.azurecontainerapps.io"
    }
  }
  mock_resource "azurerm_role_definition" {
    defaults = { role_definition_resource_id = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/Microsoft.Authorization/roleDefinitions/00000000-0000-0000-0000-0000000000f1" }
  }
  mock_resource "azurerm_container_registry" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ContainerRegistry/registries/crspecplanabc123"
      login_server = "crspecplanabc123.azurecr.io"
    }
  }
  mock_resource "azurerm_logic_app_workflow" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Logic/workflows/logic-specplan-sweep" }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ManagedIdentity/userAssignedIdentities/api"
      principal_id = "00000000-0000-0000-0000-0000000000a1"
      client_id    = "00000000-0000-0000-0000-0000000000a2"
    }
  }
}
mock_provider "azuread" {
  mock_data "azuread_client_config" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  mock_resource "azuread_application" {
    defaults = {
      id        = "/applications/00000000-0000-0000-0000-0000000000c0"
      client_id = "00000000-0000-0000-0000-0000000000c1"
    }
  }
  mock_resource "azuread_service_principal" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000c2" }
  }
}
mock_provider "azapi" {}
mock_provider "random" {
  mock_resource "random_uuid" {
    defaults = { result = "00000000-0000-0000-0000-0000000000e1" }
  }
  mock_resource "random_string" {
    defaults = { result = "abc123" }
  }
}
mock_provider "time" {}
mock_provider "msgraph" {}

variables {
  name            = "specplan"
  location        = "eastus"
  tenant_id       = "00000000-0000-0000-0000-000000000000"
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tags            = { app = "specplan", "managed-by" = "terraform" }
  planapi_image   = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
  runner_image    = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  rate_limits = {
    requests_per_minute                  = 120
    max_concurrent_runs                  = 10
    service_max_concurrent_per_workspace = 3
  }
  catalog                    = {}
  retention                  = { output_days = 30, audit_days = 365 }
  log_daily_cap_gb           = 1
  api_max_instances          = 5
  key_vault_purge_protection = false
  enable_device_code_login   = false
}


# --- The hardened profile's network (modules/azure-hardened) ---------------------

run "minimal_has_no_custom_network_and_no_firewalls" {
  command = plan
  assert {
    condition     = azurerm_container_app_environment.platform.infrastructure_subnet_id == null
    error_message = "minimal: the environment has no custom network (no fixed cost)"
  }
  assert {
    condition     = length(azurerm_storage_account.platform.network_rules) == 0 && azurerm_storage_account.platform.public_network_access == "Enabled"
    error_message = "minimal: platform storage sets no firewall (identity-only access)"
  }
  assert {
    condition     = length(azurerm_key_vault.platform.network_acls) == 0
    error_message = "minimal: the vault sets no firewall"
  }
}

run "hardened_puts_the_environment_on_its_subnet" {
  command = plan
  variables {
    profile = "hardened"
    network = {
      subnet_id      = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/virtualNetworks/vnet-specplan/subnets/snet-specplan-env"
      operator_cidrs = ["203.0.113.7/32", "198.51.100.0/24"]
    }
  }
  assert {
    condition     = azurerm_container_app_environment.platform.infrastructure_subnet_id == var.network.subnet_id
    error_message = "hardened: the environment runs on the hardened subnet, so its egress goes through the proxy"
  }
  assert {
    condition = (one(azurerm_storage_account.platform.network_rules).default_action == "Deny" &&
    toset(one(azurerm_storage_account.platform.network_rules).virtual_network_subnet_ids) == toset([var.network.subnet_id]))
    error_message = "hardened: platform storage refuses every network but the environment subnet"
  }
  assert {
    condition     = toset(one(azurerm_storage_account.platform.network_rules).ip_rules) == toset(["203.0.113.7", "198.51.100.0/24"])
    error_message = "hardened: platform storage admits exactly the operators' ranges, a single address without /32"
  }
  assert {
    condition     = toset(one(azurerm_storage_account.platform.network_rules).bypass) == toset(["None"])
    error_message = "hardened: no Azure service bypasses the storage firewall"
  }
  assert {
    condition = (one(azurerm_key_vault.platform.network_acls).default_action == "Deny" &&
      one(azurerm_key_vault.platform.network_acls).bypass == "None" &&
      length(one(azurerm_key_vault.platform.network_acls).ip_rules) == 0 &&
    toset(one(azurerm_key_vault.platform.network_acls).virtual_network_subnet_ids) == toset([var.network.subnet_id]))
    error_message = "hardened: the vault's data plane accepts the environment subnet only, not even the operators"
  }
}

run "hardened_without_a_network_is_refused" {
  command = plan
  variables {
    profile = "hardened"
  }
  expect_failures = [azurerm_container_app_environment.platform]
}

run "a_network_on_minimal_is_refused" {
  command = plan
  variables {
    network = {
      subnet_id      = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/virtualNetworks/vnet-specplan/subnets/snet-specplan-env"
      operator_cidrs = []
    }
  }
  expect_failures = [azurerm_container_app_environment.platform]
}
