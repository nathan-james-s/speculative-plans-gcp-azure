# modules/gcp-workspace

One workspace on the GCP host: its read-only plan identity, its runner job, the grants that
identity holds, its secrets' access, and its records. `deploy/gcp` calls it once per
workspace with the `workspace_inputs` output of [modules/gcp-platform](../gcp-platform).
Every permission a GCP plan identity holds is granted in this module (or, for state in
Azure, in [deploy/crosscloud/gcp-host-azure-state](../../deploy/crosscloud/gcp-host-azure-state)),
so a review of it covers them all.

## What it creates

| Resource | Notes |
|---|---|
| Service account `<name>-ws-<workspace>` | The plan identity, also the runner job's identity. No key. Long names are shortened with a hash to fit 30 characters. |
| Cloud Run job `<name>-ws-<workspace>` | One task, no retries, 2 vCPU and 4 GiB, all traffic through the platform's network (`runner_tag`). Its timeout is `run_timeout_minutes` plus 5 minutes, a backstop: the runner and the API enforce the run time limit. Its environment holds names and settings only, never a secret. |
| Managed folder `ws/<workspace>/` in the platform bucket | Where the API puts the workspace's run requests and bundles and the runner writes output. |
| Custom role `<name>_rn_<workspace>` | `storage.objects.get` only, for reading run inputs by name. |
| Custom role `<name>_rd_<workspace>` in each read scope | The plan-reader role: the root's control-plane read permissions plus `extra_read_actions`, both checked by [modules/read-actions](../read-actions). |
| Managed folder per state prefix | In the adopter's state bucket, named after the prefix. |
| Firestore documents | The workspace record (`workspaces`) and one assignment record per principal (`assignments`), in the form the Plan API reads. |
| With `warm_runner` only ([warm.tf](warm.tf)): Pub/Sub topic and pull subscription `<name>-ws-<workspace>-warm`, Cloud Run worker pool `<name>-wp-<workspace>` | The warm runner: one instance of the runner image waiting for an offer, with the job's service account, network path (subnet, network tag, all traffic), image and environment, its own CPU and memory (`warm_runner_size`, by default 1 vCPU and 1 GiB), plus `SPECPLAN_RUNNER_MODE=warm` and its subscription. Manual scaling, one instance. The subscription keeps an offer 10 minutes, has a 60 s ack deadline, never expires, and has no dead-letter topic. Long worker pool names are shortened with a hash to fit 49 characters. A fixed monthly charge ([docs/cost.md](../../docs/cost.md)). With the switch on, the job also gets `SPECPLAN_RUN_CLAIM=true`; with it off, nothing here changes. |

## What the plan identity is granted

- `roles/storage.objectViewer` on each of its gcs state locations: on the managed folder of
  the prefix, or on the bucket when the prefix is empty. Nothing that writes, so no lock and
  no state write. A state bucket must use uniform bucket-level access, and a state location
  in the platform's own bucket is refused.
- The plan-reader role in each project in `read_scopes`. Never `roles/viewer`.
- The `<name>_rn_<workspace>` role (read by name, no listing) on `ws/<workspace>/` of the
  platform bucket.
- `roles/storage.objectCreator` on the platform bucket, with a condition that limits it to
  objects named `ws/<workspace>/runs/<run>/out/...`, where `<run>` is one path segment.
  Creating can't replace an object, so the runner can't plant a request or bundle, nor
  overwrite output once written. The condition does not say which run: a runner can create
  output names under any run of its own workspace.
- With `plan_policy_archive` set: the `<name>_rn_<workspace>` role on the platform bucket,
  with a condition naming exactly the archive's object (`policy/<name>.tar.gz`). The role
  has `storage.objects.get` only, so no listing, no write, no delete.
- `roles/secretmanager.secretAccessor` on each secret in `third_party_credentials`.
- With `warm_runner` on: `roles/pubsub.subscriber` on its own warm subscription (pull and
  acknowledge), nothing on the topic, so it can't offer a run.

It holds no Firestore role, nothing on the job or the worker pool, and nothing on other
workspaces' prefixes. The Plan API gets `roles/run.jobsExecutorWithOverrides` on the job and
nothing else on it, and, with `warm_runner` on, `roles/pubsub.publisher` on the workspace's
warm topic only; it holds no role on the worker pool.
After the grants the apply waits `iam_propagation_seconds` (120 by default), so a run
started right after a fresh apply finds them in effect.

For `azurerm` state the module grants nothing in Azure: it passes the workspace's Azure plan
identity to the runner by name (`SPECPLAN_AZURE_FEDERATION`), once `azure_state.client_id`
is set, and warns until then.

## Inputs

| Variable | Notes |
|---|---|
| `platform` | `modules/gcp-platform`'s `workspace_inputs`: project, region, name, profile, labels, runner image, catalog, platform bucket, database, network, subnet, runner tag, API member, secrets parent. |
| `workspace` | Lowercase letters, digits, and hyphens, 3-40 characters. |
| `state_locations` | `{ backend, bucket, prefix, account, container }`; gcs locations get read access here. |
| `read_scopes` | Project IDs the plan identity may read for refresh. |
| `base_read_permissions` | Control-plane read permissions in every plan-reader role. |
| `extra_read_actions` | Extra permissions an admin chose; refused unless `modules/read-actions` accepts them. |
| `third_party_credentials` | Environment variable name to Secret Manager secret ID. |
| `run_timeout_minutes` | Run time limit, default 30. |
| `warm_runner` | Default `false`. Keep one runner waiting in a worker pool, offered each run through Pub/Sub ([warm.tf](warm.tf)). |
| `warm_runner_size` | Default `{ cpu = "1", memory = "1Gi" }`. The warm instance's limits; a size Cloud Run does not offer is refused. The job keeps 2 vCPU and 4 GiB. |
| `plan_policy_blocking` | Whether a plan policy failure fails the run. |
| `plan_policy_archive` | `modules/gcp-platform`'s `plan_policy_archive` output (`{ key, sha256 }`), or `null` (the default) for the policy in the runner image. The runner gets both in its environment and may read that one object. |
| `iam_propagation_seconds` | Wait after the grants, default 120. |
| `assignments` | Callers of the workspace, as the Plan API reads them: `{ principal, caller_type, operations, quota }`. |
| `azure_state` | `{ tenant_id, subscription_id, client_id }` for `azurerm` state, or `null`. |

## Outputs

| Output | Notes |
|---|---|
| `service_account` | The plan identity's email. |
| `service_account_unique_id` | Its unique ID, the subject of Azure federation. |
| `azure_federation` | For the cross-cloud root: the subject and the `azurerm` locations; `null` without `azurerm` state. |
| `state_access` | The managed folders and buckets the plan identity may read. |
| `job` | The runner job, once its grants are in effect. |
| `runner_environment` | The job's environment (configuration only). |
| `policy_archive_access` | The plan policy archive grant (bucket, role, condition); `null` without an archive. |
| `warm_runner` | `null` unless `warm_runner` is on; then the worker pool's kind, name and ID, the topic, the subscription, and its CPU and memory. |

## Labels

Every resource that can carry labels gets the platform's labels plus
`workspace = <workspace>`: the Cloud Run job and its executions, and, with `warm_runner`,
the worker pool and its revisions, the Pub/Sub topic, and the subscription. These types
cannot carry labels and are not labelled: the service account, custom roles, managed
folders, IAM members (bucket, managed folder, project, secret, job, topic, subscription),
and Firestore documents. `time_sleep` creates nothing in the cloud.

Mocked tests: `tests/` (`tofu test` or `terraform test` in this directory).
`guarantees.tftest.hcl` pins the narrowest grants (secret access per secret, the
create-only output grant and its condition) and the labels per resource type.
`grants.tftest.hcl` pins the complete set: it reads this module's `.tf` files and fails
when an IAM resource or a module call is added that it does not list, and it pins the role,
resource, member and condition of every grant, so the plan identity holds exactly what is
listed above (no Firestore role among them).
