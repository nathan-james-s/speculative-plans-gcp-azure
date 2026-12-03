# Contract: Runner

One execution handles one run for one workspace, then exits. It is the same binary on both
hosts.

## Inputs

| Input | Azure host | GCP host |
|---|---|---|
| Run ID | Message on the workspace's queue. Without `SPECPLAN_RUN_CLAIM`, received and deleted by the runner at start (at most once). With it, held (received hidden for 30 s), claimed, and only then deleted (see Warm mode) | Execution override (`SPECPLAN_RUN_ID`). The runner ignores container arguments and refuses a task count other than 1 |
| Run ID, warm mode (optional, `SPECPLAN_RUNNER_MODE=warm`) | Polls the workspace's queue; receives one message hidden for 30 s, claims the run, and only then deletes the message (see Warm mode) | Pulls one message from the workspace's warm subscription and acknowledges it |
| Plan policy archive (optional) | `SPECPLAN_PLAN_POLICY_ARCHIVE` (blob key `policy/<name>.tar.gz`) and `SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256`, set by Terraform, both or neither | Same |
| Workspace name, host kind, store endpoints | Job environment, set by Terraform | Same |
| Identity | The workspace's managed identity | The workspace's service account |

The runner validates the run ID's format, then reads `request.json` and `bundle.tar.zst` from
its own run prefix (`ws/<workspace>/runs/<run id>/`). The API wrote both. The runner has no
access to the record store. It refuses a request whose workspace isn't its own, and it trusts
nothing in the bundle.

## Environment lockdown (before any tool runs)

- Fixed `HOME` and working directory on a temporary filesystem.
- Platform CLI config: filesystem mirror only, `direct { exclude = ["*/*/*"] }`.
- Remove `TF_CLI_ARGS*`, `TF_PLUGIN_CACHE_DIR`, `TF_LOG*`, and all `TG_*` from the environment;
  set non-interactive, no-color, and no-hooks settings.
- Tools run as a non-root user that can't read the runner's own credentials files except
  those the tools need.

## Gates and steps, in order

| # | Step | On failure |
|---|---|---|
| 0 | Read `request.json`: the run ID must match; the workspace must be this runner's (else `denied`, check `authorization`); the caller type must allow the operation (else `denied`, check `operation_not_allowed`); scope and units must be clean relative paths | `denied`, check `bundle_validation`, unless stated |
| 1 | Extract the bundle; re-validate it | `denied`, check `bundle_validation` (`rejected` is only set by the API, before any runner starts) |
| 2 | **Source check** on every file in the bundle (allowlists; fail closed). Only after it passes, initialize minimal git metadata, so the check sees submitted files only Values that choose the state location (a `remote_state` `config` value, an `include` path, a `terraform.source`, and every setting of a `generate` block that writes a backend) may not depend on `get_terraform_command()`, `get_terraform_cli_args()`, the time, a random value, `get_env`, or a dependency's outputs. | `denied`, check `source_policy`, with findings |
| 3 | Render Terragrunt units with dependency outputs skipped; extract each unit's state location | `denied`, check `location_rule` |
| 4 | **Location rule**: every location must be registered to this workspace | `denied`, check `location_rule` |
| 4a | **Dependencies**: render every Terragrunt `dependency` target the source check recorded (all inside the bundle) and extract its state location. A dependency of a planned unit whose state is not registered to this workspace must have mock outputs usable for `plan` | `denied`, check `location_rule` |
| 5 | Load this workspace's third-party credentials through the platform mapping; write cross-cloud credential files; add every loaded secret to the scrub set | `failed` |
| 6 | For each unit, before `init`: if the state object doesn't exist, rewrite the working copy to an in-run local backend. Dependency outputs are read from real state, without a lock, only when every dependency target in the bundle is registered to this workspace and has state; otherwise Terragrunt reads no outputs and mock outputs are used | `denied`, check `source_policy`, if a unit can't be prepared |
| 6a | For each Terragrunt unit, with or without `terraform.source`, before `init`: **source-check generated code**. Terragrunt prepares the unit's working directory with a stand-in for OpenTofu that starts nothing there, and the files in that directory (what `generate` and `remote_state` wrote, and a copied `terraform.source`) are checked with the OpenTofu rules of step 2. Bundle files with unchanged bytes and the runner's own backend override are left out. When dependency outputs are read from state, OpenTofu is started in a dependency's working directory only after that directory has passed the same check. Terragrunt makes and removes a temporary output directory each time it reads the outputs of a dependency whose `remote_state` generates the backend. OpenTofu is not started in the first such directory: a copy of it is checked. In a later one, OpenTofu is started only for `init` and `output`, only when the directory holds exactly one regular `.tf` file beside what OpenTofu's own `init` writes there, and only when that file has exactly the bytes of a file that passed; anything else is held back and checked, or denies the run. Modules downloaded while a dependency is initialised are checked before the unit's `init` and again after it. A finding stops the run before any provider starts. | `denied`, check `source_policy`, with findings; findings in code Terragrunt prepared with credentials or real dependency outputs in reach are not listed |
| 6b | For each unit, run `init`, then **source-check downloaded modules and Terragrunt-downloaded roots**: every module `init` downloaded (`.terraform/modules`, including what those modules call) and, for a Terragrunt unit with a `terraform.source`, the root copied into `.terragrunt-cache`, with the same rules as step 2. Rule IDs `source.downloaded_module` (a finding in downloaded code) and `source.module_manifest` (OpenTofu's module manifest is missing, unreadable, or places a module outside the working directory). The check runs before that unit is planned, for every operation; a finding stops the run. The download itself happens before this check | `denied`, check `source_policy`, with findings |
| 6c | For each unit, after `init` and before anything reads its state: **check the initialised backend**. In every working directory OpenTofu initialised for the unit, the backend it recorded (`.terraform/terraform.tfstate`) must be exactly the location approved in step 4: the same backend type, account, container and key, or bucket and prefix; no other setting but those a backend may set; and the `default` workspace. For a unit planned on the runner's in-run local backend, it must be exactly that file. A dependency read from state is held to its own approved location: the backend file of a temporary output directory is compared before it is pinned; each dependency working directory initialised during preparation is compared after it; and the unit's later commands run with a guard. The guard starts OpenTofu in a dependency working directory only while its recorded backend has exactly the verified bytes, before the command and after an `init`. In a temporary output directory it starts OpenTofu only on a pinned file with no `-backend-config` argument. | `denied`, check `location_rule` |
| 7 | Run the operation with `-lock=false -input=false`. While a unit runs, its `progress` chunks carry a phase only (`start`, `validate`, `planning`, and `planning` again as a heartbeat with the seconds elapsed), no address and no count; the progress from the machine-readable event stream (phase, address, counts only) is held until the unit's exit is known, written only for a unit that succeeded, and dropped for a unit that failed; each unit's last `progress` chunk has `phase: done` and its `exit_code` | `failed` or `timed_out` |
| 8 | Build plan data with `show -json`; add every masked value to the scrub set | `failed` |
| 9 | Evaluate the adopter's plan policy on plan data. With an archive configured, the runner fetches it before step 0, refuses it over 16 MiB or when its SHA-256 differs, and unpacks it with the bundle's path and size rules (directories and `.rego` files only); it is evaluated instead of the image's policy. An archive that is missing, unreadable, mismatched, or unusable fails the run with blocking on (`failed`, before anything else is read) and is reported as skipped (policy `warn`, `skipped:` message) with blocking off | Result recorded; `fail` sets status `denied` only if the adopter configured it as blocking |
| 10 | Build plan text and structured summary from plan data; redact (masks, exact-value scrub with encodings, secret scan) | `failed`; nothing unredacted is written |
| 11 | Write `plan_text`, `summary`, `generated`, `policy`, then the `status` chunk carrying the outcome (status, exit code, denial, policy result). The API reads that chunk and updates the run record | — |
| 12 | Exit. The filesystem, plan file, and plan data are discarded | — |

## Warm mode

Optional and per workspace. When `SPECPLAN_RUN_CLAIM=true` (set on the job and the warm
instance of a workspace whose warm runner is on), a runner's first act for a run, before
step 0, is to create `out/claim` with ifAbsent. If another runner holds the claim, a job exits
0 and a warm instance keeps waiting; any other error means the run is not executed here.
On Azure a job execution with `SPECPLAN_RUN_CLAIM=true` holds its dispatch message hidden for
30 s, claims the run (retrying for up to two minutes while the claim's state is unknown), and deletes the
message only after the claim, whether it won the claim or found another runner holding it.
If the claim fails for any other reason, the message is not deleted: it comes back when the
30 s end, and the next execution takes it. An execution that receives such a message for the
fifth time and still cannot claim it deletes it, and the API times the run out. An execution
that refuses its own settings or cannot start its host deletes the message and fails once.
Without the switch a job deletes its message before doing anything else.

A warm instance (`SPECPLAN_RUNNER_MODE=warm`):

1. refuses to start if a run ID was passed to it, or if its container has served a run before
   (a marker in its writable layer), and empties and checks the IPC namespace it may share
   with an earlier container;
2. loads and validates its settings before waiting, so a misconfigured instance never claims;
3. waits for one offer, and drops any offer whose workspace is not its own, whose run ID is
   malformed, or that was sent longer ago than the run's time limit;
   An offer is acknowledged (on Azure: the queue message deleted) only once it has been
   dropped, its run claimed here, or found claimed by another runner.
4. claims the run, arms a watchdog that exits the process at the run's time limit plus five
   minutes, runs the same steps 0 to 12 as a job, and exits. On Azure the instance holds the
   message hidden for 30 s while it claims, and deletes it after the claim. If the claim
   fails for any reason other than another runner holding it (after retrying for up to two minutes), or the
   instance stops before claiming, the message is not deleted: it comes back when the 30 s
   end and the job runs the run. After such a failed claim the instance exits. A message
   that comes back after its run was claimed (its delete failed) finds the claim taken and
   is deleted by whoever takes it, with nothing executed. On GCP the offer is acknowledged
   when it is pulled, because a job is started for every run.

An instance that fails before it has claimed a run (a refusal in step 1, invalid settings, an
offer channel it cannot reach) stays up for one minute before exiting, so that a platform which
replaces an exited instance at once does not restart a failing one in a tight loop. An instance
that served a run, or was stopped while waiting, exits without that pause.

It never handles a second run. Timeouts, cancellation, audit, quotas and redaction are those
of a job run.

## Operations

| Operation | Tool invocation (shape) | Notes |
|---|---|---|
| `plan` | plan with detailed exit code; with `all`, the units are planned one after another, not with `run --all`, each with its own `init`, event stream, plan file, no-state handling, and exit code | `fast` adds `-refresh=false`, and the plan text says the refresh was skipped |
| `drift_refresh` | plan `-refresh-only` | Over the bundle's code: one commit of the repository's default branch, uploaded with the request or recorded for the workspace. The API never sends a drift check without a bundle (Spike 8, docs/spikes/refresh-only.md) |
| `drift_full` | plan of the bundle of one default-branch commit, uploaded with the request or recorded for the workspace | Same gates as `plan` |
| `generate` | plan with `-generate-config-out` over the submitted `import` blocks | Generated files: comments stripped, sensitive attributes replaced by variable references or placeholders, then redacted. State is never written |

## Output rules

- Raw tool stdout and stderr are never written to chunks.
- Error text from tools is returned only from each unit's static check. Before step 5, with no
  credential, no state, and no dependency output in reach, each unit is checked: a Terragrunt
  unit is prepared with dependency outputs skipped and what it generated is checked as in
  step 6a, `init -backend=false` runs and what it downloaded is checked as in step 6b, and
  `validate -json` runs. Its error diagnostics are returned in full, redacted like any other
  content and truncated, and the unit is not planned. A unit that fails at any later step
  returns one fixed line saying its details are withheld, and no diagnostic, no count of
  diagnostics, and no generated configuration. The only exceptions are the runner's own text
  for a time limit or a cancellation, and OpenTofu's "No value for required variable" for a
  plain OpenTofu root when it is the plan's only error.
- Chunks are append-only and indexed from 0; `status` is always last.
- Exit code: 0 no changes, 1 error, 2 changes. Multi-unit: 1 if any unit failed, else 2 if any
  has changes, else 0.
- The secret scanner (gitleaks) runs through the same tool runner as Terragrunt and OpenTofu,
  as the tool user, with a fixed environment (`PATH` and a `HOME` in its own scratch
  directory) and its own scratch directory handed to that user. It is the only tool that may
  run before the source check (step 2), to redact a denial message, because it reads only
  text the runner wrote into that directory, never the bundle.

## What the runner's identity may do

| Resource | Access |
|---|---|
| This workspace's state locations | Read only |
| This workspace's cloud scopes | Read only, plus admin-listed extra read actions |
| `ws/<workspace>/` in platform blob storage | Read `request.json`, `bundle.tar.zst`, and the run's `out/claim` (read back when creating it reports that it exists); create (never overwrite or delete) chunks and the run's claim under `out/` |
| The record store (workspaces, assignments, runs, audit) | **None.** It can't be scoped to one workspace's rows on either host |
| Shared upload content (`content/`) and other workspaces' prefixes | **None** |
| This workspace's third-party secrets | Read, granted per secret |
| The plan policy archive (`policy/<name>.tar.gz` in platform blob storage), when configured | Read that one object; no list, write, or delete |
| Its dispatch queue (Azure) | Receive and delete |
| Its warm-offer subscription (GCP, warm runner on) | Pull and acknowledge |
| Everything else | None |

Because a runner can only create chunks, a run's `status` chunk is written once. If a runner
dies without writing it, the API marks the run `failed` or `timed_out` when the run's time
limit passes.
