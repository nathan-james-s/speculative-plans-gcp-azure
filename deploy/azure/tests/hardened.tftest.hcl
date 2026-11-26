# deploy/azure's profile switch, offline with mocked providers (the same mocks
# as root.tftest.hcl, plus the network's): `tofu test` or `terraform test` in
# deploy/azure. What the proxy and the firewalls then refuse is proven against a
# real deployment (tests/conformance, docs/spikes/azure-hardened.md).

mock_provider "azurerm" {
  mock_resource "azurerm_virtual_network" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/virtualNetworks/vnet-specplan" }
  }
  mock_resource "azurerm_subnet" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/virtualNetworks/vnet-specplan/subnets/snet-specplan-env" }
  }
  mock_resource "azurerm_route_table" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/routeTables/rt" }
  }
  mock_resource "azurerm_network_security_group" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/networkSecurityGroups/nsg" }
  }
  mock_resource "azurerm_network_interface" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/networkInterfaces/nic" }
  }
  mock_resource "azurerm_linux_virtual_machine" {
    defaults = {
      id                 = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Compute/virtualMachines/vm"
      os_managed_disk_id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Compute/disks/osdisk-specplan-proxy"
    }
  }
  mock_data "azurerm_resources" {
    defaults = {
      resources = [{
        id                  = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-state/providers/Microsoft.Storage/storageAccounts/ststate"
        name                = "ststate"
        type                = "Microsoft.Storage/storageAccounts"
        location            = "eastus"
        resource_group_name = "rg-state"
        tags                = {}
      }]
    }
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
  mock_resource "azurerm_storage_queue" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Storage/storageAccounts/plat/queueServices/default/queues/q" }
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
  mock_resource "azurerm_logic_app_workflow" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Logic/workflows/logic-specplan-sweep" }
  }
  mock_resource "azurerm_user_assigned_identity" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id"
      principal_id = "00000000-0000-0000-0000-0000000000a1"
      client_id    = "00000000-0000-0000-0000-0000000000a2"
    }
  }
  mock_resource "azurerm_container_registry" {
    defaults = {
      id           = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.ContainerRegistry/registries/crspecplanabc123"
      login_server = "crspecplanabc123.azurecr.io"
    }
  }
}

mock_provider "azuread" {
  mock_data "azuread_client_config" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  mock_data "azuread_service_principal" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000a9" }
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

# The preflight sees an Owner deploying as a user, in a subscription with
# quota for the default proxy size (value: the permissions call; sizes and
# usages: the hardened profile's VM size and quota calls).
mock_provider "azapi" {
  mock_data "azapi_client_config" {
    defaults = { object_id = "00000000-0000-0000-0000-0000000000d1" }
  }
  mock_data "azapi_resource_action" {
    defaults = {
      output = {
        value  = [{ actions = ["*"], notActions = [] }]
        sizes  = [{ name = "Standard_B2pts_v2", family = "standardBpsv2Family", vcpus = "2", restriction = null }]
        usages = [{ name = "cores", current = 0, limit = 10 }, { name = "standardBpsv2Family", current = 0, limit = 2 }]
      }
    }
  }
  mock_data "azapi_resource_list" {
    defaults = { output = { names = [] } }
  }
}

mock_provider "msgraph" {
  mock_data "msgraph_resource" {
    defaults = {
      id     = "00000000-0000-0000-0000-0000000000b1"
      output = { type = "#microsoft.graph.servicePrincipal", roles = [{ id = "r1", value = "Application.ReadWrite.OwnedBy" }], ids = ["r1"] }
    }
  }
}

mock_provider "random" {
  mock_resource "random_uuid" {
    defaults = { result = "00000000-0000-0000-0000-0000000000e1" }
  }
  mock_resource "random_string" {
    defaults = { result = "abc123" }
  }
}

mock_provider "time" {}

variables {
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tenant_id       = "00000000-0000-0000-0000-000000000000"
  location        = "eastus"
  # deploy_sample_estate is left at its default (false): see the run below.
  admins = ["entra:00000000-0000-0000-0000-000000000001"]

  # Two workspaces under different prefixes of one container (T075).
  workspaces = {
    team-a = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" }]
      developers      = ["entra:00000000-0000-0000-0000-000000000002"]
    }
    team-b = {
      state_locations = [{ backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-b/" }]
    }
  }

  trusted_github_repositories = [
    { owner_id = "1234567", repository_id = "89012345", workspace = "team-a", operations = ["plan", "drift"] },
  ]
  service_callers = [
    { principal = "entra:00000000-0000-0000-0000-000000000003", workspace = "team-b", operations = ["drift"], runs_per_hour = 12, max_concurrent = 2 },
    { principal = "entra:agent:00000000-0000-0000-0000-0000000000aa", workspace = "team-a", operations = ["plan"], runs_per_hour = 6, max_concurrent = 1 },
  ]
}


# --- The profile switch -------------------------------------------------------------

# The default profile is minimal and creates nothing of the hardened profile:
# no network, no proxy, and the platform module gets no network. (That the
# minimal plan is unchanged resource for resource was checked against the real
# providers; see docs/spikes/azure-hardened.md.)
run "minimal_is_the_default_and_creates_no_network" {
  command = plan
  assert {
    condition     = var.profile == "minimal" && length(module.hardened) == 0
    error_message = "minimal must stay the default and create no network or proxy"
  }
}

run "hardened_settings_are_refused_on_minimal" {
  command = plan
  variables {
    hardened = { operator_cidrs = ["203.0.113.7/32"] }
  }
  expect_failures = [terraform_data.unsupported]
}

run "egress_destinations_are_refused_on_minimal" {
  command = plan
  variables {
    catalog = { egress_destinations = ["api.example.com"] }
  }
  expect_failures = [terraform_data.unsupported]
}

run "hardened_needs_operator_ranges" {
  command = plan
  variables {
    profile = "hardened"
  }
  expect_failures = [terraform_data.unsupported]
}

run "hardened_refuses_an_empty_operator_list" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = [] }
  }
  expect_failures = [terraform_data.unsupported]
}

run "operator_ranges_must_be_public" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["10.1.2.3/32"] }
  }
  expect_failures = [var.hardened]
}

run "an_operator_range_around_a_private_range_is_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["8.0.0.0/6"] }
  }
  expect_failures = [var.hardened]
}

run "operator_ranges_must_be_cidrs_the_firewall_takes" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.6/31"] }
  }
  expect_failures = [var.hardened]
}

run "hardened_builds_the_network_and_the_allowlist" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.7/32"] }
    images = {
      planapi = "ghcr.io/example/specplan/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
      runner  = "ghcr.io/example/specplan/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
    }
    catalog = { egress_destinations = ["api.example.com", "registry.example.net"] }
  }
  assert {
    condition     = length(module.hardened) == 1 && module.hardened[0].proxy.private_ip == "10.90.2.4"
    error_message = "hardened creates the network and the proxy"
  }
  # The allowlist: the platform's names, the image registry and where it serves
  # layers, each workspace's state account, GitHub's OIDC keys (repositories
  # are trusted in the shared variables), and the catalog's destinations.
  assert {
    condition = alltrue([for n in [
      "ghcr.io", "pkg-containers.githubusercontent.com", "ststate.blob.core.windows.net",
      "token.actions.githubusercontent.com", "api.example.com", "registry.example.net",
      "management.azure.com", "login.microsoftonline.com", "mcr.microsoft.com",
    ] : contains(module.hardened[0].proxy.allowed_names, n)])
    error_message = "the proxy's allowlist is missing a name the platform or the workspaces need"
  }
  # No wildcard over a multi-tenant storage or vault domain: those would let a
  # runner reach any account's storage through the proxy.
  assert {
    condition = !anytrue([for n in module.hardened[0].proxy.allowed_names :
      contains(["*.blob.core.windows.net", "*.core.windows.net", "*.vault.azure.net", "*.azurecr.io", "*.windows.net", "*.azure.com"], n)
    ])
    error_message = "the allowlist must name storage accounts, vaults, and registries one by one"
  }
  assert {
    condition     = local.key_vault_purge_protection
    error_message = "hardened turns purge protection on by default"
  }
}

run "no_github_keys_without_trusted_repositories" {
  command = plan
  variables {
    profile                     = "hardened"
    hardened                    = { operator_cidrs = ["203.0.113.7/32"] }
    trusted_github_repositories = []
  }
  assert {
    condition     = !contains(module.hardened[0].proxy.allowed_names, "token.actions.githubusercontent.com")
    error_message = "GitHub's OIDC host is allowed only when a repository is trusted"
  }
}

run "egress_destinations_that_are_not_host_names_are_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.7/32"] }
    catalog  = { egress_destinations = ["api.example.com", "1.1.1.1", "*", "https://evil.example.org", "evil.example.org:8443"] }
  }
  expect_failures = [terraform_data.unsupported]
}

# The contract: exact names only. A wildcard would open every subdomain of a
# domain, including ones its owner hands to other tenants.
run "wildcard_egress_destinations_are_refused" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.7/32"] }
    catalog  = { egress_destinations = ["*.example.net"] }
  }
  expect_failures = [terraform_data.unsupported]
}

# Only the platform's own list has wildcards (Microsoft's regional and
# per-tenant endpoints, modules/azure-hardened); nothing the deployment adds
# does.
run "the_only_wildcards_are_the_platform_names" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.7/32"] }
    catalog  = { egress_destinations = ["api.example.com"] }
  }
  assert {
    condition = toset([for n in module.hardened[0].proxy.allowed_names : n if startswith(n, "*")]) == toset([
      "*.data.mcr.microsoft.com", "*.login.microsoftonline.com", "*.login.microsoft.com", "*.identity.azure.net",
    ])
    error_message = "the proxy's only wildcards are the four Microsoft names of the platform list"
  }
  assert {
    condition     = !anytrue([for n in module.hardened[0].proxy.allowed_names : endswith(n, ".googleapis.com")])
    error_message = "no Google API is reachable without gcp_state"
  }
}

# gcs state on the hardened profile: the runner federates at Google's STS,
# impersonates the workspace's service account, and reads state from Cloud
# Storage, all through the proxy. Without these names every plan of a gcs
# unit would fail closed. (Not yet run on a real deployment.)
run "gcp_state_adds_the_google_names_the_runner_calls" {
  command = plan
  variables {
    profile   = "hardened"
    hardened  = { operator_cidrs = ["203.0.113.7/32"] }
    gcp_state = { project_id = "example-project", project_number = "123456789012" }
    workspaces = {
      team-a = {
        state_locations = [
          { backend = "azurerm", account = "ststate", container = "tfstate", prefix = "team-a/" },
          { backend = "gcs", bucket = "example-state", prefix = "team-a/" },
        ]
      }
    }
    trusted_github_repositories = []
    service_callers             = []
  }
  assert {
    condition = alltrue([for n in ["sts.googleapis.com", "iamcredentials.googleapis.com", "storage.googleapis.com", "oauth2.googleapis.com"] :
      contains(module.hardened[0].proxy.allowed_names, n)
    ])
    error_message = "with gcp_state the proxy must allow Google's STS, IAM Credentials, Cloud Storage, and OAuth 2.0 endpoints"
  }
  assert {
    condition     = !contains(module.hardened[0].proxy.allowed_names, "compute.googleapis.com") && !contains(module.hardened[0].proxy.allowed_names, "*.googleapis.com")
    error_message = "Google APIs a refresh reads are the adopter's to list; no wildcard over googleapis.com"
  }
}

# --- What differs between the profiles beyond the network ---------------------------

# The API's client address: the Container Apps ingress is the only proxy that
# appends to X-Forwarded-For on either profile (the hardened profile's load
# balancer works at layer 4).
run "both_profiles_trust_one_proxy_hop" {
  command = plan
  assert {
    condition     = module.platform.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS == "1"
    error_message = "minimal: one hop"
  }
}

run "hardened_trusts_one_proxy_hop" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.7/32"] }
  }
  assert {
    condition     = module.platform.api_settings.SPECPLAN_TRUSTED_PROXY_HOPS == "1"
    error_message = "hardened: one hop"
  }
}

# Audit data: a destroyed Log Analytics workspace is deleted at once on
# minimal, and kept soft-deleted (recoverable for 14 days) on hardened, whose
# audit workspace and records also carry delete locks
# (modules/azure-platform/tests/hardening.tftest.hcl).
run "minimal_deletes_log_workspaces_at_once" {
  command = plan
  assert {
    condition     = local.log_analytics_permanently_delete
    error_message = "minimal: destroy leaves nothing behind"
  }
}

run "hardened_keeps_deleted_log_workspaces_recoverable" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.7/32"] }
  }
  assert {
    condition     = !local.log_analytics_permanently_delete && local.key_vault_purge_protection
    error_message = "hardened: a deleted workspace stays recoverable, and the vault has purge protection"
  }
}

# The proxy's size reaches the preflight's quota check.
run "the_proxy_size_is_checked_against_quota" {
  command = plan
  variables {
    profile  = "hardened"
    hardened = { operator_cidrs = ["203.0.113.7/32"], proxy_vm_size = "Standard_D1pls_v7" }
  }
  override_data {
    target = module.preflight.data.azapi_resource_action.vm_sizes[0]
    values = { output = { sizes = [{ name = "Standard_D1pls_v7", family = "standardDplsv7Family", vcpus = "1", restriction = null }] } }
  }
  override_data {
    target = module.preflight.data.azapi_resource_action.vm_usages[0]
    values = { output = { usages = [{ name = "cores", current = 0, limit = 10 }, { name = "standardDplsv7Family", current = 0, limit = 10 }] } }
  }
  assert {
    condition     = module.preflight.proxy_vm.size == "Standard_D1pls_v7" && module.preflight.proxy_vm.family == "standardDplsv7Family" && module.preflight.proxy_vm.fits
    error_message = "proxy_vm: ${jsonencode(module.preflight.proxy_vm)}"
  }
}

run "minimal_checks_no_vm_quota" {
  command = plan
  assert {
    condition     = module.preflight.proxy_vm == null
    error_message = "the minimal profile has no VM to check"
  }
}
