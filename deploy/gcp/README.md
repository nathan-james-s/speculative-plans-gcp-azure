# deploy/gcp: the GCP-hosted platform

One `terraform apply` (or `tofu apply`) into one project. Inputs and outputs follow
[contracts/deploy-variables.md](../../specs/001-speculative-plan-platform/contracts/deploy-variables.md);
[example.tfvars](example.tfvars) shows a typical file. For a first deployment, follow
[docs/deploy-gcp.md](../../docs/deploy-gcp.md), which goes step by step from an empty project
to a first plan; this README is the reference for the root's limits and details.

```bash
terraform init
terraform apply -var-file=terraform.tfvars
```

## Apply time and IAM propagation

IAM grants take a minute or two to apply everywhere. The apply waits for them
(`time_sleep`, two minutes) before it starts the API and again before it finishes
each workspace, so the API answers correctly from its first request and a run started
right after the apply finds its grants. Without the wait, the API answered 500 for a
minute or two after a fresh apply (Firestore `PermissionDenied` while loading
assignments). A fresh apply with the sample estate (two workspaces) took 5 min 50 s for 75
resources, of which the waits are about four minutes.

## Rights and preflight

The deployer needs `roles/owner` on the project and nothing above it: no
organization, folder, or billing-account role. The project must have a billing
account linked and the Service Usage and Cloud Resource Manager APIs enabled already:
the preflight reads through them, so it can't enable them. Whether a new project has
them on has not been checked; if the plan says they are off, enable them once with
`gcloud services enable serviceusage.googleapis.com cloudresourcemanager.googleapis.com
--project <project>` (or under APIs & Services in the console). Terraform enables every
other API itself.

`preflight.tf` checks all of that at plan time and names what is missing. If the
deployer holds `roles/owner` through a group, the check can't see it; set
`preflight_owner_via_group = true`.

Granting a workspace read access to another project (`read_scopes`) or to a state
bucket in another project also needs the right to set IAM there. Workload owners
can instead grant the identities in the `workspace_identities` output themselves.

## What it creates

| Piece | Resource | Notes |
|---|---|---|
| Records | Firestore database `<name>-records` (Native) | API only, through a per-database IAM condition. |
| Run inputs and output | Bucket `<name>-platform-<hex>` | Uniform access, public access prevention, no soft delete, lifecycle delete after `retention.output_days`. Project viewers are removed from the legacy reader roles. |
| API | Cloud Run service `<name>-api` | Scale to zero, at most `api_max_instances`; authenticates every request itself, so Cloud Run's invoker check is off. |
| Per workspace | Service account, Cloud Run job `<name>-ws-<workspace>` | `max_retries = 0`; the API holds only `run.jobsExecutorWithOverrides` on the job. |
| Per workspace with `warm_runner` (default off) | Cloud Run worker pool `<name>-wp-<workspace>` (one instance), Pub/Sub topic and subscription `<name>-ws-<workspace>-warm` | A runner waiting for its next run, with the job's identity and network path; a fixed monthly charge. The API may only publish to the topic, the plan identity only pull from the subscription. See docs/deploy-gcp.md, "The warm runner". The `warm_runners` output lists them with their cost. |
| Network | VPC `<name>-vpc`, subnet, two firewall rules, private DNS zone | Runners use Direct VPC egress for all traffic. |
| Access logs | Data Access audit logs for Cloud Storage, Secret Manager, and Firestore | |
| Audit log copy | Log bucket `<name>-audit-<hex>` and sink `<name>-audit` | The API's audit lines, kept `retention.audit_days`. |
| Sweep trigger | Cloud Scheduler job `<name>-sweep`, service account `<name>-sweep` | Calls the API's sweep every 15 minutes; the account holds no role. |
| Secrets | One Secret Manager secret per name in `third_party_credentials` | Containers only; add values yourself. |
| Sample estate (`deploy_sample_estate`, default `false`) | [modules/sample-estate-gcp](../../modules/sample-estate-gcp) | Bucket `<project>-<name>-sample-state`, the workspaces `payments-dev` and `network-prod` (each reading only its own prefix), a stand-in apply identity, three conformance test callers, and the planted secret's container `<name>-sample-db-password`. See [The sample estate](#the-sample-estate). |

Every permission a plan identity holds is granted in
[modules/gcp-workspace/main.tf](../../modules/gcp-workspace/main.tf).

### Images

`images` takes the Plan API and runner images by digest. Until signed releases
exist, build them (`make images REGISTRY=<registry>/<path> TAG=<tag>`; without
`REGISTRY` they are tagged `localhost/specplan/...`, which names no registry) and
push them to a registry Cloud Run can pull from. An Artifact Registry Docker
repository in the same project needs no extra grant: Cloud Run pulls with its own
service agent, which can read every repository in its project, so neither the
API's nor a plan identity's service account gets a registry role. Measured in
[docs/spikes/gcp-e2e-plan.md](../../docs/spikes/gcp-e2e-plan.md).

```bash
gcloud artifacts repositories create specplan --repository-format=docker \
  --location=us-central1 --labels=app=specplan
gcloud auth configure-docker us-central1-docker.pkg.dev
make images REGISTRY=us-central1-docker.pkg.dev/<project>/specplan TAG=<tag>
for i in planapi runner; do
  docker push us-central1-docker.pkg.dev/<project>/specplan/$i:<tag>
  gcloud artifacts docker images describe \
    us-central1-docker.pkg.dev/<project>/specplan/$i:<tag> \
    --format='value(image_summary.digest)'
done
```

Artifact Registry charges for storage above 0.5 GB (about 0.10 USD per GB a
month); the two images are about 0.36 GB. A repository in another
project needs `roles/artifactregistry.reader` there for this project's Cloud Run
service agent (`service-<project number>@serverless-robot-prod.iam.gserviceaccount.com`);
that case has not been tried.

Units can only use the providers and versions baked into the runner image's
mirror (`images/runner/providers.hcl`); runners can't reach a provider registry.

### Image mirror

`image_mirror = true` pulls both images through Artifact Registry in this project
instead of from their public registry, without pushing anything: the root creates
one **remote repository** per upstream registry (`<name>-mirror-ghcr-io` for
`ghcr.io`), and the API service and every job run
`<region>-docker.pkg.dev/<project>/<repository>/<upstream path>@<same digest>`.
The repository fetches an image from upstream on the first pull and keeps it, so
the platform keeps running if the upstream image is deleted or unreachable once it
has been pulled. No upstream credentials are stored, so the upstream must allow
anonymous pulls (Docker Hub uses Artifact Registry's `DOCKER_HUB` preset, with
Docker Hub's anonymous rate limits). Images already in Artifact Registry or
`gcr.io` are refused: Cloud Run pulls them directly.

```hcl
image_mirror = true
images = {
  planapi = "ghcr.io/<owner>/speculative-plans-gcp-azure/planapi@sha256:<digest>"
  runner  = "ghcr.io/<owner>/speculative-plans-gcp-azure/runner@sha256:<digest>"
}
```

Fixed cost: none. Storage is billed like any repository, 0.10 USD per GB a month
above the 0.5 GB each billing account gets free: the two images, about 0.36 GB,
cost nothing inside the free tier and about 0.04 USD a month once it is used up. Pulls by Cloud Run in
the same region are not billed. If the project has the Container Scanning API on,
Artifact Analysis also bills for scanning each new image. Checked against the
Artifact Registry pricing page in November 2026. That the remote repository serves
the images to Cloud Run has not been tested on a real deployment yet.

### Plan identity read access

Each workspace's plan identity gets a custom "plan reader" role in each of its
`read_scopes`, with an explicit list of control-plane read permissions
(`base_read_permissions` in `main.tf`) plus the workspace's `extra_read_actions`.
It never gets `roles/viewer`: that role reads every Firestore document in the
project, and a project viewer can read every object in any bucket that keeps the
default bucket policy, including other workspaces' state
([docs/spikes/gcp-readonly-plan.md](../../docs/spikes/gcp-readonly-plan.md)).
`extra_read_actions` is an allowlist ([modules/read-actions](../../modules/read-actions)):
only permissions whose verb is `get`, `list`, or `getIamPolicy`, and none that read
objects, Firestore documents, Cloud Run executions, log entries, or secret payloads.
Permissions that read like reads but mint tokens or sign (`getAccessToken`,
`getOpenIdToken`, `signBlob`) are refused, and so is every write. The base list is held
to the same rule, and the permission drift check applies it to the live roles.

**State buckets you own**: if anything in the project holds `roles/viewer`, remove
the `projectViewer` members from the bucket's `roles/storage.legacyBucketReader`
and `roles/storage.legacyObjectReader`, or every project viewer can read your state.
State buckets need uniform bucket-level access, because a workspace's access to a
prefix is a managed folder.

## Callers

- **Developers** (`workspaces.*.developers`): `google:<email>`, lowercase.
- **Cloud agents** (`trusted_github_repositories`): GitHub Actions OIDC tokens, matched
  on GitHub's numeric repository owner ID and repository ID (no leading zeros; find
  them with `gh api repos/<owner>/<repo> --jq '.owner.id, .id'`). The API accepts
  them for its URL (`api_url`) as audience; workflows request a token with that
  audience. Cloud agents get `plan` and `drift` only.
- **Service callers** (`service_callers`): `google:<service account email>`, with
  `runs_per_hour` and `max_concurrent` (both required). `plan` and `drift` only.
- `github:` principals are always cloud agents, so they can't be developers, admins,
  or service callers. `entra:` and `entra:agent:` principals are refused: this host
  trusts only Google's and GitHub's token issuers, so no caller could ever sign in as
  one. (`modules/gcp-workspace` still accepts them, for cross-cloud callers later.) A
  principal has one assignment per workspace.

`rate_limits`: `requests_per_minute` and `max_concurrent_runs` are per caller.
`service_max_concurrent_per_workspace` (default 3) caps unfinished service-caller
runs in one workspace across all its service callers, and must be below
`workspace_max_concurrent_runs` (default 10). On GCP the host has no per-job cap on
concurrent executions (the API starts each run as its own execution), so
`workspace_max_concurrent_runs` is checked for the same headroom as on Azure but
nothing else enforces it; Cloud Run's regional job quotas still apply.

## Developer sign-in

Without `oauth_client_id`, developers sign in with `gcloud auth print-identity-token`.
`allow_gcloud_sign_in` (default `true`) keeps gcloud's tokens accepted; with
`oauth_client_id` set, `allow_gcloud_sign_in = false` takes gcloud's client out of the
trusted audiences and tells the API (`SPECPLAN_GCP_ALLOW_GCLOUD_SIGNIN`), so only tokens
issued to your client are accepted from developers. `false` without `oauth_client_id`
is refused. With the client, the CLI runs a browser sign-in with PKCE against that Desktop OAuth client
(created once in the console). Google's token endpoint also wants
the Desktop client's **client secret**, even with PKCE. Set it as
`oauth_client_secret`; it then reaches developers in the `login_config` output:

```bash
terraform output -json login_config > login.json   # -json shows sensitive values
iac login --from login.json                          # or share login.json with developers
```

Google does not treat a Desktop (installed app) client's secret as confidential:
it ships inside every copy of the app, so it identifies the client but proves
nothing, and Google's installed-app guide says so; PKCE is what protects the code
exchange. Handing it to every developer is the intended use. Still, `login_config`
is a sensitive output (so `apply` doesn't print it), the CLI stores it in its
config file with mode 0600, and the value is in this deployment's state. That is
the one value in state that a reader could call a secret; it grants nothing on its
own (a token still needs a Google sign-in by an assigned user).

`login_config.catalog` carries the approved catalog (`providers`, `module_sources`,
`data_http_hosts`, `env_allowlist`, `data_source_allowlist`) for the CLI's local source
check. `catalog.data_source_allowlist` (empty by default) names data source types the
source check refuses because they return stored content or secrets; the API, every
runner, and the CLI get the same list. `terraform_remote_state` and `external` are refused
in it: no allowlist lifts their rules.

## Plan policy

`plan_policy_bundle = { source = "starter", blocking = false }`. `blocking = true`
makes a policy failure fail the run (`SPECPLAN_PLAN_POLICY_BLOCKING` on every runner
job). `source = "starter"` is the policy built into the runner image. To use your own
policy without building an image, pack its `.rego` files and name the archive:

```bash
COPYFILE_DISABLE=1 tar -czf plan-policy.tar.gz -C my-policy .
sha256sum plan-policy.tar.gz       # shasum -a 256 on macOS
tar -tzf plan-policy.tar.gz        # only ./ and your .rego files
```

```hcl
plan_policy_bundle = {
  source   = "archive"
  archive  = { path = "plan-policy.tar.gz", sha256 = "<64 hex digits>" }
  blocking = true
}
```

On macOS, `COPYFILE_DISABLE=1` keeps `tar` from adding an AppleDouble file (`._<name>`)
for each file that has extended attributes, which files copied or downloaded on a Mac
usually do. Runners refuse an archive with such a file: with `blocking = true` every run
fails, and without it every run reports the policy as skipped (seen on a real deployment).

The root refuses a missing file, a missing or malformed `sha256`, or one that doesn't
match the file. It uploads the archive to the platform bucket as
`policy/plan-policy.tar.gz` (outside every workspace prefix and the lifecycle rule) with
the deployer's own rights; with `hardened.restrict_platform_storage` on, the machine
that applies must be in `hardened.storage_allowed_cidrs`. Every runner job and warm
pool gets `SPECPLAN_PLAN_POLICY_ARCHIVE` and `SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256`, and
its service account a bucket grant of its `storage.objects.get`-only role with a
condition naming exactly that object (no list, no write). The runner checks the digest
before it unpacks the archive; see
[docs/operations.md](../../docs/operations.md#the-plan-policy) for what it accepts and what
happens when the archive can't be used.

## Egress (minimal profile)

Runner jobs send all traffic into the VPC. A private DNS zone maps
`*.googleapis.com` to `private.googleapis.com` (199.36.153.8/30); the firewall
allows TCP 443 to that range and denies everything else. Runner connections are
recorded in the subnet's VPC Flow Logs (`logName:"compute.googleapis.com%2Fvpc_flows"`).
Flow logs sample egress packets before firewall rules apply, so denied attempts appear
too: on a real deployment as `reporter: SRC` records with no bytes and no `DEST` record
(docs/deploy-gcp.md, "Egress on the minimal profile"). Firewall rules logging does not support Direct VPC egress,
so the deny rule has none. There is no Cloud NAT, so the minimal profile reaches Google APIs only; `catalog.egress_destinations`
is refused at plan time on the minimal profile. The API service does not use the VPC: it
fetches signing keys from GitHub and Google.

## Egress (hardened profile)

`profile = "hardened"` adds `modules/gcp-hardened` (hardened.tf): an e2-micro VM that
allows TCP 443 to exact names only, by TLS server name, for runners
(`catalog.egress_destinations`, plus the Azure names when `azure_state` is used) and for the
API (its token issuers), with a tagged route sending both to it; Google APIs keep the direct
path. The API then sends all its traffic through its own subnet. With
`hardened.restrict_platform_storage = true` (an opt-in, off by default: it needs
`roles/storage.admin` for the deployer besides Owner, and has not run on a real
deployment) the platform bucket accepts requests only from the runner and API subnets and
`hardened.storage_allowed_cidrs`; the preflight checks for the role. Secret Manager and
Firestore are not network-restricted (that needs VPC Service Controls).

The hardened profile also keeps audit data from `destroy`
(`hardened.protect_audit_data`, on by default there): Firestore delete protection on the
record store, no `force_destroy` on the platform bucket, and `deletion_policy = "PREVENT"`
on the audit log bucket, and a marker with `prevent_destroy` that makes `destroy` fail at
plan time, before anything is deleted. To destroy, remove the marker from state
(`tofu state rm 'module.platform.terraform_data.audit_protection[0]'`), set
`hardened.protect_audit_data = false` and apply, then destroy. The minimal profile
destroys everything in one command. See
[docs/deploy-gcp.md](../../docs/deploy-gcp.md#the-hardened-profile) and
[docs/spikes/gcp-hardened.md](../../docs/spikes/gcp-hardened.md).

Jobs are slow to start. Measured over eight real runs: 22 to 95 seconds from Cloud
Run scheduling the task to the runner starting, on top of 7 to 19 seconds to
schedule it; the runner's own work for a small unit took 12 to 17 seconds. Google's
Direct VPC egress page lists start-up delays "of a minute or more" as a known
limitation ([docs/spikes/gcp-e2e-plan.md](../../docs/spikes/gcp-e2e-plan.md)).

## Idle cost

| Item | Monthly at idle |
|---|---|
| Cloud Run service and jobs | 0 (scale to zero) |
| Firestore | 0 within the free tier |
| Cloud Storage | cents at most |
| Private Cloud DNS zone | about 0.20 USD |
| Secret Manager | 0.06 USD per active secret version after the first six |
| VPC, subnet, firewall rules | 0 |
| VPC Flow Logs | 0 at idle; a few KB per run |
| Logs | within the 50 GiB free allotment at expected volume |

No Serverless VPC Access connector, Cloud NAT, load balancer, or Secure Web Proxy.
The hardened profile costs about 10.4 USD a month at list price (730 hours, `us-central1`):
the table above (about 0.20 USD) plus the egress proxy, 10.16 USD (e2-micro 6.11, its
external address 3.65, a 10 GB disk 0.40), most of it inside Compute Engine's free tier when
the billing account has not used it ([docs/cost.md](../../docs/cost.md#gcp-hardened-profile)).
With `image_mirror`, Artifact Registry storage is added (no fixed charge; see
"Image mirror").

## Cost controls

- `budget` is refused on GCP: a budget needs billing-account rights, which this root
  never asks for. Create one in Cloud Billing (Budgets & alerts), scoped to this
  project, and leave `budget` unset.
- `log_daily_cap_gb` is refused unless left at its default: Cloud Logging has no
  ingestion cap a project can set. What the project does instead:
  `exclude_api_request_logs` (on by default) keeps Cloud Run's request logs of the
  API below status 500 out of `_Default`, since anyone on the internet can make the API
  log a request and the API writes its own request and audit line for each. The
  API's audit lines also go to a log bucket of their own (`<name>-audit-<hex>`, kept
  `retention.audit_days`, 365 by default), which no exclusion touches. What a project
  can't do, and an adopter can in Cloud Billing: a budget with alerts, and any hard
  cap on spend or log volume.

## Limits on GCP

- Not available, and refused at plan time with a message: `catalog.egress_destinations`
  on the minimal profile, a `plan_policy_bundle.source` other than `starter` or `archive`, and `workspaces.*.module_source_allowlist` (put module sources in
  `catalog.module_sources`).
- **One deployment per project.** The Data Access audit logs for Cloud Storage, Secret
  Manager, and Firestore (FR-051) are a project-wide setting that each deployment manages.
  Destroying one deployment turns them off for every other deployment in the
  project until that one is applied again; seen in testing, when a second
  deployment's destroy stopped the first one's state-access logging.
- `run_timeout_minutes` is a whole number from 5 to 120 on both hosts, and at most 60
  for a workspace with `azurerm` state: the Google ID token its runner exchanges at
  Entra is valid for one hour, and the `azurerm` provider reads it once.
- Third-party credential variable names are UPPER_CASE or `TF_VAR_<variable name>`
  (any case); names the runner refuses to pass to the tools (`TF_LOG*`,
  `TF_CLI_ARGS*`, `TG_*`, `GIT_*`, `HOME`, `PATH`, proxies, and the rest of
  `internal/runner/lockdown.go`) are refused at plan time, and so are, in any case, the
  names that configure cloud authentication: `GOOGLE_*`, `GCLOUD_*`, `CLOUDSDK_*`,
  `GCE_*`, `ARM_*`, `AZURE_*`, `MSI_*`, `IMDS_*`, `IDENTITY_*`, `AWS_*`,
  `ACTIONS_ID_TOKEN_*`, `SYSTEM_OIDC*`, and `SYSTEM_ACCESSTOKEN`. Only the platform's own
  federation sets those; the list is the runner's (`ForbiddenCredential`). A
  `TF_VAR_` name is accepted with a plan-time warning (check `tf_var_credentials`): the
  unit's code receives the value as a variable, so any developer of the workspace can
  read it in plan output. Prefer the provider's own environment variable.
- Cloud Run's front end refuses a request to the API larger than 32 MiB with its own 413
  page, after the whole body has arrived (measured: a 31.8 MiB upload stored, 32.6 MiB
  refused), while a bundle may hold 64 MiB. The CLI therefore uploads a bundle's content
  in parts of at most 24 MiB of files each; a client of its own must do the same. Cloud
  Run also answers `/healthz` itself (404), so the API's health route is not reachable
  from outside on this host; nothing here uses it.
- A state location in the platform's own bucket (`<name>-platform-<8 hex digits>`) is
  refused: the workspace's runner would read other runs' inputs and output.
- `read_scopes` are project IDs; numbers and `projects/...` names are refused.
- `extra_read_actions` in a workspace with no `read_scopes` are refused: they are granted
  only in the read scopes, so they would grant nothing.
- `azure_state` is refused on the minimal profile, whose runners can't reach Entra or
  Blob Storage, and `azure_state.client_ids` may name only workspaces with `azurerm`
  state. A state location's own `subscription_id` is refused: every `azurerm` state
  account is in `azure_state.subscription_id`, so the value would be ignored.
- **Destroy can't finish at once.** Cloud Run keeps a `serverless-ipv4-*` address
  reserved in the runner subnet after the jobs are deleted, and it can't be deleted
  by hand; until Google releases it, deleting the subnet fails with
  `resourceInUseByAnotherResource`. Everything else is gone after the first
  `destroy`; run `destroy` again later to remove the subnet and network. They cost
  nothing while they wait. Measured: the address was released about 1 h 45 min
  after the jobs were deleted. It is reserved only once a job has run; a
  deployment whose jobs never ran destroyed in one pass.
- Enabling the Compute Engine API (needed for the runner network) makes GCP create a
  `default` network with firewall rules that allow SSH, RDP, and ICMP from anywhere.
  The platform never uses it; delete it if nothing else in the project does.
- A destroyed Firestore database's ID can't be reused for about five minutes, so an
  apply right after a destroy fails on the database; wait and apply again.
- Destroying the root leaves the APIs enabled and does not give the default compute
  service account back the Editor role the root removed. A deleted custom role is kept by GCP for 7 days;
  re-applying within that time restores it.

## Remote backend

Local state is for trying the platform out. Use a `gcs` backend in a bucket the
platform's identities can't read (see the comment in `versions.tf`). The state
holds no secret values except, when you set it, the Desktop OAuth client's
non-confidential `oauth_client_secret` (see "Developer sign-in"); it describes
every identity and grant.

## The sample estate

The sample estate is off by default: its apply identity can write sample state, and a
default deploy creates nothing that can write state (Principle I). With
`deploy_sample_estate = true` the root also applies [modules/sample-estate-gcp](../../modules/sample-estate-gcp) and adds its two
workspaces to `workspaces`:

| Workspace | State | Developers |
|---|---|---|
| `payments-dev` | `gs://<project>-<name>-sample-state/payments-dev/` | `admins`, the test callers `caller` and `other` |
| `network-prod` | the same bucket, `network-prod/` | `admins`, the test caller `other` |

Both read the project (`read_scopes`), and `payments-dev` maps
`TF_VAR_DB_PASSWORD` to the secret `<name>-sample-db-password`, which the root
creates without a value. A workspace of your own may not be called `payments-dev` or
`network-prod` while the sample is on. The deployer may act as the stand-in apply
identity and the three test callers (`roles/iam.serviceAccountTokenCreator` on each);
none of them holds anything on the platform.

The `sample_estate` output names the units (`examples/sample-estate/gcp/live`), the
placeholders to replace in a copy (`substitutions`), the bucket, the apply identity,
both workspaces with their plan identities, the planted secret, and the test callers.
To try it: add a value to the secret, copy the units, replace the placeholders, apply
`live/payments-dev/network`, `live/payments-dev/app` (with `TF_VAR_DB_PASSWORD` set to
the same value), and `live/network-prod/core` as the apply identity, then plan; see
[examples/sample-estate/gcp/README.md](../../examples/sample-estate/gcp/README.md). The
conformance suite (`make conformance-gcp`) does all of that itself.

Leave it off (`deploy_sample_estate = false`) for a deployment you keep: it is sample
data, and its test callers are assigned developers.
