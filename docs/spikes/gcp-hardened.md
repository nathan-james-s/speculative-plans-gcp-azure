# Spike: name-based egress for Cloud Run jobs in a project with no organization

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-21. Project: the organization-less test project used for the earlier GCP
spikes, region `us-central1`. Tools: OpenTofu 1.13.9, `hashicorp/google` 7.46.2, the runner
image built from the branch (its `bash`, `git`, and `getent` were the probes), and the
Cloud Billing Catalog API for prices.

Research item tested: [egress and hardened profile on GCP](../../specs/001-speculative-plan-platform/research.md#r23-egress-and-hardened-profile-on-gcp) (Cloud NGFW FQDN rules on Cloud
Run Direct VPC egress; the fallback, IP-range rules). The module it led to is
`modules/gcp-hardened`.

The question: can runners on the GCP host be limited to a list of **names**, with platform
storage and secrets reachable only from the platform's network, in one project, without an
organization, for well under 50 USD a month idle?

## What the documentation says (read 2026-11-21)

| Source | What it says |
|---|---|
| [Cloud NGFW pricing](https://cloud.google.com/firewall/pricing) | Three tiers. **Essentials** (IP ranges, ports, protocols, tags): no charge. **Standard** (FQDN objects, threat intelligence, geolocation): **0.0193 USD per GiB** evaluated, north-south only, no fixed charge. **Enterprise** (IDPS, URL filtering, TLS inspection): **1.75 USD an hour per firewall endpoint** (about 1,277.50 USD a month) plus 0.0193 USD per GiB; endpoints are organization-level resources. |
| [FQDN objects](https://docs.cloud.google.com/firewall/docs/fqdn-objects-overview) (updated 2026-11-10) | Cloud NGFW resolves each FQDN periodically and **programs the resulting IP addresses**, at most 32 IPv4 and 32 IPv6 per name; no wildcards; names behind DNS load balancing may not have all their addresses programmed; "Most Google domain names, such as googleapis.com, are subject to one or more of these situations." |
| [Direct VPC egress](https://docs.cloud.google.com/run/docs/configuring/vpc-direct-vpc) (updated 2026-11-18) | Network tags are supported. **Not supported**: VPC firewall rules logging, and "Inspecting egress traffic with Cloud Next Generation Firewall Enterprise, such as intrusion detection and prevention service, URL filtering service, and TLS inspection." Connection set-up can take a minute or more after an instance starts; with Cloud NAT, cold starts of 30 s or more. |
| [Secure Web Proxy pricing](https://cloud.google.com/secure-web-proxy/pricing) | **1.25 USD an hour per gateway** (about 912.50 USD a month) plus 0.0193 USD per GiB. |
| [Cloud NAT pricing](https://cloud.google.com/nat/pricing) | 0.0014 USD an hour per VM instance using the gateway (up to 32), **0.005 USD an hour per NAT IP address** (about 3.65 USD a month), 0.045 USD per GiB processed. |
| [Bucket IP filtering](https://docs.cloud.google.com/storage/docs/ip-filtering-overview) (updated 2026-11-17) and [bypass](https://docs.cloud.google.com/storage/docs/bypass-ip-filter) | Per bucket: allowed public CIDRs and allowed VPC networks with ranges; no organization needed; no charge listed. "Users and service accounts with administrative roles don't bypass bucket IP filtering rules by default"; `storage.buckets.exemptFromIpFilter` exempts only bucket get, update, and delete. |
| Cloud Billing Catalog API, Compute Engine SKUs, `us-central1`, effective 2026-11-21 | E2 core 0.02181159 USD an hour, E2 RAM 0.00292353 USD per GiB-hour (so an e2-micro, 0.25 vCPU and 1 GiB, is **0.0083764 USD an hour, about 6.11 USD a month**); "External IP Charge on a Standard VM" 0 for the first 720 hours a month, then **0.005 USD an hour**; "Storage PD Capacity" 0 for the first 30 GiB-months, then 0.04 USD per GiB-month. One e2-micro a month in `us-west1`, `us-central1`, or `us-east1` is in Compute Engine's free tier. |

VPC Service Controls, the only control that ties Cloud Storage, Secret Manager, and
Firestore to a network and to the project, needs an organization, so it was not tried.

## What was run

One OpenTofu root, outside the repository, created and later destroyed (everything labelled
`app=specplan`):

- a VPC with a runner subnet (Private Google Access, flow logs), the minimal profile's
  private DNS zone for `googleapis.com` and its two firewall rules (allow TCP 443 to
  `199.36.153.8/30`, deny everything else, with logging turned on). Firewall rule logging
  does not apply to Direct VPC egress (the table above), so the deny rule logs nothing for
  a Cloud Run job's refused connections; in mode `proxy` the proxy logs its own refusals
  (below);
- **mode `fqdn`**: a global network firewall policy (project-level; created and associated
  with the deployer's Owner role, no organization) with one egress rule allowing TCP 443 to
  the FQDN object `login.microsoftonline.com`, evaluated before the VPC rules, and Cloud NAT
  on the runner subnet;
- **mode `proxy`** (replacing the above): an e2-micro VM (Debian 13, shielded, no service
  account, no SSH rule, an external address) running nginx's `ssl_preread`: it reads the TLS
  server name and connects to that name, resolved by the VPC's DNS, only if it is listed;
  anything else goes to a closed port. nftables redirects TCP 443 from the runner subnet to
  nginx and drops all forwarding. A static route `0.0.0.0/0` to the VM, **tagged with the
  runner tag**, a route `199.36.153.8/30` to the internet gateway, and a firewall rule
  allowing runners TCP 443 anywhere (the route takes it to the VM);
- a bucket, a secret, and a probe service account allowed to read both.

Each mode was probed by a Cloud Run job from the runner image on the runner subnet with
the runner tag and all traffic through the VPC. A destination counts as **reached** only when
it answered an HTTP request over TLS: on the proxy, a TCP connection to any address on 443
succeeds (the VM accepts it, then closes it), so a TCP connect proves nothing there.

## Results (measured)

| Probe from a runner job | FQDN rule + Cloud NAT | SNI proxy |
|---|---|---|
| `storage.googleapis.com` (control, private path) | reached | reached |
| `login.microsoftonline.com` (allowlisted), three attempts | **2 of 3** reached; the first failed | 3 of 3 reached |
| `example.com`, `www.wikipedia.org` (not listed) | not reached | not reached, refused in milliseconds |
| `https://1.1.1.1/` (an address, no name) | not reached | not reached |
| An address of `login.microsoftonline.com`, server name `example.com` | **reached** (HTTP 302) | not reached |
| An address of `login.microsoftonline.com`, no server name | **reached** (HTTP 400) | not reached |
| `login.microsoftonline.com` sent to `1.1.1.1` (the client's choice of address) | not reached | reached the real `login.microsoftonline.com`: the proxy resolves the name itself |
| `login.microsoftonline.com` on port 80 | not reached | not reached |
| The bucket, as the probe identity | HTTP 200 | HTTP 200 |

`login.microsoftonline.com` resolved to 8 addresses from inside the job. The FQDN rule's
failed first attempt is consistent with the documented limits (addresses programmed from
the firewall's own resolution, which a DNS-load-balanced name changes), but one failure in
three does not prove the cause. The job with Cloud NAT took 190 s from execution to
completion; with the proxy, 122 s.

**Routes with network tags apply to Cloud Run Direct VPC egress.** The tagged route sent the
job's traffic to the VM; the VM, which lacks the tag, kept its own direct path. This is what
lets the proxy see runner traffic without a load balancer.

The proxy logs one line per connection to its serial port, which Cloud Logging keeps
(`logName:"serialconsole.googleapis.com" AND textPayload:"specplan-egress"`), with the
source, the server name, the upstream, and `status=502` for a refusal:

```text
specplan-egress 2026-11-21T22:50:48+00:00 src=10.20.0.17 sni="example.com" upstream=127.0.0.1:9 status=502 sent=0 received=411
specplan-egress 2026-11-21T22:50:48+00:00 src=10.20.0.17 sni="login.microsoftonline.com" upstream=<address>:443 status=200 sent=5478 received=733
```

The VM finished its boot configuration (packages from Debian, nginx, nftables) about 70 s
after it was created.

### Bucket IP filtering

Creating the bucket with an IP filter failed:

```text
Error 403: <deployer> does not have storage.buckets.setIpFilter access to the Google Cloud
Storage bucket.
```

`storage.buckets.setIpFilter`, `getIpFilter`, and `exemptFromIpFilter` are not in
`roles/owner` (nor `roles/editor`); `roles/storage.admin` has `setIpFilter` and
`getIpFilter` (`gcloud iam roles describe`, 2026-11-21; the permissions are at the BETA
stage in the custom-role listing). The deployer holds Owner only, and this spike grants it
nothing, so **the IP filter was not created in the real project**. It is built (see below)
behind a preflight that names the missing role, and tested offline only.

### Secret Manager and Firestore

Neither has a per-resource network control. Without VPC Service Controls, a secret or a
Firestore database accepts any caller IAM allows, from anywhere; the platform limits them by
IAM only (a secret to its workspace's plan identity, the record store to the API).

## Decision

- **Egress: the SNI proxy**, as `modules/gcp-hardened`. It is the only option that checks
  names (an allowlisted address under another name, or none, is refused), works with Direct
  VPC egress, needs no organization, and costs about 10 USD a month at list price. FQDN
  objects are refused: they allow addresses, not names, so they fail the guarantee the
  hardened profile adds; they also need Cloud NAT and charge per GiB. Cloud NGFW Enterprise
  (TLS inspection) does not support Direct VPC egress and is organization-level; Secure Web
  Proxy is about 18 times the cost limit. **IP-range rules (the fallback)** are what the
  minimal profile already does for Google APIs; for other hosts they would mean Cloud NAT
  and ranges shared by every customer of the destination's cloud.
- **The Plan API goes through the network too** on the hardened profile (all traffic, its own
  subnet and tag), so that platform storage can be limited to that network. Its token
  issuers (`accounts.google.com`, and `token.actions.githubusercontent.com` when GitHub
  callers are trusted) are its own list on the proxy; it may not use the runners' names, nor
  runners its.
- **Platform storage: bucket IP filtering**, an opt-in on the hardened profile
  (`hardened.restrict_platform_storage`, off by default), limited to the runner and API
  subnets and `hardened.storage_allowed_cidrs`. With it on, the deployer needs
  `roles/storage.admin` besides Owner, and the preflight refuses the plan otherwise. Left
  off, the hardened profile still has the egress proxy.
- **Secret Manager and Firestore** stay limited by IAM only: a documented gap of the GCP
  hardened profile, which only VPC Service Controls (an organization) closes.
- **Google APIs stay on the private path** on both profiles, so the minimal profile's
  exception (a copy to another project's bucket) holds on the hardened profile too.

## Idle cost

From the Cloud Billing Catalog prices above, for what stays up when nobody plans:

| Item | List price a month (730 h) | Inside the free tier |
|---|---|---|
| e2-micro proxy | 0.0083764 × 730 = 6.11 USD | 0 (one e2-micro a month per billing account) |
| Its external address | 0.005 × 730 = 3.65 USD | 0.005 × (730 − 720) = 0.05 USD |
| 10 GB standard boot disk | 0.04 × 10 = 0.40 USD | 0 (30 free GiB-months) |
| Routes, firewall rules, subnets | 0 | 0 |
| The minimal profile's fixed charges (DNS zone, scheduler job) | 0.20 to 0.30 USD | 0.20 USD |
| **Total** | **about 10.4 to 10.5 USD** | **about 0.25 USD** |

Per GiB through the proxy: Compute Engine internet egress at the standard rates (the proxy's
own traffic to the destination); no NAT, NGFW, or proxy processing charge.

## Live run on the platform

`deploy/gcp` with `profile = "hardened"`, the sample estate, images built from the branch
and pushed by digest to an Artifact Registry repository in the project,
`catalog.egress_destinations = ["login.microsoftonline.com", "management.azure.com"]`, and
`hardened.restrict_platform_storage = false` (the deployer lacks the role the bucket's IP
filter needs). Full record: [validation-gcp.md](../validation-gcp.md#hardened-profile-2026-11-21).

| Step | Result |
|---|---|
| Plan with `restrict_platform_storage = true` | **Refused by the preflight**, naming `roles/storage.admin`; nothing created |
| Apply, OpenTofu | 97 resources in 7 min 11 s, first attempt; the proxy finished its boot configuration about 70 s after it was created |
| A plan after it | only the sweep scheduler job's retry settings, a difference the minimal profile shows too |
| The Plan API through the network | whoami as a test caller: HTTP 200 in 0.20 s on a new instance, so OpenID discovery at `accounts.google.com` went through the proxy; instances started in 2.3 to 2.5 s |
| Conformance suite, first run | 285 attempts: 280 held, 4 documented exceptions, **1 violated**: a test defect (the new test wrote a canary object into platform storage, which the secrets test rightly flagged as an unexpected key); fixed by reading an existing run input instead |
| Conformance suite, second run (after the allowlist change below) | **285 attempts: 281 held, 0 violated, 0 inconclusive, 4 documented exceptions** (HMAC requests and token issuance as on minimal; platform storage from outside the network, because the filter was off; Secret Manager from outside the network), in 35 min 6 s; the hardened attempts all held: the allowlisted name reached, and `example.com`, `1.1.1.1`, the allowlisted address under another name and under none, and port 80 not reached |
| A third name added (`<a public storage account>.blob.core.windows.net`) | Apply 103 s, the proxy replaced. **Defect found**: nginx refused the new configuration (`could not build map_hash, you should increase map_hash_bucket_size: 64`) because of the longer key. The proxy stayed **closed**: a probe from the runner network reached `storage.googleapis.com` and nothing else, not even the listed names. Fixed (`map_hash_bucket_size 512`, a test with a 253-character name, and the boot script stops nginx when its configuration is refused); the next apply replaced the VM again and it was serving 3 min 15 s after the apply started |

The minimal profile's plan does not change. With the same variables, `tofu plan` and
`terraform plan` of `deploy/gcp` at the branch's base commit and at this branch against the
real project give the same 88 resource changes, planned values, and outputs (compared as
`show -json`, sorted).

What the hardened deployment had running at idle, listed after the runs: one e2-micro
instance with a one-to-one NAT (ephemeral external) address, its 10 GB `pd-standard` disk,
the private DNS zone, and the sweep's scheduler job. No router, Cloud NAT, forwarding rule,
or reserved external address. So the idle cost is the table above: about 10.4 USD a month at
list price, about 0.25 USD inside the free tier. It was not read from a bill. A second
hardened deployment on 2026-11-22, with `azure_state` and a third workspace, listed exactly
the same idle inventory.

Everything was destroyed afterwards. As on the minimal profile, Cloud Run held the runner
subnet after its jobs ran, and on this profile also the API's subnet; the spike's network
was released 1 h 25 min after its last job and destroyed by a retrying loop, which also
retries the deployment's network ([validation-gcp.md](../validation-gcp.md#teardown)).

## The cross-cloud egress question

The question: a GCP host planning Azure state needs runners to reach
`login.microsoftonline.com` and the adopter's `<account>.blob.core.windows.net` (and, to
refresh Azure resources, `management.azure.com`), but minimal-profile runners reach Google
APIs only.

**Measured on the hardened deployment** (a runner job on the runner network, after the
allowlist above plus a public storage account's blob name):

| Probe | Result |
|---|---|
| `login.microsoftonline.com`, `management.azure.com`, the listed account's blob endpoint | reached (HTTP answers from Entra, Resource Manager, and Azure Storage) |
| Another public storage account's blob endpoint, not listed | not reached |
| That other account's name sent to the listed account's address | not reached |
| The listed account's name (TLS server name) with `Host: <the other account>` | **reached**: Azure Storage answered `AccountNotFound` for the other account, so its front end routes by the HTTP `Host` header, not the TLS name. The other account was on another front end (it resolved to a different address); one on the same front end was not available to test, and would presumably be served. |
| `example.com` | not reached |
| All of the above while the proxy's configuration was refused | only `storage.googleapis.com` reached |

**Answers.**

1. **Can the hardened profile carry the names?** Yes. With `azure_state` and `azurerm`
   locations, `deploy/gcp` adds `login.microsoftonline.com`, `management.azure.com`, and each
   state account's `<account>.blob.core.windows.net` to the runners' list on the hardened
   profile (offline test `azure_state_adds_its_names_for_runners`), and the proxy carried
   those names live. On 2026-11-22 a hardened deployment with `azure_state` and a real Azure
   subscription planned the mixed estate end to end through those names, Entra token exchange
   included, passed `TestCrossCloudLive`, and refused an unregistered storage account's name
   at the proxy ([gcp-to-azure.md](gcp-to-azure.md#through-the-hardened-profile-with-no-test-only-path),
   [validation-gcp.md](../validation-gcp.md#azure-state-through-the-hardened-profile-2026-11-22)).
2. **At what idle cost?** Nothing beyond the hardened profile itself: names cost nothing on
   the proxy. The hardened profile is about 10.4 USD a month at list price, about 0.25 USD
   within Compute Engine's free tier. Per GiB, Compute Engine internet egress for what the
   proxy carries.
3. **What would an opt-in on the minimal profile cost and expose?** Two ways:
   - **Cloud NAT plus firewall rules for Azure's published ranges** (what the earlier live
     run used as a test-only path): about 3.65 USD a month for one NAT address (0.005 USD an
     hour), plus 0.0014 USD per instance-hour while jobs run and 0.045 USD per GiB. It
     exposes TCP 443 to every address in the `AzureActiveDirectory`, `AzureResourceManager`,
     and `Storage.<region>` service tags (672 IPv4 ranges for East US on 2026-11-21): every
     tenant's Entra, every subscription, every storage account in the region, with no name
     check at all, and the ranges change weekly. The firewall can't tell an allowlisted
     address under another name either (the FQDN-rule results above).
   - **The same proxy, limited to the Azure names**: the hardened profile's cost (about
     10.4 USD at list price, about 0.25 USD in the free tier), and it exposes exactly those
     names. Their front ends still serve other tenants (the `Host` result above).

   Either way the minimal profile would no longer be "Google APIs and no other host", which
   the constitution states as its exception; changing that would amend the constitution.

**Recommendation.** Keep the minimal profile Google-only and document that a GCP host with
Azure state uses `profile = "hardened"`, which now carries the names automatically. If an
opt-in on minimal is wanted, make it the proxy limited to the Azure names, not Cloud NAT
with service-tag ranges: it costs a few dollars more at list price (nothing extra within the
free tier) and exposes three names instead of every Azure endpoint in a region.
