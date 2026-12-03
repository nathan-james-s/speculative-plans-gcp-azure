# Cross-cloud state

Either host can plan units whose state is in the other cloud. Access to the other cloud is by
workload identity federation only: no key, client secret, certificate, HMAC key, or SAS is
created or stored anywhere, in either direction. Each workspace gets its own read-only
identity in the other cloud, which only that workspace's runner can act as.

A single-cloud adopter needs none of this, and no account in the other cloud: leave
`gcp_state` (Azure host) or `azure_state` (GCP host) unset.

| Root | For | Applied by | Creates |
|---|---|---|---|
| [`azure-host-gcp-state`](azure-host-gcp-state) | an Azure-hosted platform, state in GCS | Owner on the GCP project, who can also register an Entra application (the `deploy/azure` deployer can) | the audience application (assignment required, a `runner` role assigned to each workspace's managed identity), a workload identity pool and provider trusting it, one service account per workspace that only its managed identity may impersonate, read access to the workspace's gcs state locations, and a plan-reader role in its read scopes |
| [`gcp-host-azure-state`](gcp-host-azure-state) | a GCP-hosted platform, state in Azure Blob Storage | Owner on the Azure subscription | one managed identity per workspace with one federated credential trusting that workspace's service account, Storage Blob Data Reader on its azurerm state locations (with a prefix condition), and Reader on its read scopes |

Both roots take the host root's `crosscloud_inputs` output unchanged, so the names the runners
use and the names these roots create always match. Neither root writes anything the host
roots or the Plan API read at run time.

## Azure host, state in GCS

1. In `deploy/azure`, set `gcp_state = { project_id, project_number }` and give workspaces
   `gcs` locations (`{ backend = "gcs", bucket = "...", prefix = "team/" }`; a prefix is
   empty or ends in `/`). Apply. Each runner now knows its audience, pool provider, and
   service account by name.
2. In this directory's `azure-host-gcp-state`:

   ```bash
   terraform -chdir=../../azure output -json crosscloud_inputs > crosscloud_inputs.json
   echo "{\"crosscloud_inputs\": $(cat crosscloud_inputs.json)}" > inputs.auto.tfvars.json
   tofu init && tofu apply
   ```

   Optionally set `read_scopes` (GCP projects each workspace may read for refresh) and
   `extra_read_actions` (from the shared allowlist, `modules/read-actions`).
3. Plan. Nothing else changes in `deploy/azure`.

State buckets must use uniform bucket-level access (managed folders need it).

## GCP host, state in Azure

1. In `deploy/gcp`, set `azure_state = { tenant_id, subscription_id }` and give workspaces
   `azurerm` locations. Apply. This creates the service accounts whose unique IDs the
   federated credentials trust.
2. In `gcp-host-azure-state`, with `crosscloud_inputs` from `deploy/gcp`, `subscription_id`,
   and `location`, apply. Optionally set `read_scopes` (Azure scopes for Reader) and
   `extra_read_actions`. In either root, `extra_read_actions` for a workspace with no
   `read_scopes` are refused: they are granted only in the read scopes.
3. Set `azure_state` in `deploy/gcp` to this root's `azure_state` output (it adds
   `client_ids`, one per workspace) and apply `deploy/gcp` again. Until then plans of those
   workspaces' azurerm units fail with "Credentials for azure could not be prepared".

**Egress: use `profile = "hardened"`.** On the GCP host's `minimal` profile a runner reaches
Google APIs only, so it can't reach Entra or Blob Storage, and `deploy/gcp` refuses
`azure_state` there at plan time. On the hardened profile `deploy/gcp` adds
`login.microsoftonline.com`, `management.azure.com`, and each state account's
`<account>.blob.core.windows.net` to the runners' allowlist on its egress proxy, and nothing
else in Azure is reachable. A hardened deployment planned the mixed sample estate this way on
real accounts ([docs/deploy-gcp.md](../../docs/deploy-gcp.md#state-in-azure),
[docs/spikes/gcp-to-azure.md](../../docs/spikes/gcp-to-azure.md)).

Step 2 as commands, from the repository root:

```bash
(cd deploy/gcp && tofu output -json crosscloud_inputs) > crosscloud_inputs.json
cd deploy/crosscloud/gcp-host-azure-state
jq -n --slurpfile ci ../../../crosscloud_inputs.json \
  '{crosscloud_inputs: $ci[0], subscription_id: "<subscription id>", location: "eastus"}' \
  > inputs.auto.tfvars.json
tofu init && tofu apply
tofu output -json azure_state   # step 3: set this as azure_state in deploy/gcp
```

The resource group it creates is `rg-<name>-xc`.

## When workspaces change

Apply the cross-cloud root again, with a fresh `crosscloud_inputs`, after every host apply that
adds a workspace with state in the other cloud, removes one, or changes its locations. The
host's apply doesn't touch what this root created. When you offboard a workspace in particular,
its identity in the other cloud keeps its read access to the workspace's state and read scopes
until this root is applied with inputs that no longer name it.

## What each root guarantees

- Plan identities in the other cloud can read state and nothing more: object viewer on a
  managed folder or bucket in GCP, Storage Blob Data Reader in Azure. Neither can write state
  or take a lock (constitution Principle I).
- One identity per workspace, and only that workspace's runner can act as it: one subject per
  service account in GCP, one federated credential per managed identity in Azure (Principle
  IV).
- Extra read permissions pass the same allowlist as the host roots and the permission drift
  check.
- Everything that can carry a tag or label is tagged `app = specplan` (see "Tags and
  labels" below); destroy removes everything the root created. Google keeps a deleted workload identity pool's ID for 30 days; `deploy/azure`
  derives the pool ID from its random suffix, so a new deployment uses a new ID.

## Tags and labels

Each root sets `app = specplan` and `managed-by = terraform` itself, over any value its
`tags` or `labels` variable gives for those two keys, and its tests assert them on every
resource type that can carry them.

- **`azure-host-gcp-state`** (`labels`): the Entra application, whose tags are plain
  strings, so each label is written `key=value`. These types cannot carry labels and are
  not labelled: the workload identity pool and its provider, the service accounts, custom
  roles, managed folders, IAM members (service account, bucket, managed folder, project),
  project services, and the application's role assignments. The application's service
  principal is not tagged either: Entra reads a service principal's tags as switches for
  how it is shown and used, and the root sets none. `random_uuid`, `time_sleep` and
  `terraform_data` create nothing in the cloud.
- **`gcp-host-azure-state`** (`tags`): the resource group and each managed identity, which
  also carries `workspace = <workspace>`. These types cannot carry tags and are not
  tagged: federated identity credentials, role assignments, and role definitions.
  `time_sleep` and `terraform_data` create nothing in the cloud.

The spikes behind these choices: [azure-to-gcp.md](../../docs/spikes/azure-to-gcp.md) and
[gcp-to-azure.md](../../docs/spikes/gcp-to-azure.md).
