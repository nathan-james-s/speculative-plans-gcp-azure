# modules/azure-hardened offline, with a mocked provider: `tofu test` or
# `terraform test` in modules/azure-hardened. They prove what the module asks
# Azure for and what the proxy is told at first boot. That the proxy then
# refuses what it should is proven against a real deployment
# (tests/conformance, TestRunnerEgressAllowlist).

mock_provider "azurerm" {
  mock_resource "azurerm_virtual_network" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/virtualNetworks/vnet-specplan" }
  }
  mock_resource "azurerm_subnet" {
    defaults = { id = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-specplan/providers/Microsoft.Network/virtualNetworks/vnet-specplan/subnets/snet" }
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
}
mock_provider "azapi" {}
mock_provider "time" {}

variables {
  name                = "specplan"
  resource_group_name = "rg-specplan"
  location            = "eastus"
  tags                = { app = "specplan", "managed-by" = "terraform" }
  allowed_names       = ["api.example.com", "registry.example.net", "stestate.blob.core.windows.net"]
}

run "every_packet_leaves_through_the_proxy" {
  command = plan

  assert {
    condition = (length(azurerm_route_table.environment.route) == 1 &&
      one(azurerm_route_table.environment.route).address_prefix == "0.0.0.0/0" &&
      one(azurerm_route_table.environment.route).next_hop_type == "VirtualAppliance" &&
    one(azurerm_route_table.environment.route).next_hop_in_ip_address == "10.90.2.4")
    error_message = "the environment subnet's only route must send everything to the proxy"
  }
  assert {
    condition     = azurerm_route_table.environment.bgp_route_propagation_enabled == false
    error_message = "no learned route may bypass the proxy"
  }
  assert {
    condition     = azurerm_subnet.environment.default_outbound_access_enabled == false
    error_message = "the environment subnet must have no implicit outbound address"
  }
  assert {
    condition     = azurerm_subnet.environment.address_prefixes == tolist(["10.90.0.0/23"]) && azurerm_subnet.proxy.address_prefixes == tolist(["10.90.2.0/28"])
    error_message = "subnets: the environment gets the first /23, the proxy a /28 after it"
  }
  assert {
    condition     = one(azurerm_subnet.environment.delegation).service_delegation[0].name == "Microsoft.App/environments"
    error_message = "the environment subnet is delegated to Container Apps"
  }
  assert {
    condition     = toset([for e in azurerm_subnet.environment.service_endpoint : e.service]) == toset(["Microsoft.KeyVault", "Microsoft.Storage"])
    error_message = "the environment subnet needs exactly the Storage and Key Vault service endpoints, for their firewalls"
  }
}

run "nothing_but_https_leaves_the_environment_subnet" {
  command = plan

  assert {
    condition = anytrue([for r in azurerm_network_security_group.environment.security_rule :
      r.direction == "Outbound" && r.access == "Deny" && r.destination_address_prefix == "Internet" && r.destination_port_range == "*" && r.protocol == "*"
    ])
    error_message = "the environment subnet must deny all other outbound internet traffic"
  }
  assert {
    condition = alltrue([for r in azurerm_network_security_group.environment.security_rule :
      r.direction != "Outbound" || r.access != "Allow" || (r.protocol == "Tcp" && r.destination_port_range == "443")
    ])
    error_message = "the only outbound allow on the environment subnet is TCP 443"
  }
}

run "proxy_has_no_inbound_path_but_https_from_the_network" {
  command = plan

  assert {
    condition     = alltrue([for c in azurerm_network_interface.proxy.ip_configuration : c.public_ip_address_id == null])
    error_message = "the proxy must have no public IP"
  }
  assert {
    condition     = azurerm_network_interface.proxy.ip_forwarding_enabled && one(azurerm_network_interface.proxy.ip_configuration).private_ip_address == "10.90.2.4"
    error_message = "the proxy's NIC takes packets for other addresses, at the route's next hop"
  }
  assert {
    condition = [for r in azurerm_network_security_group.proxy.security_rule : r.name if r.direction == "Inbound" && r.access == "Allow"] == ["allow-network-https"] && alltrue([
      for r in azurerm_network_security_group.proxy.security_rule : r.source_address_prefix == "10.90.0.0/22" && r.protocol == "Tcp" && r.destination_port_range == "443"
      if r.direction == "Inbound" && r.access == "Allow"
    ])
    error_message = "the proxy accepts only TCP 443 from its own network"
  }
  assert {
    condition = anytrue([for r in azurerm_network_security_group.proxy.security_rule :
      r.direction == "Inbound" && r.access == "Deny" && r.source_address_prefix == "*" && r.destination_port_range == "*" && r.priority < 65000
    ])
    error_message = "every other inbound connection, from the network included, is refused"
  }
  assert {
    condition     = azurerm_subnet.proxy.default_outbound_access_enabled == true
    error_message = "the proxy reaches the internet through default outbound access, with no public IP"
  }
}

run "proxy_has_no_ssh_and_patches_itself" {
  command = plan

  assert {
    condition     = azurerm_linux_virtual_machine.proxy.disable_password_authentication && azurerm_linux_virtual_machine.proxy.admin_password == null
    error_message = "no password login"
  }
  assert {
    condition     = one(azurerm_linux_virtual_machine.proxy.admin_ssh_key).public_key == "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAYEUrWrjwNgLZsOP1ioxlR8LDS1/mpGhtjcWD711vsb no-private-key"
    error_message = "the only key is the one with no private key (sha256 of a fixed sentence)"
  }
  assert {
    condition = (strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "[systemctl, mask, ssh.socket, ssh.service]") &&
    strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "[systemctl, disable, --now, ssh.socket, ssh.service]"))
    error_message = "first boot stops and masks the SSH server"
  }
  # Azure's patching runs through the VM agent. On Ubuntu 24.04 the agent
  # (walinuxagent) depends on openssh-server, so removing that package removes
  # the agent too: a real deployment's first boot did exactly that, and the VM
  # then reported "VM Agent is unresponsive" with a patch assessment stuck in
  # progress. First boot must remove no package.
  assert {
    condition = alltrue([for cmd in ["apt-get, purge", "apt-get, remove", "apt-get, autoremove", "apt, purge", "apt, remove", "dpkg, --purge", "dpkg, -r"] :
    !strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), cmd)])
    error_message = "first boot removes no package: removing openssh-server takes the Azure VM agent, which patching needs, with it"
  }
  assert {
    condition = (azurerm_linux_virtual_machine.proxy.patch_mode == "AutomaticByPlatform" &&
      azurerm_linux_virtual_machine.proxy.patch_assessment_mode == "AutomaticByPlatform" &&
    azurerm_linux_virtual_machine.proxy.reboot_setting == "IfRequired")
    error_message = "Azure patches the proxy automatically"
  }
  assert {
    condition     = azurerm_linux_virtual_machine.proxy.size == "Standard_B2pts_v2" && one(azurerm_linux_virtual_machine.proxy.os_disk).storage_account_type == "Standard_LRS"
    error_message = "the cheapest size and disk by default (docs/cost.md)"
  }
  assert {
    condition     = one(azurerm_linux_virtual_machine.proxy.source_image_reference).sku == "server-arm64"
    error_message = "an Arm64 size gets the Arm64 image"
  }
}

run "the_proxy_allows_exactly_the_platform_names_and_the_given_ones" {
  command = plan

  assert {
    condition = toset(output.proxy.allowed_names) == toset(concat(var.allowed_names, [
      "mcr.microsoft.com", "*.data.mcr.microsoft.com", "packages.aks.azure.com", "acs-mirror.azureedge.net",
      "login.microsoftonline.com", "*.login.microsoftonline.com", "login.microsoft.com", "*.login.microsoft.com",
      "*.identity.azure.net", "management.azure.com", "graph.microsoft.com",
    ]))
    error_message = "allowlist: the platform's names plus allowed_names, nothing else"
  }
  # Every allowed name is one line of the nginx map, and nothing else maps to a
  # destination: an unknown or missing server name goes to a closed port.
  assert {
    condition = (length(regexall("\\$ssl_preread_server_name:443;", base64decode(azurerm_linux_virtual_machine.proxy.custom_data))) == length(output.proxy.allowed_names) &&
      alltrue([for n in output.proxy.allowed_names : strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "    ${n} $ssl_preread_server_name:443;")]) &&
    strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "default 127.0.0.1:9;"))
    error_message = "the proxy's map must list each allowed name once and send everything else nowhere"
  }
  assert {
    condition     = strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "resolver 168.63.129.16")
    error_message = "the proxy resolves names itself with Azure DNS"
  }
  # The redirect covers TCP 443 only; the VM forwards nothing.
  assert {
    condition = (strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "ip saddr 10.90.0.0/22 ip daddr != 10.90.2.4 tcp dport 443 redirect to :8443") &&
      strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "type filter hook forward priority filter; policy drop;") &&
    strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "net.ipv4.ip_forward = 0"))
    error_message = "only TCP 443 is redirected to the proxy, and nothing is forwarded"
  }
}

run "a_changed_allowlist_is_a_new_boot_configuration" {
  command = plan
  variables {
    allowed_names = ["api.example.com"]
  }
  assert {
    condition     = !strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "stestate.blob.core.windows.net")
    error_message = "the allowlist is part of the VM's custom data, so changing it replaces the VM"
  }
}

run "address_literals_are_refused" {
  command = plan
  variables {
    allowed_names = ["1.1.1.1"]
  }
  expect_failures = [var.allowed_names]
}

run "a_bare_wildcard_is_refused" {
  command = plan
  variables {
    allowed_names = ["*"]
  }
  expect_failures = [var.allowed_names]
}

# Names the deployment adds are exact: a wildcard would open every subdomain of
# a domain, including ones its owner hands to other tenants.
run "a_wildcard_is_refused" {
  command = plan
  variables {
    allowed_names = ["*.example.net"]
  }
  expect_failures = [var.allowed_names]
}

# A name may be as long as DNS allows (253 characters). nginx sizes its map's
# hash buckets for the longest key; with the default bucket size it refuses to
# start once a name is longer than about 46 characters, and with it every
# outbound connection of the platform stops. The rendered configuration was
# checked with `nginx -t` (see the README).
run "a_name_of_253_characters_fits_the_proxy_map" {
  command = plan
  variables {
    allowed_names = ["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.ccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc.exampledddddddddddddddddddddddddddddddddddddddddddddddddddddd"]
  }
  assert {
    condition     = length(var.allowed_names[0]) == 253 && strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "    ${var.allowed_names[0]} $ssl_preread_server_name:443;")
    error_message = "a 253-character name is accepted and written into the proxy's map"
  }
  assert {
    condition = (strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "map_hash_bucket_size 512;") &&
    strcontains(base64decode(azurerm_linux_virtual_machine.proxy.custom_data), "map_hash_max_size 4096;"))
    error_message = "the map's hash buckets must hold a 253-character key, or nginx refuses to start"
  }
}

run "a_name_longer_than_253_characters_is_refused" {
  command = plan
  variables {
    allowed_names = ["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.ccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc.exampleddddddddddddddddddddddddddddddddddddddddddddddddddddddd"]
  }
  expect_failures = [var.allowed_names]
}

run "ports_schemes_and_nested_wildcards_are_refused" {
  command = plan
  variables {
    allowed_names = ["api.example.com:443", "https://api.example.com", "*.*.example.com", "API.example.com", "example", "[::1]"]
  }
  expect_failures = [var.allowed_names]
}

run "a_small_address_space_is_refused" {
  command = plan
  variables {
    address_space = "10.90.0.0/24"
  }
  expect_failures = [var.address_space]
}

run "a_range_container_apps_reserves_is_refused" {
  command = plan
  variables {
    address_space = "172.30.0.0/22"
  }
  expect_failures = [var.address_space]
}

run "another_address_space_moves_every_address" {
  command = plan
  variables {
    address_space = "192.168.8.0/21"
  }
  assert {
    condition = (azurerm_subnet.environment.address_prefixes == tolist(["192.168.8.0/23"]) && azurerm_subnet.proxy.address_prefixes == tolist(["192.168.10.0/28"]) &&
    one(azurerm_route_table.environment.route).next_hop_in_ip_address == "192.168.10.4" && output.proxy.private_ip == "192.168.10.4")
    error_message = "subnets and the next hop follow address_space"
  }
}

run "an_x86_size_gets_the_x86_image" {
  command = plan
  variables {
    proxy_vm_size = "Standard_B2ats_v2"
  }
  assert {
    condition     = one(azurerm_linux_virtual_machine.proxy.source_image_reference).sku == "server"
    error_message = "an x86 size gets the x86 image"
  }
}

run "a_range_inside_a_reserved_one_is_refused" {
  command = plan
  variables {
    address_space = "100.100.64.0/22"
  }
  expect_failures = [var.address_space]
}

# FR-056: every resource that can carry tags does. The OS disk is created by
# Azure with the VM, and the VM resource has no argument for its tags, so they
# are set through the tags API, as an update: the disk's tags/default always
# exists, and a create of it was refused on a real deployment ("already
# exists"). Subnets and their associations can't carry tags (README).
run "every_taggable_resource_carries_the_tags" {
  # Apply against the mocks, so that the disk's ID is known.
  command = apply
  assert {
    condition = alltrue([for t in [
      azurerm_virtual_network.platform.tags,
      azurerm_route_table.environment.tags,
      azurerm_network_security_group.environment.tags,
      azurerm_network_security_group.proxy.tags,
      azurerm_network_interface.proxy.tags,
      azurerm_linux_virtual_machine.proxy.tags,
    ] : jsonencode(t) == jsonencode(var.tags)])
    error_message = "a network or VM resource is missing the deployment's tags"
  }
  assert {
    condition = (
      azapi_update_resource.proxy_os_disk_tags.type == "Microsoft.Resources/tags@2022-09-01" &&
      azapi_update_resource.proxy_os_disk_tags.resource_id == "${azurerm_linux_virtual_machine.proxy.os_managed_disk_id}/providers/Microsoft.Resources/tags/default" &&
      jsonencode(azapi_update_resource.proxy_os_disk_tags.body.properties.tags) == jsonencode(var.tags)
    )
    error_message = "the proxy's OS disk gets the deployment's tags through the tags API"
  }
}
