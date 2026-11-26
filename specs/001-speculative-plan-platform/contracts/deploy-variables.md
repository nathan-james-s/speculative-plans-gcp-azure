# Contract: Deployment Inputs and Outputs

The adopter-facing interface of the infrastructure roots. Both host roots take the same shape
wherever the clouds allow. This page describes what the roots accept today; a setting for a
capability that is not built is declared but refused at plan time, and says so.

## Roots

| Root | Creates | Rights needed |
|---|---|---|
| `deploy/azure` | Azure-hosted platform, workspaces, optional sample estate | Owner on one subscription; permission to register one Entra application |
| `deploy/gcp` | GCP-hosted platform, workspaces, optional sample estate | Owner on one project |
| `deploy/crosscloud/azure-host-gcp-state` | Audience application restricted to runner identities, workload identity pool and provider, per-workspace read-only service accounts and bindings in a GCP project | Owner on that project |
| `deploy/crosscloud/gcp-host-azure-state` | Per-workspace managed identities with federated credentials and read roles in an Azure subscription | Owner on that subscription |
| `deploy/crosssub/azure-state` | Storage Blob Data Reader role assignments (with the prefix ABAC condition `deploy/azure` uses) for the Azure host's workspace plan identities on their state containers in another subscription of the same tenant | Owner or User Access Administrator on that subscription |

A single-cloud adopter applies exactly one host root.

## Common variables

| Variable | Type | Default | Notes |
|---|---|---|---|
| `name` | string | `specplan` | Prefix for resource names: a lowercase letter, then lowercase letters, digits, and single hyphens, not ending in a hyphen; 3–16 characters on both hosts. |
| `location` / `region` | string | — | Required. |
| `profile` | `minimal` \| `hardened` | `minimal` | Azure: `hardened` puts the environment on a virtual network whose only route out is a proxy VM that allows TCP 443 to allowlisted names only, and restricts platform storage and the key vault to that network; it needs the `hardened` variable. GCP: `hardened` routes runner and API internet traffic through a proxy VM that allows TCP 443 to exact allowlisted names only (Google APIs keep the private path), protects audit data from `destroy`, and, as an opt-in, can limit the platform bucket to the platform's network. |
| `images` | object | placeholders | `{ planapi, runner }`, each `<registry>/<path>@sha256:<digest>`; tags are refused. The defaults are public sample images that deploy but do not plan (the `images_are_placeholders` output says so on both hosts). Set release digests (docs/releases.md) or a build from source. |
| `admins` | list(string) | `[]` | Principals who can see all runs. |
| `workspaces` | map(object) | `{}` | See below. |
| `trusted_github_repositories` | list(object) | `[]` | `{ owner_id, repository_id, workspace, operations }` for cloud agents. |
| `service_callers` | list(object) | `[]` | `{ principal, workspace, operations, runs_per_hour, max_concurrent }`. On Azure the principal may be `entra:agent:<client id>`, recorded as a cloud agent with its quota. |
| `rate_limits` | object | `{ requests_per_minute = 120, max_concurrent_runs = 10, workspace_max_concurrent_runs = 10, service_max_concurrent_per_workspace = 3 }` | Per caller: requests per minute and concurrent runs. Per workspace: runner executions at once (Azure: the job's max executions; GCP: checked only, the host has no per-job cap) and unfinished service-caller runs across all service callers, which must be below `workspace_max_concurrent_runs`. |
| `catalog` | object | defaults | `providers` (defaults to the providers in the runner image's mirror; a provider not listed is denied by the source check), `module_sources`, `data_http_hosts`, `env_allowlist`, `data_source_allowlist` (default empty: data source types the source check refuses because they return stored content or secrets, allowed for every caller of every workspace; `terraform_remote_state` and `external` are refused in it), extra `egress_destinations` (host names added to the hardened profile's egress allowlist; exact lowercase names, no wildcards, addresses or ports; refused unless empty on the minimal profile). |
| `retention` | object | `{ output_days = 30, audit_days = 365 }` | `output_days` (at least 1): run output, bundles, run records, and drift commit records other than a workspace's latest. `audit_days` (30–730, at least `output_days`): audit records, and the retention of the audit log copy (Azure: the audit Log Analytics workspace; GCP: the audit log bucket). |
| `deploy_sample_estate` | bool | `false` | Adds the sample estate (a state container or bucket, a stand-in apply identity that can write the sample state, the conformance suite's test callers on GCP) and its workspaces `payments-dev` and `network-prod`, with the admins as developers. Off by default because of the apply identity; turn it on in a scratch account only. |
| `plan_policy_bundle` | object | `{ source = "starter", blocking = false }` | `blocking` makes a policy failure fail the run, and a policy that can't be used fail every run. `source = "starter"` is the policy in the runner image. `source = "archive"` needs `archive = { path, sha256 }`: a local gzip-compressed tar of `.rego` files and its SHA-256 (64 lowercase hex digits). The root refuses any other source, an archive with `source = "starter"`, a missing path or sha256, and a file that is missing or doesn't match. It uploads the archive to platform storage as `policy/plan-policy.tar.gz` (outside every workspace prefix and the retention rules) and grants each workspace's runner identity a read of that one object, with no list or write (Azure: a blobs/read-only role with an ABAC condition naming the blob; the deployer gets a role limited to that blob to upload it. GCP: the runner's `storage.objects.get` role on the bucket with an IAM condition naming the object). |
| `tags` | map(string) | `{}` | Added to every resource that can carry one (labels on GCP), with `managed-by` and `app` set by the root; each module README lists the types that can't. |
| `budget` | object | `null` | `{ monthly_amount, alert_emails }`. Azure: a subscription budget. GCP: refused, because a budget needs billing-account rights. |
| `log_daily_cap_gb` | number | `1` | Azure: caps ingestion of the platform Log Analytics workspace (console and access logs) so a noisy run can't run up cost; the audit copy has its own workspace and cap, so reaching this one never stops audit logging. GCP: Cloud Logging has no ingestion cap a project can set; the root refuses any value but `1`. See `exclude_api_request_logs`. |
| `api_max_instances` | number | `5` | Upper bound on API replicas (1–30 on both hosts); bounds cost under load. The per-caller request limit is counted per instance, so it also bounds the effective request limit. |
| `image_mirror` | bool | `false` | Pull both images through a registry in the adopter's own account by the same digest. Azure: ACR Basic with artifact-cache rules (a fixed monthly charge, see the README); refused together with `image_registry` and for upstreams that need credentials. GCP: an Artifact Registry remote repository per upstream registry (no fixed charge); refused for images already in Artifact Registry or gcr.io. |
| `image_registry` | object | `null` | Azure only. `{ server, id }` of a private container registry in the subscription that already holds both images; the API and plan identities get pull-only access. On GCP an Artifact Registry repository in the same project needs no setting. |
| `enable_device_code_login` | bool | `false` | Azure host. Device-code sign-in is off by default; browser sign-in with PKCE is the default. |

### `workspaces` entry

```hcl
workspaces = {
  payments-dev = {
    state_locations = [
      { backend = "azurerm", account = "stexample", container = "payments-dev" },
      # Azure host, state in another subscription (granted by deploy/crosssub/azure-state):
      # { backend = "azurerm", account = "stexample2", container = "payments-dev", subscription_id = "<state subscription id>" },
      { backend = "gcs", bucket = "example-state", prefix = "payments-dev/" },
    ]
    read_scopes = ["<subscription or project ids the plan identity may read>"]
    developers  = ["<principals>"]           # plan, drift, generate
    third_party_credentials = {
      MONGODB_ATLAS_PUBLIC_KEY = "atlas-readonly-public"
    }
    extra_read_actions = []                   # extra read permissions for the plan identity, off by default;
                                              # an allowlist (modules/read-actions): Azure only */read actions,
                                              # GCP only get, list, getIamPolicy outside refused prefixes
    run_timeout_minutes = 30
    warm_runner = false                       # keep one runner of this workspace running so a run
                                              # starts in seconds; a fixed monthly cost per workspace
                                              # (docs/cost.md); the job stays the fallback
    warm_runner_size = { cpu = "1", memory = "1Gi" }  # GCP only: the warm instance's size (cpu "1", "2" or
                                              # "4"; memory in Mi or Gi within Cloud Run's limits);
                                              # the job keeps 2 vCPU and 4 GiB
  }
}
```

Validation at plan time: workspace names are unique and well-formed; state locations don't
overlap across workspaces; a state location's `prefix` is empty (the whole container or bucket)
or ends in `/`, with no leading `/` and no `..`, for `azurerm` and `gcs` locations alike; no state location is in the platform's own bucket (GCP) or storage
account (Azure); `generate` is never granted to cloud agents or service callers;
a state location on the other cloud (`gcs` on the Azure host, `azurerm` on the GCP host) is
refused unless `gcp_state` or `azure_state` is set; the GCP host also refuses `entra:` and
`entra:agent:` principals, which it has no issuer for. Principals are `entra:<guid>`,
`entra:agent:<guid>`, `google:<email>` or `github:<owner id>/<repository id>`, lowercase,
with canonical decimal IDs; `github:` and `entra:agent:` principals are never developers or
admins. There is one assignment per principal and workspace. `run_timeout_minutes` is a whole
number from 5 to 120; on the GCP host it is at most 60 for a workspace with `azurerm` state,
because the federation token lasts one hour and the azurerm provider reads it once. On the GCP
host, `read_scopes` are project IDs. On the Azure host an `azurerm` location may name its `subscription_id` (a lowercase GUID;
refused on any other backend). For a subscription other than the platform's, the root looks
nothing up and grants nothing there: that subscription's owner applies
`deploy/crosssub/azure-state` with the `workspace_identities` and `crosssub_inputs` outputs.
The subscriptions must be in the platform's tenant. This has not run on a real deployment.
On the Azure host a read scope that is the platform's resource group is refused; a scope that
contains it gets a custom role (`*/read` minus the actions that read platform logs, log keys,
and run history) instead of built-in Reader, and `extra_read_actions` matching those actions
are refused on it. A third-party credential mapped to a `TF_VAR_` name is accepted with a plan-time warning (a
`check` block): any developer of the workspace can read its value in plan output.
Third-party credential variables are named in UPPER_CASE or
`TF_VAR_<name>`, and never a name the runner refuses
(`ForbiddenCredential`), which both roots refuse exactly: the names that steer the tools, and,
in any letter case, every name starting with `ARM_`, `AZURE_`, `MSI_`, `IMDS_`, `IDENTITY_`,
`GOOGLE_`, `GCLOUD_`, `CLOUDSDK_`, `GCE_`, `AWS_`, `ACTIONS_ID_TOKEN_`, or `SYSTEM_OIDC`, and
`SYSTEM_ACCESSTOKEN`. Only the platform's own federation sets those. `extra_read_actions` in a workspace without `read_scopes` are refused on both hosts and in
both cross-cloud roots: they are granted only in the read scopes. A setting the deployment would ignore is
refused rather than accepted. `workspaces.*.module_source_allowlist` is refused: nothing enforces a per-workspace list, and
the workspace record has no such field; put module sources in `catalog.module_sources`.

## Host-specific variables

| Root | Variable | Notes |
|---|---|---|
| `deploy/azure` | `subscription_id`, `tenant_id` | |
| both | `sample_estate_warm_runner` | Default `false`. With `deploy_sample_estate`, turns on the warm runner of the sample's primary workspace, `payments-dev` (`workspaces.<name>.warm_runner`), which the conformance suite's warm runner tests need; refused without `deploy_sample_estate`. |
| `deploy/azure` | `audit_log_daily_cap_gb` | Default `1`. Daily ingestion cap of the audit Log Analytics workspace (`log-<name>-audit`), which keeps only the Plan API's audit lines; runner and other logs can't fill it. |
| `deploy/azure` | `api_allowed_cidrs` | Optional list of client IP ranges allowed to reach the API. When set, the sweep Logic App's outbound addresses (the region's Logic Apps addresses, shared by every Logic App there) are allowed too. |
| `deploy/azure` | `key_vault_purge_protection` | Default `false` on minimal, `true` on hardened. When on, a destroyed vault stays soft-deleted for its retention period. |
| `deploy/azure` | `enable_agent_id` | Default `false`. `true` creates, per workspace, an Entra Agent ID blueprint, its principal, and one agent identity with a sponsor, assigned as a `cloud_agent` caller of its own workspace (plan and drift). No credential is created. The deployer needs the Agent ID Graph permissions the preflight names. Run on a real tenant with OpenTofu: the objects were created on 2026-11-23, and on 2026-11-24 a token issued to an agent identity was accepted by the Plan API (docs/validation-azure.md); a full deployment with it on destroyed in one pass is still unproven. An agent identity created outside the root can be listed in `service_callers` as `entra:agent:<client id>`. |
| `deploy/azure` | `agent_sponsors` | Map of workspace → sponsor (a user or Microsoft 365 group object ID), for `enable_agent_id`: required for every workspace when it is on, refused when it is off or for an unknown workspace. |
| `deploy/azure` | `hardened` | Required with `profile = "hardened"`, refused on minimal. `{ operator_cidrs, address_space, proxy_vm_size }`: `operator_cidrs` are the public ranges Terraform and operators reach platform storage from (the machine that applies must be in one); `address_space` is the virtual network's range, /22 or larger (default `10.90.0.0/22`); `proxy_vm_size` defaults to `Standard_B2pts_v2`. Adopter names in `catalog.egress_destinations` are exact, no wildcards. With `gcp_state`, `sts.googleapis.com`, `iamcredentials.googleapis.com`, `storage.googleapis.com` and `oauth2.googleapis.com` are added to the allowlist; Google APIs read during refresh must be listed in `catalog.egress_destinations`. The preflight refuses a `proxy_vm_size` that is not offered to the subscription in the region or lacks free vCPU quota in its family or the region, naming the family, how to request quota, and the cheapest size with quota and its monthly cost. On hardened, the audit Log Analytics workspace and the records table carry delete locks. |
| `deploy/azure` | `gcp_state` | Optional `{ project_id, project_number }` of the project that holds the workload identity pool and the plan service accounts. Enables workspaces with `gcs` state; the bindings come from `deploy/crosscloud/azure-host-gcp-state`, applied after this root with its `crosscloud_inputs` output. |
| `deploy/gcp` | `project_id` | |
| `deploy/gcp` | `oauth_client_id` | Optional. Enables audience-bound developer sign-in; created once in the console. |
| `deploy/gcp` | `allow_gcloud_sign_in` | Default `true`: the API accepts developers' gcloud identity tokens (issued to gcloud's shared client, so replayable between services that accept them). With `oauth_client_id` set and this left `true`, both clients are accepted. `false` removes gcloud's client, so developer tokens issued to `oauth_client_id` only are accepted. Service callers' tokens (audience: the API URL) are accepted either way. See docs/decisions.md. |
| `deploy/gcp` | `exclude_api_request_logs` | Default `true`: keeps Cloud Run's request logs of the Plan API (status below 500) out of the `_Default` bucket, since anyone on the internet can make the API log a request and the API writes its own line for each. Audit lines are never excluded; they also go to their own log bucket, kept `retention.audit_days`. |
| `deploy/gcp` | `oauth_client_secret` | Optional, sensitive. The desktop OAuth client's secret (Google treats it as non-confidential for desktop clients); requires `oauth_client_id` and is passed to the CLI in `login_config`. |
| `deploy/gcp` | `hardened` | Hardened profile only, refused on minimal. `{ restrict_platform_storage, storage_allowed_cidrs, protect_audit_data, proxy_machine_type, proxy_zone }`: `restrict_platform_storage` (default `false`, an opt-in that has not run on a real deployment) limits the platform bucket to the platform's network and `storage_allowed_cidrs` with bucket IP filtering, for which the deployer needs `roles/storage.admin` besides Owner; `storage_allowed_cidrs` is required while it is on and refused while it is off. `protect_audit_data` (default `true`) keeps audit data from `destroy`: Firestore delete protection on the record store, no `force_destroy` on the platform bucket, `deletion_policy = "PREVENT"` on the audit log bucket, and a marker (`module.platform.terraform_data.audit_protection[0]`) with `prevent_destroy` that makes any plan deleting it, or replacing one of the three, fail at plan time; to destroy, remove the marker from state, set it `false` and apply, then destroy. `proxy_machine_type` defaults to `e2-micro`, `proxy_zone` to `<region>-a`. With `azure_state`, the Entra, Resource Manager and state account names are added to the runners' allowlist. |
| `deploy/gcp` | `azure_state` | Optional `{ tenant_id, subscription_id, client_ids }`. Enables workspaces with `azurerm` state; the bindings come from `deploy/crosscloud/gcp-host-azure-state`, applied after this root with its `crosscloud_inputs` output. `client_ids` (workspace → managed identity client ID) is that root's output: a client ID can't be known in advance, so this root is applied a second time with it. Refused on the minimal profile, whose runners reach Google APIs only and so can't reach Entra or Blob Storage: set `profile = "hardened"`. `client_ids` may name only workspaces with `azurerm` state; any other key is refused. |
| `deploy/gcp` | `deprivilege_default_service_accounts` | Default `true`: removes Editor from the project's default compute service account (not restored on destroy). |
| `deploy/gcp` | `preflight_owner_via_group` | Default `false`. Skips the preflight's check for a direct `roles/owner` binding, for a deployer who holds Owner through a group. |

## Outputs

| Output | Use |
|---|---|
| `api_url` | Passed to `iac login`. |
| `login_config` | Client IDs and host kind the CLI needs, plus `catalog` = `{ providers, module_sources, data_http_hosts, env_allowlist, data_source_allowlist }`; on GCP also `oauth_client_secret` when set. Sensitive on GCP: read it with `terraform output -json login_config`. |
| `agent_identities` | `deploy/azure` only. Null unless `enable_agent_id`; otherwise, per workspace, the agent identity's client ID, principal, sponsor, and blueprint IDs. |
| `workspace_identities` | Per workspace: principal ID or service account, for granting read access to state the platform doesn't own. Azure also gives `state_access` (scope, role, condition) and `external_state` (subscription_id, account, container, prefix, role, condition for each location in another subscription, which this root does not grant) per workspace. |
| `warm_runners` | Null unless some workspace has `warm_runner` on; otherwise, per such workspace, the warm instance's kind and name and its fixed monthly cost (Azure: kind `container_app`, plus its resource ID; GCP: kind `cloud_run_worker_pool`, plus its Pub/Sub topic and subscription). |
| `crosscloud_inputs` | Values to feed the matching cross-cloud root: names and IDs only, no secret. Azure: `null` without `gcp_state`. |
| `crosssub_inputs` | `deploy/azure` only. Per subscription other than the platform's holding `azurerm` state: `subscription_id`, `tenant_id`, `platform_subscription_id`, and `state_locations` by workspace, for `deploy/crosssub/azure-state`. Null when all `azurerm` state is in the platform's subscription. |
| `sample_estate` | Paths and names used by the quickstart and conformance suite; `null` without `deploy_sample_estate`. |
| `estimated_idle_cost` | Text note pointing to the cost table in the docs; it names each warm runner and its fixed monthly cost when there is one. |
| `resource_group_name` | Azure only: the platform's resource group. |
| `images_are_placeholders` | Both hosts: `true` while the placeholder images are deployed. |
| `integration_test_env` | GCP only: settings for the integration test in `internal/cloud/gcp`. |

## Guarantees of the roots

- `init` and `apply` work unchanged with Terraform and OpenTofu.
- `destroy` removes everything the root created, except that on the GCP hardened profile, while `hardened.protect_audit_data` is on, `destroy` is refused at plan time and deletes nothing (a `prevent_destroy` marker); removing the marker from state and applying with the setting off first lets `destroy` finish. On GCP `destroy` also turns the project's Data Access audit configuration off, does not give Editor back to the default compute service account, and needs a second pass about two hours after the last job ran, when Cloud Run releases the network. On the Azure hardened profile the audit Log Analytics workspace and the records table carry delete locks that Terraform keeps (`prevent_destroy`): `destroy` is refused until an operator removes them (docs/deploy-azure.md, Destroy), and destroyed Log Analytics workspaces stay recoverable for 14 days.
- No resource or role assignment above subscription or project scope.
- Role assignments for plan identities are defined only in the workspace modules and, for state in the other cloud or in another Azure subscription, in `deploy/crosscloud` and `deploy/crosssub`, so a review
  of those modules covers every permission a plan identity can hold. `CODEOWNERS` requires
  review of those modules.
- Images are referenced by digest, never by a mutable tag.
- The roots create secret containers but never secret values, and create no keys or client
  secrets for any platform identity, so the deployment's own state holds nothing sensitive.
  The one exception is the optional GCP `oauth_client_secret`, which the adopter supplies and
  Google treats as non-confidential.
- Platform storage accepts identity-based access only (no account keys, no public access),
  requires TLS 1.2 or later, and enforces retention with lifecycle rules.
- Access logging is on for platform storage, the record store (GCP: Firestore Data Access logs;
  Azure: Table Storage, part of the storage account's logs), and the secret store, and for the
  sample estate's state storage.
- Every resource that can carry tags or labels carries the root's; each module README lists the types that cannot.
- Each root documents a remote backend configuration; local state is for trying it out only.
