# modules/gcp-hardened

The GCP host's hardened profile: a name-based egress allowlist for runners and the Plan
API. Used by `deploy/gcp` when `profile = "hardened"`; the root also passes the API's
network settings and the platform bucket's IP filter to `modules/gcp-platform`. Why it is
built this way, and what was measured, is in
[docs/spikes/gcp-hardened.md](../../docs/spikes/gcp-hardened.md).

| Resource | Notes |
|---|---|
| Subnet `<name>-api` (`api_cidr`, default `10.8.1.0/26`) | The Plan API's Direct VPC egress (all traffic), with Private Google Access and flow logs. Its own range lets the proxy apply the API's list, not the runners'. |
| Subnet `<name>-egress` (`proxy_cidr`, default `10.8.2.0/28`) | Holds the proxy. |
| VM `<name>-egress` | `machine_type` (e2-micro), Debian (`image`, a `debian-cloud` family), shielded, IP forwarding allowed at the VPC level but off in the kernel with a drop-all forward chain. No service account, project SSH keys blocked, no ingress rule for SSH, and the image's sshd stopped and masked by the boot script before anything else; an external address for its own connections. Its boot script installs nginx, nftables, and unattended-upgrades from Debian; nginx reads each connection's TLS server name and connects to that name, resolved by the VPC's DNS, only if it is listed for the connection's source subnet. Each connection is logged to the serial port (kept by Cloud Logging). A changed list replaces the VM. |
| Route `<name>-egress-via-proxy` | `0.0.0.0/0` to the VM, priority 800, only for the runner and API network tags. |
| Route `<name>-private-google-apis` | `199.36.153.8/30` to the internet gateway, so Google APIs keep Private Google Access. |
| Firewall `<name>-egress-allow-443` | Runners and the API may open TCP 443 anywhere; the route sends it to the proxy. The platform's rules still deny everything else for runners; `<name>-api-deny-egress` does the same for the API. Neither has firewall rules logging, which Direct VPC egress does not support; the subnets' flow logs record connections. |
| Firewall `<name>-egress-proxy-in` | Only the runner and API subnets reach the proxy, on TCP 443. |
| Firewall `<name>-egress-proxy-out`, `-deny` | The proxy may open TCP 80 and 443 (destinations and Debian's mirrors), nothing else. |

Inputs: `project_id`, `region`, `zone`, `name`, `labels`, `network`, `runner_tag`,
`runner_cidr` (from `modules/gcp-platform`'s `network` output), `api_cidr`, `proxy_cidr`,
`runner_destinations` and `api_destinations` (exact lowercase host names; wildcards, IP
addresses, and ports are refused), `machine_type`, `image`.

Outputs: `api_network_interface` (for the API service), `api_cidr`, `allowlist`, and `proxy`
(name, zone, and the log filter for its connection lines).

Idle cost: a hardened deployment costs about 10.4 USD a month at list price in
`us-central1` (730 hours): this module's 10.16 USD (e2-micro 6.11, its external address
3.65, a 10 GB standard disk 0.40) plus the minimal profile's fixed charge, about 0.20 USD for
the private DNS zone. Most of the module's part is within Compute Engine's free tier when the
billing account does not use it elsewhere ([docs/cost.md](../../docs/cost.md#gcp-hardened-profile)).

What it does not do: Google APIs are not filtered (a copy to another project's bucket stays
possible, as on the minimal profile), and a name that fronts many tenants is not narrowed to
one tenant, because the proxy sees the server name, not the HTTP request.

Labels: the VM and its boot disk carry `labels`. These types cannot carry labels and are
not labelled: the subnets, routes (their `tags` are network tags), and firewall rules.
`terraform_data` creates nothing in the cloud.

`tests/hardened.tftest.hcl` checks the module offline with a mocked provider. The
conformance suite's `TestGCPHardenedProfile` and `TestRunnerEgressAllowlist` attack it on a
real deployment.
