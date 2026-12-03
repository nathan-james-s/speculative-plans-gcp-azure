# Spike, local half: refresh-only drift with no submitted code

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-20. Machine: macOS arm64, offline. Tools: OpenTofu 1.13.9 (`versions.env`).
Providers: `hashicorp/time` 0.14.2, `hashicorp/random` 3.9.1 and `hashicorp/azurerm` 5.14.0,
from binaries already on the machine, served through a filesystem mirror with
`direct { exclude = ["*/*/*"] }`, so nothing was downloaded.

Research item: the refresh-only drift spike in research.md ("whether providers that require configuration can refresh
from state alone; fallback is to require a stored bundle"). The question is how
`drift_refresh` runs when the caller submits no code: a root the platform generates for the
registered state location, or the caller's code (an uploaded working tree, or the bundle the
caller uploaded for a commit).

No cloud account was used. Every `tofu` command ran with an empty environment (`env -i`), a
throwaway `HOME` and `AZURE_CONFIG_DIR`, no `ARM_*` or Google credentials, and a local backend
holding a copy of a state file. The cloud half of the spike is listed at the end.

## Setup

Each case ran `init -input=false -lock=false`, then `plan -refresh-only -lock=false
-input=false -detailed-exitcode -out=…`, then `show -json` of the plan file, and compared the
state file's hash before and after.

- **Generated root**: a directory holding only `terraform { backend "local" { path = … } }`,
  which is all a platform could write for a registered location without the code.
- **With code**: the unit's own configuration with the backend replaced by a local one, as
  the runner does for a unit with no state (`internal/runner/nostate.go`).
- States: the sample estate's `payments-dev/network` state (builtin `terraform_data`, an
  output), and states written by a local `apply` of small configurations for the cases that
  need a real provider: a `time_rotating` resource past its rotation time (its provider's read
  reports it gone, which is real drift with no network), a `random_pet` behind an aliased
  provider, a `random_pet` in a module with its own `provider` block, and a hand-written
  `azurerm_resource_group`.

## Results (measured)

| # | Case | Exit | Plan data | State |
|---|---|---|---|---|
| E1 | Generated root, `terraform_data` state with one output, nothing changed | 2 | `resource_drift` empty; `output_changes`: `subnet_id` **delete** | unchanged |
| E2 | Unit's code, same state, nothing changed | 0 | no drift; `subnet_id` no-op | unchanged |
| E3 | Unit's code, the resource's recorded id changed (stands in for a live change) | 2 | `subnet_id` **update** old → new | unchanged |
| E4a | Unit's code, `time_rotating` past its rotation | 2 | `resource_drift`: `time_rotating.key` **delete**; `rotates_at` update | unchanged |
| E4b | Generated root, the same state | 2 | **`resource_drift` empty**; `rotates_at` **delete**; warning `No resource schema found for time_rotating when decoding prior state` | unchanged |
| E5 | Generated root, state from a resource on an aliased provider | 1 | `Provider configuration not present … provider["registry.opentofu.org/hashicorp/random"].alt is required, but it has been removed` | unchanged |
| E6 | Generated root, state from a module with its own `provider` block | 1 | `Provider configuration not present … module.m.provider[…random] is required` | unchanged |
| E7 | Generated root, `azurerm_resource_group` in state | 1 | `Provider "registry.opentofu.org/hashicorp/azurerm" requires explicit configuration` and `Missing required argument` | unchanged |
| E7b | E7 with a synthesized `provider "azurerm" { features {} }`, no credentials | 1 | Fails building an authorizer; it shelled out to the Azure CLI (against the empty config directory) | unchanged |
| E8 | Unit's code with an uncommitted edit to the resource's input, state as recorded | 0 | no drift (a plain plan of the same code exits 2) | unchanged |

Also observed:

- `init` in the generated root installed `hashicorp/time` from the state alone, choosing the
  newest version in the mirror ("Finding latest version"), not the version the code's lock file
  pins.
- In a refresh-only plan, `prior_state` is the refreshed state: the values the object had
  before the refresh are only in `resource_drift[].change.before`. In E4a the deleted object's
  attributes appear nowhere else in the plan data.
- `-refresh-only -detailed-exitcode` exits 2 when only outputs change (E3), not only on
  resource drift.

## Decision

**`drift_refresh` runs on code, never on a platform-generated root.** It runs `plan
-refresh-only` through every gate a plan passes.

Which code was decided later, and supersedes what this spike first said (that a drift check
used the caller's uploaded working tree, or a bundle the caller had uploaded for a commit). A
drift check runs on a commit of the remote repository's default branch, never on a working
tree: `iac drift` (and the local `drift_check` tool) fetches the default branch, uploads its
latest commit, and the API records that commit per workspace, with its uploader. A caller with
the drift operation in the workspace can then check drift with no upload, on the workspace's
latest recorded commit or one named by `revision` (`iac drift --revision`, `POST /v1/runs`,
the remote `start_full_drift` tool). See FR-038 and `internal/api/drift.go`.

Why:

1. **A generated root misses real drift** (E4b against E4a). With no configuration for a
   resource, OpenTofu doesn't load its schema and reports no drift for it, while the same state
   with the code reports the deletion. This alone rules the generated root out.
2. It reports false drift: every root output is planned as deleted (E1, E4b), so every check
   of a unit with outputs exits 2.
3. It fails for aliased providers and for module-level provider blocks (E5, E6), and for any
   provider that requires configuration (E7). Writing that configuration means the platform
   inventing settings the adopter's code holds (`features`, subscription, project, region,
   aliases), outside the source check, for every provider in the catalog.
4. A request without code can't say which state object to check. `RunRequest` carries a scope
   and units, not a state key, and `RunnerIdentity` can only test that a state object exists,
   not list a location (both frozen). Checking every state object of a workspace would need a
   new interface method and list access the plan identity doesn't otherwise use.
5. It installs whatever provider version is newest in the mirror, not the code's.
6. With code, a refresh-only plan behaves as needed (E2, E3, E4a, E8): it reports only what
   changed outside OpenTofu, in `resource_drift` and `output_changes`; edits to the code's
   resources make no difference; nothing is written.

So a refresh-only check compares state with live infrastructure only and needs no code
**changes**, and with a recorded commit it needs no upload. It does need the repository's code
for provider configuration and the state location. US7 and FR-038 now say so.

What the implementation does with the findings:

- The runner adds `-refresh-only` to the plan's arguments and builds the drift text and
  summary from `resource_drift` and `output_changes` (`internal/runner/drift.go`,
  `internal/summary/drift.go`).
- `resource_drift` before and after values under a mask or a schema-sensitive attribute join
  the scrub set, because nothing else in the plan data holds the before values
  (`internal/summary/sensitive.go`).
- The API never sends a runner a drift check without a bundle. A request with no
  `bundle_digest` uses a commit recorded for its workspace, and is refused, saying how to
  upload one, when there is none (`internal/api/drift.go`).

### Contract changes

The contracts now say this: `RunRequest.bundle_digest` and `revision` in
`contracts/plan-api.openapi.yaml`, the `drift_refresh` row of `contracts/runner.md`, the Run
and revision records in `data-model.md`, and US7 and FR-038 in the spec.

## Still to prove on real clouds (the other half of this spike)

Everything above ran against local state with no cloud. On both hosts, with the sample estate:

1. `plan -refresh-only -lock=false` as each workspace's plan identity, with exactly the
   read-only roles of the read-only plan spikes
   ([Azure](azure-readonly-plan.md), [GCP](gcp-readonly-plan.md)): state read, no lock or state write attempted, no
   403 on the state location (the conformance secrets test already submits a `drift_refresh` of
   `live/payments-dev/app` and should be rerun now that the runner runs it).
2. A real out-of-band change detected in both modes: for example a tag changed and a
   resource deleted outside Terraform in each cloud, reported as `resource_drift` update and
   delete, and the read roles of research.md's read-only roles decision being enough for refresh-only reads.
3. A sensitive attribute changed out of band (for example a secret version) on `google` and
   `azurerm`: the masks in `resource_drift` before and after, and the value absent from every
   chunk.
4. Drift checks across clouds (each host checking state in the other cloud) with federation
   only, as plan does.
5. A full drift check of a recorded commit on each host, by a caller other than its uploader:
   the commit's bundle copied to the run prefix and read by the runner identity.

**Covered since** by the validation runs on real deployments
([validation-azure.md](../validation-azure.md#run-of-2026-11-22),
[validation-gcp.md](../validation-gcp.md#quickstart-sections-on-the-minimal-profile)):
items 1 and 5 on both hosts (refresh-only and full drift checks as the plan identity, with the
lock untouched, and a service caller checking a recorded commit with no checkout), and item 2
in part: a change made out of band was reported on both hosts (a tag on Azure, a display name
on GCP); a resource deleted out of band was not tried. **Not covered yet**: item 3, a
sensitive attribute changed out of band, and item 4, drift checks of state in the other cloud.
