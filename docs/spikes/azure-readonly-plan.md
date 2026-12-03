# Spike: read-only plans on the azurerm backend, and minimal refresh roles (Azure)

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Research: [units with no state](../../specs/001-speculative-plan-platform/research.md#r8-units-with-no-state), [per-workspace state scoping](../../specs/001-speculative-plan-platform/research.md#r18-per-workspace-state-scoping), and [read-only roles for refresh](../../specs/001-speculative-plan-platform/research.md#r27-read-only-roles-for-refresh). Run on 2026-11-18, region
`eastus2`, with OpenTofu 1.13.9 and `azurerm` 5.14.0, in Container Apps jobs (the runner's
real environment), each with one user-assigned managed identity.

## Setup

- **State**: a storage account with account keys off and a `tfstate` container. The
  deploying service principal, standing in for an adopter's apply identity, held Storage
  Blob Data Owner on it and applied a small estate: a resource group, a storage account
  (account keys off), and a Key Vault (role-based). Its state is `estate.tfstate`.
- **Identity `full`**: Storage Blob Data Reader on the `tfstate` container.
- **Identity `prefix`**: Storage Blob Data Reader on the same container with an ABAC
  condition limiting reads to blob paths starting with `estate` (how
  `modules/azure-workspace` scopes a location that has a prefix).
- Each job downloaded `tofu` 1.13.9, wrote the estate's configuration, and ran the
  scenarios below with `ARM_USE_MSI=true`, the identity's client ID, and the backend's
  `use_azuread_auth = true`.

## Results

| Scenario | `full` | `prefix` |
|---|---|---|
| (a) `init`, then `plan -lock=false`, existing state, Reader on the estate's resource group | init ok; plan exit 0, "No changes" | same |
| (a) `plan -lock=false -refresh-only` | exit 2: storage account keys refresh to `null` (below) | same |
| (b) `init` for a key with no state object | **fails**: 404 on the state blob, then 403 on `PUT` | fails: 403 listing blobs (key outside its prefix) |
| (b) `plan -lock=false`, no state object | **fails**: `failed to lock azure state: PUT …/missing-unit.tfstate` 403 | fails (init) |
| (c) `plan` **without** `-lock=false` | fails: `Error acquiring the state lock`, `PUT` 403 | same |
| (c) `az storage blob lease acquire` on the state blob | denied | denied |
| (c) upload a new blob / overwrite the state blob / delete it | denied / denied / denied | denied |
| (c) `state pull` | ok, 9,342 bytes | — |
| (c) `state push -force -lock=false` of a changed state (serial + 1, new output) | **fails**: `Failed to persist state`, `PUT` 403 | — |
| (c) same, without `-force` | fails, `PUT` 403 | — |

After all runs the state blob's last-modified time was still the deployer's apply.

An identical-state `state push -force` exited 0 in a first run because OpenTofu skips the
upload when nothing changed; the blob was not modified. The changed-state push above is the
real test.

### (b) confirms the decision on units with no state

With no state object, both `init` and `plan -lock=false` try to take a lease or write an
empty state and fail with 403. A read-only identity can't plan a unit that has no state
against the real backend. The runner must check for the state object first
(`RunnerIdentity.StateExists`) and plan such a unit on an in-run local backend.

### A path-only ABAC condition breaks `init` (correction to the per-workspace state scoping decision)

The first `prefix` run used a condition on `blobs:path` only. `tofu init` failed:

```text
Error: Failed to get existing workspaces: error listing blobs: GET https://<account>.blob.core.windows.net/tfstate
RESPONSE 403: AuthorizationPermissionMismatch
```

`init` lists blobs to discover workspaces, and a List Blobs request has no blob path, so
the condition can't be met. OpenTofu lists with `prefix = <key> + "env:"`
(`internal/backend/remote-state/azure/backend_state.go`, `Workspaces`). The working
condition allows a list whose **request prefix** starts with the location prefix, and keeps
the path condition for every other read:

```text
(
 ( !(ActionMatches{'…/blobs/read'} AND NOT SubOperationMatches{'Blob.List'}) )
 OR
 ( @Resource[…/blobs:path] StringStartsWith '<prefix>' )
)
AND
(
 ( !(ActionMatches{'…/blobs/read'} AND SubOperationMatches{'Blob.List'}) )
 OR
 ( @Request[…/blobs:prefix] StringStartsWith '<prefix>' )
)
```

With it, `init` and `plan` work for keys under the prefix, and `init` is still refused for
a key outside it. `modules/azure-workspace` uses this form.

### The azurerm provider can't use the Container Apps identity endpoint

The first runs failed in the provider, not the backend:

```text
Error: building account: could not acquire access token to parse claims:
ManagedIdentityAuthorizer: failed to request token from metadata endpoint:
Get "http://169.254.169.254/metadata/identity/oauth2/token?…"
```

Container Apps has no instance metadata endpoint. Its identity endpoint
(`IDENTITY_ENDPOINT`) needs an `X-IDENTITY-HEADER` header, and the provider (5.14.0) can
set a custom endpoint and API version (`ARM_MSI_ENDPOINT`, `ARM_MSI_API_VERSION`) but not
headers. The OpenTofu backend uses the Azure SDK for Go, which handles Container Apps
itself, so `init` worked.

A loopback token endpoint that speaks the metadata protocol and gets tokens from the
container's identity endpoint fixed it: with `ARM_MSI_ENDPOINT` pointing at it, the
provider authenticated and refreshed. `internal/cloud/azure` now starts that endpoint in
`RunnerIdentity.PrepareAzure` (`tokenshim.go`, loopback only, the runner's own identity
only, `Metadata: true` required). It gives the tools nothing they couldn't already get from
`IDENTITY_ENDPOINT`.

### Minimal refresh roles

| Resource | Role that refreshes it |
|---|---|
| Resource group | Reader on the resource group |
| Storage account (account keys off) | Reader; see below |
| Key Vault (role-based) | Reader |
| State (backend) | Storage Blob Data Reader on the container (with the condition above for a prefix) |

Without Reader, refresh failed at the resource group (`AuthorizationFailed` on
`Microsoft.Resources/subscriptions/resourceGroups/read`). With Reader on the resource
group only, and no data-plane role on the estate's storage account or vault, `plan`
reported "No changes".

**Refresh-only shows false drift on storage accounts.** `plan -refresh-only` reported:

```text
# azurerm_storage_account.sa has changed
  - primary_access_key             = (sensitive value) -> null
  - primary_blob_connection_string = (sensitive value) -> null
  - primary_connection_string      = (sensitive value) -> null
  - secondary_access_key           = (sensitive value) -> null
  - secondary_connection_string    = (sensitive value) -> null
```

Reader can't call `listKeys`, so the provider records the keys as `null`, even though the
account has keys turned off. The same refresh as the deployer showed no changes. The only
way to avoid this is `Microsoft.Storage/storageAccounts/listkeys/action`, which returns
real keys. At the time of the spike that stayed an admin's opt-in `extra_read_actions` entry
(the read-only roles decision), off by default. It has since been withdrawn: `extra_read_actions` is now an allowlist
that accepts only `/read` actions on Azure ([modules/read-actions](../../modules/read-actions/README.md)),
because a storage key can write state, so key-listing can't be opted into at all. The drift
summary should treat changes confined to sensitive attributes as such, not as drift.

## Decisions

- The decision on units with no state holds: check for the state object first; plan a unit with no state on an in-run
  local backend.
- Per-workspace state scoping holds with a corrected condition: a prefix location needs the list-prefix clause.
- The read-only roles decision holds: Reader on the read scopes is the default. (Revised later: key-listing actions
  are no longer available even as an opt-in; see above.)
- The runner's Azure identity setup must include the loopback token endpoint; the
  environment variables alone don't work on Container Apps.

## Cleanup

The estate, the spike root, and their resource groups were destroyed after recording.
