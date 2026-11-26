# modules/azure-hardened

The Azure host's `hardened` profile network: a name-based egress allowlist for runners, and
the subnet that lets platform storage and Key Vault refuse every other network.
`deploy/azure` uses it when `profile = "hardened"`; `modules/azure-platform` puts the
Container Apps environment on its subnet and sets the storage and vault firewalls. The
design and its live test are in `docs/spikes/azure-hardened.md`.

| Piece | What it does |
|---|---|
| Virtual network `vnet-<name>` (`address_space`, default `10.90.0.0/22`) | The first /23 is the environment subnet, the /28 at offset 512 the proxy subnet. |
| Environment subnet `snet-<name>-env` | Delegated to `Microsoft.App/environments`. Service endpoints for `Microsoft.Storage` and `Microsoft.KeyVault` (the storage and vault firewalls admit this subnet). No default outbound access. |
| Route table `rt-<name>-env` | One route, `0.0.0.0/0` to the proxy VM, and no learned routes: everything that is not for the network or a service endpoint goes through the proxy. |
| NSG `nsg-<name>-env` | Outbound: TCP 443 only; everything else to the internet is denied, so the proxy is not the only line. Inbound: the rules Azure documents for a workload profiles environment. |
| Proxy subnet `snet-<name>-proxy` and NSG `nsg-<name>-proxy` | Inbound: TCP 443 from the network only; everything else denied, SSH included. Outbound: HTTPS, and HTTP for Ubuntu's package mirror. Default outbound access (no public IP). |
| Proxy VM `vm-<name>-proxy` (`proxy_vm_size`, default `Standard_B2pts_v2`) | Ubuntu 24.04 LTS. No public IP, no password, no SSH server running (stopped and masked at first boot; the package stays, because the Azure VM agent, which patching needs, depends on it), and only an SSH key nobody holds. Patched by Azure (`AutomaticByPlatform`). Configured once by cloud-init; nothing configures it afterwards. |

## How the proxy allowlists

The NIC accepts packets addressed elsewhere (IP forwarding on), but the kernel forwards
nothing. nftables redirects TCP 443 from the network to nginx's stream proxy, which reads the
server name from the TLS ClientHello without decrypting anything, and:

- for a name on the list, opens its own connection to that name, resolved by Azure DNS. The
  address the client dialled is ignored, so an allowlisted name sent to another address still
  reaches only the allowlisted host;
- for any other name, or no name (an IP literal), closes the connection.

Other ports and protocols are dropped. `allowed_names` are exact names (`api.example.com`)
up to 253 characters; wildcards are refused. The platform's own list has the only wildcards,
four Microsoft names that Microsoft documents as wildcards because it serves them from
subdomains it chooses (`*.data.mcr.microsoft.com`, `*.login.microsoftonline.com`,
`*.login.microsoft.com`, `*.identity.azure.net`); each matches subdomains only, not the name
itself.

The nginx map's hash buckets are sized for a 253-character name (`map_hash_bucket_size 512`):
with nginx's default, one name longer than about 46 characters stops nginx from starting, and
with it every outbound connection of the platform. The configuration rendered with such a
name passes `nginx -t` (nginx 1.26 with the stream module), and fails it without the setting.

The allowlist is the platform's own names (Microsoft Container Registry and the AKS package
mirror for the environment's system images, Entra ID and the managed identity endpoint, Azure
Resource Manager, Microsoft Graph) plus `allowed_names`. `deploy/azure` adds the image
registry and where it serves layers, each workspace's state account, GitHub's OIDC host when
a repository is trusted, Google's STS, IAM Credentials, Cloud Storage, and OAuth 2.0 names
with `gcp_state`, and `catalog.egress_destinations`.

Changing the list changes the VM's custom data, which replaces the VM: runs cannot reach the
internet for the few minutes that takes.

## What it does not do

- **DNS.** Runners resolve any name through Azure DNS, so a name lookup itself can carry a few
  bytes to whoever runs that name's DNS servers.
- **Service endpoints bypass the proxy.** Traffic from the subnet to Azure Storage and Key
  Vault in the region goes straight to the service, for any account or vault, not only the
  platform's. The proxy cannot see it, so code holding another account's credentials could
  reach that account.
- **Multi-tenant names.** `login.microsoftonline.com` and `management.azure.com` serve every
  tenant, so code holding another tenant's credentials could use them.

## Tags

The network, route table, both network security groups, the NIC, and the VM carry `tags`.
The VM's OS disk is created by Azure with the VM, and the VM resource has no argument for its
tags, so `azapi_update_resource.proxy_os_disk_tags` sets them through the tags API
(`Microsoft.Resources/tags`, which replaces the disk's whole tag set). It is an update, not a
create: the disk's `tags/default` always exists, and Azure refused a create of it as already
existing on a real deployment, where it had also copied the VM's tags to the disk already. The
deployer needs `Microsoft.Resources/tags/write`; Owner has it and the root's preflight checks
it.

Not tagged:

- Subnets and the route table and NSG associations: Azure has no tags on them.
- The environment's managed resource group (`ME_<environment>_<resource group>_<region>`), its
  load balancer, and its public IP. Container Apps creates them for an environment on a
  custom network and protects the group with a deny assignment; the platform does not write
  to them. Not checked on a real deployment: whether that deny assignment refuses a tag
  write.
- `NetworkWatcherRG` and its network watcher, which Azure creates once per region in a
  subscription when the first virtual network appears there. The root does not create or
  delete them.

## Inputs

| Variable | Default | |
|---|---|---|
| `name`, `resource_group_name`, `location`, `tags` | | From the root. |
| `address_space` | `10.90.0.0/22` | /22 or larger; not a range Container Apps reserves. |
| `allowed_names` | `[]` | Exact host names besides the platform's own. No wildcards, address literals, ports, or schemes. |
| `proxy_vm_size` | `Standard_B2pts_v2` | Arm64 sizes get the Arm64 image. |
| `proxy_boot_seconds` | `180` | How long the environment waits for the proxy's first boot. |

Outputs: `environment_subnet_id` (ready only when the route, the NSGs, and the proxy are),
`environment_subnet_prefix`, `proxy` (`private_ip`, `vm_id`, `allowed_names`),
`virtual_network_id`.

Tests: `tests/hardened.tftest.hcl` (offline, mocked provider).
