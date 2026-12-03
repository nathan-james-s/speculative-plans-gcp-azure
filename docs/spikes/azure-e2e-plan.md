# Check: one real speculative plan, end to end, on Azure

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Not a numbered spike: the first time the platform ran a plan on a cloud. Until now
`deploy/azure` had only been applied with placeholder images
([azure-deploy-check.md](azure-deploy-check.md)). Run on 2026-11-19 (UTC), region `eastus`,
OpenTofu 1.13.9, `azurerm` 5.14.0, with the Plan API and runner images built from this
repository (`make images`), the real `iac` CLI, a real Entra token, and a real runner job.
Everything was destroyed afterwards (see Cleanup).

## Setup

- **Images**: pushed to an Azure Container Registry (Basic, 0.1666 USD a day, admin user
  off) in the same subscription and referenced by digest. Nothing was pushed to a public
  registry. The apps pull with their managed identities through the new `image_registry`
  variable (below).
- **Estate**, built for this check and kept outside the repository:
  - a storage account (account keys off) with a `tfstate` container;
  - unit `units/rg`: one `azurerm_resource_group` with three tags, applied by the deployer,
    state at `units/rg/terraform.tfstate` in that container;
  - unit `units/fresh`: a resource group that was never applied; no state object;
  - unit `tg/rg`: a Terragrunt unit (`remote_state` with `generate`), never applied, with a
    data source that reads the estate's resource group.
- **Platform**: `deploy/azure`, minimal profile, two workspaces:
  - `e2e`: state location `{ azurerm, <state account>, tfstate, prefix "units/" }` (so the
    prefix ABAC condition is in play), Reader on the estate's resource group, one developer;
  - `e2e-b`: prefix `other/`, nobody assigned.
  - `catalog.providers = ["hashicorp/azurerm", "hashicorp/null"]`.
- **Caller**: the deployer service principal, listed as the `e2e` developer. The root
  assigns every listed principal the API's `caller` app role, so a client-credentials
  request for `api://<api client id>/.default` returns a v2 token with that principal's
  `oid`. The CLI has no Azure sign-in yet (`iac login` is not built); it reads the token
  from `IAC_TOKEN`, which is how it was given here. The CLI's `catalog_file` held the same
  catalog as the deployment.
- **Change under test**: in the working copy of `units/rg`, tag `stage` changed from
  `"one"` to `"two"` (uncommitted).

Apply: 59 resources in 19 min 50 s, no errors; the Container Apps environment alone took
16 min 35 s. The API answered `/healthz` with 200 and an unauthenticated `/v1/whoami` with
401 straight away. `iac whoami` returned the principal, caller type `developer`, and
workspace `e2e` with `plan, drift, generate`.

## What worked first time

The deploy with real images from a private registry, the token, `whoami`, upload, dispatch
through the queue, the job scaler, `ClaimRun`, the runner's gates, the azurerm backend with
the prefix condition, the provider through the loopback token endpoint, redaction, the
status chunk, the event stream, and the CLI's exit codes. No Go code had to change.

## What broke, and the fixes

| # | Failure | Fix |
|---|---|---|
| 1 | The root had no way to pull from a private registry: images had to be public. | New `image_registry = { server, id }` in `deploy/azure`. The API's identity and each workspace's identity get AcrPull (pull only) on that registry and the app and jobs pull with those identities; no password or admin user. The grant for the plan identity is in `modules/azure-workspace/main.tf` with every other role it holds. `tests/registry.tftest.hcl` covers it offline. |
| 2 | `iac check` (and so every plan) was denied: `provider azurerm … is not in the approved catalog`. `deploy/azure` hard-coded `catalog.providers = []` and its `catalog` variable had no `providers` key, so no deployment could approve any provider. | `catalog.providers` added to the root variable (same shape as `deploy/gcp`) and passed through. The default is still empty, so **a default deployment denies every plan until providers are listed**; see Follow-ups. |

Failure 2 was found before the first run, by the CLI's local source check with the
deployment's catalog.

## Evidence

### 1. The plan

`iac plan units/rg`, timed from the CLI's own output lines:

| Moment | Seconds after `run … started` |
|---|---|
| First progress line (`[units/rg] starting`) | 35.1 |
| `azurerm_resource_group.estate will update`, counts | 40.1 |
| Plan text and policy result printed | 42.1 |
| CLI exit | 42.3 |

The run record agrees: created 01:27:56.7, started 01:28:32.9, finished 01:28:39.0 (42.2 s;
the plan itself took 6.1 s). The wait is the job starting from zero: the scaler polls every
15 s and the execution started 13 s after the submit, then the container started and
claimed the message. The four later dispatched runs showed first output after 27 to 37 s.

Plan text, as returned:

```text
OpenTofu will perform the following actions:

  # azurerm_resource_group.estate will be updated in-place
  ~ resource "azurerm_resource_group" "estate" {
      ~ tags = { app = "specplan", purpose = "e2e", stage = "one" } -> { app = "specplan", purpose = "e2e", stage = "two" }
        # (5 unchanged attributes hidden)
    }

Plan: 0 to add, 1 to change, 0 to destroy.
```

Structured summary (`iac result <run> --json`): `counts = { add 0, change 1, destroy 0,
import 0 }`, one resource `azurerm_resource_group.estate`, action `update`,
`changed_attributes = ["tags"]`. Policy result `pass`. Run status `succeeded`, exit code 2;
the CLI exited 2.

### 2. State untouched

| | Before | After the plan | After all runs |
|---|---|---|---|
| ETag | `0x8DF45D9345ED8CB` | same | same |
| Content-MD5 | `W58beVeQ4gd8YpjpLl/gzQ==` | same | same |
| SHA-256 of the content | `16c6d97b…0bc7af` | same | same |
| Last modified | 01:05:29 (the deployer's apply) | same | same |
| Lease | `available`, `unlocked` | same | same |

The container held exactly one blob before and after: no lock blob, no new state. The plan
identity's role assignments, listed from the live system, were: Storage Blob Data Reader on
the `tfstate` container (with the prefix condition), Reader on the estate's resource group,
the custom runner blob role on `platform` (with its condition), the two queue roles on its
own queue, and AcrPull on the registry. Reader on blobs can't take a lease
([azure-readonly-plan.md](azure-readonly-plan.md)); a lease taken and released would not
show in the blob's properties, so the role list is the proof that none was possible.

### 3. A unit with no state

`iac plan units/fresh`: succeeded, exit code 2, `1 to add`, plan text
`# azurerm_resource_group.fresh will be created`. First progress after 32.1 s, result after
36.1 s. The container's blob list was identical before and after: no state object was
created for the unit. The Terragrunt unit `tg/rg` (also without state) planned the same
way in 42.1 s and its data source read the live resource group.

### 4. Denials

| Case | Result |
|---|---|
| `local-exec` provisioner, normal CLI | Stopped locally in 0.2 s: `units/bad/main.tf:17: tf.provisioner: provisioners run commands; remove the provisioner block`. Nothing sent. Exit 3. |
| Same bundle sent with the CLI's local check switched off (a test build) | Run `denied`, check `source_policy`, the same finding, 32.1 s after submit. Exit 3. The run has one output chunk (the status), no exit code, and `started_at` equal to `finished_at`: no unit started, no tool ran. |
| Backend pointing at container `unregistered` in the same account | `workspaces:resolve` answered "not onboarded"; the CLI fell back to the caller's only workspace. Run `denied`, check `location_rule`: `Unit "units/x" keeps its state in azurerm account "<state account>" container "unregistered" key "units/x/terraform.tfstate", which is not registered to workspace "e2e".` One output chunk. Exit 3. |

### 5. Callers who may not

| Caller | Result |
|---|---|
| No token (`curl`, GET and POST) | 401, check `authentication` |
| CLI without `IAC_TOKEN` | `not signed in`, exit 4, nothing sent |
| Malformed token | 401 |
| A real Entra token for the same principal but another audience (Azure Resource Manager) | 401 |
| Valid token, `--workspace e2e-b` (no assignment) | 403, check `authorization`: `… has no assignment for workspace "e2e-b"`. Exit 4. The run is recorded as `rejected` and nothing was dispatched: the job had exactly four executions for the four dispatched runs at that point. |

### 6. Records and logs

- **Run records**: one per run in the `records` table, with requester, workspace, scope,
  bundle digest, status, exit code, policy result, chunk count, and times; plus one
  per-caller index row each.
- **Audit records**: two per dispatched run (admission with the source revision and dirty
  flag, completion with status, exit code, and policy result) and one for the rejected
  request (`decision: authorization`). The same events are in the API's log as `audit`
  lines.
- **Runner logs** (Log Analytics, all executions): two kinds of line only, `run finished`
  (workspace, run ID, status, exit code, policy) and `cloud credentials not available`
  for `gcp`. Runner, API, and system logs were searched for JWTs, bearer values, the
  identity header, `client_secret`, `access_token`, signatures, and long base64 or hex
  strings: the only matches were bundle digests, a git revision, and URL paths.

## Follow-ups (not fixed here)

- **Default catalog approves no provider.** Both roots default `catalog.providers` to
  empty, and the source check then denies everything. Either default it to the runner
  image's mirror list or make it required; the contract's `catalog` row doesn't mention
  providers at all.
- **`image_registry` is not in `contracts/deploy-variables.md`** (frozen). `image_mirror`
  (the root creating and filling a registry) is still not built.
- **No offline test for the root's catalog pass-through.** A root-level `tofu test` needs
  every provider mocked with well-formed IDs, and `override_module` did not stop OpenTofu
  from evaluating the modules; it was not finished here.
- **Azure sign-in in the CLI** is still `IAC_TOKEN` only.
- **Audit details**: a run denied by the runner has completion `decision: allowed`
  (`status: denied` carries the outcome); completion records don't repeat the source
  revision; a 401 has a log line but no audit record (there is no principal).
- **`iac plan --all`** finds Terragrunt units only; on plain roots it fails with
  `no Terragrunt units`.
- **Cold start**: about 30 s from submit to the runner's first line, almost all of it the
  job starting. The runner image is 345 MB.
- `deploy/azure/.terraform.lock.hcl` is rewritten by whichever of `tofu init` and
  `terraform init` ran last, so `make tf-validate` in the same checkout breaks a
  deployment's next command until `init` is run again.

## Not verified

- A principal **without** the `caller` app role being refused a token by Entra. An
  attempt to create a second application with a secret for this failed (the service
  principal and secret could not be created with the deployer's Graph permission), and it
  was removed.
- Interactive developer sign-in (browser or device code), GitHub OIDC callers, service
  callers with quotas, third-party credentials, `drift`, `generate`, `--fast`, timeouts,
  and the hardened profile.
- Redaction of a real secret value: this estate has none.

## Cleanup

Destroy order: the platform (59 resources, 26 minutes, almost all of it the Container Apps
environment), then the estate unit, then the registry and state storage account. The four
Entra applications created here (the platform's three and the unused test application)
were deleted and purged from deleted items. The registry login used a throwaway Docker
configuration directory, which was deleted.

Checked afterwards with the deployer's credentials: no resource groups, no resources, no
Container Apps environments, no custom role definitions, no budgets, no soft-deleted Key
Vaults, no soft-deleted Log Analytics workspaces, no owned or deleted Entra applications,
and no role assignments except the two Owner assignments that existed before.

Cost: the registry for about 70 minutes (0.01 USD), under a minute of runner time and a
few minutes of API time on Consumption, and a few megabytes of storage and logs: a few
cents in total.
