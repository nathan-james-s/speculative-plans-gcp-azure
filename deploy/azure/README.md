# deploy/azure — the Azure-hosted platform

One root deploys the whole platform into one subscription: platform storage, the Key Vault,
logging, the Container Apps environment, the Plan API, the sign-in applications, and one
read-only identity, runner job, and dispatch queue per workspace. Inputs and outputs follow
[`contracts/deploy-variables.md`](../../specs/001-speculative-plan-platform/contracts/deploy-variables.md).

This README is a short reference for the root. The step-by-step guide, from an empty
subscription to a first plan, is [docs/deploy-azure.md](../../docs/deploy-azure.md); read
that first if you are deploying for the first time.

## Rights needed

- **Owner** on the subscription (role assignments and custom roles are created at subscription
  scope or below; nothing at management-group or tenant level).
- **Register applications**: a service principal deployer needs the Microsoft Graph application
  permission `Application.ReadWrite.OwnedBy`. A user deployer needs app registration allowed
  in the tenant, or the Application Developer role.

`preflight.tf` checks both at plan time and names any missing right.

## Deploy

```bash
cp example.tfvars terraform.tfvars   # then edit
tofu init        # or: terraform init
tofu apply
```

Authenticate as for any `azurerm` deployment: `az login`, or `ARM_CLIENT_ID`,
`ARM_TENANT_ID`, `ARM_SUBSCRIPTION_ID`, and a credential for a service principal.

After apply:

- Give each third-party credential its value:
  `az keyvault secret set --vault-name <vault> --name <secret> --file <path>`.
  The apply creates each secret with a placeholder and never sets or reads the real value.
  Setting it needs a data-plane role on the vault (Key Vault Secrets Officer), which the
  root grants to nobody; see [After apply](../../docs/deploy-azure.md#after-apply).
- Grant `workspace_identities` read access to any `read_scopes` outside this subscription
  you couldn't grant at apply time. For state in another subscription (a location with
  `subscription_id`), that subscription's owner applies
  [deploy/crosssub/azure-state](../crosssub/azure-state) with the `workspace_identities` and
  `crosssub_inputs` outputs.
- `iac login --from <(terraform output -json login_config)`. `login_config` also carries
  the approved catalog (`catalog`: `providers`, `module_sources`, `data_http_hosts`,
  `env_allowlist`, `data_source_allowlist`) for the CLI's local source check.

## Callers

- **Developers** (`workspaces.*.developers`) and **admins**: `entra:<object id>`, a
  lowercase GUID.
- **Cloud agents** (`trusted_github_repositories`): GitHub Actions OIDC tokens, matched
  on GitHub's numeric owner and repository IDs (no leading zeros;
  `gh api repos/<owner>/<repo> --jq '.owner.id, .id'`). Their tokens must be requested
  for the audience `api://<API client ID>` (the `scope` in `login_config` without
  `/access_as_user`). `plan` and `drift` only.
- **Service callers** (`service_callers`): managed identities or service principals
  (`entra:<object id>`) with `runs_per_hour` and `max_concurrent`, both required, and
  `plan` and `drift` only. An **Entra agent identity** (`entra:agent:<client id>`, what
  the API calls an agent identity's token) is accepted here too: it is recorded as a
  cloud agent, keeps its quota, and gets the API's caller role through its service
  principal, which the plan looks up (a service principal deployer then needs
  `Application.Read.All`). Agent identities can't be developers or admins.
- **Agent identities created here** (`enable_agent_id`, off by default, with a sponsor per
  workspace in `agent_sponsors`): [modules/azure-agent-id](../../modules/azure-agent-id/README.md)
  creates a blueprint and an agent identity per workspace, each a cloud agent of its own
  workspace with `plan` and `drift`. It needs Graph Agent ID permissions, which the
  preflight checks; what has run on a real tenant is in
  [docs/deploy-azure.md](../../docs/deploy-azure.md#the-agent-id-switch).
- A principal has one assignment per workspace.
- The API's access tokens carry the optional claims `idtyp`, `xms_act_fct` and
  `xms_sub_fct`, which `internal/auth/entra.go` uses to tell an agent identity's token
  from a developer's.
- The CLI and agent applications register `http://127.0.0.1` and `http://localhost` as
  redirect URIs; the CLI uses `http://127.0.0.1:<port>`.

`rate_limits`: `requests_per_minute` and `max_concurrent_runs` are per caller.
`workspace_max_concurrent_runs` (default 10) is each runner job's maximum concurrent
executions. `service_max_concurrent_per_workspace` (default 3) caps unfinished
service-caller runs in one workspace and must be below `workspace_max_concurrent_runs`,
so interactive runs always have room.

## Shared state containers

Two workspaces may share a container under different prefixes. Each plan identity gets
Storage Blob Data Reader on the container with an ABAC condition: reads only blob paths
under its prefix, and lists only with a request prefix under it (`tofu init` lists
blobs; docs/spikes/azure-readonly-plan.md). Locations that overlap (same container and
one prefix starts with the other; no prefix means the whole container) are refused at
plan time, by the root and again by each workspace module. A prefix like `team` also
covers `team-b/`, so end prefixes with `/`. `workspace_identities.*.state_access` shows
each grant and its condition.

## Plan policy

`plan_policy_bundle = { source = "starter", blocking = false }`. `blocking = true` makes
a policy failure fail the run (`SPECPLAN_PLAN_POLICY_BLOCKING` on every runner job).
`source = "starter"` is the policy built into the runner image. To use your own policy
without building an image, pack its `.rego` files and name the archive:

```bash
COPYFILE_DISABLE=1 tar -czf plan-policy.tar.gz -C my-policy .
sha256sum plan-policy.tar.gz
```

On macOS, `COPYFILE_DISABLE=1` keeps `tar` from adding an AppleDouble file (`._<name>`)
for each file with extended attributes; runners refuse an archive that has one.

```hcl
plan_policy_bundle = {
  source   = "archive"
  archive  = { path = "plan-policy.tar.gz", sha256 = "<64 hex digits>" }
  blocking = true
}
```

The root refuses a missing file, a missing or malformed `sha256`, or one that doesn't
match the file. It uploads the archive to the platform container as
`policy/plan-policy.tar.gz` (outside every workspace prefix and the retention rule), and
gives the deployer a role that can read, write, and delete that one blob and nothing
else. Every runner job gets `SPECPLAN_PLAN_POLICY_ARCHIVE` and
`SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256`, and its identity a read of exactly that blob (no
list, no write). The runner checks the digest before it unpacks the archive; see
[docs/operations.md](../../docs/operations.md#the-plan-policy) for what it accepts and what
happens when the archive can't be used.

## Images in a private registry

The default images are public. To run images you built, push them to an Azure Container
Registry in this subscription (Basic is enough; 0.1666 USD a day) and set:

```hcl
images = {
  planapi = "<name>.azurecr.io/planapi@sha256:<digest>"
  runner  = "<name>.azurecr.io/runner@sha256:<digest>"
}
image_registry = {
  server = "<name>.azurecr.io"
  id     = "/subscriptions/<id>/resourceGroups/<rg>/providers/Microsoft.ContainerRegistry/registries/<name>"
}
```

The API's identity and each workspace's identity get AcrPull (pull only) on that registry;
no registry password or admin user is used. The root doesn't create the registry or copy
images.

## Image mirror

`image_mirror = true` is the other way to pull through a registry in your subscription,
without pushing anything: the root creates an Azure Container Registry (Basic, no admin
user) with an **artifact cache** rule per image (`mirror/planapi`, `mirror/runner`), and
the API and runner jobs pull `<registry>.azurecr.io/mirror/<image>@<same digest>` with
their managed identities (AcrPull). The registry fetches an image from upstream on the
first pull and keeps it, so the platform keeps running if the upstream image is deleted
or unreachable once it has been pulled.

```hcl
image_mirror = true
images = {
  planapi = "ghcr.io/<owner>/speculative-plans-gcp-azure/planapi@sha256:<digest>"
  runner  = "ghcr.io/<owner>/speculative-plans-gcp-azure/runner@sha256:<digest>"
}
```

How it relates to `image_registry`:

| | `image_registry` | `image_mirror` |
|---|---|---|
| Registry | yours, already exists | created by the root |
| Images get there | you push them | pulled from upstream on first use |
| `images` point at | your registry | the public upstream; the root rewrites them |
| Pull identity | API and workspace identities, AcrPull | the same |

They are alternatives: setting both is refused at plan time, and so are mirror images
that are already in an Azure Container Registry. The mirror stores no upstream
credentials, so the images must come from a registry ACR's artifact cache reads
anonymously: `mcr.microsoft.com`, `ghcr.io`, `quay.io`, `public.ecr.aws`,
`registry.k8s.io`, `gcr.io`, `nvcr.io`, or `registry.access.redhat.com`. Docker Hub
needs a credential set and is refused; push those images to your own registry instead.
The deployer needs the `Microsoft.ContainerRegistry` rights preflight lists (Owner has
them), and the root registers that resource provider only when the mirror is on.

**Fixed cost: about 5.07 USD a month** (ACR Basic, 0.1666 USD a day, with 10 GB of
storage included; Azure retail prices for eastus, November 2026). It is the only fixed
charge of the minimal profile and is off by default. That the cache serves the images to
Container Apps has not been tested on a real deployment yet.

## What the minimal profile does and does not do

- No custom network: the API, storage, and Key Vault are reachable from the internet and
  accept Entra ID identities only (storage account keys are off). `api_allowed_cidrs`
  limits who can reach the API at no extra cost; the sweep's Logic App, which calls the API,
  is let through by its region's Logic Apps outbound addresses.
- **No egress allowlist for runners.** This is one of the four documented exceptions to Principle III's egress rule, and the
  widest:
  any egress control needs a custom network with a fixed monthly cost. Runner egress is
  limited instead by the source check, mirror-only providers, and the module-source
  allowlist. Use the hardened profile (below) for an egress allowlist;
  `catalog.egress_destinations` is refused on minimal, since nothing would enforce it.
- Idle cost: near zero. Container Apps on Consumption cost nothing while idle. On a
  two-workspace deploy each workspace's job scaler read its queue every 15 s (about 172,800
  calls a month; computed from list prices read 2026-11-19, about 0.07 USD a month), and the access-log rows for those reads add
  about 0.25 GB a month to Log Analytics, which is free up to 5 GB a month per billing
  account and 2.30 USD/GB after. Storage capacity is a few cents. `image_mirror` adds
  about 5.07 USD a month. The sweep trigger (a Logic App) is about 0.05 USD a month.
- Logs go to two workspaces with their own daily caps: `log-<name>`
  (`log_daily_cap_gb`, 30 days) for everything, and `log-<name>-audit`
  (`audit_log_daily_cap_gb`, `retention.audit_days`, 365 by default), whose ingestion
  rule keeps only the API's audit lines. A flood of runner, API, or access logs can fill
  the first cap but never stops the audit copy. Keeping a year of audit lines costs
  cents a month (0.10 USD per GB a month past the first 31 days).

## Limits found while building it

- A new subscription allows **one** Container Apps environment in total. The platform needs
  exactly one; preflight warns if the subscription already has one.
- Destroying the environment takes about 25 minutes.
- `destroy` removes the three Entra applications, but Entra keeps deleted applications in
  its deleted items for 30 days, where they can be restored. To remove them for good:
  `az rest -m delete -u https://graph.microsoft.com/v1.0/directory/deletedItems/<object id>`.
  On minimal, the Key Vault (purge protection off) and the Log Analytics workspaces are
  deleted permanently. On hardened, `destroy` is refused until you remove the delete locks
  on the audit workspace and the `records` table (see
  [Destroy](../../docs/deploy-azure.md#destroy)); the workspaces then stay soft-deleted for
  14 days and the vault for 90.
- State storage accounts named in `workspaces` must exist in this subscription at plan time
  (the root looks them up to grant read roles), unless the location names another
  subscription in `subscription_id`. The sample estate's account is the exception: the
  root creates it first. For a location in another subscription of the same tenant, this
  root grants nothing and lists it in `crosssub_inputs`; that subscription's owner grants
  it with [deploy/crosssub/azure-state](../crosssub/azure-state), which has not run on a
  real deployment (the test tenant has one subscription). A hand-made grant for an
  unregistered location would not help, because the runner refuses state whose location
  isn't registered for its workspace.
- `run_timeout_minutes` is a whole number from 5 to 120, the same range as on GCP.
- Third-party credential variable names are UPPER_CASE or `TF_VAR_<variable name>` (any
  case); names the runner refuses to pass to the tools (`TF_LOG*`, `TF_CLI_ARGS*`, `TG_*`,
  `GIT_*`, `HOME`, `PATH`, proxies, and the rest of `internal/runner/lockdown.go`) are
  refused at plan time, and so are, in any case, the names that configure cloud
  authentication (`ARM_*`, `AZURE_*`, `MSI_*`, `IMDS_*`, `IDENTITY_*`, `GOOGLE_*`,
  `GCLOUD_*`, `CLOUDSDK_*`, `GCE_*`, `AWS_*`, `ACTIONS_ID_TOKEN_*`, `SYSTEM_OIDC*`,
  `SYSTEM_ACCESSTOKEN`), which only the platform's own federation sets. The list is the
  runner's (`ForbiddenCredential`); see [Third-party credentials](../../docs/operations.md#third-party-credentials).
  A credential mapped to a `TF_VAR_` name is accepted with a plan-time warning: any
  developer of the workspace can read it in plan output.
- A read scope that is the platform's resource group is refused; one that contains it (the
  platform's subscription) gets a custom reader without the actions that read the platform's
  logs, log keys, and run history, instead of built-in Reader
  ([modules/azure-workspace](../../modules/azure-workspace/README.md#read-scopes-and-the-platforms-resource-group)).
- On the hardened profile, the plan checks that `hardened.proxy_vm_size` is offered to the
  subscription in the region and has free vCPU quota, and otherwise names the family, how
  to ask for quota, and the cheapest size with quota and its cost.
- A state location in the platform's own storage account, or in any account named like it
  (the first 12 letters and digits of `name`, then 6 more), is refused.
- Settings the root would otherwise drop are refused: `extra_read_actions` in a workspace
  with no `read_scopes`, and `module_source_allowlist` (use `catalog.module_sources`).
- `catalog.egress_destinations` (hardened profile) are exact, lowercase host names; wildcards
  are refused.

## The sample estate

The sample estate is off by default: it makes the deployer an apply identity that can write
sample state, and a default deploy creates nothing that can write state (Principle I). With
`deploy_sample_estate = true` the root also applies
[modules/sample-estate-azure](../../modules/sample-estate-azure) and adds its workspaces
`payments-dev` and `network-prod` to `workspaces`:

| Workspace | State | Read scope | Developers |
|---|---|---|---|
| `payments-dev` | `st<name>state<hex>/tfstate`, prefix `payments-dev/` | the workload group `rg-<name>-estate-workload` | `admins` |
| `network-prod` | the same container, prefix `network-prod/` | none | `admins` |

`payments-dev` maps `TF_VAR_DB_PASSWORD` to the Key Vault secret `payments-db-password`,
created without a value; the root generates no planted secret, so its state holds no secret
value. A workspace of your own may not be called `payments-dev` or `network-prod` while the
sample is on. The deployer may apply the units (Storage Blob Data Contributor on the state
container, Contributor on the workload group). Every name is derived from the subscription
and `name`, so it is known at plan time; the sample workspaces' modules wait for the state
account (plus 30 s) before looking it up, and your own workspaces don't depend on the
estate. No fixed charge: cents a month of storage and access logs, plus the two
workspaces' polling.

The `sample_estate` output names the units (`examples/sample-estate/azure/live`), the
`substitutions` to make in a copy, the state account, the apply identity, both workspaces
with their plan identities, and the vault and secret to set; the steps are in
[docs/deploy-azure.md](../../docs/deploy-azure.md#the-sample-estate).

The conformance suite's test issuer and callers (the module's `conformance = true`) are not
created here: their object IDs exist only after they are created, and the root keys callers
and assignment records by principal. The suite uses its own estate root,
[examples/sample-estate/azure](../../examples/sample-estate/azure/main.tf), beside a
deployment with `deploy_sample_estate = false`.

It is for evaluation. If the deployer is also one of the `admins` (or a developer), it is a
platform caller that can write state, which the conformance suite's permission check
reports; the plan warns about it (check `sample_estate_deployer_is_not_a_caller`). Take the
deployer out of the callers before running the suite. Leave it off for a deployment you
keep. Destroy the units' resources before the estate.

## The hardened profile

`profile = "hardened"` with `hardened = { operator_cidrs = [...] }` adds
`modules/azure-hardened`: the environment on its own subnet, every outbound connection
through a proxy VM that allows only TCP 443 to allowlisted host names (checked by TLS server
name), Storage and Key Vault service endpoints, and firewalls on the platform storage account
(the subnet and `operator_cidrs`) and Key Vault (the subnet only). Apply from an address in
`operator_cidrs`: Terraform writes registry records through the storage data plane. Idle cost
is about 30 USD a month with the default proxy size, almost all of it the environment's load
balancer and public IP and the VM. See docs/deploy-azure.md and
docs/spikes/azure-hardened.md.

## Warm runner

`workspaces.<name>.warm_runner = true` keeps one runner replica of that workspace waiting
(a Container App, `modules/azure-workspace/warm.tf`), so a run starts without the job's
container start; the job stays the fallback. It is the minimal profile's only per-workspace
fixed charge, about 23.65 USD a month at Container Apps' idle rate in East US and up to
78.84 USD at the active rate; the `warm_runners` output lists each one with its cost. See
[docs/deploy-azure.md](../../docs/deploy-azure.md#the-warm-runner).

## Not available yet

A `plan_policy_bundle.source` other than `starter` or `archive` is refused at plan time.

## State

Local state is for trying the platform out. See `versions.tf` for a remote backend block.
The state holds no secret values.
