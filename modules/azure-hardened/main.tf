# The hardened profile's network (research.md R19, spike docs/spikes/azure-hardened.md):
#
# - A virtual network with two subnets: the Container Apps environment's
#   (delegated to Microsoft.App/environments) and the egress proxy's.
# - The environment subnet sends every packet that is not for the virtual
#   network or a service endpoint to the proxy VM (a route 0.0.0.0/0 with the VM
#   as next hop). The VM accepts TCP 443 only, reads the TLS server name, and
#   connects to that name, resolved by itself, only when it is on the allowlist.
#   Everything else is dropped: other ports, UDP, IP literals (no server name),
#   and a server name off the list.
# - Service endpoints for Storage and Key Vault on the environment subnet, so the
#   platform's storage account and vault can refuse every network but that subnet
#   (their firewalls are set in modules/azure-platform). Traffic to a service
#   endpoint goes over Azure's backbone, not through the proxy.
#
# Nothing here has an inbound path from the internet: the proxy VM has no public
# IP and no running SSH server (stopped and masked at first boot, and no
# inbound rule for it). The environment's own public ingress (the Plan API) uses
# a load balancer Azure manages outside this subnet.

locals {
  env_subnet_prefix   = cidrsubnet(var.address_space, 23 - tonumber(split("/", var.address_space)[1]), 0)
  proxy_subnet_prefix = cidrsubnet(var.address_space, 28 - tonumber(split("/", var.address_space)[1]), 32)
  # The proxy's fixed address: the subnet's first usable host (Azure reserves .0
  # to .3).
  proxy_ip = cidrhost(local.proxy_subnet_prefix, 4)

  # What the platform itself needs on port 443 whatever the workloads are
  # (Azure documentation, "Use Azure Firewall with Azure Container Apps", and the
  # spike): the environment's system images (Microsoft Container Registry and the
  # AKS package mirror), Entra ID and the managed identity endpoint, and Azure
  # Resource Manager and Microsoft Graph, which the azurerm and azuread providers
  # call to refresh. Each is a multi-tenant Microsoft service; see
  # docs/security-model.md.
  #
  # Four of them are wildcards, and only these, as that documentation lists
  # them: Microsoft serves registry layers (<region>.data.mcr.microsoft.com)
  # and the Entra and managed identity endpoints from subdomains it chooses
  # and may change, so no exact list stays right. Adopters can't add a
  # wildcard: var.allowed_names takes exact names only, as deploy/azure's
  # catalog.egress_destinations does.
  platform_names = [
    "mcr.microsoft.com",
    "*.data.mcr.microsoft.com",
    "packages.aks.azure.com",
    "acs-mirror.azureedge.net",
    "login.microsoftonline.com",
    "*.login.microsoftonline.com",
    "login.microsoft.com",
    "*.login.microsoft.com",
    "*.identity.azure.net",
    "management.azure.com",
    "graph.microsoft.com",
  ]

  allowed_names = sort(distinct(concat(local.platform_names, var.allowed_names)))
}

resource "azurerm_virtual_network" "platform" {
  name                = "vnet-${var.name}"
  resource_group_name = var.resource_group_name
  location            = var.location
  address_space       = [var.address_space]
  tags                = var.tags
}

# --- The Container Apps environment's subnet ---------------------------------

resource "azurerm_subnet" "environment" {
  name                 = "snet-${var.name}-env"
  resource_group_name  = var.resource_group_name
  virtual_network_name = azurerm_virtual_network.platform.name
  address_prefixes     = [local.env_subnet_prefix]
  # The environment's outbound traffic goes through the proxy, never Azure's
  # implicit outbound address.
  default_outbound_access_enabled = false

  service_endpoint {
    service = "Microsoft.KeyVault"
  }
  service_endpoint {
    service = "Microsoft.Storage"
  }

  delegation {
    name = "container-apps"
    service_delegation {
      name    = "Microsoft.App/environments"
      actions = ["Microsoft.Network/virtualNetworks/subnets/join/action"]
    }
  }
}

resource "azurerm_route_table" "environment" {
  name                          = "rt-${var.name}-env"
  resource_group_name           = var.resource_group_name
  location                      = var.location
  bgp_route_propagation_enabled = false
  tags                          = var.tags

  route {
    name                   = "everything-through-the-proxy"
    address_prefix         = "0.0.0.0/0"
    next_hop_type          = "VirtualAppliance"
    next_hop_in_ip_address = local.proxy_ip
  }
}

resource "azurerm_subnet_route_table_association" "environment" {
  subnet_id      = azurerm_subnet.environment.id
  route_table_id = azurerm_route_table.environment.id
}

# A second line behind the proxy: nothing but TCP 443 may leave the subnet for
# outside the virtual network, even if the proxy were to forward it. A network
# security group judges the packet's real destination, before the route sends it
# to the proxy. DNS to Azure's resolver (168.63.129.16) is not subject to it.
# Inbound: the rules Azure documents for a workload profiles environment. The
# Plan API's public ingress does not pass through this subnet.
resource "azurerm_network_security_group" "environment" {
  name                = "nsg-${var.name}-env"
  resource_group_name = var.resource_group_name
  location            = var.location
  tags                = var.tags

  security_rule {
    name                       = "allow-ingress"
    priority                   = 100
    direction                  = "Inbound"
    access                     = "Allow"
    protocol                   = "Tcp"
    source_address_prefix      = "Internet"
    source_port_range          = "*"
    destination_address_prefix = local.env_subnet_prefix
    destination_port_ranges    = ["80", "443", "31080", "31443"]
  }
  security_rule {
    name                       = "allow-load-balancer-probes"
    priority                   = 110
    direction                  = "Inbound"
    access                     = "Allow"
    protocol                   = "Tcp"
    source_address_prefix      = "AzureLoadBalancer"
    source_port_range          = "*"
    destination_address_prefix = local.env_subnet_prefix
    destination_port_range     = "30000-32767"
  }
  security_rule {
    name                       = "allow-https-out"
    priority                   = 100
    direction                  = "Outbound"
    access                     = "Allow"
    protocol                   = "Tcp"
    source_address_prefix      = local.env_subnet_prefix
    source_port_range          = "*"
    destination_address_prefix = "*"
    destination_port_range     = "443"
  }
  security_rule {
    name                       = "deny-other-internet-out"
    priority                   = 4000
    direction                  = "Outbound"
    access                     = "Deny"
    protocol                   = "*"
    source_address_prefix      = "*"
    source_port_range          = "*"
    destination_address_prefix = "Internet"
    destination_port_range     = "*"
  }
}

resource "azurerm_subnet_network_security_group_association" "environment" {
  subnet_id                 = azurerm_subnet.environment.id
  network_security_group_id = azurerm_network_security_group.environment.id
}

# --- The proxy's subnet ----------------------------------------------------------

resource "azurerm_subnet" "proxy" {
  name                 = "snet-${var.name}-proxy"
  resource_group_name  = var.resource_group_name
  virtual_network_name = azurerm_virtual_network.platform.name
  address_prefixes     = [local.proxy_subnet_prefix]
  # The proxy reaches the internet through Azure's default outbound access: an
  # address Azure assigns, with no inbound path and no charge. A public IP, a NAT
  # gateway, or a firewall would each add a fixed monthly cost (docs/cost.md).
  default_outbound_access_enabled = true
}

# Inbound: only the virtual network (the environment subnet is the only one
# routed here), only TCP 443, to any destination: the packets the route sends
# here are still addressed to their real destination.
# Outbound: HTTPS for the allowlisted names, and HTTP for Ubuntu's package
# mirror, which serves its signed packages over HTTP.
resource "azurerm_network_security_group" "proxy" {
  name                = "nsg-${var.name}-proxy"
  resource_group_name = var.resource_group_name
  location            = var.location
  tags                = var.tags

  security_rule {
    name                       = "allow-network-https"
    priority                   = 100
    direction                  = "Inbound"
    access                     = "Allow"
    protocol                   = "Tcp"
    source_address_prefix      = var.address_space
    source_port_range          = "*"
    destination_address_prefix = "*"
    destination_port_range     = "443"
  }
  security_rule {
    name                       = "deny-other-inbound"
    priority                   = 4000
    direction                  = "Inbound"
    access                     = "Deny"
    protocol                   = "*"
    source_address_prefix      = "*"
    source_port_range          = "*"
    destination_address_prefix = "*"
    destination_port_range     = "*"
  }
  security_rule {
    name                       = "allow-web-out"
    priority                   = 100
    direction                  = "Outbound"
    access                     = "Allow"
    protocol                   = "Tcp"
    source_address_prefix      = local.proxy_subnet_prefix
    source_port_range          = "*"
    destination_address_prefix = "Internet"
    destination_port_ranges    = ["80", "443"]
  }
  security_rule {
    name                       = "deny-other-out"
    priority                   = 4000
    direction                  = "Outbound"
    access                     = "Deny"
    protocol                   = "*"
    source_address_prefix      = "*"
    source_port_range          = "*"
    destination_address_prefix = "Internet"
    destination_port_range     = "*"
  }
}

resource "azurerm_subnet_network_security_group_association" "proxy" {
  subnet_id                 = azurerm_subnet.proxy.id
  network_security_group_id = azurerm_network_security_group.proxy.id
}
