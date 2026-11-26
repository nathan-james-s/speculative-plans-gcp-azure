# Cost

What a deployment costs when nobody is planning (idle), and what one plan adds. **No figure
on this page was read from a bill.** Every cost is computed from list prices (the date each
was read is in [Prices used](#prices-used)), applied to what real deployments held and did:
the resources a deployment kept at idle, the calls it made, and how long its runs took, which
were measured (the spike and validation records in [spikes/](spikes/)). Per-plan figures are
**estimates** on top of that, with a low and a high case where the billed time is not
known.

This page is for whoever pays for or sizes a deployment. It uses terms from the
[README](../README.md) and the deploy guides: a **workspace** has one **runner job** (the
container job that runs its plans); the **profile** is `minimal` (the default) or `hardened`
(adds a network with an egress proxy); the **sweep trigger** is the scheduled call that
finishes runs nobody read ([operations.md](operations.md#sweeps)). The defaults that trade
security for cost are explained in [decisions.md](decisions.md).

The goal (success criterion SC-008 of the
[specification](../specs/001-speculative-plan-platform/spec.md)) is an idle cost under
50 USD a month on every host and profile, ideally zero.

## Summary

| Host and profile | Idle, computed from list prices | Per single-unit plan, estimated |
|---|---|---|
| Azure, minimal | about 0.07 USD a month per workspace, plus about 0.05 USD a month for the sweep trigger and log ingestion beyond the free 5 GB | about 0.001 to 0.003 USD, and 0 inside the monthly free grant |
| GCP, minimal | about 0.20 USD a month per deployment, plus 0.10 USD a month for the sweep trigger once the billing account's 3 free Cloud Scheduler jobs are used | about 0.002 to 0.006 USD, and 0 inside the monthly free tier |
| Azure, `hardened` | about 29.80 USD a month with the default proxy VM (`Standard_B2pts_v2`), computed from list prices on 2026-11-21 for the resources a real deployment held; about 55 USD, above the 50 USD target, when the subscription has no quota for a burstable size (as the test subscription had none) | as Azure minimal |
| GCP, `hardened` | about 10.4 USD a month at list price (the minimal profile plus an e2-micro egress proxy, its external address, and its disk); about 0.25 USD while the proxy fits Compute Engine's free tier | the minimal profile's, plus internet egress for bytes the proxy carries |
| Azure, optional warm runner (either profile) | **about 23.65 USD a month per workspace** with `warm_runner` on, at Container Apps' idle rate, and up to 78.84 USD at the active rate, on top of the profile's idle cost; see [Optional: a warm runner](#optional-a-warm-runner) | the profile's |
| GCP, optional warm runner (either profile) | **about 33 USD a month per workspace** with `warm_runner` on at its default size (us-central1 and other Tier 1 regions; about 39 USD in Tier 2), on top of the profile's idle cost; see [GCP warm runner](#gcp-warm-runner) | the profile's, plus a few seconds of the job, which still starts for each run |

Both minimal profiles scale every compute piece to zero. What remains at idle:

- **GCP**: one fixed charge, the private Cloud DNS zone for Google APIs, about 0.20 USD a month
  per deployment, and the sweep trigger's Cloud Scheduler job (free for the first 3 jobs per
  billing account, then 0.10 USD a job a month). The root's `estimated_idle_cost` output says
  0.20 to 1 USD, allowing for storage and logs at low volume, and names the Scheduler job and
  the audit log bucket.
- **Azure**: no resource billed by the hour, but each workspace's queue scaler polls all the
  time, about 0.07 USD a month per workspace, plus its access logs; the sweep trigger's Logic
  App runs every 15 minutes, about 0.05 USD a month; and keeping a year of audit lines costs
  cents a month. The root's `estimated_idle_cost` output lists the same items.
- **Optional, Azure**: `image_mirror` (or a registry you run yourself for `image_registry`) is
  a fixed charge of about 5.07 USD a month; see [Image mirror](#image-mirror). On GCP the
  mirror has no fixed charge.
- **Optional, Azure**: a warm runner (`workspaces.<name>.warm_runner`) is one replica running
  all month, about 23.65 USD a month per warm workspace at Container Apps' idle rate and up
  to 78.84 USD at the active rate; see [Optional: a warm runner](#optional-a-warm-runner).

## Prices used

| Item | Price | Source, read 2026-11-19 |
|---|---|---|
| Azure Container Apps, Consumption, active vCPU | 0.000024 USD per vCPU-second | Azure retail prices API, East US |
| Azure Container Apps, Consumption, active memory | 0.000003 USD per GiB-second | same |
| Azure Container Apps, requests | 0.40 USD per million; jobs pay no request charge | same, and the Container Apps pricing page |
| Azure Container Apps free grant | 180,000 vCPU-seconds, 360,000 GiB-seconds, 2 million requests per subscription per month | Container Apps pricing page |
| Azure Storage Queue operations (LRS) | 0.004 USD per 10,000 | Azure retail prices API, East US |
| Azure Blob write operations (Hot LRS) | 0.05 USD per 10,000 | same |
| Azure Log Analytics ingestion | first 5 GB free, then 2.30 USD per GB | same |
| Azure Log Analytics retention past 31 days | 0.10 USD per GB a month | same, as stated in `modules/azure-platform/monitoring.tf` (November 2026) |
| Azure Log Analytics "Logs Processed" (data a transformation filters out beyond 50 %) | 0.10 USD per GB | same; see the note under Azure idle |
| Azure Logic Apps, Consumption, built-in actions | first 4,000 a month free, then 0.000025 USD each | as stated in `modules/azure-platform/sweep.tf` (Azure retail prices, East US, November 2026) |
| Azure Container Registry, Basic | 0.1666 USD a day (about 5.07 USD a month) | same |
| Cloud Run jobs, us-central1 | 0.000018 USD per vCPU-second, 0.000002 USD per GiB-second | Cloud Run pricing page |
| Cloud Run jobs free tier | 240,000 vCPU-seconds, 450,000 GiB-seconds a month, per billing account | same |
| Cloud Run services, request-based billing, us-central1 | 0.000024 USD per vCPU-second and 0.0000025 USD per GiB-second while a request is in flight; 0.40 USD per million requests | same |
| Cloud Run services free tier | 180,000 vCPU-seconds, 360,000 GiB-seconds, 2 million requests a month, per billing account | same |
| Cloud DNS managed zone | 0.000273973 USD an hour, about 0.20 USD a month | Cloud DNS pricing page |
| Secret Manager active secret version | first 6 free per billing account, then 0.000082192 USD an hour, about 0.06 USD a month | Secret Manager pricing page |
| Artifact Registry storage | first 0.5 GiB free per billing account, then about 0.10 USD per GiB a month | Artifact Registry pricing page |
| Firestore | free quota for one database per project (1 GiB stored, 50,000 reads and 20,000 writes a day) | Firestore pricing page |
| Cloud Logging | first 50 GiB per project a month free; retention past 30 days about 0.01 USD per GiB a month | Cloud Logging pricing page; retention as stated in `modules/gcp-platform/logging.tf` (November 2026) |
| Cloud Scheduler | 3 jobs a month free per billing account, then 0.10 USD a job a month | as stated in `modules/gcp-platform/sweep.tf` (November 2026) |
| Cloud Run worker pools, us-central1 (Tier 1) | 0.000011244 USD per vCPU-second, 0.000001235 USD per GiB-second, billed while an instance exists; no free tier (the SKUs are priced from the first second) | Cloud Billing Catalog API, Cloud Run SKUs "Worker Pools CPU/Memory in us-central1", read 2026-11-22 |
| Cloud Run worker pools, Tier 2 regions (for example europe-west2) | 0.000013492 USD per vCPU-second, 0.000001482 USD per GiB-second | same |
| Pub/Sub message delivery (basic) | first 10 GiB a month free, then 40 USD per TiB | Cloud Billing Catalog API, Pub/Sub SKU "Message Delivery Basic", read 2026-11-22 |
| Azure Standard load balancer | 0.025 USD an hour for the first 5 rules | Azure retail prices API, read 2026-11-21 |
| Azure Standard static public IPv4 | 0.005 USD an hour | same, East US |
| Azure VM `Standard_B2pts_v2`, Linux | 0.0084 USD an hour | same, East US |
| Azure VM `Standard_D1pls_v7`, Linux | 0.0433 USD an hour | same, East US |
| Azure VMs `Standard_B2ats_v2`, `Standard_B1s`, `Standard_B2ts_v2`, `Standard_A1_v2`, `Standard_D2pls_v6`, `Standard_D2pls_v5`, Linux | 0.0094, 0.0104, 0.0104, 0.043, 0.062, and 0.068 USD an hour | Azure retail prices API, East US, read 2026-11-22 (the preflight's fallback sizes for the hardened proxy) |
| Azure Standard HDD managed disk S4 | 1.536 USD a month | same, East US |
| Azure virtual network, subnets, route table, network security groups, classic service endpoints, default outbound access | no charge | Azure virtual network pricing page and service endpoints documentation, read 2026-11-21 |

## Azure, minimal profile

### Idle, computed from list prices

Computed from list prices read on 2026-11-19, for the usage measured on a two-workspace
deployment on 2026-11-18 ([spikes/azure-deploy-check.md](spikes/azure-deploy-check.md)):

- Each workspace's runner job has a queue scaler that reads its queue every 15 seconds:
  84 calls in 10 minutes for two queues, about 172,800 calls a month per workspace.
  172,800 × 0.004 / 10,000 = **0.069 USD a month per workspace**.
- Those reads are access-logged to Log Analytics: about 1.3 KB per row, about **0.25 GB a
  month per workspace**. The first 5 GB a month are free per billing account, then 2.30 USD
  per GB.
- Container Apps on the Consumption profile with no dedicated profile, private endpoint, or
  planned maintenance has no idle charge ([spikes/azure-identity-ingress.md](spikes/azure-identity-ingress.md)).
  Each of those three would add an environment meter of 0.10 USD an hour (about 73 USD a
  month), which is why the platform module uses none of them.
- Key Vault, the Entra applications, managed identities, and the budget have no fixed
  charge. Storage capacity is a few cents.
- **Sweep trigger** (computed from list prices read 2026-11-19; the usage is estimated): the Logic App runs two built-in actions
  every 15 minutes, 5,760 a month; past the 4,000 free, (5,760 − 4,000) × 0.000025 =
  **about 0.05 USD a month**.
- **Audit log copy** (computed from list prices read 2026-11-19; the usage is estimated): the audit workspace keeps only the
  API's audit lines, a few hundred bytes per request, for `retention.audit_days`. A year of
  them at a few MB a day is **cents a month** of retention. The environment's console logs are
  sent to that workspace and filtered by its transformation; Azure bills "Logs Processed" at
  0.10 USD per GB for data filtered out beyond 50 %. That is near zero idle and **about
  0.10 USD per GB of console output** under load. This last figure is an estimate inferred
  from the price list; it has not been read from a bill.

| Workspaces | Queue polling | Logs beyond 5 GB free | Idle total a month |
|---|---|---|---|
| 1 | 1 × 0.069 = 0.07 | 0 | about 0.07 USD |
| 10 | 10 × 0.069 = 0.69 | 0 (2.5 GB) | about 0.69 USD |
| 20 | 20 × 0.069 = 1.38 | 0 (5 GB) | about 1.38 USD |
| 50 | 50 × 0.069 = 3.45 | (12.5 − 5) × 2.30 = 17.25 | about 20.70 USD |

The 5 GB log allowance is shared with everything else in the billing account, so treat the
"logs" column as the worst case if other workloads already use it. `log_daily_cap_gb`
(default 1) caps the platform workspace's ingestion per day, and `audit_log_daily_cap_gb`
(default 1) the audit workspace's. The table leaves out the sweep trigger (about 0.05 USD a
month) and audit retention (cents).

The scaler's polling interval is a module variable (`polling_interval_seconds` in
`modules/azure-workspace`, default 15). A longer interval lowers this cost and makes runs
start later; the root does not expose it.

### Per plan, estimated

What one single-unit plan uses:

- **Runner**: 1 vCPU and 2 GiB (`modules/azure-workspace/job.tf`). Cost per second:
  1 × 0.000024 + 2 × 0.000003 = 0.000030 USD. The measured plan took 6.1 s from the runner
  starting work to its status chunk, and the container started about 30 s after submit
  ([spikes/azure-e2e-plan.md](spikes/azure-e2e-plan.md)). It is not known from a bill which
  part of the start-up is billed, so this uses 10 s as a low case and 60 s as a high case:
  0.0003 to 0.0018 USD.
- **API**: 0.5 vCPU and 1 GiB while a replica is active (`modules/azure-platform/api.tf`):
  0.5 × 0.000024 + 1 × 0.000003 = 0.000015 USD a second. For a stream of about 45 s
  (measured: 42.3 s from `run … started` to the CLI exiting): 0.0007 USD. A replica that
  stays up after the last request is billed at the lower idle rate until it scales to zero;
  that is not included.
- **Storage**: about 30 blob writes (uploaded files, the run's request and bundle copy, about
  ten output chunks): 30 × 0.05 / 10,000 = 0.00015 USD. Reads, queue messages, and table
  transactions add less than that.

Total: **about 0.0011 to 0.0026 USD per single-unit plan**, before the free grant.

The free grant covers the first 180,000 vCPU-seconds and 360,000 GiB-seconds per
subscription per month. At the high case one plan uses 60 + 0.5 × 45 = 82.5 vCPU-seconds
and 120 + 45 = 165 GiB-seconds, so roughly **2,000 single-unit plans a month** cost nothing
for compute. A multi-unit plan runs its units one after another in one execution, so its
runner time grows with the number of units.

### Optional: a warm runner

`workspaces.<name>.warm_runner = true` ([deploy-azure.md](deploy-azure.md#the-warm-runner))
keeps one replica of the workspace's runner running all month: a fixed charge, unlike
everything else on the minimal profile. From the Azure retail prices API for East US (read
2026-11-22), for one replica of 1 vCPU and 2 GiB over 730 hours (2,628,000 seconds):

| Billed as | Price per second | A month |
|---|---|---|
| Idle (the rate Container Apps uses for a replica that is running but under its activity threshold) | 1 × 0.000003 (vCPU idle) + 2 × 0.000003 (memory) = 0.000009 USD | **23.65 USD** |
| Active, all month (the worst case) | 1 × 0.000024 + 2 × 0.000003 = 0.000030 USD | **78.84 USD** |

Which rate Azure applies to a waiting warm runner was not read from a bill: the replicas
used to measure it ran for under an hour, and Cost Management had not shown them when the
deployment was removed; a real warm runner deployed on 2026-11-23 had shown no rows either
three hours later (that deployment was left running, so a later bill can settle it). The instance polls its queue every 3 seconds and is otherwise idle,
which is what the idle rate is for; budget for the active rate until a bill shows otherwise.
The free grant (180,000 vCPU-seconds a month) is shared with every other Container Apps
resource in the subscription and is left out.

The polling adds to that: 876,000 queue reads a month at 3 s, 876,000 × 0.004 / 10,000 =
**0.35 USD a month**, and each read is access-logged like the scaler's (1.03 KB a row,
measured), about **0.9 GB a month** of Log Analytics ingestion (free within the billing
account's 5 GB, then 2.30 USD per GB, so up to about 2.10 USD a month). `warm_poll_interval_seconds` in `modules/azure-workspace`
(1 to 10, default 3) trades these against how soon a run starts. A run the warm runner
serves costs what a job execution's run costs, without the container start.

The `warm_runners` output gives each warm runner's fixed cost, and `estimated_idle_cost`
counts it. One warm workspace at the idle rate puts a minimal deployment at about 24 to 27 USD
a month, within the 50 USD goal; at the active rate, one warm workspace alone is above it.

### Optional: a private registry

Running images you built needs a registry. The tested setup used Azure Container Registry
Basic in the same subscription (`image_registry`): 0.1666 USD a day, about 5.07 USD a month,
which is the largest fixed cost of that setup. See [deploy-azure.md](deploy-azure.md#images).
The image mirror below costs the same.

## GCP, minimal profile

### Idle, computed from list prices

Computed from list prices read on 2026-11-19, for what the deployment of the end-to-end check
on 2026-11-19 kept at idle ([spikes/gcp-e2e-plan.md](spikes/gcp-e2e-plan.md),
[deploy/gcp/README.md](../deploy/gcp/README.md)):

| Item | Idle a month |
|---|---|
| Cloud Run service and jobs | 0, scale to zero |
| Firestore | 0 within the free quota (one free database per project) |
| Cloud Storage | cents at most |
| Private Cloud DNS zone for Google APIs | 0.000273973 × 730 hours = **0.20 USD** |
| Secret Manager | 0 for the first 6 active secret versions, then about 0.06 USD per version |
| VPC, subnet, firewall rules | 0 |
| VPC Flow Logs | 0 at idle; a few KB per run |
| Cloud Logging | within the 50 GiB free allotment at expected volume; the API's own request logs are excluded by default (`exclude_api_request_logs`) |
| Audit log bucket | a year of audit lines at a few MB a day: well under a cent a month (computed from list prices read 2026-11-19; the usage is estimated) |
| Cloud Scheduler job (sweep trigger) | 0 within the 3 free jobs per billing account, then **0.10 USD** (list price) |

So a GCP deployment costs **about 0.20 USD a month idle** however many workspaces it has
(0.30 USD once the billing account's free Scheduler jobs are used), plus 0.06 USD a month for
each third-party credential version beyond six. Cloud Logging has no ingestion cap a project
can set; the request-log exclusion and the separate audit bucket are what the root does
instead, and a budget is an adopter step in Cloud Billing. There is no
Serverless VPC Access connector, Cloud NAT, load balancer, or Secure Web Proxy.

### Per plan, estimated

- **Runner**: 2 vCPU and 4 GiB (`modules/gcp-workspace/main.tf`). Cost per second:
  2 × 0.000018 + 4 × 0.000002 = 0.000044 USD. Measured runner time, from the container
  starting to the task completing, was 12.3 to 26.2 s for plans and 4.7 to 7.1 s for
  denied runs. Using 12 s as a low case and 60 s as a high case: 0.0005 to 0.0026 USD.
- **API**: 1 vCPU and 512 MiB, billed while a request is in flight
  (`modules/gcp-platform/main.tf`): 1 × 0.000024 + 0.5 × 0.0000025 = 0.00002525 USD a second.
  The CLI keeps an event stream open until the result arrives: measured 46.9 to 132.4 s.
  That is 0.0012 to 0.0033 USD if the stream is the only request on its instance. Concurrent
  requests share an instance, so this is an upper bound.
- Requests (0.40 USD per million), storage operations, and flow logs add well under
  0.0001 USD.
- Firestore's Data Access logs: measured at about 0.4 MB per run (about 1,960 entries of
  about 2.9 KB in 27 minutes of active use, about 13 runs), so the free 50 GiB a month of
  Cloud Logging ingestion covers on the order of 100,000 runs
  ([validation-gcp.md](validation-gcp.md#firestore-data-access-logs)).

Total: **about 0.002 to 0.006 USD per single-unit plan**, before the free tiers.

The jobs free tier (240,000 vCPU-seconds and 450,000 GiB-seconds a month) covers about
450,000 / (4 × 60) = 1,875 plans at the high case and far more at the low case. The service
free tier (180,000 vCPU-seconds) covers about 180,000 / 132 = 1,360 plans at the longest
measured stream. Both are per billing account.

### Optional: a registry in the project

The tested setup pushed both images (about 0.36 GB) to an Artifact Registry repository in the
project, inside the 0.5 GiB free storage. See [deploy-gcp.md](deploy-gcp.md#images).

## Azure, hardened profile

### Idle, computed from list prices for a real deployment's resources

Deployed on 2026-11-21 with the sample estate's two workspaces
([spikes/azure-hardened.md](spikes/azure-hardened.md),
[validation-azure.md](validation-azure.md#run-of-2026-11-21-hardened-profile)). Besides
everything the minimal profile has, the deployment held exactly these billable resources, read
from Azure after the apply, and priced from the list prices read on 2026-11-21:

| Item | What it is | A month |
|---|---|---|
| Standard load balancer, 2 rules | In the environment's managed resource group: Azure adds it to any environment on a custom network, for the API's public ingress | 0.025 × 730 = **18.25 USD** |
| Standard static public IP | Same group, the ingress address | 0.005 × 730 = **3.65 USD** |
| Proxy VM, `Standard_B2pts_v2` (the default) | The egress proxy | 0.0084 × 730 = **6.13 USD** |
| Its 30 GiB Standard HDD disk (billed as S4) | | **1.54 USD** |
| Virtual network, two subnets, route table, two network security groups, service endpoints | | 0 |

So the hardened profile's fixed charge is **about 29.57 USD a month**, and **about 29.80 USD a
month** with two workspaces' queue polling and the sweep trigger (as on minimal). The
Container Apps documentation says a custom-network environment gets a second public IP for
egress; the deployed environment, whose egress goes through the proxy, had one.

**The test subscription could not use the default size.** Burstable VM families had a quota
of 0 vCPUs in every region checked, and `Standard_B1ls` was not offered, so the deployment ran
the proxy on `Standard_D1pls_v7` (0.0433 USD an hour, 31.61 USD a month): about **55 USD a
month** idle, above the 50 USD goal. Checked again on 2026-11-22 in `eastus`: the `Bpsv2`,
`Bsv2`, and `Basv2` families still had 0 vCPUs; the older `BS` family had 10, but the region
offers no size of it. Self-service requests for 2 vCPUs of each of the three burstable v2
families in East US were refused on the test subscription the same day. **A new subscription
may have no quota for any burstable family.** The plan checks it: on the hardened profile the
preflight refuses a proxy size without free quota, before anything is created, and names the
family, how to ask for quota, and the cheapest size that has quota
([deploy-azure.md](deploy-azure.md#the-hardened-profile)). 2 vCPUs are enough.

The sizes the preflight suggests, cheapest first, with the hardened profile's idle cost on
each (about 23.67 USD a month without the VM: the load balancer, the public IP, the disk, and
what minimal has). East US Linux list prices from the Azure retail prices API, read
2026-11-21 and 2026-11-22, 730 hours a month; other regions differ.

| Size | Kind | VM a month | Hardened idle a month |
|---|---|---|---|
| `Standard_B2pts_v2` (the default) | burstable, Arm64 | 6.13 USD | about 29.80 USD |
| `Standard_B2ats_v2` | burstable | 6.86 USD | about 30.53 USD |
| `Standard_B1s` | burstable | 7.59 USD | about 31.26 USD |
| `Standard_B2ts_v2` | burstable | 7.59 USD | about 31.26 USD |
| `Standard_A1_v2` | general purpose | 31.39 USD | about 55.06 USD |
| `Standard_D1pls_v7` (ran on 2026-11-21) | general purpose, Arm64 | 31.61 USD | about 55.28 USD |
| `Standard_D2pls_v6` | general purpose, Arm64 | 45.26 USD | about 68.93 USD |
| `Standard_D2pls_v5` | general purpose, Arm64 | 49.64 USD | about 73.31 USD |

**Without quota for a burstable family, the hardened profile is above the 50 USD a month
idle target**: the cheapest fallback costs about 55 USD a month.

Not included: data processed by the load balancer (0.005 USD per GB, the API's ingress) and
outbound data from the proxy VM; both are per GB and near zero at idle.

### Per plan, estimated

As on the minimal profile: the runner and the API are the same. The proxy adds no
per-request charge. A plan's provider traffic passes through the proxy VM, which is billed by
the hour whether it is busy or not.

## GCP, hardened profile

Prices from the Cloud Billing Catalog API (Compute Engine SKUs, `us-central1`, effective
2026-11-21) and the vendor pricing pages read the same day
([spikes/gcp-hardened.md](spikes/gcp-hardened.md)). What runs at idle was checked on a real
deployment; the charges are list prices, not read from a bill.

| Item | List price a month (730 h) | Within the free tier |
|---|---|---|
| The minimal profile (above) | about 0.20 to 0.30 USD | about 0.20 USD |
| Egress proxy, e2-micro (0.25 vCPU × 0.02181159 + 1 GiB × 0.00292353 = 0.0083764 USD an hour) | 6.11 USD | 0: one e2-micro a month per billing account in `us-west1`, `us-central1`, or `us-east1` |
| Its external IPv4 address (0.005 USD an hour after 720 free hours a month) | 3.65 USD if the free hours are used elsewhere | 0.05 USD |
| Its 10 GB standard boot disk (0.04 USD per GiB-month after 30 free) | 0.40 USD | 0 |
| Routes, firewall rules, the API's subnet, bucket IP filtering | 0 | 0 |
| **Total** | **about 10.4 USD** | **about 0.25 USD** |

The free tier is per billing account, so it applies only if nothing else in the account
uses it. Moving the proxy (`hardened.proxy_zone`) to a region outside the free tier, or a
larger `hardened.proxy_machine_type`, raises the VM line.

Per plan: nothing fixed. Bytes the proxy carries to a destination outside Google are billed
as Compute Engine internet egress; Google APIs stay on the private path, as on the minimal
profile. On the hardened profile the API runs with Direct VPC egress, which Google documents
can delay an instance's first connections by up to a minute after it starts; see
[validation-gcp.md](validation-gcp.md#hardened-profile-2026-11-21) for what was measured.

Rejected because of their fixed cost (list prices, 2026-11-21): Secure Web Proxy, 1.25 USD
an hour (about 912.50 USD a month); Cloud NGFW Enterprise, 1.75 USD an hour per firewall
endpoint (about 1,277.50 USD a month), which also does not inspect Direct VPC egress. Cloud
NGFW Standard FQDN rules have no fixed charge (0.0193 USD per GiB) but allow addresses, not
names, and need Cloud NAT (0.005 USD an hour per NAT address, about 3.65 USD a month, plus
0.045 USD per GiB).

## GCP warm runner

`workspaces.<name>.warm_runner = true` keeps one runner of that workspace waiting in a
Cloud Run worker pool ([deploy-gcp.md](deploy-gcp.md#the-warm-runner)). The instance exists,
and is billed, all the time, whether or not anyone plans. Its size is `workspaces.<name>.warm_runner_size`, by default 1 vCPU and 1 GiB, and worker
pools have no free tier:

| Item | A month (730 hours, 2,628,000 s) |
|---|---|
| CPU: 1 × 2,628,000 × 0.000011244 | 29.55 USD |
| Memory: 1 × 2,628,000 × 0.000001235 | 3.25 USD |
| **Worker pool at the default size, us-central1 (Tier 1)** | **32.79 USD** |
| The same in Tier 2 (2,628,000 × 0.000013492 + 2,628,000 × 0.000001482) | 39.35 USD |
| At the job's size, 2 vCPU and 4 GiB (`warm_runner_size = { cpu = "2", memory = "4Gi" }`) | 72.08 USD in Tier 1, 86.49 USD in Tier 2 |
| Pub/Sub: one offer per run, about 70 bytes | 0: even counted as 1 KB published and 1 KB delivered, 10,000 runs a month is about 20 MB, inside the free 10 GiB |
| The job, still started for every run: it starts, finds the run claimed, and exits | a few seconds per run at the job prices above, inside the jobs free tier at normal volume |

Each warm workspace therefore adds **about 33 USD a month** in us-central1 to the profile's
idle cost at the default size; the warm runner is off by default and costs nothing until it
is turned on for a workspace. The default is the smallest size with room to spare for what
was measured: across the runner jobs and warm instances of every validation deployment
(Cloud Monitoring, 99th percentile per hour, all at 2 vCPU and 4 GiB), a plan of the sample
estate peaked at about 0.7 vCPU and 0.32 GiB. The job keeps 2 vCPU and 4 GiB, since it is
billed only while it runs. A plan that needs more memory than the warm instance has fails
there, so raise `warm_runner_size` for a workspace with large plans
([decisions.md](decisions.md#gcp-the-warm-runner-is-a-worker-pool-beside-the-job-not-instead-of-it)).
The default size ran on a real hardened deployment on 2026-11-26, with the warm runner's
conformance attacks; the earlier warm runs, and their timings, were at the job's size. The
`warm_runners` output and
`estimated_idle_cost` give the figure per deployment. These are list prices read from the
Cloud Billing Catalog API on 2026-11-22, not a bill; the validation deployment ran its warm
runner for about three hours ([validation-gcp.md](validation-gcp.md#the-warm-runner-2026-11-22)).

## Image mirror

`image_mirror = true` makes the root create a registry in your account that caches the two
public images ([Azure](deploy-azure.md#the-image-mirror), [GCP](deploy-gcp.md#the-image-mirror)).
It is off by default. It has been validated offline only, so these costs are from list
prices, not from a deployment.

| Host | What the root creates | Fixed cost | Usage cost |
|---|---|---|---|
| Azure | Azure Container Registry, Basic, with two cache rules | **0.1666 USD a day, about 5.07 USD a month** (0.1666 × 365 / 12), with 10 GB of storage included | None at this size: the two images are well under 10 GB |
| GCP | One Artifact Registry remote repository per upstream registry | None | Storage above the 0.5 GiB free per billing account at about 0.10 USD per GiB a month; the two images (about 0.36 GB) fit in the free tier, and cost about 0.04 USD a month once it is used up. Pulls by Cloud Run in the same region are not billed. |

Sources: the Azure daily price is the "Basic Registry Unit" meter in the Azure retail prices
API for East US (looked up 2026-11-19); the 10 GB of included storage is as stated in
[`deploy/azure/README.md`](../deploy/azure/README.md) (Azure retail prices, November 2026),
not checked again here. The GCP storage price and free tier are from the Artifact Registry
pricing page (looked up 2026-11-19); that same-region pulls by Cloud Run are not billed is as
stated in [`deploy/gcp/README.md`](../deploy/gcp/README.md). On Azure the mirror is a fixed charge
roughly 70 times a one-workspace deployment's idle cost (5.07 / 0.07). If the GCP
project has the Container Scanning API on, Artifact Analysis also bills for scanning each
new image; the platform does not turn it on.

## Time is the larger cost

On both hosts the wait for a plan is mostly the runner job starting, not the plan:

| Measured | Azure | GCP |
|---|---|---|
| From the command to the CLI's "run accepted" line | 0.7 to 1.1 s (2026-11-22, [validation.md](validation.md#azure-host)) | 1.7 to 4.8 s (2026-11-22, [validation.md](validation.md#gcp-host)); 2.1 to 4.0 s (2026-11-21) |
| From the command to the runner's own first line | 27 to 59 s in 10 of 12 plans (2026-11-22); 35.1 s, then 27 to 37 s, in earlier runs | 66 to 86 s (2026-11-22); 54.6 to 64.2 s (2026-11-21); 32.5 to 111.2 s in earlier runs |
| Runner's own work, single small unit | 6.1 s | 12.3 to 17.4 s |
| Platform apply | 5 min 4 s with placeholder images; 19 min 50 s in the end-to-end check, 16 min 35 s of it the Container Apps environment; 5 to 6 min in the later deploy tests; 7 min 41 s with the sample estate (83 resources) on 2026-11-22 | 6 min 46 s with the sample estate (88 resources) on 2026-11-22, most of it waiting for IAM grants to propagate; 5 min 50 s (75 resources) in an earlier run; 74 s before those waits were added |
| Container Apps environment create | 2 min 54 s to 17 min 31 s | not applicable |
| Destroy | 22 to 29 min, almost all the environment | one pass plus a second about two hours later (the runner subnet) |

On GCP the first two executions after a deploy started in about 22 s from scheduling and
later ones in 53 to 95 s; why is not known. Google documents start-up delays of a minute or
more as a known limitation of Direct VPC egress, which the minimal profile uses.

## Cross-cloud state

- **Azure host, state in GCS**: `deploy/crosscloud/azure-host-gcp-state` creates only objects
  with no charge (an Entra application, a workload identity pool and provider, a service
  account per workspace, IAM grants, managed folders); a plan adds a few
  Security Token Service and Cloud Storage requests and the egress of the state it reads. The
  `deploy/azure` side adds what any workspace adds. Not read from billing.
- **GCP host, state in Azure**: needs the hardened profile and adds
  no fixed cost to it: the Azure names ride the same proxy, and the Azure side (a managed
  identity, a federated credential, and role assignments per workspace) has no charge. Checked
  on a real hardened deployment with Azure state, whose idle inventory was the same as
  without it ([validation-gcp.md](validation-gcp.md#idle-cost)). Per plan: Compute Engine
  internet egress for the bytes the proxy carries to Azure.
