# Changes to frozen files since the freeze

The contracts and shared types were frozen before parallel work started, so that every
workstream could build against them. The frozen paths are `specs/**/contracts/`,
`internal/model/`, `internal/cloud/iface/`, `internal/sourcecheck/api.go`,
`internal/locate/api.go`, and `.specify/memory/constitution.md`.

**The freeze point** is commit `3d849f1` (2026-11-17), "Add agreed package APIs, host
registry, and project rules for parallel work". It added the stub APIs of
`internal/sourcecheck/api.go` and `internal/locate/api.go` and the rule in `CLAUDE.md` that
nobody changes a frozen file on their own. The contracts, the domain types, the cloud
interfaces, and the constitution had been written in the three commits before it
(`5d80919`, `4f4c9cb`, `bd3c2d9`).

**Who made these changes.** Every change below was made by the session coordinating the
work, not by the owner. Some were made at a workstream's request (a workstream that found a
frozen file wrong or incomplete reported it, as `CLAUDE.md` asks); the commit history does
not record which workstream asked for which change, so the list does not name one. The owner
did not approve these changes one by one before they were made: **the owner reviews this
list after the fact.** A change the owner does not accept is reverted or amended through the
specification.

Every commit since the freeze that touches a frozen path, oldest first. "Why" is taken from
the commit message and the diff. Merge commits are listed when the merge itself changed a
frozen file.

**About the commit hashes.** The freeze commit and every hash in the table below belong to
the history from before the repository was published. The published history starts from a
single squashed commit, so none of these hashes exists in it; the pre-publication history
is kept privately, outside the repository. Changes made after publication are listed
[at the end](#after-publication), by pull request.

| Date | Commit | File | What changed, and why |
|---|---|---|---|
| 2026-11-17 | `b448ca9` | `internal/sourcecheck/api.go` | The body of `Check` filled in with the real source check; the signature is unchanged. The stub was meant to be filled in this way. |
| 2026-11-17 | `09996fd` | `internal/locate/api.go` | The bodies of `FindUnits` and `StateRef` filled in with the real state-location extraction; signatures unchanged. As planned for the stub. |
| 2026-11-18 | `baecbd9` | `contracts/runner.md`, `contracts/deploy-variables.md` | Recorded what the first real-cloud spikes found: the custom plan-reader role on GCP, planning units one by one, and the Azure job scaler's roles and list condition. |
| 2026-11-18 | `a9925a8` | `contracts/deploy-variables.md` | `catalog.providers` defaults to the runner image's provider mirror, so a default deployment no longer denies every plan; `image_registry` added on Azure. Found by the first end-to-end plans. |
| 2026-11-18 | `1b8a04d` | `contracts/cli-mcp.md`, `contracts/plan-api.openapi.yaml` | Documented what was built: the caller-type header, the 403 for callers with no assignment, content possession on bundle announce, and the login and MCP plan inputs. |
| 2026-11-19 | `9b3bd5c` | `contracts/deploy-variables.md` | `login_config` carries the approved catalog (and on GCP the desktop client secret), so the CLI's local source check approves the deployment's providers. |
| 2026-11-20 | `ff742d8` | `contracts/cli-mcp.md` | `iac generate` takes `--out FILE`, `--workspace`, and `--json`, as built. |
| 2026-11-20 | `0571beb` | `contracts/cli-mcp.md`, `contracts/plan-api.openapi.yaml`, `contracts/runner.md` | Drift checks always run on code: `--revision` for both drift modes, a run request's bundle digest required except for a recorded revision, and the runner's refresh-only drift over the bundle's code (spike 8 showed refresh needs the configuration). |
| 2026-11-20 | `a453981` (merged in `96c4792`) | `internal/cloud/iface/iface.go`, `internal/cloud/iface/contracttest/contracttest.go` | `RecordStore` gained `Delete` (conditional with a version) and `Scan` (paged, in key order), with contract tests, for retention pruning and finishing runs nobody reads. |
| 2026-11-20 | `7113e98` (merged in `409c845`) | `contracts/cli-mcp.md`, `contracts/plan-api.openapi.yaml`, `contracts/runner.md` | Drift commits recorded per workspace and used without a checkout: `revision` and `commit_time` on a run request, `GET /v1/units`, and the drift code in a run's result. |
| 2026-11-20 | `ce6b7d7` | `contracts/plan-api.openapi.yaml` | Declared the statuses the API already returned (401, 413, 429, and each handler's 403, 404, 409, 422), its caps, and what `/mcp` answers. No behaviour changed. |
| 2026-11-20 | `b639fe0` | `contracts/cli-mcp.md`, `contracts/cloud-interfaces.md`, `contracts/deploy-variables.md`, `contracts/runner.md` | Brought the contracts up to the code: CLI configuration keys, `--json`, exit 130; the runner's request and dependency gates; the real interface signatures, `ClaimRun`, and the GCP dispatcher's retry of quota refusals; what the roots accepted and refused at the time. |
| 2026-11-20 | `c236cdf` | `.specify/memory/constitution.md` | Version 1.3.0: the GCP minimal profile's egress exception (every Google API) beside the Azure one; HMAC keys on GCP and the adopter step that refuses them; the audit scope; "dispatch path" instead of "queue" for GCP; controls that need rights above a project or subscription. Followed the owner's delegated decisions on the GCP host (spec.md, [Accepted exceptions](spec.md#accepted-exceptions-on-the-gcp-minimal-profile)). |
| 2026-11-20 | `e2b090b` | `contracts/plan-api.openapi.yaml` | A 500 carries the check `internal` (the CLI had waited on `not_ready` until its deadline); declared the 400s each route answers, the 404s of drift checks of recorded commits, and the event stream's leading progress event. |
| 2026-11-20 | `98c2fca` | `internal/model/run.go` | `AuditRecord` gained `action` and, for drift runs, the commit and uploader of the code the run used, so every record says what the request did (FR-021). |
| 2026-11-20 | `f3f1205` | `internal/cloud/iface/iface.go`, `contracts/cli-mcp.md`, `contracts/cloud-interfaces.md`, `contracts/runner.md` | The `Dispatcher` may retry only a refusal that started no execution; `RecordStore.Delete` and `Scan` documented; the runner's check of downloaded modules after `init` (step 6a); the CLI and MCP outputs as built. |
| 2026-11-20 | `4c05a7f` | `contracts/deploy-variables.md` | Brought the deployment inputs up to the roots: name rules, audit retention 30 to 730 days, the GCP request-log exclusion instead of an ingestion cap, the Azure audit workspace cap, `images_are_placeholders`, `extra_read_actions` as an allowlist. |
| 2026-11-21 | `f04196a` | `contracts/plan-api.openapi.yaml` | A drift result's `remote` is absent when the uploader's remote is a local path or `file:` URL, so a path on the uploader's machine is never shown. |
| 2026-11-21 | `8d09c12` | `contracts/cli-mcp.md`, `contracts/plan-api.openapi.yaml` | A recorded commit's unit listing returns only the workspace's own units (`commit_units`). Fixes a finding of the real-deployment runs: a caller could list other workspaces' unit names. |
| 2026-11-21 | `7c97297` | `contracts/deploy-variables.md` | `enable_agent_id` and `agent_sponsors` built (they had been refused), and the `agent_identities` output. |
| 2026-11-21 | `8992040` | `contracts/deploy-variables.md` | Cross-cloud state built: `gcp_state`, `azure_state`, the two `deploy/crosscloud` roots, and `crosscloud_inputs`. |
| 2026-11-21 | `396bca7` | `contracts/deploy-variables.md` | The Azure hardened profile built: `profile = "hardened"` and the `hardened` variable. |
| 2026-11-21 | `9288fe5` (merge) | `contracts/deploy-variables.md` | The GCP hardened profile built: `profile = "hardened"` on GCP, its `hardened` variable, and exact names in `catalog.egress_destinations`. The merge commit itself carries this change. |
| 2026-11-22 | `8616b2f` | `contracts/deploy-variables.md` | GCP fixes from the real-deployment runs: no state location in the platform bucket, at most 60 minutes for a workspace with Azure state, project IDs as read scopes, refused credential name prefixes, `azure_state` refused on minimal. |
| 2026-11-22 | `34804b8` | `contracts/deploy-variables.md` | Azure fixes from the real-deployment runs: `extra_read_actions` need `read_scopes`, the sweep's Logic Apps addresses admitted with `api_allowed_cidrs`, exact names in the hardened allowlist and the Google names added with `gcp_state`. |
| 2026-11-22 | `86c5986` | `internal/model/location.go`, `internal/cloud/iface/contracttest/contracttest.go`, `contracts/plan-api.openapi.yaml` | A state prefix must be empty or end in `/`, so one workspace's prefix can't cover another's (`ws-a` and `ws-ab`); the 403 for callers with no assignment declared on five routes; more record store contract tests. |
| 2026-11-22 | `c71d89a` | `internal/sourcecheck/api.go`, `internal/locate/api.go`, `contracts/deploy-variables.md` | Removed the unused `ErrNotImplemented` errors of the stubs; recorded the prefix rule and the full list of refused credential names in the deployment contract. |
| 2026-11-22 | `0d5714c` | `internal/cloud/iface/iface.go`, `internal/model/run.go`, `contracts/cloud-interfaces.md`, `contracts/deploy-variables.md`, `contracts/runner.md` | The optional warm runner (FR-059): the run claim object (`model.ClaimKey`, `model.RunClaim`), the dispatcher's offer to a warm instance, `warm_runner` per workspace, and the runner's warm mode. |
| 2026-11-22 | `1543234` | `contracts/runner.md` | A warm runner drops an offer older than the run's time limit and reads its claim back when the create reports that it exists. |
| 2026-11-22 | `1dc7aa4` | `contracts/deploy-variables.md` | The `warm_runners` output on Azure. |
| 2026-11-22 | `cd4246a` | `contracts/deploy-variables.md`, `contracts/runner.md` | A warm instance that fails before claiming waits a minute before exiting, so it is not restarted in a tight loop; `sample_estate_warm_runner` on Azure; `warm_runners` on both hosts. |
| 2026-11-22 | `1dfe800` | `internal/model/run.go`, `contracts/plan-api.openapi.yaml` | Every operation declares 500 and the caller-type header, and the contract test fails on an undeclared status; `AuditRecord` gained the count and window of a summary of refusals not stored one by one. From the audit of 2026-11-22. |
| 2026-11-22 | `8c86229` | `internal/model/access.go` | `ApprovedCatalog` gained `data_source_allowlist`, for the source check's refusal of data sources that return stored content or secrets. From the audit of 2026-11-22. |
| 2026-11-22 | `dc3a142` | `contracts/cloud-interfaces.md`, `contracts/runner.md` | The runner checks the code Terragrunt generates before `init` (step 6a, the old 6a became 6b); the Azure warm runner holds a queue message until it has claimed the run; gitleaks runs as the tool user. From the audit of 2026-11-22. |
| 2026-11-22 | `b9b3d98` | `contracts/deploy-variables.md` | GCP hardened: `restrict_platform_storage` off by default (it has not run on a real deployment) and `protect_audit_data`; `catalog.data_source_allowlist`; the `TF_VAR_` credential warning; "every resource that can carry" tags. From the audit of 2026-11-22. |
| 2026-11-22 | `eafc299` | `contracts/deploy-variables.md` | Azure: a read scope that is the platform's resource group is refused and one that contains it gets a custom reader role; the proxy size quota preflight; delete locks on the hardened profile's audit data; tags on every resource that can carry one. From the audit of 2026-11-22. |
| 2026-11-22 | `9776947` | `internal/model/access.go` | Removed `Workspace.ModuleSourceAllowlist` (always empty; both roots refuse it; module sources are in `catalog.module_sources`). |
| 2026-11-22 | `42c53f6` | `.specify/memory/constitution.md` | Version 1.4.0: the two hardened egress exceptions beside the two minimal ones, the optional warm runner under Principle IV, and what the hardened profile adds. From the audit of 2026-11-22, on the owner's decisions. |
| 2026-11-22 | `12ff8d1` | `.specify/memory/constitution.md`, `contracts/deploy-variables.md` | The constitution's GCP log wording corrected; the destroy guarantee for GCP hardened audit data. |
| 2026-11-22 | `e49b272` | `internal/cloud/iface/iface.go`, `internal/cloud/iface/contracttest/contracttest.go` | `ErrNotStarted`: a dispatcher returns it only when it is certain no runner started, and the API rejects a run only on that error. With a contract test. |
| 2026-11-22 | `cea73bc` | `contracts/cloud-interfaces.md`, `contracts/runner.md` | `ErrNotStarted`, and the Azure job holding its message until it has claimed the run when claims are on. |
| 2026-11-22 | `685abb7` | `contracts/runner.md`, `contracts/deploy-variables.md`, `contracts/cloud-interfaces.md` | An adopter's plan policy as an archive in platform storage, checked by digest (`plan_policy_bundle`); Azure state in another subscription (`deploy/crosssub/azure-state`). |
| 2026-11-22 | `9b49f3d` | `contracts/deploy-variables.md` | The removed workspace field, and the tested tool floor (Terraform and OpenTofu 1.13). |
| 2026-11-23 | `22c23b6` | `contracts/runner.md` | How a dependency's temporary output directory is checked before any tool starts in it. |
| 2026-11-23 | `55d5979` | `contracts/runner.md` | The reconciled dependency check: the first such directory is copied and checked, later ones run only `init` and `output` on a byte-identical backend file. |
| 2026-11-24 | `79b3995` | `contracts/runner.md` | Step 6c: the backend OpenTofu actually initialised must equal the approved location; state-location values may not depend on the command, the time, or a dependency's outputs. |
| 2026-11-24 | `998f481` | `contracts/deploy-variables.md` | GCP hardened: while `protect_audit_data` is on, a `prevent_destroy` marker refuses `destroy` at plan time, where it used to delete everything else first. From the live run of 2026-11-24. |
| 2026-11-24 | `e4e22bd` | `contracts/deploy-variables.md` | `workspaces.<name>.warm_runner_size` on GCP, 1 vCPU and 1 GiB by default; the job keeps 2 vCPU and 4 GiB. The owner's decision. |

The table above was brought up to date in the pre-publication history with
`git log --reverse 3d849f1..HEAD -- <the frozen paths>`, and for each merge commit in the
output, `git diff <merge>^1 <merge> -- <the frozen paths>`. That command does not work in
the published repository, where `3d849f1` does not exist. There, list the changes since
publication with `git log --reverse <the first published commit>..HEAD -- <the frozen paths>`
and add each to the section below with its pull request.

## After publication

Changes to frozen paths since the repository was published, oldest first. Each names its
pull request once it has one. Unlike the changes in the table above, these were approved by
the owner before they were made.

| Date | Commit or pull request | File | What changed, and why | Asked by |
|---|---|---|---|---|
| 2026-11-25 | uncommitted, 2026-11-25 | `contracts/deploy-variables.md` | The `enable_agent_id` row said "Not yet run on a real tenant". It now says what docs/validation-azure.md records: the objects created on 2026-11-23 and an agent identity's token accepted by the Plan API on 2026-11-24, with OpenTofu; a full deployment with it on destroyed in one pass still unproven. Text only; no variable changed. | The owner, as part of the audit remediation |
| 2026-11-25 | uncommitted, 2026-11-25 | `contracts/cloud-interfaces.md` | The contract suite's path corrected from `internal/cloud/iface` (`contracttest`) to `internal/cloud/iface/contracttest/`. Text only. | The owner, as part of the audit remediation |
| 2026-11-25 | uncommitted, 2026-11-25 | `internal/cloud/iface/contracttest/` | `contracttest.go`: three subtests added inside `RecordStore` (a conditional delete is atomic under concurrency; a conditional delete never removes a concurrent update; a scan has no repeats or gaps while the kind changes), and a section in the package comment mapping each row of the behaviour table that an in-process suite cannot exercise to the test that does. No exported signature and no existing subtest changed; `iface.go` untouched. | The owner, as part of the audit remediation |
| 2026-11-27 | uncommitted, 2026-11-27 | `contracts/runner.md` | What the contract says about a failed unit's error text, diagnostics, and progress, reworded to the two-tier design the owner chose on 2026-11-27 (a failed plan could return a whole secret through function errors, which conditions failed, and the progress of what was planned). Output rules: error text is returned only from each unit's static check (a Terragrunt preparation with dependency outputs skipped, `init -backend=false`, and `validate -json`, before step 5, with no credential, state, or dependency output in reach), in full; a unit that fails at any later step returns one fixed line and no diagnostic, count, or generated configuration, except the runner's text for a time limit or a cancellation and "No value for required variable" for a plain OpenTofu root. Step 7: while a unit runs its progress carries phases only, and the event stream's progress is held until the unit's exit is known, written only for a unit that succeeded. Step 6a's "On failure": findings in code Terragrunt prepared with credentials or real dependency outputs in reach are not listed. No other text changed; the gates table has no row of its own for the static check. | The owner, on 2026-11-27 |
| 2026-11-27 | uncommitted, 2026-11-27 | `contracts/runner.md` | The two places that said the run claim is tried "three tries" now say it is retried for up to two minutes while the claim's state is unknown, which is what the runner has done since the claim retry was changed on 2026-11-27. Text only. | The owner, on 2026-11-27 |
