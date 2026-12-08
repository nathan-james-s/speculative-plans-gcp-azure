# Deploy on Azure

This page is for the person who deploys the platform into an Azure subscription. Read the
[README](../README.md) first: it says what the platform does and defines the terms used here
(unit, workspace, plan identity, host, caller).

The Azure host runs the Plan API as a Container App and each workspace's runner as an
event-driven Container Apps job, in one subscription. This page covers a first deployment
with the `minimal` profile, from an empty subscription to a first plan, and how to remove it
again. [The hardened profile](#the-hardened-profile) adds an egress allowlist for runners and
network-restricted storage and secrets.

What to read next: [operations.md](operations.md) for onboarding workspaces and callers and
for third-party credentials, [security-model.md](security-model.md) for what the platform
protects and what it does not, and, for a long-lived deployment,
[deploy-production.md](deploy-production.md).

The root is [`deploy/azure`](../deploy/azure). Its own README lists the limits found while
building it; this page repeats the ones you need.

## What you get

One resource group `rg-<name>` holding:

| Piece | What it is |
|---|---|
| Storage account | Account keys off, no public blobs, TLS 1.2. Container `platform` (uploaded content, run inputs, run output), table `records` (workspaces, assignments, runs, audit), one queue per workspace. Run output and uploads are deleted after `retention.output_days`. |
| Log Analytics workspace `log-<name>` | Every console and system log of the Container Apps environment (the API and the runner jobs), sent by diagnostic settings, plus access logs for the storage account (blobs, the `records` table, queues) and Key Vault. Daily cap `log_daily_cap_gb`, kept 30 days. |
| Log Analytics workspace `log-<name>-audit` | The audit log copy: the environment's console logs also go here, and a transformation (data collection rule `dcr-<name>-audit`) keeps only the Plan API's audit lines. Its own daily cap `audit_log_daily_cap_gb`, so a flood of other logs that reaches the first cap never stops audit logging; kept `retention.audit_days`. The API's identity has no role on it. |
| Sweep trigger | A Consumption Logic App `logic-<name>-sweep` that calls the API's `POST /internal/sweep` every 15 minutes with the user-assigned identity `id-<name>-sweep`, which holds only the API application's `caller` role and no Azure role. The sweep finishes runs nobody read and prunes old records while the API is scaled to zero. |
| Key Vault | Role-based access. One secret per third-party credential, created with the placeholder value `unset`. |
| Container Apps environment `cae-<name>` | Consumption profile only, no custom network, so no fixed charge. |
| Plan API `ca-<name>-api` | Scales from 0 to `api_max_instances`. Its identity can use the platform storage and send to the queues, and nothing else. |
| Per workspace | A user-assigned managed identity (the workspace's read-only plan identity), a queue `run-<workspace>`, and a runner job `job-<workspace>`. With `warm_runner` on, also a Container App `wr-<workspace>`; see [The warm runner](#the-warm-runner). |

In Entra ID (the directory), owned by the deployer:

- `<name>-api`: the API application. Single tenant, no secret or certificate, and
  **assignment required**: only principals given its `caller` role can get a token for the
  API. The root gives that role to every admin, developer, and service caller you list.
  Its access tokens carry the optional claims `idtyp`, `xms_act_fct`, and `xms_sub_fct`,
  which the API uses to tell an Entra agent identity's token from a developer's.
- `<name>-cli` and `<name>-agent`: two public clients, pre-authorized, with the redirect
  URIs `http://127.0.0.1` and `http://localhost` (the CLI uses `http://127.0.0.1:<port>`).
  The agent client exists so that a local AI agent's requests are recorded as
  `local_agent` rather than `developer`.

With `image_mirror`, the resource group also holds an Azure Container Registry; see
[Images](#images).

With `deploy_sample_estate = true` (off by default), two more resource groups, `rg-<name>-estate` and
`rg-<name>-estate-workload`, hold the sample estate, and the workspaces `payments-dev` and
`network-prod` are added; see [The sample estate](#the-sample-estate).

Every role a plan identity holds is in
[`modules/azure-workspace/main.tf`](../modules/azure-workspace/main.tf). See the module
READMEs ([azure-platform](../modules/azure-platform/README.md),
[azure-workspace](../modules/azure-workspace/README.md)) for the full list.

## Required rights

- **Owner on the subscription.** The root creates role assignments and custom roles at
  subscription scope or below, and nothing at management-group or tenant level.
- **The right to register applications** in the directory:
  - a service principal deployer needs the Microsoft Graph application permission
    `Application.ReadWrite.OwnedBy` (or `Application.ReadWrite.All`) with admin consent;
  - a user deployer needs app registration to be allowed in the tenant, or the Application
    Developer role.
- Only when a service caller is an Entra agent identity (`entra:agent:<client id>`): the
  root looks up its service principal, so a service principal deployer also needs
  `Application.Read.All`.
- Only with `image_mirror`: the rights to create a container registry and its cache rules,
  which Owner includes and the preflight then checks.
- Only with `enable_agent_id`: the Microsoft Graph Agent ID permissions listed in
  [The Agent ID switch](#the-agent-id-switch), which the preflight checks for a service
  principal deployer.

The root's preflight ([`deploy/azure/preflight/main.tf`](../deploy/azure/preflight/main.tf))
runs at plan time, before anything is created. It reads your effective permissions on the
subscription and fails with the list of missing actions: one for each kind of resource the
root and its modules create, down to the storage container, table, and queues and joining
the Container Apps environment (a repository test fails when a module adds a resource type
the list does not cover). It also checks the Graph permission of a service principal
deployer, warns a user deployer that it cannot check app registration, and warns when the
subscription already has a Container Apps environment. On the hardened profile
it also checks that the proxy VM's size is offered to the subscription in the region and has
free vCPU quota (see [The hardened profile](#the-hardened-profile)).

The plan also warns when a workspace maps a third-party credential to a `TF_VAR_` name: any
developer of that workspace can read such a value in plan output
([operations.md](operations.md#third-party-credentials)).

## Before you start

- **One Container Apps environment per subscription.** The subscriptions used to build the
  platform allowed one environment in total (`MaxNumberOfGlobalEnvironmentsInSubExceeded` on
  a second). The platform needs exactly one. If your subscription already has one, ask for a
  quota increase or use another subscription.
- **State storage accounts must exist when you plan.** Every storage account named in a
  workspace's `state_locations` must exist in the deployment's subscription when you plan,
  because the root looks it up to grant read access; an account it can't find there fails the
  plan. For an account in another subscription of the same tenant, add
  `subscription_id = "<state subscription id>"` to the location: the root then looks nothing
  up and grants nothing for it, and that subscription's owner grants the read access by
  applying [deploy/crosssub/azure-state](../deploy/crosssub/azure-state/README.md) with this
  root's `workspace_identities` and `crosssub_inputs` outputs. That path is tested offline
  only. See [deploy-production.md](deploy-production.md#state-in-other-subscriptions-or-projects).
- **Images.** The default images are public placeholders that prove the infrastructure
  deploys but do not run plans; the `images_are_placeholders` output says `true` while they
  are in use. Set `images` to the digests of a release ([releases.md](releases.md)), or
  build the images and push them to a registry (next section).
- **Shared state containers.** Several workspaces may share one container under different
  prefixes. A prefix is empty (the whole container) or ends in `/`, for `azurerm` and `gcs`
  locations alike; anything else is refused at plan time, because a prefix like `team` would
  also cover `team-b/`.
- **Tools.** Terraform 1.13 or later, or OpenTofu 1.13 or later
  ([why](decisions.md#one-terraform-and-opentofu-floor)); Go 1.27 to build the `iac` CLI;
  Docker to build images; the Azure CLI (`az`). The sample estate's steps also use `git`,
  `jq`, `openssl`, and Terragrunt (the version in `versions.env`).
- **Time.** Measured applies took 5 min 4 s (placeholder images) and 19 min 50 s (real
  images, with 16 min 35 s of it the Container Apps environment). Creating the environment
  has taken from 2 min 54 s to 17 min 31 s.

## Images

The release workflow (`.github/workflows/release.yml`) builds, scans, attests, and signs
both images on a version tag; [releases.md](releases.md) says how to use and verify release
images on Azure (Container Apps can pull them from `ghcr.io` directly). The first release,
`v0.1.0`, is a pre-release, and no real deployment has run its images yet. To build them
yourself instead, push them to an Azure Container Registry in the same subscription. Basic
is enough (0.1666 USD a day; see [cost.md](cost.md)).

```bash
az group create --name rg-specplan-images --location eastus --tags app=specplan
az acr create --resource-group rg-specplan-images --name <registry> --sku Basic --tags app=specplan
az acr login --name <registry>

make images REGISTRY=<registry>.azurecr.io/specplan TAG=<tag>
docker push <registry>.azurecr.io/specplan/planapi:<tag>
docker push <registry>.azurecr.io/specplan/runner:<tag>
docker inspect --format '{{index .RepoDigests 0}}' <registry>.azurecr.io/specplan/planapi:<tag>
docker inspect --format '{{index .RepoDigests 0}}' <registry>.azurecr.io/specplan/runner:<tag>
```

`make images` builds for `linux/amd64` with the tool versions in `versions.env`, and tags
the images with `REGISTRY` (`TAG` defaults to `dev`). Always set `REGISTRY` to your own
registry: without it the images are tagged `localhost/specplan/planapi` and
`localhost/specplan/runner`, which name no one's registry. Then set:

```hcl
images = {
  planapi = "<registry>.azurecr.io/specplan/planapi@sha256:<digest>"
  runner  = "<registry>.azurecr.io/specplan/runner@sha256:<digest>"
}
image_registry = {
  server = "<registry>.azurecr.io"
  id     = "/subscriptions/<subscription id>/resourceGroups/rg-specplan-images/providers/Microsoft.ContainerRegistry/registries/<registry>"
}
```

Images must be referenced by digest; the root refuses a tag. With `image_registry` set, the
API's identity and each workspace's identity get AcrPull (pull only) on that registry. No
registry password or admin user is used. Both images must be in that registry.

The runner starts as root and runs the tools as a separate non-root user. It refuses to start
as root unless `SPECPLAN_TOOL_UID` and `SPECPLAN_TOOL_GID` name that user (both non-zero), so
untrusted tools never run as root. The image `make images` builds sets them
(`images/runner/Dockerfile`); a runner image of your own must set them too.

### The image mirror

Once images are published in a public registry, `image_mirror = true` pulls them through a
registry in your subscription without pushing anything. The root creates an Azure Container
Registry (Basic, no admin user) with an artifact cache rule per image (`mirror/planapi`,
`mirror/runner`), and the API and runner jobs pull
`<registry>.azurecr.io/mirror/<image>@<same digest>` with their managed identities (AcrPull).
The registry fetches each image from upstream on first pull and keeps it, so the platform
keeps running if the upstream image is later deleted or unreachable.

```hcl
image_mirror = true
images = {
  planapi = "ghcr.io/<owner>/<repository>/planapi@sha256:<digest>"
  runner  = "ghcr.io/<owner>/<repository>/runner@sha256:<digest>"
}
```

| | `image_registry` | `image_mirror` |
|---|---|---|
| Registry | Yours, already exists | Created by the root |
| How images get there | You push them | Pulled from upstream on first use |
| `images` point at | Your registry | The public upstream; the root rewrites the references |
| Pull identity | API and workspace identities, AcrPull | The same |

They are alternatives: setting both is refused at plan time, and so are mirror images that
are already in an Azure Container Registry. The mirror stores no upstream credentials, so the
images must come from a registry the artifact cache reads anonymously: `mcr.microsoft.com`,
`ghcr.io`, `quay.io`, `public.ecr.aws`, `registry.k8s.io`, `gcr.io`, `nvcr.io`, or
`registry.access.redhat.com`. Docker Hub needs credentials and is refused.

The mirror is the minimal profile's only fixed charge: about 5.07 USD a month (see
[cost.md](cost.md#image-mirror)). **Validated offline only:** the root's tests
(`modules/azure-platform/tests/`, `deploy/azure/tests/`) cover it with mocked providers, but
it has never been deployed, so whether the cache serves the images to Container Apps is not
tested.

## Variables

Copy [`deploy/azure/example.tfvars`](../deploy/azure/example.tfvars) to `terraform.tfvars`.
Files ending in `.tfvars` other than the example are ignored by git.

| Variable | Default | What it does |
|---|---|---|
| `subscription_id`, `tenant_id` | required | The subscription to deploy into and its Entra tenant. |
| `location` | required | Azure region, for example `eastus`. |
| `name` | `specplan` | Prefix for resource names: 3 to 16 lowercase letters, digits, and single hyphens, starting with a letter (the same rule as the GCP root). |
| `profile` | `minimal` | `hardened` adds a network, an egress proxy, and storage and Key Vault firewalls; see [The hardened profile](#the-hardened-profile). |
| `hardened` | `null` | Hardened profile only, refused on minimal: `{ operator_cidrs, address_space = "10.90.0.0/22", proxy_vm_size = "Standard_B2pts_v2" }`. `operator_cidrs` is required: the public ranges you apply Terraform from. |
| `images` | placeholders | `{ planapi, runner }`, each `…@sha256:<digest>`. |
| `image_registry` | `null` | `{ server, id }` of a container registry in this subscription that holds both images. |
| `image_mirror` | `false` | Create a registry that caches the public images; the alternative to `image_registry`. See [The image mirror](#the-image-mirror). |
| `admins` | `[]` | `entra:<object id>` principals (lowercase GUIDs) who can see every run. |
| `workspaces` | `{}` | Map of workspace name to its settings; see below. |
| `catalog` | see below | The approved catalog: `providers`, `module_sources`, `data_http_hosts`, `env_allowlist`. `egress_destinations`: host names runners may reach on port 443, on the hardened profile only; the minimal profile has no allowlist to extend, so the root refuses it there. Exact, lowercase names (`api.example.com`): wildcards, addresses, ports, and schemes are refused, so list each name a provider calls. `data_source_allowlist` (default empty): data source types the source check refuses because they return stored content or secrets, which you allow anyway (for example `azurerm_key_vault_secret`); every caller of every workspace can then use them ([decisions.md](decisions.md#data-sources-that-read-stored-content-or-secrets-are-refused)). `terraform_remote_state` and `external` can't be allowed. The API, the runners, and `login_config` get the same list. |
| `trusted_github_repositories` | `[]` | GitHub Actions callers (cloud agents): `{ owner_id, repository_id, workspace, operations }`; see [Callers](#callers). |
| `service_callers` | `[]` | `{ principal, workspace, operations, runs_per_hour, max_concurrent }`; see [Callers](#callers). |
| `rate_limits` | see [Callers](#callers) | `requests_per_minute` (120) and `max_concurrent_runs` (10) per caller; `workspace_max_concurrent_runs` (10, at most 100), each runner job's maximum concurrent executions; `service_max_concurrent_per_workspace` (3), unfinished service-caller runs per workspace, which must be below `workspace_max_concurrent_runs`. |
| `retention` | 30 days output, 365 days audit | `output_days` (at least 1): run output and uploads are deleted by a storage lifecycle rule, and the API prunes old run records. `audit_days` (30 to 730, at least `output_days`): audit records, and the audit workspace's retention. |
| `plan_policy_bundle` | `{ source = "starter", blocking = false }` | `blocking = true` makes a failing plan policy deny the run. `source` is `starter`, the policy in the runner image, or `archive`, your own policy as a digest-pinned archive ([operations.md](operations.md#the-plan-policy)); any other value is refused. |
| `tags` | `{}` | Added to every resource; `app = "specplan"` and `managed-by = "terraform"` are always set. |
| `budget` | `null` | `{ monthly_amount, alert_emails }`: a subscription budget that alerts at 80 % actual and 100 % forecast. |
| `log_daily_cap_gb` | `1` | Daily ingestion cap of `log-<name>` (console and access logs). Reaching it never stops the audit copy. |
| `audit_log_daily_cap_gb` | `1` | Daily ingestion cap of `log-<name>-audit`, which keeps only the API's audit lines (the cap counts data after the filter), so only requests to the API can fill it. |
| `api_max_instances` | `5` | Upper bound on API replicas, 1 to 30. |
| `api_allowed_cidrs` | `[]` | Client IP ranges allowed to reach the API, at no extra cost. Empty allows any client; every request is still authenticated. When set, the root also allows the outbound addresses of the sweep's Logic App, which calls the API to finish unread runs and apply retention. Those are the Logic Apps addresses of the region, shared by every Logic App there: they pass the address filter, and like anyone else still need a token the API accepts. Run on a real deployment with one client address: the sweep and a plan from that address succeeded ([validation-azure.md](validation-azure.md#other-checks-on-the-same-deployment)). |
| `enable_device_code_login` | `false` | Allow `iac login --device`. |
| `key_vault_purge_protection` | off on minimal | When on, a destroyed vault stays soft-deleted for 90 days. |
| `deploy_sample_estate` | `false` | Deploy the sample estate and its workspaces `payments-dev` and `network-prod`; see [The sample estate](#the-sample-estate). Off by default because its stand-in apply identity can write the sample state; turn it on in a scratch subscription only. |
| `sample_estate_warm_runner` | `false` | With `deploy_sample_estate` only (refused without it): turn the warm runner on for the sample workspace `payments-dev`; see [The warm runner](#the-warm-runner). A fixed monthly cost. |
| `enable_agent_id`, `agent_sponsors` | `false`, `{}` | One Entra agent identity per workspace, each with the sponsor named in `agent_sponsors`. Needs Graph Agent ID permissions. See [The Agent ID switch](#the-agent-id-switch), which also says what has run on a real tenant. |
| `gcp_state` | `null` | `{ project_id, project_number }` of a GCP project, so workspaces can also have `gcs` state locations (`{ backend = "gcs", bucket, prefix }`), read through workload identity federation. Then apply [deploy/crosscloud/azure-host-gcp-state](../deploy/crosscloud/README.md) with the `crosscloud_inputs` output. |

A workspace:

```hcl
workspaces = {
  payments-dev = {
    state_locations = [
      # Whole container:
      { backend = "azurerm", account = "<state account>", container = "payments-dev" },
      # Or only keys under a prefix of a shared container:
      # { backend = "azurerm", account = "<state account>", container = "tfstate", prefix = "payments-dev/" },
      # An account in another subscription of the same tenant also takes
      # subscription_id = "<state subscription id>"; see "Before you start".
    ]
    read_scopes             = ["<subscription id>"]   # or "/subscriptions/<id>/resourceGroups/<name>"
    developers              = ["entra:<object id>"]   # lowercase
    third_party_credentials = {}                      # ENV_VAR_NAME or TF_VAR_<name> = "key-vault-secret-name"
    extra_read_actions      = []                      # allowlist: "/read" actions only; see operations.md
    run_timeout_minutes     = 30                      # whole minutes, 5 to 120
    warm_runner             = false                   # see "The warm runner"; a fixed monthly cost
  }
}
```

The root checks at plan time: names; overlapping locations (no two locations in the same
container may have one prefix starting with the other, and an empty prefix is the whole
container), refused by the root and again by each workspace module; principal formats; one
assignment per principal and workspace; credential variable names; and that cloud agents
and service callers never get `generate`. A setting the deployment would ignore is refused
rather than accepted: `extra_read_actions` in a workspace with no `read_scopes` (they are
granted only there), and `module_source_allowlist` (put module sources in
`catalog.module_sources`). State is never in the platform's own storage account, which holds
every run's inputs and output: a location whose account has its form (the first 12 letters
and digits of `name`, then 6 more) is refused at plan time, and each workspace module also
refuses the account's real name. Name your state accounts otherwise.

**Credential variable names.** `third_party_credentials` are for third-party providers. The
root refuses exactly the names the runner refuses: names that steer the tools
(`TF_CLI_ARGS*`, `TF_LOG*`, `TG_*`, `GIT_*`, `HOME`, `PATH`, proxies, and the like) and, in
any case, the names that configure cloud authentication: `ARM_*`, `AZURE_*`, `MSI_*`,
`IMDS_*`, `IDENTITY_*`, `GOOGLE_*`, `GCLOUD_*`, `CLOUDSDK_*`, `GCE_*`, `AWS_*`,
`ACTIONS_ID_TOKEN_*`, `SYSTEM_OIDC*`, and `SYSTEM_ACCESSTOKEN`. Only the platform's own
federation sets those; a stored cloud credential there would let a plan act as something
other than its workspace's read-only identity. The full list is in
[operations.md](operations.md#third-party-credentials). A credential mapped to
`TF_VAR_<name>` is accepted with a plan-time warning: it becomes an input variable that the
code a developer submits can copy into plan output, transformed past redaction, so any
developer of the workspace can read it. A provider's own environment variable (for example
`MONGODB_ATLAS_PRIVATE_KEY`) can't be read from HCL; prefer it.

**Read scopes and the platform's own resource group.** `read_scopes` get built-in Reader,
except that a scope which contains the platform's resource group (in practice, the
platform's subscription) gets a custom role instead: Reader's `*/read` without the actions
that read the platform's logs, log keys, and run history, so a plan identity can't query
other workspaces' runner logs or the audit copy. A read scope that is the platform's
resource group itself is refused. An `extra_read_actions` entry that would give one of the
removed actions back on such a scope is refused too. See
[decisions.md](decisions.md#azure-a-read-scope-that-contains-the-platform-gets-reader-without-platform-data).

**Shared containers.** When workspaces share a container, each plan identity gets Storage
Blob Data Reader on the container with an attribute-based (ABAC) condition: it reads only
blob paths under its prefix, and lists only with a request prefix under it (`tofu init`
lists blobs). The `workspace_identities` output shows each grant's scope, role, and
condition under `state_access`. A prefix condition was used in the real Azure end-to-end
check ([spikes/azure-e2e-plan.md](spikes/azure-e2e-plan.md)); the refusal of overlapping
prefixes across workspaces is validated offline only
(`modules/azure-workspace/tests/shared_container.tftest.hcl`).

**The catalog.** `catalog.providers` defaults to every provider in the runner image's
mirror (`images/runner/providers.hcl`): `hashicorp/azurerm`, `azuread`, `google`, `random`,
`null`, `time`, and `http`. A provider that is not listed is denied by the source check.
Narrow the list if you want fewer. The `login_config` output carries the catalog to the
CLI, so its local check approves the same providers.

### Callers

| Caller | Declared in | Principal | Operations |
|---|---|---|---|
| Developer | `workspaces.<name>.developers` | `entra:<object id>` | `plan`, `drift`, `generate` |
| Admin | `admins` | `entra:<object id>` | sees every run |
| Cloud agent (GitHub Actions) | `trusted_github_repositories` | `github:<owner id>/<repository id>`, GitHub's numeric IDs without leading zeros | `plan` and/or `drift` |
| Service caller | `service_callers`, with `runs_per_hour` and `max_concurrent` | `entra:<object id>` of a managed identity or service principal | `plan` and/or `drift` |
| Entra agent identity | `service_callers`, with a quota | `entra:agent:<client id>`; recorded as a cloud agent | `plan` and/or `drift` |
| Entra agent identity created by the root | `enable_agent_id`, one per workspace | `entra:agent:<client id>`, in the `agent_identities` output; a cloud agent | `plan` and `drift` |

- Find a repository's IDs with `gh api repos/<owner>/<repository> --jq '.owner.id, .id'`. A
  workflow requests its OIDC token for the audience `api://<API client id>` (the `scope` in
  `login_config` without `/access_as_user`).
- Service callers request a token for `api://<API client id>/.default` and send it as the
  bearer token. Each needs `runs_per_hour` and `max_concurrent`; together, service callers
  get at most `rate_limits.service_max_concurrent_per_workspace` unfinished runs in one
  workspace, so scheduled work cannot fill the runner job and starve interactive plans.
- `github:` and `entra:agent:` principals are always cloud agents and can never be
  developers or admins. A principal has one assignment per workspace.
- A **scheduled** GitHub Actions workflow (a nightly drift check, say) is a cloud agent too,
  by design: it gets the per-caller limits, not a service caller's quota or the shared
  service pool. To put scheduled work under a quota, run it as a service caller with a cloud
  workload identity. See [decisions.md](decisions.md#scheduled-github-actions-jobs-are-cloud-agents).

**Tested how:** the roots write these assignments and the tests in `deploy/azure/tests/`
check them. A service caller (a managed identity with `drift` in one workspace) called a real
deployment with its own Entra token and no checkout: it ran drift checks of the workspace's
recorded commit and was refused `plan`
([validation-azure.md](validation-azure.md#cli-operations-against-the-sample-estate)). An
Entra agent identity created by the root planned and checked drift on a real deployment and
was refused in another workspace and for `generate`
([validation-azure.md](validation-azure.md#entra-agent-id-end-to-end)). On 2026-11-26 a
service caller running `examples/drift-scheduler` from a VM's managed identity was refused
by its hourly quota on the third check, and a real GitHub Actions job of a trusted repository
planned as a cloud agent and was refused another workspace and `generate`
([validation-azure.md](validation-azure.md#run-of-2026-11-26-hardened-profile)).

To find your own object ID: `az ad signed-in-user show --query id -o tsv`. For a service
principal: `az ad sp show --id <application id> --query id -o tsv`. For `subscription_id` and
`tenant_id`: `az account show --query '{subscription_id: id, tenant_id: tenantId}'`.

## Deploy

```bash
cd deploy/azure
cp example.tfvars terraform.tfvars   # then edit
az login                             # or ARM_CLIENT_ID, ARM_TENANT_ID, ARM_SUBSCRIPTION_ID and a credential
tofu init                            # or: terraform init
tofu apply
```

Use one tool per checkout. `tofu init` and `terraform init` each rewrite
`.terraform.lock.hcl` for their own registry, so after switching tools run `init` again.

Outputs:

| Output | Use |
|---|---|
| `api_url` | The Plan API's URL. |
| `login_config` | What `iac login` needs: host, API URL, tenant, the two client IDs, the scope, whether device code is on, and the approved `catalog` (`providers`, `module_sources`, `data_http_hosts`, `env_allowlist`, `data_source_allowlist`). |
| `workspace_identities` | Per workspace: `principal_id`, `client_id`, `queue`, `job`, `state_access` (scope, role, and condition of each state grant), and `external_state` (the same for state in another subscription, which this root does not grant). Use the principal ID to grant read access you manage yourself. |
| `crosssub_inputs` | With state in another subscription: per such subscription, the values [deploy/crosssub/azure-state](../deploy/crosssub/azure-state/README.md) needs (no secret). `null` otherwise. |
| `resource_group_name` | The platform's resource group. |
| `warm_runners` | Per workspace with `warm_runner` on: its Container App and fixed monthly cost. `null` when no workspace has one. |
| `agent_identities` | With `enable_agent_id`: per workspace, the agent identity and its blueprint. `null` otherwise. |
| `sample_estate` | With `deploy_sample_estate`: the units' path, the `substitutions` to make in a copy of them, the state account, workload group, apply identity, access-log workspace, both sample workspaces with their plan identities, and where to set the planted secret. `null` otherwise. |
| `crosscloud_inputs` | With `gcp_state`: the names and IDs `deploy/crosscloud/azure-host-gcp-state` needs (no secret). `null` otherwise. |
| `images_are_placeholders` | `true` while the default placeholder images are deployed; they do not run the platform. |
| `estimated_idle_cost` | A one-line note; see [cost.md](cost.md). |

## After apply

**Third-party credentials.** Each secret is created with the value `unset`; Terraform never
sets or reads the real value. Setting a value needs a data-plane role on the vault, which the
root does not grant to anyone:

```bash
vault=$(az keyvault list --resource-group rg-<name> --query "[0].name" -o tsv)
az role assignment create --role "Key Vault Secrets Officer" \
  --assignee "$(az ad signed-in-user show --query id -o tsv)" \
  --scope "$(az keyvault show --name "$vault" --query id -o tsv)"
az keyvault secret set --vault-name "$vault" --name <secret name> --file <path>
```

See [operations.md](operations.md#third-party-credentials) for how runners use them.

**Read access you manage yourself.** For read scopes you did not list, grant the workspace's
`principal_id` the access it needs. See
[deploy-production.md](deploy-production.md#how-workload-owners-grant-read-access).

## Sign in

Build the CLI and sign in with the deployment's `login_config`:

```bash
# from the repository root
go build -o bin/ ./cmd/iac                                   # or: make build
(cd deploy/azure && tofu output -json login_config) > login.json   # or terraform output
bin/iac login --from login.json
bin/iac whoami
```

Put `bin/iac` on your `PATH`; the rest of this page calls it `iac`.

`iac login` saves the settings in `~/.config/iac/config.toml` (or `$IAC_CONFIG`), writes the
deployment's approved catalog to `catalog.json` beside it for the CLI's local source check,
opens a browser for sign-in with PKCE on a loopback redirect to `http://127.0.0.1:<port>`,
keeps the session in a file next to the config file (mode 0600), and checks the result with
`whoami`. With `enable_device_code_login = true`, `iac login --device` uses the device-code
flow instead. Hand `login.json` to your developers; it holds no secret on the Azure host.

For a local AI agent, also run `iac login --agent`. That signs in the agent client, which
`iac mcp` uses, so the agent's runs are recorded as `local_agent`. Agents that can't run
`iac` can follow runs through the API's `/mcp` endpoint with their own token. See
[mcp.md](mcp.md) for both.

`IAC_TOKEN`, when set, is used instead of any sign-in. Service callers and the end-to-end
checks use it with a token for the scope `api://<API client id>/.default`.

> **Tested how:** the browser and device-code sign-in flows are tested only against fake
> identity providers in `internal/cli/login_test.go`. On a real deployment (2026-11-23) a user
> completed both the browser sign-in and `iac login --device`, and `iac whoami` and a plan then
> succeeded with the device-code session
> ([validation-azure.md](validation-azure.md#interactive-sign-in-by-the-owner-2026-11-23)).
> Every other real Azure check used a token passed in `IAC_TOKEN`.

## First plan

In a unit whose state is in a registered location, change something without committing it:

```bash
cd <your repository>/<unit>
iac plan
```

You should see the unit mapped to its workspace, the upload, the run ID, progress lines
after about 30 to 40 seconds, then the redacted plan text and the policy result. The exit
code is 0 for no changes, 2 for changes, 1 for an error, 3 when a check denied the run, 4
for authentication or authorization (also when you have no workspace that allows `plan`),
and 5 for a usage or local validation error. See the
[README](../README.md#the-cli) for the other commands.

Measured on Azure: first progress 35.1 s after the run started, result 42.1 s, with the plan
itself taking 6.1 s ([spikes/azure-e2e-plan.md](spikes/azure-e2e-plan.md)).

## The sample estate

With `deploy_sample_estate = true` (off by default) the root also applies
[modules/sample-estate-azure](../modules/sample-estate-azure) and adds its two workspaces to
`workspaces`. A workspace of your own may not be called `payments-dev` or `network-prod`
while it is on; the plan refuses it.

| Piece | What it is |
|---|---|
| `rg-<name>-estate` | State account `st<name>state<6 hex>` (container `tfstate`; account keys off, no public access, TLS 1.2), its access logs in Log Analytics workspace `log-<name>-estate` (daily cap 0.5 GB), and the stand-in apply identity `id-<name>-estate-apply` (the adopter's CI/CD). |
| `rg-<name>-estate-workload` | What the units manage (`payments-dev/app` creates one managed identity). |
| Workspace `payments-dev` | State: prefix `payments-dev/` of the container. Reader on the workload group, so plans refresh real resources. Maps `TF_VAR_DB_PASSWORD` to the Key Vault secret `payments-db-password`, which the platform creates without a value. |
| Workspace `network-prod` | State: prefix `network-prod/` of the same container. No read scope. A `payments-dev` plan may never read it. |

The admins are the developers of both sample workspaces, and nobody else is. The deployer
may apply the units: it gets Storage Blob Data Contributor on the state container and
Contributor on the workload group, as the apply identity has. Nothing in the estate is
granted to a platform identity except, through the workspace modules, each workspace's read
access to its own prefix and `payments-dev`'s Reader on the workload group.

**For evaluation only.** The deployer, which already holds Owner, becomes the sample's apply
identity as well, with write access to the sample state. If the deployer is also one of the
`admins` (as in the steps below, so that you can plan the sample yourself), it is a developer
of both sample workspaces too: a caller of the platform who can write state, which is exactly
what the platform otherwise keeps apart and what the conformance suite's permission check
reports (a caller holding Owner). The conformance suite is the set of tests in
`tests/conformance` that attack a live deployment (`make conformance-azure`). The plan warns
about the deployer being a caller (check `sample_estate_deployer_is_not_a_caller`) and goes on. That is fine for trying the platform.
Before running the conformance suite, take the deployer out of `admins` and every
`developers` list and sign in as someone else, as the deployment validation did
([validation-azure.md](validation-azure.md)); and don't keep this setup in a deployment you
rely on.

The account's six hex characters are derived from the subscription ID and `name`, not drawn
at random, so every name is known at plan time; the root needs that to key the state grants.
The sample workspaces wait for the state account (and 30 s more, for Azure Resource
Manager's resource list to show it) before they look it up; your own workspaces don't
depend on the estate. The root generates no planted secret, so its state still holds no
secret value: you pick one.

**Idle cost.** No fixed charge. The two sample workspaces cost what any workspace does
(queue polling, about 0.07 USD a month each, and their share of access logs); the estate
itself adds a few cents a month of state storage and access-log ingestion. The
`estimated_idle_cost` output says so when it is on.

**Tested how:** applied through the root on a real subscription (83 resources, 6 min 13 s)
and tried with the steps below; the only difference was that the planted secret was set
through Resource Manager rather than `az keyvault secret set`
([validation-azure.md](validation-azure.md#the-sample-estate-through-the-root)).

**Try it.** The `sample_estate` output names everything below. Pick a password, set it as the
planted secret (with the Key Vault role from [After apply](#after-apply)), copy the units,
replace the placeholders, and apply the three units that have state as yourself:

```bash
# in deploy/azure
so() { tofu output -json sample_estate | jq -r "$1"; }
PW=$(openssl rand -hex 16)
az keyvault secret set --vault-name "$(so .planted_secret.key_vault)" --name "$(so .planted_secret.name)" --value "$PW"
so '.substitutions | to_entries[] | "s/\(.key)/\(.value)/g"' > /tmp/estate.sed

cp -R ../../examples/sample-estate/azure/live /tmp/estate && cd /tmp/estate
grep -rl . --include='*.tf' --include='*.hcl' | xargs sed -i.bak -f /tmp/estate.sed
find . -name '*.bak' -delete && git init -q && git add -A && git commit -qm estate

export ARM_SUBSCRIPTION_ID=<subscription id>
(cd payments-dev/network && terragrunt run -- apply)
(cd payments-dev/app && tofu init && TF_VAR_DB_PASSWORD="$PW" TF_VAR_legacy_token="$(printf %s "$PW" | base64)" tofu apply)
(cd network-prod/core && terragrunt run -- apply)
```

Without a data-plane role on the vault (for example as a service principal, for which
`az ad signed-in-user show` returns nothing), set the secret through Resource Manager instead,
which Owner allows and which never returns the value. In `deploy/azure`, in place of the
`az keyvault secret set` line:

```bash
jq -n --arg v "$PW" '{properties: {value: $v}}' > /tmp/secret.json
az rest --method put --body @/tmp/secret.json \
  --url "https://management.azure.com$(so .planted_secret.key_vault_id)/secrets/$(so .planted_secret.name)?api-version=2023-07-01"
rm /tmp/secret.json
```

To try `iac generate import-example` (generating configuration for `import` blocks), also copy
`../../examples/sample-estate/azure/import-example` into `/tmp/estate` and apply the same
`sed`.

The deployer's data role on the state container can take a few minutes to apply after the
platform's apply; an `AuthorizationPermissionMismatch` on the first unit means wait and
retry. Then plan as one of the `admins`:

```bash
iac plan payments-dev/fresh       # never applied: plans all-new, creates no state
iac plan network-prod/core        # the other workspace
```

`payments-dev/api` depends on `network` in the same workspace with no mock outputs: `iac plan
payments-dev/api` lets that through, and the runner reads `network`'s real output from state,
without a lock. `iac check`, which knows no workspace, still asks for mock outputs.

**Not here: the conformance fixtures.** The conformance suite needs the module's
`conformance = true` (a test token issuer and three test caller identities). The callers'
object IDs exist only once they are created, and the root keys the API's callers and
assignment records by principal, so the root can't create and assign them in one plan. The
suite therefore keeps its own estate root,
[examples/sample-estate/azure](../examples/sample-estate/azure/main.tf), applied with
`conformance = true` beside a deployment with `deploy_sample_estate = false`
([validation-azure.md](validation-azure.md)). Use one or the other in a subscription: both
create `rg-<name>-estate`. That root's `workspaces` output, passed to this root as
`workspaces`, then also has a third workspace, `estate-reader`, whose read scope is the
subscription: the subject of the suite's read-scope attacks
([decisions.md](decisions.md#azure-a-read-scope-that-contains-the-platform-gets-reader-without-platform-data)).
It has its own state prefix and no developers.

**Keep it off** (`deploy_sample_estate = false`, the default) for a deployment you keep: it is
sample data, the admins become its developers, and its stand-in apply identity can write
state in your subscription. Before destroying the estate (or the whole root),
destroy the units' resources (`payments-dev/app`'s managed identity in the workload group):
the root refuses to delete a resource group that still holds resources.

## The Agent ID switch

For cloud agents that should have directory-managed identities rather than GitHub tokens,
`enable_agent_id = true` creates, in the same apply
([`modules/azure-agent-id`](../modules/azure-agent-id/README.md)):

- per workspace, a Microsoft Entra Agent ID **blueprint** (`<name>-<workspace>-blueprint`)
  with its blueprint principal, and one **agent identity** (`<name>-<workspace>`) created
  from it, all sponsored by that workspace's entry in `agent_sponsors`;
- for each agent identity, the API's `caller` role and one assignment:
  `entra:agent:<client id>`, a cloud agent of its own workspace only, with `plan` and
  `drift`. It holds no Azure role.

Each workspace has its own blueprint because a blueprint's credential can get tokens for
every agent identity of that blueprint; a shared one would let one workspace's agent act as
another's.

```hcl
enable_agent_id = true
agent_sponsors = {
  payments-dev = "entra:<object id of a user or group>"   # every workspace needs one
}
```

A sponsor is the person (or a Microsoft 365 group, or a group with dynamic membership)
accountable for the agent. Every workspace needs one, sample workspaces included; the plan
refuses a workspace without a sponsor, a sponsor for a workspace that doesn't exist, and
`agent_sponsors` with the switch off. Service principals and security groups can't be
sponsors.

**Rights.** Off by default because the default deploy needs no Agent ID rights. A service
principal deployer needs these Microsoft Graph application permissions, with admin consent
(a Privileged Role Administrator can grant them), besides `Application.ReadWrite.OwnedBy`:

| Objects | Create | Read | Delete |
|---|---|---|---|
| Blueprint | `AgentIdentityBlueprint.Create` | `AgentIdentityBlueprint.Read.All` | `AgentIdentityBlueprint.DeleteRestore.All` |
| Blueprint principal | `AgentIdentityBlueprintPrincipal.Create` | `AgentIdentityBlueprintPrincipal.Read.All` | `AgentIdentityBlueprintPrincipal.DeleteRestore.All` |
| Agent identities | `AgentIdentity.Create.All` | `AgentIdentity.Read.All` | `AgentIdentity.DeleteRestore.All` |

The `...ReadWrite.All` permission of each family covers its row, except deleting agent
identities, which only `AgentIdentity.DeleteRestore.All` allows. The preflight checks all
nine at plan time and names the missing ones. A user deployer needs the Agent ID Developer
or Agent ID Administrator role (or the tenant setting that lets users create agent
blueprints); that path was not tested, and the preflight only warns. No licence is needed to
create agent identities; Conditional Access, ID Protection, and lifecycle governance for
agents need Microsoft Agent 365, and the platform uses none of them.

**After the apply.** The `agent_identities` output lists, per workspace, the agent identity
and its blueprint. Before an agent can get a token, give its workspace's blueprint a
credential for the agent's runtime, preferably a federated identity credential for its
managed identity
(`POST https://graph.microsoft.com/v1.0/applications/<blueprint object id>/federatedIdentityCredentials`).
That needs the Graph permission `AgentIdentityBlueprint.AddRemoveCreds.All`. Owning the
blueprint is not enough for a service principal: on a real tenant the deployer, which creates
the blueprints and is their owner, was refused (`403 Authorization_RequestDenied`, on the
`v1.0` and `beta` endpoints, with and without the `agentIdentityBlueprint` type cast) with the
nine permissions above and `Application.ReadWrite.OwnedBy`. Grant that permission to whoever
adds the runtime's credential, or have an administrator add it. The
root creates no credential, so its state holds no secret. The runtime authenticates as the
blueprint, then as the agent identity, and requests a token for
`api://<API client id>/.default`; the API accepts only an agent identity acting on its own
(an app-only token), never an agent acting for a signed-in user.

**Changes.** Graph takes sponsors when an object is created and documents no update of them,
so the root never updates these objects in place: changing a workspace's sponsor (or
`name`) replaces that workspace's blueprint and agent identity. The agent gets a new client
ID and the new blueprint needs the runtime's credential again.

**What is proven.** The Graph requests, the sponsor checks, the assignments, and the
preflight are tested offline with both Terraform and OpenTofu, and the preflight's refusal
was seen live. On 2026-11-23 a real tenant, with the nine permissions granted, created a
blueprint, its principal, and an agent identity for each of three workspaces with a
Microsoft 365 group as sponsor, gave each agent identity the API's caller role, and wrote
its assignment; a second plan was empty
([validation-azure.md](validation-azure.md#run-of-2026-11-23)). On 2026-11-24, on a hardened
deployment and with `AgentIdentityBlueprint.AddRemoveCreds.All` granted, the deployer added
a federated credential to a blueprint with the `v1.0` request above (`201`), the runtime got
a token as the agent identity with the two steps above, and that agent identity planned and
checked drift in its own workspace, was refused in another workspace and for `generate`, and
was audited as `cloud_agent`; Entra refused to issue the blueprint itself a token for the API
([validation-azure.md](validation-azure.md#entra-agent-id-end-to-end)). Such a token
carries `idtyp = app`, facet 11 in `xms_act_fct` and `xms_sub_fct`, and the agent's client ID
in `azp` (no `appid`, no parent-application claim). See
[spikes/agent-id.md](spikes/agent-id.md).

An agent identity created outside the root can still be listed in `service_callers` as
`entra:agent:<client id>` (see [Callers](#callers)).

## The warm runner

A run normally starts a Container Apps job execution, which takes 25 to 60 seconds before the
runner's first line (the queue scaler polls every 15 s, then the image is pulled and the
container created). `workspaces.<name>.warm_runner = true` keeps one runner of that
workspace already running, so a run can start in seconds. Off by default.

```hcl
workspaces = {
  payments-dev = {
    # ...
    warm_runner = true
  }
}
```

What it adds, per workspace: one Container App `wr-<workspace>` (the job's name rule, at most
32 characters) in the platform's environment, with one replica, no ingress, and no Dapr. It
runs the job's image, size (1 vCPU, 2 GiB), registry, and environment variables, as the
workspace's own user-assigned identity, so it has exactly the job's access and network path;
no role is added for it. The job's environment gains `SPECPLAN_RUN_CLAIM=true`. The
`warm_runners` output names each warm runner and its fixed cost, and `estimated_idle_cost`
counts it.

With the sample estate, `sample_estate_warm_runner = true` turns it on for `payments-dev`
only, which the conformance suite's warm runner tests need; it is refused without
`deploy_sample_estate`.

How a run reaches it: the instance polls the workspace's dispatch queue every 3 seconds
(`warm_poll_interval_seconds` in `modules/azure-workspace`, 1 to 10), holds a message
(receives it hidden from everyone else for 30 seconds and checks it names this workspace and
a well-formed run ID), creates the run's claim, deletes the message only then (a message
whose claim fails, or whose instance stops first, comes back for the job), runs exactly the steps a job
runs, and exits. The job's scaler sees the same queue. Every runner of such a workspace
creates the run's claim object before reading anything of the run, and only the one whose
create succeeded executes it, so a run is never executed twice; a job execution that finds
the queue empty exits without doing anything. While the instance is busy or restarting, the
job runs the next run as it always does.

After each run Container Apps restarts the instance's container in place. What was measured
(2026-11-22, [validation-azure.md](validation-azure.md)):

- the restarted container has a new writable layer, a new `/dev/shm`, and a new System V IPC
  namespace: nothing the earlier run's tools left there reaches the next run (the runner also
  checks this at start and refuses to wait if it finds otherwise);
- Container Apps treats an exit like a crash: it waits 10 s before the first restart and
  doubles the wait after each further exit, up to 5 minutes, as Kubernetes does. Runs spaced
  minutes apart keep the instance away longer and longer, and the job serves the runs in
  between.

The warm runner itself on a real deployment (2026-11-23,
[validation-azure.md](validation-azure.md#run-of-2026-11-23)):

- 12 runs back to back: 5 served by the instance, 7 by the job; the runner's first line 3.2
  to 42.9 s after the command (3.2 s for the first, which found the instance waiting).
- The job's queue scaler counts a message a runner holds: while one was hidden, it started an
  execution. A held message whose runner stops comes back after 30 s (the queue reports its
  delivery count) and is executed once; a runner claims within a second of starting.
- Restarting the replica, or changing its revision, does not cut off a run in progress: the
  old container finishes it. After a change of settings, the old revision's replica can still
  restart once and serve a run with the old settings, for about half a minute.

Cost: about 23.65 USD a month per warm workspace in East US at Container Apps' idle rate
(one replica of 1 vCPU and 2 GiB), up to 78.84 USD if Azure bills it at the active rate all
month, plus the queue polling and its access logs; see [cost.md](cost.md). The trade-offs
are in [decisions.md](decisions.md#azure-the-warm-runner-restarts-in-place).

## Destroy

```bash
tofu destroy        # or: terraform destroy
```

- Measured: 22 to 29 minutes, almost all of it deleting the Container Apps environment.
- Minimal profile: the Key Vault (purge protection off by default) is purged and both Log
  Analytics workspaces are deleted permanently, so a new apply can reuse the names. Destroy
  deletes the audit records and the audit log copy with them.
- Hardened profile: the audit data is protected, and `destroy` is refused at plan time until
  you remove that protection on purpose. The audit workspace `log-<name>-audit` and the
  `records` table (audit records) each carry a `CanNotDelete` lock, `<name>-keep-audit-logs`
  and `<name>-keep-audit-records`, which Terraform will not delete (`prevent_destroy`). Copy
  or export what you must keep first, then:

  ```bash
  # in deploy/azure; rg-<name> is the root's resource_group_name output
  tofu state rm 'module.platform.azurerm_management_lock.audit'
  az lock list --resource-group rg-<name> \
    --query "[?starts_with(name, '<name>-keep-audit-')].id" -o tsv |
    while read -r id; do az lock delete --ids "$id"; done
  tofu destroy
  ```

  Deleting a lock needs Owner or User Access Administrator. The same refusal stops a change
  from hardened to minimal, and any change that would replace the audit workspace or the
  table. After destroy, both Log Analytics workspaces stay soft-deleted, and recoverable,
  for 14 days; the vault has purge protection and stays soft-deleted for 90 days, so its name
  can't be reused until then.
- Entra keeps the three deleted applications in its deleted items for 30 days, where they
  can be restored. To remove one for good:
  `az rest -m delete -u https://graph.microsoft.com/v1.0/directory/deletedItems/<object id>`.
- With `enable_agent_id`, the blueprints, their principals, and the agent identities are
  deleted too, about 10 s each; Entra keeps them restorable for 30 days. A deployment applied
  with a version before 2026-11-24 holds settings in its state that stall that delete (a
  retry on Graph's "not found", and a separate blueprint delete): run `apply` once with this
  version before `destroy`, which updates them in place and sends no delete. Without that,
  `destroy` waits 30 minutes on the agent identities and fails, and running it again
  finishes (a third run if a blueprint delete reports `404`). To delete a blueprint yourself:
  `az rest -m delete -u https://graph.microsoft.com/v1.0/applications/<object id>/microsoft.graph.agentIdentityBlueprint`.
- Resource provider registrations stay; they are a free subscription setting.
- A registry you created for `image_registry` is not part of the root; delete it yourself
  (`az group delete --name rg-specplan-images`). The `image_mirror` registry is in the
  platform's resource group and is destroyed with it.
- With the sample estate, destroy the units' resources first (see
  [The sample estate](#the-sample-estate)); otherwise the workload group's deletion is refused.
- A destroy that stopped part-way can be run again. A workspace whose state storage account
  has already been deleted still plans its destroy; on a plan or apply that is not a destroy,
  a state account that can't be found is still refused, with a message naming it.

## The hardened profile

`profile = "hardened"` keeps everything above and adds:

| Piece | What it does |
|---|---|
| Virtual network `vnet-<name>` | The Container Apps environment runs on its subnet (`hardened.address_space`, default `10.90.0.0/22`; the first /23). |
| Proxy VM `vm-<name>-proxy` | Every outbound connection of the environment goes through it. It allows TCP 443 to allowlisted host names only, checked by the TLS server name, and connects to the name itself; anything else is dropped. No public IP, no SSH server running (stopped and masked at first boot), configured once at first boot, patched by Azure through its VM agent. |
| Storage and Key Vault firewalls | The platform storage account admits only the environment's subnet and `hardened.operator_cidrs`; Key Vault only the subnet. An Entra identity with a role is still required. |
| Key Vault purge protection | On by default (`key_vault_purge_protection`). |

The allowlist is the platform's own names (Entra ID and the managed identity endpoint, Azure
Resource Manager, Microsoft Graph, Microsoft Container Registry and the AKS package mirror for
the environment's system images), the registry the images come from and where it serves
layers (`ghcr.io` adds `pkg-containers.githubusercontent.com`), each workspace's state account,
GitHub's OIDC host when you trust a repository, Google's federation and storage names when
`gcp_state` is set (below), and `catalog.egress_destinations`. Names you add are exact: the
root refuses a wildcard in `catalog.egress_destinations`. The platform's own list has four
wildcards, and only these, because Microsoft documents them so and serves those endpoints from
subdomains it chooses: `*.data.mcr.microsoft.com`, `*.login.microsoftonline.com`,
`*.login.microsoft.com`, and `*.identity.azure.net` (`modules/azure-hardened/main.tf`). The
root's `estimated_idle_cost` output names the fixed charges. What the list
cannot see (DNS, the Storage and Key Vault service endpoints, multi-tenant Microsoft names) is
in [security-model.md](security-model.md#the-azure-hardened-profile).

**GCP state on the hardened profile.** With `gcp_state`, the root adds the names a runner
needs to read `gcs` state: `sts.googleapis.com` (it exchanges its Entra token for a Google
one), `iamcredentials.googleapis.com` (it impersonates the workspace's service account),
`storage.googleapis.com` (the state itself), and `oauth2.googleapis.com` (Google's token
endpoint, which Google's client libraries may also call). A plan that refreshes Google
resources also calls the APIs of those resources, which the root can't know: list each in
`catalog.egress_destinations`, for example `compute.googleapis.com` or
`cloudresourcemanager.googleapis.com`; a call to a name that isn't listed fails, and the plan
with it. `gcp_state` has run on a real deployment on both profiles: on hardened, a unit with
`gcs` state that refreshes its bucket planned through the proxy with no name added
([validation-azure.md](validation-azure.md#run-of-2026-11-24-hardened-profile)).

```hcl
profile = "hardened"
hardened = {
  operator_cidrs = ["203.0.113.7/32"]   # where you run terraform apply from
}
catalog = {
  egress_destinations = ["api.example.com"]   # a third-party provider's API, if any
}
```

Things to know:

- **Apply from an operator range.** Terraform writes the registry records (each workspace
  and its callers' assignments, which the API reads) into the platform storage account's
  table, which refuses every other network. A plan or apply from elsewhere
  fails with `AuthorizationFailure` (HTTP 403). Keep the list short; anyone in it still needs a
  data role.
- **Set secrets through Azure Resource Manager.** The vault's firewall refuses
  `az keyvault secret set` from outside the network. Use the management plane, which needs a
  write role on the vault and never returns the value:

  ```bash
  az rest --method put \
    --url "https://management.azure.com<key vault id>/secrets/<name>?api-version=2023-07-01" \
    --body @secret.json     # {"properties": {"value": "..."}}
  ```

- **A changed allowlist replaces the proxy VM.** The list is in the VM's boot configuration,
  so adding a workspace's state account or an egress destination recreates the VM; runs started
  in those few minutes fail and can be retried.
- **Changing the profile replaces the environment.** An environment's network is fixed when
  it is created, so switching between `minimal` and `hardened` recreates it and every app and
  job in it (about 20 to 30 minutes, most of it deleting the old environment).
- **VM size and quota.** The default, `Standard_B2pts_v2` (Arm64, burstable), is the cheapest
  size offered in the regions checked. A new subscription may have no vCPU quota for any
  burstable family: on the project's test subscription, self-service requests for 2 vCPUs of
  each of the three burstable v2 families (`Bpsv2`, `Bsv2`, `Basv2`) in East US were refused
  on 2026-11-22. The plan checks this before anything is created: the preflight reads the
  region's VM sizes and the subscription's vCPU usage, and refuses a `hardened.proxy_vm_size`
  that is not offered to the subscription there, or whose family (or the region's total) has
  fewer free vCPUs than the size needs. The refusal names the family, how to ask for quota
  (Azure portal, **Quotas**, **Compute**, filtered on the family and region; when a
  self-service request is refused, a support request for a quota increase), and the
  cheapest size the preflight knows that is offered and has quota, with its cost. For example:

  ```text
  Preflight: hardened.proxy_vm_size = "Standard_B2pts_v2" needs 2 vCPUs of the VM family
  standardBpsv2Family in eastus, and this subscription has 0 free (quota 0). ... Or set
  hardened.proxy_vm_size = "Standard_A1_v2" (family standardAv2Family, which has quota here):
  about 31.39 USD a month at East US list prices, which puts the hardened profile's idle cost
  at about 55.06 USD a month, above the 50 USD a month idle target (docs/cost.md).
  ```

  Another burstable size (`Standard_B2ats_v2`, `Standard_B1s`, `Standard_B2ts_v2`, 6.86 to
  7.59 USD a month) keeps the profile near 30 USD a month if its family has quota. When none
  has, the cheapest fallback (`Standard_A1_v2`, about 31.39 USD a month, or
  `Standard_D1pls_v7`, 31.61 USD) takes the hardened profile to about 55 USD a month, above
  the 50 USD a month idle target ([cost.md](cost.md#azure-hardened-profile)). Arm64 sizes get
  the Arm64 image. The live runs used `Standard_D1pls_v7`; the default size has not run on a
  real deployment. The two calls are read-only (`GET` of the Resource SKUs list and of the
  region's Compute usages). On the test subscription the preflight's refusal named
  `Standard_D1pls_v7` (31.61 USD a month), not `Standard_A1_v2`: that size's family has quota
  there, but the SKU list marks the size `NotAvailableForSubscription` in East US, and the
  preflight skips sizes that are not offered.
- **Rights.** The deployer also needs to create networks, network interfaces, and VMs, and
  the VM's OS disk, which Azure creates and deletes with the VM; write tags (the proxy's OS
  disk is tagged through the tags API); and create and delete management locks (the audit
  data's locks, which you remove before a destroy). Owner includes all of it, and the
  preflight checks it.
- **Audit data can't be destroyed by accident.** The audit workspace and the `records` table
  carry delete locks that Terraform won't remove; see [Destroy](#destroy).
- **Cost.** About 30 USD a month at idle with the default VM size, almost all of it fixed; see
  [cost.md](cost.md#azure-hardened-profile).

## Limits on the minimal profile

- **No egress allowlist for runners.** A runner can open connections to any address. This is
  the widest of the documented exceptions to the rule that runners reach only allowlisted
  destinations: any egress control on Azure needs a custom network with a fixed monthly
  cost. See [security-model.md](security-model.md#the-azure-minimal-egress-exception).
- The API, storage, and Key Vault are reachable from the internet and accept Entra ID
  identities only. `api_allowed_cidrs` narrows who can reach the API.
- Use [the hardened profile](#the-hardened-profile) for an egress allowlist and storage and
  Key Vault firewalls.

## Planned

These are not built yet, or not yet run on a real deployment. Do not rely on them yet.

- State storage in another subscription (`subscription_id` on a state location, granted with
  [deploy/crosssub/azure-state](../deploy/crosssub/azure-state/README.md)): built and tested
  offline, never applied to a real deployment.
- The hardened profile's default proxy size, `Standard_B2pts_v2`: the test subscription has
  no quota for it, so the live hardened runs used `Standard_D1pls_v7`.
- `image_mirror` and a retention pass that deletes old records are built and tested on the
  local harness or offline, but not yet run on a real deployment. The scheduled permission
  check has not run from GitHub against an Azure deployment: it needs the Microsoft Graph
  permission `Application.Read.All` with admin consent
  ([deploy-production.md](deploy-production.md#check-permissions-every-day)).

These have run on a real deployment
([validation-azure.md](validation-azure.md#run-of-2026-11-21)): `iac generate`; `iac drift`
(refresh-only, full, and `--revision`) and a service caller's drift check with no checkout;
the sample estate through the root; the sweep trigger, including finishing a run nobody read
while the API had no instance; the audit workspace with its transformation; and a retention
pass (nothing was old enough to delete). On 2026-11-22: `gcp_state` with a workspace holding
an `azurerm` and a `gcs` location, planned in one request through the API and a runner job;
the local MCP server's `plan` tool (`iac mcp`, audited as `local_agent`) and the remote
`/mcp` tools ([validation-azure.md](validation-azure.md#run-of-2026-11-22)). On 2026-11-23
([validation-azure.md](validation-azure.md#run-of-2026-11-23)): the warm runner, with its
conformance attacks, timings, a revision change, and runs held or interrupted; a policy
archive (`plan_policy_bundle.source = "archive"`), advisory and blocking; the custom reader
role for a read scope that contains the platform, attacked; `catalog.data_source_allowlist`;
the trusted proxy hop count (two client addresses got separate limits, and a forged
`X-Forwarded-For` did not escape its own); a maximum-size upload over a slow connection; the
`images_are_placeholders` output (`false` with built images); and interactive sign-in, in the
browser and with a device code
([validation-azure.md](validation-azure.md#interactive-sign-in-by-the-owner-2026-11-23)). On
2026-11-24, on the hardened profile
([validation-azure.md](validation-azure.md#run-of-2026-11-24-hardened-profile)): an agent
identity created with `enable_agent_id` calling the deployment with its own token; `gcp_state`
through the proxy; the proxy size quota preflight's refusal; the delete locks on the audit
data; and the tags on the proxy VM's OS disk. On 2026-11-26
([validation-azure.md](validation-azure.md#run-of-2026-11-26-hardened-profile)): the full
conformance suite on the hardened profile in one run, 450 attempts with none violated or
inconclusive; the quickstart section by section on that profile, with every
local MCP tool; a deployment with `enable_agent_id` applied with Terraform and destroyed in
one pass; the deploy test's offboarding and leftover check with both tools; generate and
drift with a real `azurerm` sensitive attribute; the drift scheduler as a service caller;
and a GitHub Actions job as a cloud agent.
