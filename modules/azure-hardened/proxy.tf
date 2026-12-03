# The egress proxy: one small VM that allowlists by TLS server name.
#
# - No public IP, and no SSH: the image's SSH server is stopped and masked at
#   first boot (cloud-init.yaml.tftpl; the package stays installed, because the
#   Azure VM agent depends on it), the network security group refuses every
#   inbound connection except TCP 443 from the environment subnet, and the only
#   key Azure is given is one nobody holds (below).
# - Configured once, at first boot, from custom data (cloud-init.yaml.tftpl).
#   Nothing configures it later; a change to the allowlist replaces the VM.
# - Patched automatically: Azure installs critical and security updates in the
#   region's off-peak hours (patch_mode AutomaticByPlatform) and reboots if one
#   needs it.
#
# How it allowlists: the VM forwards nothing (IP forwarding is off in the
# kernel). nftables redirects TCP 443 from the environment subnet to nginx's
# stream proxy, which reads the server name from the TLS ClientHello (it never
# decrypts) and, for a name on the list, opens its own connection to that name
# as Azure DNS resolves it. The address the client dialled is ignored, so a
# connection to another address with an allowlisted name reaches the
# allowlisted host, and an allowlisted address with another name reaches
# nothing. A connection with no server name (an IP literal) or a name off the
# list is closed.

resource "azurerm_network_interface" "proxy" {
  name                = "nic-${var.name}-proxy"
  resource_group_name = var.resource_group_name
  location            = var.location
  # Azure delivers packets addressed elsewhere to this NIC only with forwarding
  # on; the kernel then redirects port 443 locally and drops everything else.
  ip_forwarding_enabled = true
  tags                  = var.tags

  ip_configuration {
    name                          = "proxy"
    subnet_id                     = azurerm_subnet.proxy.id
    private_ip_address_allocation = "Static"
    private_ip_address            = local.proxy_ip
  }
}

locals {
  # Arm64 sizes have a "p" among the feature letters after the core count
  # (B2pts_v2, D2ps_v5) and need the Arm64 image.
  proxy_arm64 = can(regex("^Standard_[A-Z]+[0-9]+[a-z]*p[a-z]*(_v[0-9]+)?$", var.proxy_vm_size))

  cloud_init = templatefile("${path.module}/cloud-init.yaml.tftpl", {
    nginx_conf = templatefile("${path.module}/nginx.conf.tftpl", { allowed_names = local.allowed_names })
    nft_conf = templatefile("${path.module}/egress.nft.tftpl", {
      address_space = var.address_space
      proxy_ip      = local.proxy_ip
    })
  })
}

resource "azurerm_linux_virtual_machine" "proxy" {
  name                  = "vm-${var.name}-proxy"
  computer_name         = "proxy"
  resource_group_name   = var.resource_group_name
  location              = var.location
  size                  = var.proxy_vm_size
  network_interface_ids = [azurerm_network_interface.proxy.id]
  tags                  = var.tags

  admin_username                  = "specplan"
  disable_password_authentication = true
  # Azure requires a key for a Linux VM without a password. This one has no
  # private key: its 32 key bytes are the SHA-256 of a fixed sentence, so nobody
  # can hold the matching private key. Reproduce it with
  #   python3 -c 'import hashlib,base64,struct as s; k=hashlib.sha256(b"speculative-plans: the egress proxy has no SSH key").digest(); f=lambda b: s.pack(">I",len(b))+b; print(base64.b64encode(f(b"ssh-ed25519")+f(k)).decode())'
  # The SSH server is stopped and masked at first boot anyway.
  admin_ssh_key {
    username   = "specplan"
    public_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAYEUrWrjwNgLZsOP1ioxlR8LDS1/mpGhtjcWD711vsb no-private-key"
  }

  custom_data = base64encode(local.cloud_init)

  # Azure-orchestrated patching needs the VM agent and runs as a VM extension.
  # Nobody else can add an extension or run a command without a write role on
  # the VM (see docs/security-model.md).
  provision_vm_agent                                     = true
  allow_extension_operations                             = true
  patch_mode                                             = "AutomaticByPlatform"
  patch_assessment_mode                                  = "AutomaticByPlatform"
  reboot_setting                                         = "IfRequired"
  bypass_platform_safety_checks_on_user_schedule_enabled = false

  os_disk {
    name                 = "osdisk-${var.name}-proxy"
    caching              = "ReadWrite"
    storage_account_type = "Standard_LRS"
    disk_size_gb         = 30
  }

  source_image_reference {
    publisher = "Canonical"
    offer     = "ubuntu-24_04-lts"
    sku       = local.proxy_arm64 ? "server-arm64" : "server"
    version   = "latest"
  }

  # The serial log, kept by Azure (no storage account of ours), shows whether
  # the first boot configured the proxy.
  boot_diagnostics {}

  # The image is resolved once; a newer image does not replace a running proxy
  # (it is patched in place instead).
  lifecycle {
    ignore_changes = [source_image_reference[0].version]
  }
}

# The OS disk is a resource of its own (a managed disk), created by Azure with
# the VM; the VM resource has no argument for its tags. The tags API sets them
# on the disk. It replaces the disk's whole tag set, which holds nothing else.
#
# An update, not a create: the disk's tags resource (`tags/default`) always
# exists, so a create is refused as "already exists". On a real deployment
# (2026-11-24) Azure had also already copied the VM's tags to the disk; the
# update keeps the tags right whether it does or not.
resource "azapi_update_resource" "proxy_os_disk_tags" {
  type        = "Microsoft.Resources/tags@2022-09-01"
  resource_id = "${azurerm_linux_virtual_machine.proxy.os_managed_disk_id}/providers/Microsoft.Resources/tags/default"
  body = {
    properties = {
      tags = var.tags
    }
  }
}

# The VM reports "created" before cloud-init has installed and started the
# proxy. The environment must not start pulling its images through the route
# before then.
resource "time_sleep" "proxy_boot" {
  create_duration = "${var.proxy_boot_seconds}s"
  triggers = {
    vm = azurerm_linux_virtual_machine.proxy.id
  }
}
