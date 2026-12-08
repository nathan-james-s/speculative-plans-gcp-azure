# Deploy on GCP

The GCP host runs the Plan API as a Cloud Run service and each workspace's runner as a Cloud
Run job, in one project. This page covers a first deployment with the `minimal` profile,
from an empty project to a first plan, and how to remove it again. For a long-lived
deployment, read [deploy-production.md](deploy-production.md) as well.

This page is for the person who deploys the platform, who needs Owner on the project. Read
the [README](../README.md) first: it defines unit, workspace, plan identity, host, and
caller, and shows how a run goes. After the first plan, [operations.md](operations.md)
covers adding workspaces and credentials.

The root, meaning the Terraform configuration you apply, is [`deploy/gcp`](../deploy/gcp).
Its own README has more detail on egress and on what destroy leaves behind.

## What you get

| Piece | What it is |
|---|---|
| Firestore database `<name>-records` (Native mode) | Workspaces, assignments, runs, audit. Only the API can use it, through an IAM condition on this database. On the hardened profile it has delete protection ([Destroy](#destroy)). |
| Bucket `<name>-platform-<hex>` | Uploaded content, run inputs, run output. Uniform access, public access prevention, no soft delete, deleted after `retention.output_days`. Project viewers are removed from its legacy reader roles. |
| Cloud Run service `<name>-api` | The Plan API. Scales from 0 to `api_max_instances`. It checks every token itself, so Cloud Run's own invoker check is off. |
| Per workspace | A service account (the read-only plan identity) and a Cloud Run job `<name>-ws-<workspace>` with `max_retries = 0`. The API may only start that job with overrides. |
| Network | VPC `<name>-vpc`, subnet `<name>-runners` with flow logs, two firewall rules, a private DNS zone for `googleapis.com`. |
| Access logs | Data Access audit logs for Cloud Storage, Secret Manager, and Firestore (the record store) in the project. |
| Audit log copy | A log sink `<name>-audit` that routes only the Plan API's audit lines to a log bucket of their own, `<name>-audit-<hex>`, kept `retention.audit_days`. No platform identity holds a Logging role. |
| Request-log exclusion | With `exclude_api_request_logs` (on by default): an exclusion `<name>-api-requests` that keeps Cloud Run's request logs of the API below status 500 out of `_Default`. The API logs each request itself. |
| Sweep trigger | A Cloud Scheduler job `<name>-sweep` that calls the API's `POST /internal/sweep` every 15 minutes as the service account `<name>-sweep`, which holds no role and has no key. The sweep finishes runs nobody read and prunes old records while the API is scaled to zero. |
| Secrets | One Secret Manager secret, with no version, per name in `third_party_credentials`. |
| Image mirror | Only with `image_mirror`: one Artifact Registry remote repository per upstream registry. |
| Warm runner | Only for a workspace with `warm_runner`: a Cloud Run worker pool `<name>-wp-<workspace>` with one waiting runner, and a Pub/Sub topic and subscription; a fixed monthly charge. See [The warm runner](#the-warm-runner). |

[`modules/gcp-platform/README.md`](../modules/gcp-platform/README.md) lists the shared
resources in more detail.

The root also enables the APIs it needs and removes the automatic Editor role from the
project's default compute service account (`deprivilege_default_service_accounts`, on by
default; not restored on destroy).

Every permission a plan identity holds is granted in
[`modules/gcp-workspace/main.tf`](../modules/gcp-workspace/main.tf), and, with a warm runner,
its subscriber role on its own warm subscription in
[`warm.tf`](../modules/gcp-workspace/warm.tf) beside it.

## Required rights

- **`roles/owner` on the project**, and nothing above it: no organization, folder, or
  billing-account role.
- A **billing account linked** to the project.
- The **Service Usage** and **Cloud Resource Manager** APIs **already enabled**. The
  preflight (the root's checks of the project and the deployer, which run at plan time)
  reads the project through them, so it cannot enable them itself; Terraform
  enables every other API. Whether a new project has them on has not been checked, so if
  the plan reports either as disabled (or fails reading the project with an "API has not
  been used in project" error), enable both once and plan again:

  ```bash
  gcloud services enable serviceusage.googleapis.com cloudresourcemanager.googleapis.com \
    --project <project>
  ```

  or enable them under **APIs & Services** in the console.

The preflight ([`deploy/gcp/preflight.tf`](../deploy/gcp/preflight.tf)) checks all three at
plan time and names what is missing. It looks for a direct `roles/owner` binding for the
deployer's email; if you hold Owner through a group, it cannot see it, so set
`preflight_owner_via_group = true`.

**The hardened profile with `hardened.restrict_platform_storage = true`** (an opt-in, off by
default) also needs **`roles/storage.admin`** for the deployer (or a custom role with
`storage.buckets.setIpFilter` and `storage.buckets.getIpFilter`): Owner does not include
them, and setting the bucket's IP filter fails without them. The preflight checks for a
direct binding and names the role; `preflight_owner_via_group = true` skips that check too.
The default hardened profile needs Owner only.

Registering a state location in a bucket, or a read scope in another project, also needs
the right to set IAM there, because the root creates the grants. See
[deploy-production.md](deploy-production.md#state-in-other-subscriptions-or-projects).

## Before you start

- **Tools.** Terraform 1.13 or later, or OpenTofu 1.13 or later
  ([why](decisions.md#one-terraform-and-opentofu-floor)); Go 1.27 to build the `iac` CLI;
  Docker to build images; the Google Cloud CLI (`gcloud`).
- **Images.** The default images are public Google sample images that prove the
  infrastructure deploys but do not run plans; the `images_are_placeholders` output says
  `true` while they are in use. Set `images` to the digests of a release: on GCP they
  need `image_mirror = true`, because Cloud Run cannot pull from `ghcr.io`
  ([releases.md](releases.md)). Or build the images and push them to Artifact Registry
  (next section).
- **State buckets** need uniform bucket-level access, because a workspace's access to a
  prefix is a managed folder. If anything in the bucket's project holds `roles/viewer`,
  remove the `projectViewer` members from the bucket's `roles/storage.legacyBucketReader`
  and `roles/storage.legacyObjectReader`, or every project viewer can read that state.
- **Time.** A fresh apply with the sample estate took 5 min 50 s for 75 resources, and
  6 min 46 s to about 7 min 20 s for 88 or 89 once the audit log copy and the sweep trigger
  were added. From an empty registry to a first plan took 12 minutes of commands
  ([validation.md](validation.md#gcp-host)).
  About four minutes of that is waiting for IAM grants to apply everywhere: two minutes
  before the API starts and two minutes after each workspace's grants (in parallel), so
  the API answers correctly from its first request and a run started right after the
  apply finds its grants. Without the wait the API answered 500 for a minute or two after
  a fresh apply.

## Images

The release workflow builds, scans, attests, and signs both images on a version tag
([releases.md](releases.md)); the first release, `v0.1.0`, is a pre-release, and no real
deployment has run its images yet. To build them yourself instead, push them to an Artifact
Registry repository in the same project. Cloud Run pulls with its own service agent, which can read every repository in its
project, so no platform identity needs a registry role. The two images are about 0.36 GB,
inside the 0.5 GiB free storage.

```bash
# from the repository root, signed in to gcloud as the deployer
gcloud artifacts repositories create specplan --repository-format=docker \
  --location=us-central1 --labels=app=specplan --project <project>
gcloud auth configure-docker us-central1-docker.pkg.dev

make images REGISTRY=us-central1-docker.pkg.dev/<project>/specplan TAG=<tag>
for i in planapi runner; do
  docker push us-central1-docker.pkg.dev/<project>/specplan/$i:<tag>
  gcloud artifacts docker images describe \
    us-central1-docker.pkg.dev/<project>/specplan/$i:<tag> \
    --format='value(image_summary.digest)'
done
```

`make images` builds for `linux/amd64` with the tool versions in `versions.env`, and tags
the images with `REGISTRY` (`TAG` defaults to `dev`). Always set `REGISTRY` to your own
repository: without it the images are tagged `localhost/specplan/planapi` and
`localhost/specplan/runner`, which name no one's registry.

Then set, by digest:

```hcl
images = {
  planapi = "us-central1-docker.pkg.dev/<project>/specplan/planapi@sha256:<digest>"
  runner  = "us-central1-docker.pkg.dev/<project>/specplan/runner@sha256:<digest>"
}
```

The runner starts as root and runs the tools as a separate non-root user. It refuses to start
as root unless `SPECPLAN_TOOL_UID` and `SPECPLAN_TOOL_GID` name that user (both non-zero), so
untrusted tools never run as root. The image `make images` builds sets them
(`images/runner/Dockerfile`); a runner image of your own must set them too.

A repository in another project would need `roles/artifactregistry.reader` there for this
project's Cloud Run service agent
(`service-<project number>@serverless-robot-prod.iam.gserviceaccount.com`). That case has
not been tried.

### The image mirror

Once images are published in a public registry, `image_mirror = true` pulls them through
Artifact Registry in this project without pushing anything. The root creates one **remote
repository** per upstream registry (`<name>-mirror-ghcr-io` for `ghcr.io`), and the API
service and every job run
`<region>-docker.pkg.dev/<project>/<repository>/<upstream path>@<same digest>`. The
repository fetches each image from upstream on first pull and keeps it, so the platform
keeps running if the upstream image is later deleted or unreachable.

```hcl
image_mirror = true
images = {
  planapi = "ghcr.io/<owner>/<repository>/planapi@sha256:<digest>"
  runner  = "ghcr.io/<owner>/<repository>/runner@sha256:<digest>"
}
```

No upstream credentials are stored, so the upstream must allow anonymous pulls (Docker Hub
uses Artifact Registry's Docker Hub preset, with Docker Hub's anonymous rate limits). Images
already in Artifact Registry or `gcr.io` are refused: Cloud Run pulls those directly.
Without `image_mirror`, the root refuses at plan time an image on any registry Cloud Run
can't pull from (anything but Artifact Registry, `gcr.io`, and Docker Hub, for example
`ghcr.io`), instead of failing late in the apply (checked on a real deployment: nothing was
applied). There
is no `image_registry` setting on GCP, because an Artifact Registry repository in the
project needs no grant.

No fixed charge; see [cost.md](cost.md#image-mirror). **Validated offline only:**
`modules/gcp-platform/tests/` and `deploy/gcp/tests/` cover it with mocked providers, but it
has never been deployed, so whether the remote repository serves the images to Cloud Run is
not tested.

## Variables

Copy [`deploy/gcp/example.tfvars`](../deploy/gcp/example.tfvars) to `terraform.tfvars`.
The example holds placeholder entries: a state bucket, a read scope, a third-party
credential, a GitHub repository, and a service caller. Replace each with your own or delete
it before you apply, because the root creates grants and records for every entry. It leaves
`images` commented out, so set `images` as well.

| Variable | Default | What it does |
|---|---|---|
| `project_id` | required | The project to deploy into. |
| `region` | required | For example `us-central1`. |
| `name` | `specplan` | Prefix for resource names: 3 to 16 lowercase letters, digits, and single hyphens, starting with a letter (the same rule as the Azure root). |
| `profile` | `minimal` | `hardened` adds an egress proxy for names in `catalog.egress_destinations` and protects audit data from `destroy`, and can limit the platform bucket to the platform's network. See [The hardened profile](#the-hardened-profile). |
| `hardened` | `{}` | Hardened profile only: `restrict_platform_storage` (`false`; an opt-in that needs `roles/storage.admin` and has not run on a real deployment), `storage_allowed_cidrs` (`[]`, required while `restrict_platform_storage` is on and refused while it is off), `protect_audit_data` (`true`; see [Destroy](#destroy)), `proxy_machine_type` (`e2-micro`), `proxy_zone` (`<region>-a`). Refused on the minimal profile. |
| `images` | placeholders | `{ planapi, runner }`, each `<registry>/<path>@sha256:<digest>`. |
| `image_mirror` | `false` | Pull the images through Artifact Registry remote repositories. See [The image mirror](#the-image-mirror). |
| `oauth_client_id`, `oauth_client_secret` | `""` | Optional Desktop OAuth client for developer sign-in, and its secret. See [Sign-in options](#sign-in-options). |
| `admins` | `[]` | `google:<email>` principals, lowercase, who can see every run. `entra:` principals are refused on this host: it trusts no Entra issuer, so no token could ever become one. |
| `workspaces` | `{}` | Map of workspace name to its settings; see below. |
| `catalog` | see below | The approved catalog, the list of what units may use: `providers`, `module_sources`, `data_http_hosts`, `env_allowlist`, `data_source_allowlist` (`[]`; see below). `egress_destinations`: on the hardened profile, exact lowercase host names runners may reach on TCP 443 besides Google APIs (no wildcard, IP address, or port); on the minimal profile it must stay empty, because nothing would enforce it. |
| `trusted_github_repositories` | `[]` | GitHub Actions callers (cloud agents): `{ owner_id, repository_id, workspace, operations }`; see [Callers](#callers). |
| `service_callers` | `[]` | `{ principal, workspace, operations, runs_per_hour, max_concurrent }`; see [Callers](#callers). |
| `rate_limits` | see [Callers](#callers) | `requests_per_minute` (120) and `max_concurrent_runs` (10) per caller; `service_max_concurrent_per_workspace` (3), unfinished service-caller runs per workspace; `workspace_max_concurrent_runs` (10, at most 100), which the service cap must stay below. |
| `retention` | 30 days output, 365 days audit | `output_days` (at least 1): run output and uploads are deleted by a bucket lifecycle rule, and the API prunes old run records. `audit_days` (30 to 730, at least `output_days`): audit records, and the audit log bucket's retention. |
| `plan_policy_bundle` | `{ source = "starter", blocking = false }` | `blocking = true` makes a failing plan policy deny the run. `source` is `starter`, the policy in the runner image, or `archive`, your own policy as a digest-pinned archive ([operations.md](operations.md#the-plan-policy)); any other value is refused. |
| `tags` | `{}` | Labels on every resource; `app = "specplan"` and `managed-by = "terraform"` are always set. GCP label rules apply (lowercase). |
| `api_max_instances` | `5` | Upper bound on API instances, 1 to 30 (the same range as the Azure root). |
| `deprivilege_default_service_accounts` | `true` | Remove Editor from the default compute service account. |
| `preflight_owner_via_group` | `false` | Skip the direct-Owner check when Owner comes through a group. |
| `deploy_sample_estate` | `false` | Adds the sample estate and its workspaces `payments-dev` and `network-prod`; see [The sample estate](#the-sample-estate). Off by default because its stand-in apply identity can write the sample state; turn it on in a scratch project only. |
| `sample_estate_warm_runner` | `false` | With `deploy_sample_estate`: the warm runner for `payments-dev`, as the warm runner tests of the conformance suite (the repository's tests that attack a live deployment, `make conformance-gcp`) need; refused without the sample estate. See [The warm runner](#the-warm-runner). |
| `allow_gcloud_sign_in` | `true` | Accept developers' gcloud identity tokens. With `oauth_client_id` set and this left `true`, both are accepted; set `false`, with `oauth_client_id`, to accept only tokens issued to your own OAuth client. See [Sign-in options](#sign-in-options). |
| `budget` | `null` | Refused unless `null`: a budget needs billing-account rights, which the root never asks for. Create one in Cloud Billing (Budgets & alerts), scoped to the project. |
| `log_daily_cap_gb` | `1` | Refused unless left at 1: Cloud Logging has no ingestion cap a project can set. What the root does instead is `exclude_api_request_logs` and the separate audit log bucket; watch the project's ingestion metric, or create a budget in Cloud Billing. |
| `exclude_api_request_logs` | `true` | Keep Cloud Run's request logs of the API (status below 500) out of `_Default`: anyone on the internet can make the API log a request, and the API writes its own line for each. Audit lines are never excluded. |
| `azure_state` | `null` | `{ tenant_id, subscription_id, client_ids }`: plan units whose state is in Azure Blob Storage. Refused unless `profile = "hardened"`; see [State in Azure](#state-in-azure). |

A workspace:

```hcl
workspaces = {
  payments-dev = {
    state_locations = [
      # A prefix is empty (the whole bucket) or ends in "/", for gcs and azurerm alike.
      { backend = "gcs", bucket = "<state bucket>", prefix = "payments-dev/" },
    ]
    read_scopes             = ["<project id>"]          # project IDs the plan identity may read
    developers              = ["google:dev@example.com"] # lowercase
    third_party_credentials = {}                         # ENV_VAR_NAME or TF_VAR_<name> = "secret-id"; see below
    extra_read_actions      = []                         # allowlist: get, list, getIamPolicy; see operations.md
    run_timeout_minutes     = 30                         # whole minutes, 5 to 120 (60 with azurerm state)
    warm_runner             = false                      # a runner kept waiting; see "The warm runner"
  }
}
```

A workspace name is 3 to 40 lowercase letters, digits, and hyphens, and a workspace needs at
least one state location. `warm_runner_size` (`{ cpu, memory }`, by default 1 vCPU and
`1Gi`) sets the warm runner's size.
`module_source_allowlist` must stay empty: nothing enforces a per-workspace list, so the
root refuses it. Put module sources in `catalog.module_sources`. An `azurerm` state location
(`{ backend = "azurerm", account, container, prefix }`) is refused unless `azure_state` is
set. The root checks names, overlapping locations, principal formats, one
assignment per principal and workspace, and credential variable names at plan time, and
refuses a setting the deployment would ignore rather than accepting it. It also refuses:

- a state location prefix that is neither empty nor ends in `/`, for `gcs` and `azurerm`
  locations alike: `team` would also cover `team-b/`;
- a state location in the platform's own bucket (`<name>-platform-<8 hex digits>`), which
  would let the workspace's runner read other runs' inputs and output;
- a credential variable that would give the tools another cloud identity or tell them where
  to find one: in any case, any name starting with `GOOGLE_`, `GCLOUD_`, `CLOUDSDK_`,
  `GCE_`, `ARM_`, `AZURE_`, `MSI_`, `IMDS_`, `IDENTITY_`, `AWS_`, `ACTIONS_ID_TOKEN_`, or
  `SYSTEM_OIDC`, and `SYSTEM_ACCESSTOKEN`, as well as the names that change how the tools
  run ([Third-party credentials](operations.md#third-party-credentials) has the full list,
  which is the runner's). Only the platform's own federation sets those; a runner plans as
  its workspace's identity only;
- `read_scopes` entries that are not project IDs (project numbers and `projects/...` names
  are refused);
- `extra_read_actions` in a workspace with no `read_scopes`: they are granted only in the
  read scopes, so they would grant nothing.

**Credentials as `TF_VAR_` names.** A credential mapped to `TF_VAR_<name>` is accepted, but
**any developer of the workspace can read its value in plan output**: the unit's code
receives it as an input variable and can transform it (split it, reverse it, put it in a
resource name) before it reaches the output, where redaction recognizes only the exact
value and common encodings. The plan warns for each one (check `tf_var_credentials`). Map
a credential to the provider's own environment variable instead (for example
`MONGODB_ATLAS_PRIVATE_KEY`) wherever the provider reads one: that value never reaches HCL.
See [Third-party credentials](operations.md#third-party-credentials).

For each state location with a prefix, the root creates a managed folder in your bucket and
grants the plan identity `roles/storage.objectViewer` on it; with no prefix it grants that
role on the bucket. For each read scope it creates a custom role `<name>_rd_<workspace>`
with an explicit list of control-plane read permissions and grants it. The plan identity
never gets `roles/viewer`: that role reads every Firestore document in the project, and a
project viewer can read every object in a bucket that keeps its default policy
([spikes/gcp-readonly-plan.md](spikes/gcp-readonly-plan.md)).

**The catalog.** `catalog.providers` defaults to every provider in the runner image's
mirror: `hashicorp/azurerm`, `azuread`, `google`, `random`, `null`, `time`, and `http`. A
provider that is not listed is denied by the source check (the check of a unit's code that
the CLI runs before uploading and the runner runs again). Units must use exactly the
provider versions in the mirror (`images/runner/providers.hcl`), for example
`hashicorp/google` 8.12.0. The `login_config` output carries the catalog to the CLI, so its
local check approves the same providers.

`catalog.data_source_allowlist` (empty by default) names data source types the source
check refuses because they return the content of stored objects or secrets (for example
`google_storage_bucket_object_content` or `google_secret_manager_secret_version`). A type
named here is allowed for every caller of every workspace, so name one only when what it
reads is not secret to them. The API, every runner, and the CLI's local check get the same
list. `terraform_remote_state` and `external` are refused here: their own rules always
apply. See [decisions.md](decisions.md#data-sources-that-read-stored-content-or-secrets-are-refused).

### Callers

| Caller | Declared in | Principal | Operations |
|---|---|---|---|
| Developer | `workspaces.<name>.developers` | `google:<email>`, lowercase | `plan`, `drift`, `generate` |
| Admin | `admins` | `google:<email>` | sees every run |
| Cloud agent (GitHub Actions) | `trusted_github_repositories` | `github:<owner id>/<repository id>`, GitHub's numeric IDs without leading zeros | `plan` and/or `drift` |
| Service caller | `service_callers`, with `runs_per_hour` and `max_concurrent` | `google:<service account email>` | `plan` and/or `drift` |

- Find a repository's IDs with `gh api repos/<owner>/<repository> --jq '.owner.id, .id'`. A
  workflow requests its OIDC token with the API URL (`api_url`) as audience.
- Service callers send a Google-signed ID token whose audience is the API URL. Together,
  they get at most `rate_limits.service_max_concurrent_per_workspace` unfinished runs in one
  workspace, so scheduled work leaves room for interactive plans. GCP has no per-job cap on
  concurrent executions (the API starts each run as its own execution), so
  `workspace_max_concurrent_runs` is only checked to be above the service cap; Cloud Run's
  regional job quotas still apply.
- `github:` principals are always cloud agents and can never be developers or admins.
  `entra:` and `entra:agent:` principals are refused on this host, which trusts no Entra
  issuer. A principal has one assignment per workspace.
- A **scheduled** GitHub Actions workflow (a nightly drift check, say) is a cloud agent too,
  by design: it gets the per-caller limits, not a service caller's quota or the shared
  service pool. To put scheduled work under a quota, run it as a service caller with a cloud
  workload identity. See [decisions.md](decisions.md#scheduled-github-actions-jobs-are-cloud-agents).

**Tested how:** a service caller (a service account with `drift` in one workspace) called a
GCP deployment with a Google ID token for the API URL and ran drift checks
([validation-gcp.md](validation-gcp.md#audit-copy-sweep-trigger-sign-in-switch-drift-and-generate-2026-11-21)).
On 2026-11-26 a service caller running `examples/drift-scheduler` in a Cloud Run job was
refused by its hourly quota on the third check, and a real GitHub Actions job of a trusted
repository planned as a cloud agent and was refused another workspace and `generate`
([validation-gcp.md](validation-gcp.md#run-of-2026-11-26)). `deploy/gcp/tests/` checks the
assignments offline.

## Deploy

```bash
cd deploy/gcp
cp example.tfvars terraform.tfvars   # then edit
gcloud auth application-default login   # or GOOGLE_APPLICATION_CREDENTIALS for a service account
tofu init                               # or: terraform init
tofu apply
```

Use one tool per checkout. `tofu init` and `terraform init` each rewrite
`.terraform.lock.hcl` for their own registry, so after switching tools run `init` again.

Outputs:

| Output | Use |
|---|---|
| `api_url` | The Plan API's URL, `https://<name>-api-<project number>.<region>.run.app`. |
| `login_config` | What `iac login` needs: host, API URL, project, OAuth client ID (and its secret when set), which sign-in applies, and the approved `catalog`. **Sensitive**: `apply` does not print it; read it with `tofu output -json login_config` (or `terraform output -json`). |
| `workspace_identities` | Per workspace: `service_account`, `member`, `unique_id`, `job`. |
| `images_are_placeholders` | `true` while the placeholder images are deployed. |
| `crosscloud_inputs` | The input of [`deploy/crosscloud/gcp-host-azure-state`](../deploy/crosscloud/gcp-host-azure-state): the deployment's name, `azure_state`, and each workspace with `azurerm` state (its service account's unique ID and its locations). |
| `sample_estate` | With `deploy_sample_estate`: the units' path, the placeholders to replace, the bucket, the apply identity, both sample workspaces, the planted secret, and the test callers. Otherwise `null`. |
| `warm_runners` | `null` unless a workspace has `warm_runner` on; then per workspace the warm instance's `kind` (`cloud_run_worker_pool`), `name`, `topic`, `subscription`, and `fixed_monthly_cost`. |
| `estimated_idle_cost` | A one-line note, which names the warm runners and their cost when there are any; see [cost.md](cost.md). |
| `integration_test_env` | Settings for the GCP integration test in `internal/cloud/gcp`. |

## The sample estate

`deploy_sample_estate = true` (off by default) adds
[modules/sample-estate-gcp](../modules/sample-estate-gcp): a state bucket
`<project>-<name>-sample-state` with uniform access and versioning, a stand-in apply
identity that plays your CI/CD, three conformance test callers with no role, and two
workspaces that share the bucket:

| Workspace | State prefix | Developers |
|---|---|---|
| `payments-dev` | `payments-dev/` | `admins`, test callers `caller` and `other` |
| `network-prod` | `network-prod/` | `admins`, test caller `other` |

`payments-dev` loads `TF_VAR_DB_PASSWORD` from the secret `<name>-sample-db-password`,
created without a value. The deployer may act as the apply identity and the test
callers. The units are in [examples/sample-estate/gcp](../examples/sample-estate/gcp);
its README shows how to apply them and plan. `make conformance-gcp` uses all of it
([validation-gcp.md](validation-gcp.md)). A workspace of your own can't be named
`payments-dev` or `network-prod` while the sample is on.

## After apply

Add each third-party credential's value. The root creates the secret with no version and
never sees the value:

```bash
gcloud secrets versions add <secret id> --data-file=<path> --project <project>
```

## Sign-in options

The GCP host has two ways for developers to sign in. Both are configured by the deployment;
the CLI reads which one applies from `login_config`.

| | Default: gcloud identity tokens | Optional: your own OAuth client |
|---|---|---|
| Setting | `oauth_client_id = ""` (and `allow_gcloud_sign_in = true`, the default) | `oauth_client_id = "<number>-<id>.apps.googleusercontent.com"`. Left at the default `allow_gcloud_sign_in = true`, both clients are accepted; `allow_gcloud_sign_in = false` removes gcloud's client |
| Console steps | None | Once: create an OAuth consent screen and a Desktop OAuth client in the Google Cloud console |
| How the CLI gets a token | Runs `gcloud auth print-identity-token` for the user's gcloud account and keeps no credential of its own | Browser sign-in with PKCE on a loopback redirect; the session is kept in a file next to the config file |
| Token audience | gcloud's own OAuth client, shared by every gcloud user | Your deployment's client only |
| Who can get a token the API accepts | Anyone with a Google account. The API still refuses everyone without an assignment | Anyone who can sign in to your client. The API still refuses everyone without an assignment |
| Replay | A developer's token is also good at any other service that accepts gcloud identity tokens, and theirs here, for the token's hour | Bound to your client; with `allow_gcloud_sign_in = false`, a gcloud token is refused |

Google describes the gcloud user token as development-grade because its audience is not
specific to one service: every gcloud user's token has the same audience, so a token sent to
one service that accepts gcloud tokens can be replayed to another. The default needs no
console step, which keeps the deploy to one apply. For real use, create the OAuth client and
set `allow_gcloud_sign_in = false`, so the API accepts developer tokens issued to your client
only (service callers' tokens, with the API URL as audience, are accepted either way). See
[decisions.md](decisions.md#gcp-gcloud-sign-in-is-the-zero-setup-default). Google's API for creating OAuth
clients was shut down and its replacement needs an organization, so the client cannot be
created by Terraform in a project without one.

Google's token endpoint requires the Desktop client's secret even with PKCE. Set it as
`oauth_client_secret` (it requires `oauth_client_id`); the root passes it to developers in
`login_config`, and `iac login --from` stores it in the CLI's config file (mode 0600).
`IAC_OAUTH_CLIENT_SECRET` overrides it. Google does not treat a Desktop client's secret as
confidential: it ships with every copy of an installed app, identifies the client, and proves
nothing on its own; PKCE protects the code exchange. Even so, `login_config` is a sensitive
output, and the value is in the deployment's Terraform state. It is the one value in that
state that a reader could call a secret, and it grants nothing without a Google sign-in by an
assigned user.

Service callers send a Google-signed ID token whose audience is the API URL; the API always
accepts that audience. For example, a service account can use
`gcloud auth print-identity-token --audiences=<api_url>` and pass the token in `IAC_TOKEN`.

> **Tested how:** the gcloud sign-in ran on real deployments: `iac login --from` with a
> service account as the gcloud account, then plans, in the GCP validation and deploy test
> ([validation-gcp.md](validation-gcp.md)). With `allow_gcloud_sign_in = false` a gcloud token
> was refused (401) while a service caller's token was accepted
> ([validation-gcp.md](validation-gcp.md#sign-in)). The OAuth-client flow is tested only
> against a fake identity provider in `internal/cli/login_test.go`; no real OAuth client has
> been tried.

## Sign in

```bash
# from the repository root
go build -o bin/ ./cmd/iac                                 # or: make build
(cd deploy/gcp && tofu output -json login_config) > login.json   # -json shows the sensitive output
gcloud auth login                                          # default sign-in only
bin/iac login --from login.json
bin/iac whoami
```

Put `bin/iac` on your `PATH`; the rest of this page calls it `iac`. `iac login --from` saves
the settings in `~/.config/iac/config.toml` (or `$IAC_CONFIG`) and writes the deployment's
approved catalog to `catalog.json` beside it for the CLI's local source check. `login.json`
is what you hand to developers; with `oauth_client_secret` set it contains that
(non-confidential) secret.

A local AI agent uses the same sign-in: `iac mcp` declares itself on each request, so its
runs are recorded as `local_agent`. `iac login --agent` is for the Azure host only. Agents
that can't run `iac` can follow runs through the API's `/mcp` endpoint with their own token.
See [mcp.md](mcp.md).

## First plan

A plan needs real images (the `images_are_placeholders` output is `false`), your
`google:<email>` among a workspace's `developers`, and a unit whose `gcs` backend is inside
one of that workspace's state locations. The CLI finds the workspace from the unit's state
location; if it can't, pass `--workspace <name>`.

```bash
cd <your repository>/<unit>
iac plan
```

Measured on GCP over seven plans on 2026-11-21: the CLI's "run accepted; waiting for the
runner" line 2.1 to 4.0 seconds after the command started, the runner's own first line 54.6
to 64.2 seconds after it, and the result 61.1 to 73.8 seconds after it. Almost all of the wait
is Cloud Run starting the job; drift checks and generate behaved the same
([validation-gcp.md](validation-gcp.md#time-to-the-first-progress-line-sc-002)). On a fresh
deployment on 2026-11-22, over sixteen runs: "run accepted" after 1.7 to 3.5 seconds, the
runner's first line after 66 to 86 seconds, the result after 79 to 101 seconds
([validation.md](validation.md#gcp-host)). Earlier runs
took 32.5 to 111.2 seconds to the runner's first line, with the runner's own work for a small
unit taking 12 to 17 seconds ([spikes/gcp-e2e-plan.md](spikes/gcp-e2e-plan.md)).

## The warm runner

Most of the wait before a plan's first line is Cloud Run starting the workspace's job. A
workspace can instead keep one runner waiting, so a run starts in seconds:

```hcl
workspaces = {
  payments-dev = {
    # ...
    warm_runner = true   # off by default; a fixed monthly charge, see below
  }
}
```

With the sample estate, `sample_estate_warm_runner = true` turns it on for `payments-dev`
(refused without `deploy_sample_estate`).

**What it adds, per workspace** ([`modules/gcp-workspace/warm.tf`](../modules/gcp-workspace/warm.tf)):

| Piece | What it is |
|---|---|
| Cloud Run worker pool `<name>-wp-<workspace>` | One instance of the runner image, manually scaled to 1, with the job's service account, image, environment, and network path, and its own size (`warm_runner_size`, by default 1 vCPU and 1 GiB; the job has 2 vCPU and 4 GiB): the same subnet, network tag and all-traffic egress, so the same firewall rules and private Google APIs path apply (and, on the hardened profile, the same proxy route). It has no ingress. Long names are shortened with a hash. |
| Pub/Sub topic and pull subscription `<name>-ws-<workspace>-warm` | The workspace's offer channel. The subscription has a 60 s ack deadline, keeps an offer 10 minutes, never expires, and has no dead-letter topic. |
| Two grants | The API: `roles/pubsub.publisher` on that topic only. The plan identity: `roles/pubsub.subscriber` on that subscription only. The API holds no role on the worker pool. |
| On the job | `SPECPLAN_RUN_CLAIM=true`. |
| Once per deployment | The Pub/Sub API is enabled, and the API's `SPECPLAN_STORES` gains `warm_topics` and `warm_workspaces`. |

With the switch off nothing of this exists and the plan is the same as without the
switch, which was checked by planning a deployment made without it.

On the hardened profile the worker pool has the job's subnet, network tag and all-traffic
egress, so its connections outside Google APIs go through the egress proxy like the job's:
on a real deployment its `data "http"` read of an allowlisted name answered, and a name
off the list got nothing (the proxy logged `status=502`), and its first line came 3.4 to
6.1 seconds after the command in six spaced plans
([validation-gcp.md](validation-gcp.md#hardened-profile-with-the-warm-runner-2026-11-24)).

**How a run goes.** The API starts the workspace's job as always (including its retries of
Cloud Run's quota refusals). Only once Cloud Run has accepted the execution does it
publish `{workspace, run_id}` to the workspace's topic, waiting at most 2 seconds; a
failed publish is logged and never fails the run. The waiting instance pulls the offer,
acknowledges it, checks that it names its own workspace, a well-formed run ID, and was
published less than the run time limit ago, and creates the run's claim object
(`ws/<workspace>/runs/<run>/out/claim`, create-if-absent). The job's execution starts about
a minute later, finds the claim taken, and exits 0 without reading the run. If the instance
is busy, starting, or gone, the job creates the claim first and runs the plan as before, and
the instance, which never reads a run it did not claim, keeps waiting. Each run is executed
once either way.

**One run per instance.** After its run the instance exits, and Cloud Run starts a new one
with a new filesystem and a new sandbox. Measured: a new instance within 2 to 3 seconds of
every exit, whatever the exit code; nothing written by the old one (files, `/dev/shm`,
System V IPC objects) was visible to the new one. The runner checks that anyway before it
waits, and refuses to start (exit 3) if it finds a reuse marker it left. An instance that
exits at once, for a wrong setting for example, is restarted every 2 to 4 seconds, about 20
times a minute, for as long as it lasts: Cloud Run neither backs off nor gives up, and the
worker pool stays "Ready". Look at the worker pool's logs if warm runs stop.

**Time limit.** A worker pool has no request or execution timeout. The runner enforces the
run time limit itself and, as a backstop, exits at the limit plus 5 minutes.

**Updates.** Changing the worker pool (a new image, a changed setting) shuts the old
instance down and starts a new one; a run the old instance is executing at that moment would
be stopped with it, and the API would mark it failed when its time limit passes (not yet seen
with a run in flight). Apply such changes when no warm run is in progress.

**Cost.** The instance is billed all the time, at Cloud Run's worker pool prices, with no
free tier: about 33 USD a month in us-central1 and other Tier 1 regions (about 39 USD in
Tier 2) at the default 1 vCPU and 1 GiB. A workspace whose plans need more sets
`warm_runner_size = { cpu = "2", memory = "4Gi" }` (about 72 USD); a plan that outgrows the
warm instance's memory fails there rather than moving to the job. Pub/Sub's share is nothing at this volume (its first 10 GiB a
month are free, and an offer is under 100 bytes). The job is still started for every run and
bills its few seconds. The `warm_runners` output gives the kind, name, and fixed monthly
cost per workspace, and `estimated_idle_cost` includes them. See
[cost.md](cost.md#gcp-warm-runner).

The region must be a Cloud Run region of the project; the apply checks it before creating
any worker pool.

## Egress on the minimal profile

> **Runners reach every Google API and no other host.** Only Google providers work, and code
> that got past the source check could copy what its workspace's identity can read to a
> bucket in another project. This is an accepted exception; closing it needs VPC Service
> Controls (organization level) or a paid proxy. See
> [security-model.md](security-model.md#the-gcp-minimal-exceptions).

Runner jobs send all traffic into the VPC. A private DNS zone maps `*.googleapis.com` to
`private.googleapis.com` (199.36.153.8/30); the firewall allows TCP 443 to that range and
denies everything else. There is no Cloud NAT, so runners reach Google APIs only. That means:

- module sources on hosts outside Google (for example a Git host) cannot be downloaded by a
  runner; keep modules in the bundle;
- `data "http"` sources and third-party providers that call non-Google APIs fail to connect;
- `catalog.egress_destinations` is refused at plan time; the hardened profile is what allows
  other destinations.

Runner connections are recorded in the subnet's VPC Flow Logs
(`logName:"compute.googleapis.com%2Fvpc_flows"`), denied ones included: flow logs sample
egress packets before firewall rules apply. On a real deployment, connections a worker pool
and the conformance suite's probe jobs on the runner subnet tried to `1.1.1.1:443`,
`8.8.8.8:53` and two web addresses on 443 appeared as records with `reporter: SRC`,
`bytes_sent: 0`, one to six packets (the connection attempts), no matching `DEST` record, and
`src_serverless_details` naming the worker pool or the job; allowed connections to `199.36.153.8/30` appear with
both a `SRC` and a `DEST` record. A query for blocked attempts:
`logName:"compute.googleapis.com%2Fvpc_flows" AND jsonPayload.reporter="SRC" AND NOT
jsonPayload.connection.dest_ip:"199.36.153."`. **The deny rule itself is not logged:**
firewall rules logging does not support Direct VPC egress (an earlier build turned it on and
it recorded nothing), so the rule has no logging and denied connections appear only in the
VPC Flow Logs, as above. The API service does not use
the VPC: it fetches token-signing keys from Google and GitHub.

## The hardened profile

`profile = "hardened"` keeps everything above and adds, from
[`modules/gcp-hardened`](../modules/gcp-hardened):

- **An egress proxy** `<name>-egress`: an e2-micro VM in its own subnet, with no SSH (no
  firewall rule for it, project SSH keys blocked, and the image's `sshd` stopped and masked
  at every boot), no service account, and no inbound access from the internet. It installs nginx from Debian at
  boot and keeps itself patched (unattended upgrades, rebooting at 04:00 UTC when an update
  needs it). A route sends the runners' and the API's internet traffic to it; Google APIs
  keep the direct path. It accepts TCP 443 only, reads the TLS server name, and connects to
  that name only if it is on the list for the source:
  - runners: `catalog.egress_destinations`, plus `login.microsoftonline.com`,
    `management.azure.com`, and `<account>.blob.core.windows.net` for each `azurerm` state
    location when you use `azure_state`;
  - the Plan API: its token issuers, `accounts.google.com` and, with GitHub callers,
    `token.actions.githubusercontent.com`.

  The runner jobs' `SPECPLAN_CATALOG` shows the effective runner list. A connection to a
  name not on the list, to an address with no name, or to a listed name's address under
  another name gets nothing. Each connection is logged to the VM's serial port, which Cloud
  Logging keeps: `logName:"serialconsole.googleapis.com" AND textPayload:"specplan-egress"`
  (`status=502` is a refusal). A changed list replaces the VM: about three minutes (measured) in which
  only Google APIs are reachable. The same apply gives the API a new revision, and an API
  instance that has not yet read its token issuers' discovery documents can't reach
  `accounts.google.com` in that time either, so it answers every signed-in caller 401
  ("issuer unavailable" in its log) until the proxy serves again. Measured once: the new
  VM finished its boot configuration 78 s after it was created, and the API accepted
  tokens again 58 s after the apply ended. Change the list when nobody is planning.
- **The Plan API in the network.** It sends all its traffic through its own subnet
  `<name>-api`, so it reaches platform storage from the platform's network and its token
  issuers through the proxy.
- **Audit data kept from `destroy`** (`hardened.protect_audit_data`, on by default): the
  record store has Firestore delete protection, the platform bucket has no `force_destroy`,
  and the audit log bucket has `deletion_policy = "PREVENT"`, and a marker with
  `prevent_destroy` makes `destroy` fail at plan time, before anything is deleted. See
  [Destroy](#destroy).
- **Optional: platform storage limited to the network**
  (`hardened.restrict_platform_storage = true`; **off by default**, because it needs a role
  beyond Owner and has not run on a real deployment): bucket IP filtering on the platform
  bucket allows the runner and API subnets and the public ranges in
  `hardened.storage_allowed_cidrs`, and nothing else, whatever IAM allows. List the ranges
  you run Terraform and the operator tools from: administrators do not bypass the filter, so
  a plan from anywhere else fails on the bucket. The deployer needs `roles/storage.admin`
  (see [Required rights](#required-rights)). This part has been tested offline only.

Not changed by the hardened profile: Secret Manager and Firestore accept any caller their IAM
allows, from any network (only VPC Service Controls, at organization level, changes that),
and runners still reach every Google API, so a copy to another project's bucket is still
possible for code that got past the source check. See
[security-model.md](security-model.md#the-gcp-hardened-profile) and
[decisions.md](decisions.md#gcp-hardened-profile-an-egress-proxy-vm-not-a-managed-firewall-product).

Idle cost: about 10.4 USD a month at list price, or about 0.25 USD while the e2-micro, its
address, and its disk fit Compute Engine's free tier ([cost.md](cost.md#gcp-hardened-profile)).

```hcl
profile = "hardened"
catalog = { egress_destinations = ["registry.example.org"] }
# Optional, needs roles/storage.admin besides Owner:
# hardened = {
#   restrict_platform_storage = true
#   storage_allowed_cidrs     = ["203.0.113.0/28"] # where you run Terraform
# }
```

## State in Azure

A GCP host can plan units whose state is in Azure Blob Storage. A runner gets an Azure token
by workload identity federation: it asks the metadata server for a Google ID token and
Entra exchanges it for a token of the workspace's own managed identity, which trusts only
that workspace's service account. No key, secret, or SAS is stored anywhere.

It needs `profile = "hardened"`, and the root refuses `azure_state` on the minimal profile:
there runners reach Google APIs only, so they can't reach Entra or Blob Storage, and every
plan of an `azurerm` unit would fail. On the hardened profile the root adds
`login.microsoftonline.com`, `management.azure.com`, and `<account>.blob.core.windows.net`
of each `azurerm` location to the runners' allowlist on the proxy; nothing else in Azure is
reachable.

A workspace with `azurerm` state has a run time limit of at most 60 minutes. The Google ID
token is valid for one hour, and the `azurerm` provider reads it once, when it starts, so a
longer run could fail when it needs a new Azure token. `client_ids` may name only workspaces
with `azurerm` state.

1. In `deploy/gcp`, set `azure_state = { tenant_id, subscription_id }` and give the
   workspace `azurerm` locations
   (`{ backend = "azurerm", account = "<account>", container = "tfstate", prefix = "team/" }`).
   Apply. A check warns that the workspace has no Azure identity yet.
2. Apply [`deploy/crosscloud/gcp-host-azure-state`](../deploy/crosscloud/gcp-host-azure-state)
   as an Owner of the Azure subscription, with this root's `crosscloud_inputs` output,
   `subscription_id`, `location`, and, to refresh Azure resources, `read_scopes`. The
   commands start at the repository root and need `jq` and Azure credentials for that
   subscription:

   ```bash
   (cd deploy/gcp && tofu output -json crosscloud_inputs) > crosscloud_inputs.json
   cd deploy/crosscloud/gcp-host-azure-state
   jq -n --slurpfile ci ../../../crosscloud_inputs.json \
     '{crosscloud_inputs: $ci[0], subscription_id: "<subscription id>", location: "eastus",
       read_scopes: {"<workspace>": ["/subscriptions/<subscription id>/resourceGroups/<group>"]}}' \
     > inputs.auto.tfvars.json
   tofu init && tofu apply
   tofu output -json azure_state     # tenant_id, subscription_id, client_ids
   ```

3. Set `azure_state` in `deploy/gcp` to that output (it adds `client_ids`) and apply again.

The state accounts must be in that subscription and use Entra authorization (shared-key
access can be off). See [deploy/crosscloud](../deploy/crosscloud/README.md) and
[examples/sample-estate/mixed](../examples/sample-estate/mixed), a repository with one unit in
each cloud that `iac plan --all` plans in one request.

## Destroy

```bash
tofu destroy        # or: terraform destroy
```

**On the hardened profile, remove the audit data protection on purpose first.** With
`hardened.protect_audit_data` on (the default there), `destroy` is refused at plan time
and deletes nothing: the root keeps a marker, `module.platform.terraform_data.audit_protection[0]`,
with `prevent_destroy`, and OpenTofu and Terraform refuse any plan that would delete it
("Instance cannot be destroyed"). The same refusal stops a plan that would switch to minimal,
turn the protection off, or replace the record store, the platform bucket, or the audit log
bucket. Behind it, each of the three refuses its own delete as well: Google refuses to
delete a database with delete protection, the platform bucket can't be deleted while it holds
run inputs or output, and the provider refuses a log bucket with `deletion_policy =
"PREVENT"`. Keep a copy of what you need (Firestore export, the audit log bucket's entries),
then, in this order:

```hcl
hardened = {
  # ... your other settings
  protect_audit_data = false
}
```

```bash
tofu state rm 'module.platform.terraform_data.audit_protection[0]'   # the marker only; nothing in GCP
tofu apply          # turns delete protection off, lets destroy empty the bucket
tofu destroy
```

A deployment made before the marker existed gets it at its next apply. Without it (or with
`-target`), a plain `destroy` with the protection on is not refused up front: it deletes
the rest first, in dependency order, and stops at the three: on a real deployment 87 of 106
resources, among them the API, the jobs, the identities, the proxy and the workspace records,
were gone before it stopped
([validation-gcp.md](validation-gcp.md#hardened-profile-with-the-warm-runner-2026-11-24)).
To finish from there, turn the protection off on just those three and destroy (not yet run
on a real deployment):

```bash
tofu apply -target=module.platform.google_firestore_database.records \
  -target=module.platform.google_storage_bucket.platform \
  -target=module.platform.google_logging_project_bucket_config.audit   # with protect_audit_data = false
tofu destroy
```

A plain `apply` would first rebuild everything the half-finished destroy removed.

On the minimal profile nothing is protected and `destroy` removes the records, the bucket,
and the audit log bucket (Cloud Logging keeps a deleted log bucket restorable for 7 days).

**It cannot finish in one pass once a job has run.** Cloud Run keeps an address reserved in
the runner subnet after the jobs are deleted, and until Google releases it, deleting the
subnet fails with `resourceInUseByAnotherResource`. Everything else is gone after the first
`destroy`; run `destroy` again later. Measured: the addresses were released 1 h 45 min, about
2 h, and about 2 h 10 min after the last job ran (on the hardened profile the API's subnet is
held the same way). The network and subnets cost nothing while they wait. A
deployment whose jobs never ran destroyed in one pass.

Also left after destroy:

- the enabled APIs;
- the default compute service account without the Editor role the root removed;
- deleted custom roles, which GCP keeps for 7 days (re-applying within that time restores
  them);
- the `default` network that GCP creates when the Compute Engine API is enabled, with
  firewall rules that allow SSH, RDP, and ICMP from anywhere. The platform never uses it;
  delete it if nothing else in the project does;
- the Artifact Registry repository you created for images. (The `image_mirror` remote
  repositories are part of the root and are destroyed with it; the Artifact Registry API
  stays enabled.)

The Data Access audit logs for Cloud Storage, Secret Manager, and Firestore are a
project-wide setting that the deployment manages, so destroying a deployment turns them off
for the whole project, including any other deployment in it. Keep one deployment per project.

A destroyed Firestore database's ID cannot be reused for about five minutes, so an apply
right after a destroy fails on the database; wait and apply again.

## Planned

These are not built yet, or not yet run on a real deployment. Do not rely on them yet.

- `hardened.restrict_platform_storage` on a real deployment: built and tested offline; the
  test deployer lacked `roles/storage.admin`. Off by default until it has run.
- Built, but not yet run against a GCP deployment: the local MCP tools `drift_check` and
  `generate_config`, `image_mirror`, GitHub Actions callers,
  sign-in through your own OAuth client, a retention pass that deletes old records, and the
  scheduler alone finishing a run nobody read with no API instance alive. `iac drift`
  (refresh-only, full, `--revision`), drift checks a service caller started through the API
  with no checkout, `iac generate`, the sample estate through the root, the sweep trigger and
  its identity's limits, a retention pass (nothing was old enough to delete), the audit log
  bucket and sink, the request-log exclusion, and the refusal of gcloud tokens with
  `allow_gcloud_sign_in = false` have run
  ([validation-gcp.md](validation-gcp.md#audit-copy-sweep-trigger-sign-in-switch-drift-and-generate-2026-11-21)),
  and so have the local MCP tools `check_source`, `plan`, and `get_status`, every remote MCP
  tool, and onboarding and offboarding a workspace
  ([validation-gcp.md](validation-gcp.md#quickstart-sections-on-the-minimal-profile)).
