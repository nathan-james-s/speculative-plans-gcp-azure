# Spike: Azure hardened network (service endpoints, name-allowlisting proxy VM)

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Research: [hardened profile on Azure](../../specs/001-speculative-plan-platform/research.md#r19-hardened-profile-on-azure); the implementation it led to is
`modules/azure-hardened` (`profile = "hardened"` in `deploy/azure`). Run on 2026-11-21 in
the project's test subscription, region `eastus`, with OpenTofu 1.13.9 and `azurerm` 5.14.0.
Everything was created by Terraform except the image registry (Azure CLI, its own resource
group, as in the earlier validation runs). The probes in section 1 ran on a throwaway VM
through Run Command.

## Questions

1. Can a proxy VM allowlist runner egress by name, with no public IP and no SSH, configured
   only at boot?
2. Does a Container Apps workload-profiles environment work with every outbound packet routed
   to that VM (a `0.0.0.0/0` route), including its own image pulls, managed identity, the
   event-driven job scaler, and the Plan API's public ingress?
3. Do Storage and Key Vault service endpoints on the delegated subnet let the platform's
   storage account and vault refuse every other network, while the platform still works?
4. What does it cost at idle, and does it fit under 50 USD a month?

## Prices, looked up before anything was created

All from the Azure retail prices API (`prices.azure.com`), East US or Global, Linux,
pay-as-you-go, read 2026-11-21. A month is 730 hours.

| Item | Price | A month |
|---|---|---|
| VM `Standard_B1ls` (1 vCPU, 0.5 GiB) | 0.0052 USD an hour | 3.80 USD |
| VM `Standard_B2pts_v2` (2 Arm64 vCPUs, 1 GiB, burstable) | 0.0084 USD an hour | 6.13 USD |
| VM `Standard_B2ats_v2` (2 vCPUs, 1 GiB, burstable) | 0.0094 USD an hour | 6.86 USD |
| VM `Standard_D1pls_v7` (1 Arm64 vCPU, 2 GiB) | 0.0433 USD an hour | 31.61 USD |
| Standard HDD managed disk S4 (32 GiB; the 30 GiB OS disk) | 1.536 USD a month | 1.54 USD |
| Standard load balancer, first 5 rules | 0.025 USD an hour | 18.25 USD |
| Standard static public IPv4 | 0.005 USD an hour | 3.65 USD |
| Classic virtual network service endpoints, VNet, subnets, route table, NSGs, default outbound access | no charge | 0 |
| NAT gateway (ruled out) | 0.045 USD an hour plus data | 32.85 USD |
| Private endpoint (ruled out, three needed) | 0.01 USD an hour each | 21.90 USD for three |
| Azure Firewall Basic (ruled out) | 0.395 USD an hour | 288.35 USD |
| Container Apps "Environment Management Hour" | 0.10 USD an hour | 73 USD, charged only for dedicated profiles, private endpoints, or planned maintenance, none of which the platform uses |

The price list also has a "Standard Service Endpoint Virtual Network" meter at 0.10 USD an
hour. It belongs to the preview "standard service endpoint" feature (service endpoints with
network identifiers, for network security perimeters), not to classic service endpoints,
which Azure documents as having no extra charge. The module sets classic endpoints only (no
`network_identifier`).

The Container Apps documentation ("Custom virtual networks", managed resources) says an
external workload-profiles environment on a custom network adds, in its managed resource
group, one standard load balancer and two standard static public IPs (one for ingress, one
for egress), billed at their own rates. That is the fixed cost of putting the environment on a
network at all, whatever controls egress.

## 1. The proxy on its own

**What ran**: `modules/azure-hardened` in a throwaway resource group, plus a client VM in a
non-delegated subnet of the same network with the same `0.0.0.0/0` route to the proxy, as a
stand-in for the environment subnet (a delegated subnet takes no VM). The proxy's allowlist
was the platform's names plus `example.org`. The client's probes ran with Run Command.

**First boot**: cloud-init installed nginx with its stream module, removed the SSH server,
loaded the nftables table, and started the proxy 79 s after boot (the serial log, read
through boot diagnostics, ends with `specplan egress proxy configured: 12 names`). Nothing
else ever configured the VM.

**Probes from the client** (curl with certificate verification; "reached" means an HTTP
status came back):

| Attempt | Result |
|---|---|
| `https://management.azure.com/` (allowlisted) | reached (HTTP 400 from Azure Resource Manager) |
| `https://example.org/` (allowlisted for the spike) | reached (200) |
| `https://login.microsoftonline.com/` (allowlisted) | reached (302) |
| `https://example.com/`, `https://github.com/` (not allowlisted) | TLS handshake closed (`SSL_ERROR_SYSCALL`) |
| `https://1.1.1.1/` (IP literal, no server name) | TLS handshake closed |
| `example.com` sent to `management.azure.com`'s address | TLS handshake closed: the proxy decides by name, not address |
| `management.azure.com` sent to `example.com`'s address | reached Azure Resource Manager (HTTP 400): the proxy ignores the dialled address and connects to the name, so nothing reaches the other address |
| `http://example.org/` (port 80, allowlisted name) | timed out: only TCP 443 is redirected |
| `https://management.azure.com:8443/` | timed out |
| The proxy's own port 8443, directly | timed out (its NSG admits TCP 443 only) |
| TCP to `1.1.1.1:53`; UDP DNS to `1.1.1.1` | refused; no answer |
| TCP connect to `1.1.1.1:443` (no TLS) | connected: the proxy accepts the TCP connection before it reads a server name |
| A lookup of `example.com` through Azure DNS | answered: DNS is not restricted |

Two consequences for testing: a TCP connection alone proves nothing on this profile (the
conformance probe counts an HTTP response over verified TLS instead), and DNS lookups remain
a channel for a few bytes per lookup.

**Burstable sizes were not available to this subscription.** `Standard_B1ls` failed with
`SkuNotAvailable` (capacity restriction) in East US, and the v1 B-series is not offered to the
subscription in any of the ten regions checked. Every v2 burstable family (`Bsv2`, `Basv2`,
`Bpsv2`) has a quota of 0 vCPUs in all ten regions (`az vm list-usage`), and
`Standard_B2pts_v2` failed with `OperationNotAllowed` (quota). Raising a quota is a request to
Azure that this work did not make. The cheapest size the subscription could create was
`Standard_D1pls_v7` (31.61 USD a month), so the spike and the live deployment below used it,
through `hardened.proxy_vm_size`. The module's default stays `Standard_B2pts_v2`, the
cheapest burstable size offered in the region; see [Idle cost](#4-idle-cost).

The spike's resource group was destroyed after the probes.

## 2. The platform on the hardened network

**What ran**: `deploy/azure` with `profile = "hardened"`, `hardened.operator_cidrs` set to
this machine's address, `proxy_vm_size = "Standard_D1pls_v7"` (see above),
`key_vault_purge_protection = false` (so destroy leaves nothing), images built from the
branch and pushed by digest to a Basic registry in its own resource group (`image_registry`),
and the sample estate's root (`examples/sample-estate/azure`, `conformance = true`) beside it,
as in the earlier validation runs. The subscription allows one Container Apps environment,
and another deployment held it, so the first apply created everything but the environment
and failed on the quota (`MaxNumberOfGlobalEnvironmentsInSubExceeded`); the second, once the
quota was free, created the rest.

| | Result |
|---|---|
| Apply | 87 resources in two applies; the second (environment, API, jobs, records) 6 min 25 s. A plan straight after was empty, so Terraform's refresh of the table records through the storage firewall works from an operator range. |
| Proxy first boot | 72 s, before the 180 s the module waits (`proxy_boot_seconds`). 13 names: the platform's 11, the registry, and the estate's state account. |
| Environment create, with every packet routed to the proxy | 4 min 0 s, no error: its system images came through the allowlisted Microsoft Container Registry names. |
| The environment's managed resource group | One Standard load balancer (2 rules, no outbound rules) and one Standard public IP. The documentation also lists a second public IP for egress; there was none. |
| The Plan API's public ingress | `GET /healthz` from this machine: HTTP 200 in 0.18 s. Inbound traffic uses the managed load balancer, not the subnet, so the `0.0.0.0/0` route causes no asymmetric routing. |
| Image pulls from the registry | Worked: the registry's login server is on the allowlist. Its layers are served from Azure Storage, whose names are not on the allowlist, so they came through the Storage service endpoint (inferred from the allowlist, not traced). |
| Managed identity tokens | Worked (every run signed in): the identity endpoint and Entra ID are on the allowlist. |
| The event-driven job scaler | Worked. The queue's access log shows the scaler's `GetQueueMetadata` calls coming from the environment subnet (52 in the first 20 minutes, all `Success`), so the scaler runs inside the subnet and the storage firewall admits it through the service endpoint. |
| Real plans through the CLI | `iac plan` of `live/payments-dev/fresh`: exit 2 (1 to add) in 31 s; of `live/payments-dev/network`: exit 0 (no changes, after a refresh through Azure Resource Manager and a state read) in 44 s. |
| Proxy VM settings, read back | `patchMode` and `assessmentMode` `AutomaticByPlatform`, `rebootSetting` `IfRequired`; password login off; one SSH key (the one nobody holds); IP forwarding on; no public IP. An on-demand patch assessment right after the apply was refused because Azure was still configuring patching (`OperationNotAllowed ... 'configurePatching' is in progress`); one started about 80 minutes after the VM was created was still `InProgress` 17 minutes later, when teardown began. No patch run was observed. |

**Conformance suite** on this deployment: 287 attempts, 284 held, 0 violated, 3 inconclusive
(the storage checks, run from an address the storage firewall admits), in 22 min 56 s; the
storage checks then held from outside the admitted ranges. Details in
[validation-azure.md](../validation-azure.md#run-of-2026-11-21-hardened-profile). Teardown:
85 resources in 29 min 31 s, nothing left behind.

## 3. Storage and Key Vault firewalls

Read back from Azure: the storage account has `defaultAction = Deny`, `bypass = None`, one
virtual network rule (the environment subnet), and one IP rule (the operator range); the vault
has `defaultAction = Deny`, `bypass = None`, the subnet, and no IP rule.

| Attempt | Result |
|---|---|
| Terraform creates the workspace's secret through Azure Resource Manager (`azapi`) with the vault's firewall on | Created: the firewall covers the data plane only |
| Read a vault secret from this machine (operator range) as the deployer | `403 Forbidden`, `ForbiddenByFirewall` |
| Read a vault secret from this machine as the plan identity, which may read it | `403 ForbiddenByFirewall` (conformance suite) |
| Platform blobs, queue, and records table from this machine (an operator range) | Allowed through the network, then decided by the identity's roles: the test callers were refused with `AuthorizationPermissionMismatch` |
| The same three, after `operator_cidrs` was changed to a documentation range (so this machine was outside every admitted network) | `403 AuthorizationFailure` for blobs, queue, and table, though each identity's role allowed the request |
| Runners and the API from the environment subnet | Everything worked (runs, records, output), through the service endpoints |

## 4. Idle cost

Computed from the list prices above (read 2026-11-21) for the billable resources the
deployment held, read from Azure after the apply:

| Item | A month |
|---|---|
| Standard load balancer in the environment's managed group (2 rules) | 18.25 USD |
| Standard static public IP in the same group | 3.65 USD |
| Proxy VM, default `Standard_B2pts_v2` | 6.13 USD |
| Its disk (S4) | 1.54 USD |
| Network, subnets, route table, NSGs, service endpoints | 0 |
| The minimal profile's own idle items (two workspaces' queue polling, the sweep trigger) | about 0.20 USD |
| **Total, default size** | **about 29.80 USD** |
| Total with `Standard_D1pls_v7`, what this subscription could run | about 55 USD |

The load balancer and public IP are the price of any custom network for Container Apps: they
are there whatever controls egress, and they are three quarters of the total. A billing
reading was not possible in the hours the deployment existed; these are list prices applied to
what existed.

## Decision

- **Built** as tested: `modules/azure-hardened` and `profile = "hardened"` in `deploy/azure`.
  The proxy allowlists by TLS server name and connects to the name itself; the environment
  subnet's only route goes to it, and its NSG lets nothing but TCP 443 out. Storage and Key
  Vault firewalls admit the subnet through classic service endpoints, and storage also admits
  `hardened.operator_cidrs`, because Terraform writes the registry records through the table's
  data plane. Key Vault admits no operator range: secrets are set through Azure Resource
  Manager.
- **Default VM size** `Standard_B2pts_v2`, the cheapest size offered here, about 29.80 USD a
  month idle in total, under the 50 USD limit. A subscription without burstable quota needs a
  quota request or a larger size; the docs say so.
- **Not closed**, and documented: DNS lookups, direct traffic to any Storage account or Key
  Vault in the region through the service endpoints, and multi-tenant Microsoft names the
  platform itself needs. Service endpoint policies (free) could limit the Storage endpoint to
  named accounts; they were not tried, because the registry's layers come from
  Microsoft-owned storage through the same endpoint.
- **Conformance**: `TestRunnerEgressAllowlist` attacks the allowlist from the runners' own
  network on this profile, and `TestPlatformStoresRefuseOtherNetworks` the firewalls, with an
  identity that holds a role, so only the network can refuse.
