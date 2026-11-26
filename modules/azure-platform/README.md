# modules/azure-platform

Shared platform resources for the Azure host, on both profiles. Used by `deploy/azure`. On
the hardened profile the root also passes `network` (the subnet from `modules/azure-hardened`
and the operator ranges), which puts the environment on that subnet and turns on the storage
and Key Vault firewalls.

| Resource | Notes |
|---|---|
| Resource group `rg-<name>` | Everything below lives here. |
| Storage account | Account keys off, no public blobs, TLS 1.2, infrastructure encryption, soft delete 7 days. Container `platform` (bundles, run output), table `records` (registry, runs, audit). Lifecycle rule deletes `ws/` and `content/` after `retention.output_days`. Old run and audit records in `records` are removed by the Plan API, which gets both periods as `SPECPLAN_RETENTION_OUTPUT_DAYS` and `SPECPLAN_RETENTION_AUDIT_DAYS`. |
| Log Analytics workspaces | `log-<name>` (cap `log_daily_cap_gb`, 30 days): every console and system log of the environment, and the storage and Key Vault access logs. `log-<name>-audit` (cap `audit_log_daily_cap_gb`, kept `retention.audit_days`): the environment's console logs through a WorkspaceTransforms data collection rule that keeps only the Plan API's audit lines, so the daily cap (counted after the rule) can't be filled by anything else. The environment logs through diagnostic settings (`logs_destination = "azure-monitor"`), which need no key, so both workspaces refuse shared-key authentication (`local_authentication_enabled = false`). Both refuse resource-context reads without workspace permissions (`allow_resource_only_permissions = false`). |
| Audit protection (`audit_protection.tf`) | Hardened profile only: a `CanNotDelete` management lock on the audit workspace and on the `records` table, with `prevent_destroy`, so Azure refuses to delete either (or the resource group) and Terraform refuses any plan that would remove a lock. Minimal: none, so destroy removes everything. |
| Sweep trigger | A Consumption Logic App calls `POST <api_url>/internal/sweep` every `sweep_interval_minutes` (15) as its own user-assigned identity, which holds only the API's `caller` app role and is the API's `SPECPLAN_SWEEP_PRINCIPALS`. About 0.05 USD a month. |
| Key Vault | Role-based access; purge protection from `key_vault_purge_protection`. Third-party credential secrets are created through the management plane with a placeholder value, so no secret value is ever in Terraform state. |
| Container Apps environment | Consumption only, no custom network: no fixed charge. |
| Plan API container app | Scales 0 to `api_max_instances`; image by digest; optional ingress IP allowlist (`api_allowed_cidrs`, plus the sweep Logic App's outbound addresses when set, so the sweep still reaches the API); user-assigned identity with Blob Data Contributor on `platform`, Table Data Contributor on `records`, Queue Message Sender on the account. No Key Vault access. |
| Entra applications | API (single tenant, v2 tokens, assignment required, `caller` app role, `access_as_user` scope; access tokens carry the optional claims `idtyp`, `xms_act_fct`, `xms_sub_fct`, which tell an agent identity's token from a developer's) and two pre-authorized public clients, CLI and agent, with redirect URIs `http://127.0.0.1` and `http://localhost`. The identifier URI and the pre-authorizations are one Microsoft Graph write (`msgraph_update_resource`) that destroy leaves to the application's deletion. No secrets or certificates. Owned by the deployer. |
| Image mirror | With `image_mirror`: an Azure Container Registry, Basic, no admin user, with an artifact cache rule per image (`mirror/planapi`, `mirror/runner`). Fixed cost about 5.07 USD a month (0.1666 USD a day). The `images` output gives the rewritten references and `image_registry` the registry the API and workspaces pull from. Refused together with `image_registry`, and for upstreams the cache can't read anonymously. |
| Runner blob role | Custom role with `blobs/read` and `blobs/add/action` only (no write, no delete). Assigned per workspace with an ABAC condition in `modules/azure-workspace`. |
| Budget | Optional subscription budget with email alerts at 80% spent and 100% forecast. The `budget` output names it, or is null when none is configured. |

The API gets `SPECPLAN_TRUSTED_PROXY_HOPS` from `trusted_proxy_hops` (default 1): the
Container Apps ingress is the one proxy that appends to `X-Forwarded-For`, on either profile.

## Tags

Every resource that can carry tags gets `tags`: Azure resources as a map, the Entra
applications and service principals as `key=value` strings, and the Key Vault secrets in
their management-plane body (`tests/hardening.tftest.hcl` checks each). These can't carry
tags, in Azure or in Entra: role definitions and role assignments, the storage container,
the plan policy blob (blobs have metadata, not resource tags),
table, and lifecycle policy, diagnostic settings, the Logic App's trigger and action (parts
of the workflow), app role assignments, the registry's cache rules, management locks, and
the budget. `random_*`, `time_sleep`, `terraform_data`, and the Graph and ARM write
resources (`msgraph_update_resource`, `azapi_update_resource`) create no Azure object of
their own.

With `image_registry` or `image_mirror` set, the API's identity gets AcrPull on that
registry and the app pulls its image with it. `rate_limits.service_max_concurrent_per_workspace`
reaches the API as `SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE`. `tests/` checks the
claims, redirect URIs, mirror, and API settings offline.

The deployer gets Storage Table Data Contributor on `records` so the apply can write the
workspace registry and assignments.

With `plan_policy_archive` set (`policy.tf`), the module uploads the adopter's policy
archive to the `platform` container as `policy/plan-policy.tar.gz`, outside `ws/` and
`content/` (so the retention rule never deletes it), and defines two custom roles at the
storage account: one for the deployer (`blobs/read`, `blobs/write`, `blobs/delete`),
assigned with a condition naming that one blob, and one with `blobs/read` only, which
`modules/azure-workspace` assigns to each runner with the same kind of condition. The
`plan_policy_archive` output carries the key, the SHA-256, and the reader role;
`plan_policy_access` shows the blob, both roles' actions, and the deployer's condition.
Without it nothing is created.
