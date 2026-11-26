# modules/azure-workspace

One workspace on the Azure host: one read-only identity, one dispatch queue, one
event-driven runner job (Principle IV). **Every role a plan identity holds is defined in
`main.tf`**, so reviewing that file reviews every permission a plan identity can have.

| Access | Grant |
|---|---|
| Its dispatch queue `run-<workspace>` | Storage Queue Data Message Processor and Storage Queue Data Reader on that queue only. The job's scaler uses the same identity and needs Reader. |
| Platform blobs | Custom runner role (`blobs/read`, `blobs/add/action`) on the `platform` container with an ABAC condition: read only under `ws/<workspace>/`, create only under `ws/<workspace>/runs/*/out/`, and the create action only as Put Blob, Put Block List, or Copy Blob (the `Blob.Write.WithTagHeaders` suboperation), because Azure's create action also authorizes Append Block. No overwrite, no append, no delete, no listing, no `content/`. |
| The plan policy archive (`plan_policy_archive`, only when the deployment has one) | The platform's policy reader role (`blobs/read` only) on the `platform` container with an ABAC condition naming exactly the archive's blob (`policy/<name>.tar.gz`). No listing, no write, no create, no delete. The job and the warm runner get `SPECPLAN_PLAN_POLICY_ARCHIVE` and `SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256`. |
| Records table | **None.** |
| State locations | Storage Blob Data Reader on each container. A location with a prefix adds an ABAC condition: reads only under the prefix, and lists only with a request prefix under it (`tofu init` lists blobs). Reader can't take a lease, so it can't lock or write state. |
| Read scopes | Reader on each subscription or resource group, except the two cases below. |
| A read scope that contains the platform's resource group (the platform's subscription) | A custom role, `<name>-plan-scoped-reader-<workspace>-<suffix>`, defined at that subscription: `*/read` minus the actions that read platform data (Log Analytics queries, search, and shared keys; resource-context log queries; Logic App run and trigger history; Container Apps job executions and detectors). Built-in Reader is not granted there. See [Read scopes and the platform's resource group](#read-scopes-and-the-platforms-resource-group). |
| A read scope that is the platform's resource group | **Refused** at plan time. |
| `extra_read_actions` | A custom role with exactly those actions, on the read scopes. Off by default. Only actions [modules/read-actions](../read-actions) accepts (`/read` actions); key-listing and SAS actions are refused. With a scope that contains the platform's resource group, an action the custom reader subtracts is refused too. |
| Third-party credentials | Key Vault Secrets User on each mapped secret only. |
| Runner image | AcrPull on the registry in `image_registry` (the adopter's registry or the platform's image mirror), only when the deployment pulls from a private registry. Pull only. |

## Read scopes and the platform's resource group

Built-in Reader is `*/read`, and in the platform's resource group several `/read` actions read
platform data rather than configuration: `Microsoft.OperationalInsights/workspaces/query/read`
(and per table), `search/read`, `sharedKeys/read` and `listKeys/read` on both Log Analytics
workspaces (every workspace's runner logs, the audit copy), `Microsoft.Insights/logs/*/read`
(the same logs through the environment's own scope), `Microsoft.Logic/workflows/runs/*` and
`triggers/histories/read` (the sweep's inputs and outputs), and
`Microsoft.App/jobs/executions/read` and the `detectors/read` actions (other runs' executions
and diagnostics). With Reader on the platform's subscription, a plan identity could read
another workspace's runner output in the logs.

A read scope is a subscription (its ID, or `/subscriptions/<id>`) or a resource group
(`/subscriptions/<id>/resourceGroups/<name>`); the module refuses any other shape whoever
calls it. A management group or the root scope contains the platform's resource group, and a
single resource may be inside it, and neither can be told apart from an ordinary scope by
comparing it with the platform's subscription and resource group.

So the module refuses a read scope that is the platform's resource group, and on a scope that
contains it grants the custom role above instead of Reader. Its `NotActions` subtract from
that role only; they are not a deny. So `extra_read_actions` that match one of them are
refused on such a scope, and the module grants the identity no other role in the platform's
group that has any of them (its roles there are on its own queue and blob prefix). The list is
`local.platform_data_actions` in `main.tf`; `tests/read_scopes.tftest.hcl` pins it.

The platform's Log Analytics workspaces also refuse resource-context queries without
workspace permissions (`allow_resource_only_permissions = false`, in
`modules/azure-platform`).

## Tags

The identity, the runner job, and the warm runner carry the deployment's `tags` plus
`workspace = <name>` (the warm runner also `role = warm-runner`); `tests/hardening.tftest.hcl`
checks each. These can't carry tags: the dispatch queue (Azure Storage queues have metadata,
not tags), role definitions and role assignments, and the registry's table entities.

## Warm runner

`warm_runner = true` (default `false`) adds `warm.tf`'s Container App `wr-<workspace>` (the
job name's rule: a shortened, hashed name past 29 characters): one Consumption replica, no
ingress, no Dapr, the job's image, size, registry, and environment plus
`SPECPLAN_RUNNER_MODE=warm` and `SPECPLAN_WARM_POLL_INTERVAL`, under the same user-assigned
identity. It adds no role. The job's environment then gets `SPECPLAN_RUN_CLAIM=true`, so both
claim each run before reading it. `warm_poll_interval_seconds` (1 to 10, default 3) is how
often the instance polls the queue while it waits. With the switch off the module plans
exactly what it did before (`tests/warm.tftest.hcl`).

## Shared containers

Several workspaces may share one state container under different prefixes. The module
refuses at plan time:

- a location that overlaps one in `other_state_locations` (every other workspace's
  locations, which `deploy/azure` passes): same account and container, and one prefix
  starts with the other; an empty prefix is the whole container;
- two of its own locations that overlap;
- a prefix that starts with `/` or contains a quote or backslash, which could change the
  meaning of the ABAC condition it is written into;
- a location in the platform's own storage account (`platform.storage_account_name`), which
  holds every run's inputs and output.

The `state_access` output lists each state grant with its scope, role, and condition.
State storage accounts are looked up in the deploying subscription. A location whose
`subscription_id` names another subscription is neither looked up nor granted here (the
module has no rights there): the `external_state` output lists it with the role and
condition [deploy/crosssub/azure-state](../../deploy/crosssub/azure-state) must grant, both
taken from [modules/azure-state-read](../azure-state-read), as this module's own are. The
runner and the workspace record get such a location like any other.

## Assignments

`assignments` must use the principals the Plan API produces: `entra:<object id>`,
`entra:agent:<client id>` (lowercase GUIDs), or `github:<owner id>/<repository id>`
(canonical decimal). `github:` and `entra:agent:` principals are always `cloud_agent`;
`generate` is for developers only; a `service` caller needs a quota; one assignment per
principal.

The job runs one execution per queue message (`queueLength` 1), at most
`max_concurrent_runs` at once, never retries (`replicaRetryLimit` 0), and times out after
the workspace's run timeout plus five minutes. The runner takes its run ID from the
message with `internal/cloud/azure.ClaimRun`.

The module also writes the workspace record and its assignments to the registry, in the
layout `internal/cloud/azure.RecordStore` reads.

Names: queue `run-<workspace>` and job `job-<workspace>`, shortened with a hash when the
workspace name has `--` or is too long for a job name (32 characters). `tests/` checks the
derivation, the shared-container conditions, and the input rules offline with
`tofu test` or `terraform test`; the Go tests check the same name table.
