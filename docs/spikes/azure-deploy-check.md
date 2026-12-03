# Check: full apply and destroy of deploy/azure (minimal profile)

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Not a numbered spike: the end-to-end proof of the Azure root, its workspace module, and its
permission design, recorded before the conformance suite existed. Run on 2026-11-18 in a fresh subscription, region `eastus`, with
OpenTofu 1.13.9, `azurerm` 5.14.0, `azuread` 3.10.0, `azapi` 2.14.0, `msgraph` 0.6.0. The
deployer was a service principal: Owner on the subscription plus the Graph application
permission `Application.ReadWrite.OwnedBy`.

**Images were placeholders**: the API and runner images were not built yet when this
ran, so the API ran a public ASP.NET sample image (listening on 8080) and the
runners a public sample job image, both pinned by digest. This proves the infrastructure,
identities, and roles, not plan execution.

## Inputs

Two workspaces, state in an existing storage account in the same subscription:

- `ws-a`: whole container `state-a`; Reader on one resource group; one developer
  (the deployer); one third-party credential `atlas-ro-a`; one trusted GitHub repository.
- `ws-b`: container `state-b` with prefix `units/`; credential `atlas-ro-b`; 20-minute
  timeout.
- `api_allowed_cidrs` = one address; a 50 USD budget; `deploy_sample_estate = false`.

## Results

| Step | Result |
|---|---|
| `plan` with live preflight | passed: `missing_actions = []`, `can_register_apps = true`; the environment-quota warning fired while a spike environment still existed |
| `apply` | 61 resources. Environment created in 2 min 54 s |
| Re-`plan` | first showed 4 in-place updates (`workload_profile` added by Azure); fixed by declaring the Consumption profile; then "No changes" |
| API from the allowed address | 200 (cold start from zero: 28 s) |
| Registry records | `workspaces/ws-a`, `workspaces/ws-b`, and both assignments read back through `internal/cloud/azure.RecordStore` and pass `model` validation |
| Isolation, as `ws-a`'s identity | 23 of 23 as designed (below) |
| `destroy` | first cycle: failed on the placeholder secrets (below); second cycle: 61 destroyed, empty state |

### Bug found and fixed

The first apply failed reading back an assignment entity: its row key held `%` (from
the API's `PrincipalKey` escaping plus the store's own `%` escaping), and the `azurerm`
provider puts the key in the request URL unescaped, so the service answered 400. The Go
SDK escapes keys and was unaffected. The store's escape character is now `!`, and a
Terraform test and a Go test pin the same encoded key.

### Destroy failed on management-plane secrets, fixed

ARM can't delete a Key Vault secret (`405 DeleteNotSupported`), so the placeholder
secrets, created as `azapi_resource`, blocked the first destroy. They are now a one-off
`azapi_resource_action` PUT with `ignore_changes = all`: nothing to delete (the secrets go
with the vault), and the PUT can never run again to overwrite an admin's value.

### Second full cycle, final code

Apply 05:44:17 to 05:49:21 UTC (5 min 4 s, no errors); re-plan "No changes"; API 200;
destroy finished at 06:15:33 (61 resources; the environment alone takes 22-24 min).

### Isolation checks

A temporary manual job in the deployed environment ran as `ws-a`'s user-assigned identity
with the Azure CLI. The deployer had first written `ws/ws-a/runs/r1/request.json`,
`ws/ws-b/runs/r1/request.json`, `content/abc`, and `ws/ws-a/runs/r1/out/00000000`.

| Check | Expected | Got |
|---|---|---|
| read own `request.json` | allow | allow |
| read `ws/ws-b/…` | deny | deny |
| read `content/abc` | deny | deny |
| create own chunk `out/00000001` | allow | allow |
| create the same chunk again | deny | deny |
| overwrite own chunk `out/00000000` | deny | deny (content unchanged) |
| overwrite own `request.json` | deny | deny |
| create outside `out/` | deny | deny |
| create a chunk under `ws/ws-b/` | deny | deny |
| create under `content/` | deny | deny |
| delete own chunk | deny | deny |
| list own prefix | deny | deny |
| query the records table | deny | deny |
| receive from own queue | allow | allow |
| receive from `ws-b`'s queue | deny | deny |
| send to own queue | deny | deny |
| read own secret | allow | allow |
| read `ws-b`'s secret | deny | deny |
| list secrets | deny | deny |
| read own state container | allow | allow |
| lease own state blob | deny | deny |
| overwrite own state blob | deny | deny |
| read `ws-b`'s state | deny | deny |

This confirms the ABAC runner role (`blobs/read` and `blobs/add/action` only):
`add/action` creates a new blob and can't overwrite one.

### Idle cost, computed from list prices for the measured calls

- Each workspace's scaler calls `GetQueueMetadata` every 15 s: 84 calls in 10 minutes for
  two queues, about 172,800 a month per workspace. At 0.004 USD per 10,000 (queue
  operations, GPv2, East US) that is about 0.07 USD a month per workspace.
- Those calls are access-logged: about 1.3 KB per row, about 0.25 GB a month per
  workspace in Log Analytics. Free up to 5 GB a month per billing account, then
  2.30 USD/GB.
- Container Apps: no idle charge on Consumption with no dedicated profile, private
  endpoint, or planned maintenance (see [azure-identity-ingress](azure-identity-ingress.md)). Key Vault, Entra applications, managed
  identities, and the budget have no fixed charge. Storage capacity is a few cents.

So the minimal profile with two workspaces costs roughly 0.15 USD a month idle while the
free log allowance lasts, and about 1.30 USD a month beyond it.

## Cleanup

After the second destroy and the integration-test fixture's destroy, the subscription
had no resource groups, resources, custom role definitions, budgets, managed identities,
soft-deleted vaults, or soft-deleted Log Analytics workspaces, and no role assignments
except the two Owner assignments that existed before this work. Entra keeps destroyed
applications in deleted items for 30 days; they were purged by hand
(`DELETE /directory/deletedItems/<id>`, allowed with `Application.ReadWrite.OwnedBy`).
Resource provider registrations stay; they are a free subscription setting.

The soft-deleted Log Analytics workspaces left by the spike roots (which lacked
`permanently_delete_on_destroy`) were recovered and force-deleted. `deploy/azure` now sets
that feature.
