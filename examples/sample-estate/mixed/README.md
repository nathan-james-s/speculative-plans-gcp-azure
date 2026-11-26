# Mixed sample estate: state in both clouds

Two units in one repository and one workspace, one with state in Azure Blob Storage and one
with state in Cloud Storage. On either host, `iac plan --all live` plans both in one request
and returns one combined result (spec US4). The unit whose state is in the host's own cloud is
read with the workspace's identity; the other through workload identity federation
([deploy/crosscloud](../../../deploy/crosscloud)).

| Unit | State | Refreshes |
|---|---|---|
| `live/azure-state` | `azurerm`, `<prefix>/azure-state/terraform.tfstate` | a resource group (Reader) |
| `live/gcp-state` | `gcs`, `<prefix>/gcp-state` | the state bucket (`storage.buckets.get`, in the plan-reader role) |

Each unit's `marker_id` is random at apply and recorded only in its state, so a plan that shows
no change for `terraform_data.marker` read the state for real.

## Use it

1. Pick an Azure storage account (Entra auth; account keys can stay off) with a `tfstate`
   container, a GCS bucket with uniform bucket-level access, a prefix such as `mixed`, the
   resource group of the account, and the bucket's project. Replace the placeholders in a
   copy:

   ```bash
   cp -R examples/sample-estate/mixed /tmp/mixed && cd /tmp/mixed
   grep -rl MIXED_ live | xargs sed -i.bak -e s/MIXED_STATE_ACCOUNT/<account>/g \
     -e s/MIXED_RESOURCE_GROUP/<resource group>/g -e s/MIXED_STATE_BUCKET/<bucket>/g \
     -e s/MIXED_PROJECT_ID/<project>/g -e s/MIXED_PREFIX/mixed/g
   find . -name '*.bak' -delete && git init -q && git add -A && git commit -qm mixed
   ```

2. Apply both units with your CI/CD's identities, the way they are normally applied; the
   platform never applies.
3. Register one workspace with both locations, in `deploy/azure` or `deploy/gcp`:

   ```hcl
   workspaces = {
     mixed = {
       state_locations = [
         { backend = "azurerm", account = "<account>", container = "tfstate", prefix = "mixed/" },
         { backend = "gcs", bucket = "<bucket>", prefix = "mixed/" },
       ]
       developers = ["<you>"]
     }
   }
   ```

   A developer is `google:<email>` on a GCP host and `entra:<object id>` on an Azure host.
   The host root must also allow state in the other cloud: `azure_state` on a GCP host,
   which needs `profile = "hardened"` there, or `gcp_state` on an Azure host.

   Then set up the other cloud for it ([deploy/crosscloud](../../../deploy/crosscloud)) and
   give the workspace read access for refresh: Reader on the resource group, and a
   plan-reader role in the bucket's project (`read_scopes` of the host root for its own
   cloud, of the cross-cloud root for the other).

4. Plan:

   ```bash
   iac plan --all live --workspace mixed
   ```

   Expected: one result with `=== plan: live/azure-state ===` and `=== plan: live/gcp-state ===`,
   no change to either `terraform_data.marker`, and exit 0.
