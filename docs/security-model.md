# Security model

This page is for anyone who wants to know what "read-only" means here and how far to trust
it: a newcomer evaluating the design, or a security reviewer before a deployment. Read the
[README](../README.md) first; the [glossary](glossary.md) defines the terms. The first
section is a plain summary, and the rest is the detail behind it.

A plan needs a credential that can read state, and state holds secrets in cleartext. The
platform's job is to keep that credential, and everything it can read, on the platform, and
to let only redacted output leave. This page says what is protected, from whom, by which
control, and what is left over. Where a control has been tried against a real deployment,
the evidence is linked; where it has not, that is said.

## The model in plain terms

**What read-only means.** Each workspace has one cloud identity, the plan identity, and its
runner job runs as it. That identity is given reader roles and nothing else: on Azure,
Storage Blob Data Reader on the state and Reader on the resources it plans; on GCP,
`roles/storage.objectViewer` on the state and a custom role made only of read permissions.
The cloud itself therefore refuses a state write, a state lock (which is a write: a blob
lease on Azure, a lock object on GCP), and any change to a resource, whatever code the
runner is given. The platform also passes `-lock=false` to every command so that a plan does
not fail for want of a lock, but that flag is a convenience; the roles are the guarantee.
Nothing in a default deployment can apply: it creates no identity with a write role. (The
opt-in sample estate does create one, to stand in for your own apply pipeline.)

**Why that is not enough, and what is added.** A read-only identity can still read every
secret in state, so four more things have to hold:

1. *Callers never get that identity.* A developer or agent holds only a sign-in token for
   the Plan API. The API checks it on every request and looks up the caller's assignment:
   which workspace, which operations. Callers have no role on state, storage, or secrets.
2. *Submitted code cannot take over the runner.* Before any tool starts, the source check
   reads every file in the bundle against allowlists and denies anything that could run a
   command, read the environment, reach the network, or point a provider somewhere else.
   Anything it does not recognise is denied. Providers come only from a set built into the
   runner image.
3. *One workspace cannot read another.* Each workspace has its own identity and its own
   runner job. The runner works out where each unit's state really is and refuses the run
   unless that location is registered to its own workspace (the location rule); and its
   identity could not read another workspace's state in any case.
4. *Secrets do not leave in the output.* Callers never see the tools' raw output. The
   platform builds the plan text from plan data, leaves out sensitive values, replaces every
   known secret value wherever it appears, and scans the result for anything that looks like
   a secret ([Redaction layers](#redaction-layers)).

**What is left over.** No such design is complete, and this page says where it stops. The
largest gaps are network egress on the default profile (the
[Azure exception](#the-azure-minimal-egress-exception), the
[GCP exceptions](#the-gcp-minimal-exceptions)) and the [residual risks](#residual-risks)
of redaction, such as a secret that code has deliberately transformed.

The same points as rules the project holds itself to are Principles I to IV of its
[constitution](../.specify/memory/constitution.md): read-only by construction, callers never
see state or secrets, submitted code is untrusted, and one workspace has one identity.

What to read next: [decisions.md](decisions.md) for each default that trades security for
cost, [status.md](status.md) for what has been tried on a real cloud, and
[deploy-production.md](deploy-production.md) before putting real state behind a deployment.

Diagrams: [architecture](diagrams/architecture.md), [one request](diagrams/request-sequence.md),
[runner gates](diagrams/runner-gates.md). The defaults that trade security for cost or
convenience, and the accepted exceptions, are listed in [decisions.md](decisions.md).

> **On GCP, runners can reach every Google API.** The GCP `minimal` profile lets runners reach
> `*.googleapis.com` and no other host. Only Google providers work there, and code that got
> past the source check could copy what its workspace's identity can read to a Cloud Storage
> bucket in another project. See [the GCP minimal exceptions](#the-gcp-minimal-exceptions).

## Terms

- **Plan identity**: the one read-only cloud identity of a workspace. On Azure a
  user-assigned managed identity, on GCP a service account. The workspace's runner job runs
  as it.
- **Caller**: whoever asks for a plan: a developer, a local AI agent acting for a developer,
  a cloud AI agent (for example a GitHub Actions job), or a service caller (for example a
  scheduled job). Callers hold only a token for the Plan API.
- **Bundle**: the uploaded snapshot of a caller's working tree.
- **Source check**: the platform's static check of a bundle (`internal/sourcecheck`). It
  works from allowlists and fails closed: an unknown file type, block, function, provider, or
  parse error is a denial.
- **Location rule**: a unit may be planned only in the workspace its real state location is
  registered to.

## What is protected

| Asset | Why it matters |
|---|---|
| State | Holds secret values in cleartext. Writing it, or holding its lock, breaks the adopter's apply. |
| The ability to apply | The platform must never hold, create, or accept a credential that can change infrastructure. |
| Third-party credentials | Read-only API keys for providers such as a SaaS provider, held in the platform's secret store. |
| Other workspaces | Each workspace's state, code, and output must stay away from every other workspace. |
| Platform records | Workspaces, assignments, runs, and audit. Whoever can write them decides who may plan what. |

## Guarantees and how they hold

| Guarantee | Control | Evidence |
|---|---|---|
| A plan identity cannot write state, take a lock, or change a resource | **IAM, not flags.** Azure: Storage Blob Data Reader (no lease, no write) and Reader. GCP: `roles/storage.objectViewer` (no object create, so no lock object) and a custom role with read permissions only. Every command also runs with `-lock=false -input=false`. | Real accounts: lease, overwrite, delete, `state push`, and planning with locking on were all denied ([azure-readonly-plan](spikes/azure-readonly-plan.md), [gcp-readonly-plan](spikes/gcp-readonly-plan.md)). End-to-end plans left state byte-for-byte unchanged and created no lock object ([azure-e2e-plan](spikes/azure-e2e-plan.md), [gcp-e2e-plan](spikes/gcp-e2e-plan.md)). |
| A unit with no state is plannable and no state is created | The runner checks whether the state object exists before `init`; if not, it plans a copy rewritten to a local backend inside the run. Override files are denied, so code cannot out-rank the rewrite. | On both clouds `init` fails with 403 against the real backend for a missing state object, and the platform's path created no object ([gcp-e2e-plan](spikes/gcp-e2e-plan.md) section 3, [azure-e2e-plan](spikes/azure-e2e-plan.md) section 3). |
| Callers never touch state, secrets, or platform storage | Callers hold only an API token. No caller is given any role on storage, queues, secrets, or state. | By construction in `modules/*-workspace` and `modules/*-platform`. The conformance suite tried it with three test callers' own tokens on both hosts: state, secrets, platform storage, records, queues, and runner jobs all refused (`TestCallersHaveNoDirectAccess`, [validation-azure](validation-azure.md), [validation-gcp](validation-gcp.md)). |
| Submitted code cannot run commands, read the environment, reach the network, redirect credentials, unmask values, or shape the plan with a secret | The source check runs before any Terragrunt or OpenTofu process, in the CLI and again in the runner. Tools run with a fixed environment, a non-root user, and a platform CLI configuration. | `tests/sourcecheck-corpus/` (allowed and denied fixtures), `internal/runner/gates_test.go` (no tool before the check). The dev harness sends units that count with the planted secret, from state and from the credential, and each is denied before any tool runs (`tests/e2e/shape_test.go`); the conformance suite makes the same attacks on a real deployment (`TestSecretShapeIsDeniedBeforeAnyToolRuns`, not yet run there). The dev harness also sends units that read a provider's unmarked copy of the planted secrets (a `terraform_data`'s `output` with its `input` ignored or unchanged, the whole resource, `null_data_source`, `time_static`): before rule `tf.unmarked_copy` each showed the state secret or the credential, upper-cased, cut, or spelled out, in the plan text, the structured summary, `iac result --json`, and the MCP result; now each is denied before any tool runs and, with two different secrets, every surface is the same; a unit that reads `input` in place of `output` still plans, with the value masked (`tests/e2e/unmarked_test.go`). A test with the real OpenTofu fails if it starts to mark one of these copies (`TestOpenTofuDoesNotMarkProviderCopies`). The conformance suite makes the attacks on a real deployment, where the sample estate's `terraform_data.db` holds the planted password in an unmarked `output` (`TestUnmarkedCopyIsDeniedBeforeAnyToolRuns`, not yet run there). On real deployments a `local-exec` provisioner was denied in the runner with no tool started ([azure-e2e-plan](spikes/azure-e2e-plan.md) section 4, [gcp-e2e-plan](spikes/gcp-e2e-plan.md) section 4). |
| A workspace named by a caller is only a claim | The runner of the named workspace renders the code, extracts every unit's real state location, and denies the run unless it is registered to that workspace. After each unit's `init`, before anything reads state, it compares the backend OpenTofu actually recorded (`.terraform/terraform.tfstate`) with that location and denies the run unless they are the same; a dependency read from state is held to its own location for every command. That runner's identity can read only its own workspace's state. | Denied with check `location_rule` on both hosts for a backend outside the workspace. The comparison after `init` is tested with the real tools against a unit whose backend changes between `render` and `init`, and a dependency whose backend changes when its outputs are read (`internal/runner/backend_test.go`); it has not yet been run against a real deployment. |
| One workspace cannot reach another | One identity, one job, one dispatch path per workspace. Runner blob access is limited to `ws/<workspace>/`: read the run's request and bundle, create output chunks only. No runner holds any role on the record store. | 23 of 23 isolation probes as a runner identity on Azure, including reading another workspace's prefix and secret, reading `content/`, overwriting or deleting a chunk, and querying the records table ([azure-deploy-check](spikes/azure-deploy-check.md)). On GCP the audit log of eight runs shows only reads of its own state and run inputs and creates under `out/`. |
| Runs execute at most once | Azure: a job's runner deletes its queue message before doing anything, and the job never retries. GCP: `max_retries = 0`; the runner refuses a task count other than 1. With a warm runner on (either host), every runner of the workspace creates the run's claim object before reading anything, and only the one whose create succeeded executes the run; the Azure warm instance deletes its message only after that. | [azure-job-scaler](spikes/azure-job-scaler.md), [gcp-job-exec](spikes/gcp-job-exec.md), `cmd/runner/runid_test.go`. |
| Every caller is authenticated, then authorized per workspace, operation, and caller type | The API validates tokens itself against trusted issuers and audiences, then checks the assignment. Cloud agents and service callers never get `generate`, at apply time and at request time. | 401 for no token, a malformed token, and a real token with the wrong audience; 403 with nothing dispatched for an unassigned workspace, on both hosts. A service caller with `drift` only was refused `plan` (Azure), and on GCP a gcloud token was refused (401) with `allow_gcloud_sign_in = false` ([validation-azure](validation-azure.md#cli-operations-against-the-sample-estate), [validation-gcp](validation-gcp.md#sign-in)). |
| Output is redacted | Three layers; see below. | A real 40-character password in GCP state: not found, plain or encoded, in any output chunk, the stored request and bundle, the result, or any log entry ([gcp-e2e-plan](spikes/gcp-e2e-plan.md) section 6). The conformance suite plants a password and finds a secret held only in state, then searches the output of a plan, both drift checks, and generate for both in every encoding: absent from all 45 caller-visible surfaces of its five runs, on each host (`TestPlantedSecretNeverLeaves`, 2026-11-21). The local suite does the same (`tests/e2e/local_test.go`). |
| A dependency's sensitive output is shown to no caller | Terragrunt passes a dependency's outputs to a unit as plain input variables, so OpenTofu masks one only if the receiving variable is declared `sensitive = true`. Every OpenTofu start Terragrunt makes goes through the runner's stand-in, which keeps a copy of each `output` result; from it the runner learns which outputs the dependency's state marks sensitive. The source check works out which variable each `inputs` entry sets from which outputs. Before the unit is initialised or planned, and again after the plan against the declarations in the plan data, the runner denies the run (check `source_policy`, rule `tg.sensitive_input`) unless every variable that receives a sensitive output, as it is or transformed, is declared sensitive; outputs it could not see read deny the run too. OpenTofu then masks the value and everything computed from it. The source check refuses a value that may carry dependency outputs anywhere Terragrunt uses it itself (rule `tg.dependency_outputs`: `generate`, `remote_state`, and other settings, and an input's name). Every sensitive output's value joins the scrub set, and no error text of a plan that could read one is shown (next row). See [decisions.md](decisions.md#a-sensitive-dependency-output-needs-a-sensitive-variable). | The dev harness sends a unit that reads a dependency's sensitive outputs (a string, an object, a number, the planted password) into root outputs and resource attributes, transformed in OpenTofu and in Terragrunt, all at once, merged, through a configuration read in locals, beside mock outputs, through Terragrunt's error text, and through a generated file and an input's name; before this rule each of these showed the value or a bit of it, and now none appears in any form in a chunk, the CLI's output, the result, the MCP result, or the log, while legitimate uses still plan (`tests/e2e/depoutput_test.go`). The conformance suite makes the attack on a real deployment (`TestDependencySensitiveOutputIsNotShown`, not yet run there). |
| A failed plan shows no secret | **Two tiers of errors.** Before the runner loads any credential, writes any state copy or credential file, or lets Terragrunt read a dependency's outputs, it checks each unit as `tofu validate` would, in the environment of the location render (nothing the runner loaded): a Terragrunt unit is prepared with dependency outputs skipped and what it generated is source-checked; `tofu init -backend=false` installs modules (source-checked) and providers; `tofu validate -json` runs with no credential and no state. Its errors are shown in full and the unit is not planned. Any failure after that (Terragrunt's preparation with credentials and real outputs, `init` with the backend, the plan, `show`, the provider schemas, the plan data, the policy evaluation, a generated configuration) shows one fixed line for the unit and nothing else: no diagnostic, no count of them, no configuration a failed `generate` wrote. The exceptions are the runner's own words for a time limit or a cancellation, and "No value for required variable" for a plain OpenTofu root when it is the plan's only error: which variables have values is decided by the code and the names in the credential mapping, and OpenTofu reports it alone, before evaluating anything. A unit's plan progress (refresh count, changes by address, change counts) is held until the unit's outcome is known and written only for a unit that succeeded; while a unit runs, its progress says only that it started, is being checked, and is planning (with a heartbeat every 15 seconds). Findings in code Terragrunt prepared with credentials or real outputs in reach deny the run without being listed. See [decisions.md](decisions.md#a-failed-plan-shows-only-its-static-errors). | The dev harness sends, in one run of many units, the attacks that leaked before this: 248 resource preconditions whose failing sites spell four characters, postconditions, output preconditions, a child module's variable validation, resources that depend on failing ones (so are not refreshed), `check` blocks, and sixteen functions that quote their argument (including `cidrhost(substr(s, 2, 3), 0)`), each over a secret in state, a `TF_VAR_` credential, and a dependency's sensitive output; Terragrunt inputs that fail on a dependency output (arithmetic, an index) and on a credential read with `get_env`; and a provider that echoes its argument. With two different random secrets the chunks, the CLI's output, `iac result --json`, and the MCP result are byte for byte the same, no 5-character substring of a secret appears anywhere or in the log, one unit's failure leaves another's output unchanged, the static tier's errors are shown in full, and every start of the static tier had no credential in its environment and no state or credential file in the run (`tests/e2e/failtext_test.go`). A test with the real OpenTofu fails if a function stops quoting its argument or the allowlisted diagnostic changes (`TestOpenTofuQuotesArgumentsInErrors`). The conformance suite makes the attack on a real deployment (`TestFailedPlanShowsNoSecret`, not yet run there). |
| No plan file or raw plan data is kept | The plan file and `show -json` output stay in the runner's temporary filesystem, which is discarded when the execution ends. Only redacted chunks are written. | The GCP audit log shows the runner creating only `out/<n>` objects. The conformance suite inspects platform storage after runs on both hosts (`TestPlantedSecretNeverLeaves`). |
| Results are visible only to the requester, while assigned to the run's workspace, and to admins | The API checks the requester and their current assignment to the run's workspace on every run read, and again every 30 seconds on an open event stream. | `internal/api` tests; on GCP a second caller got 404 for another's run. Removal from a workspace has not been tried on a real deployment. |
| Every request that starts or changes something is audited | An audit record for every request that starts a run, changes something, or is refused for a signed-in caller; for every finished run, including runs nobody reads again (a sweep finishes and audits them); and for each caller's first read of a run's output (its result, or plan output on the event stream). Each record says what the request did (`action`) and, for a drift run, whose commit it ran on. The record goes to the record store and as a log line to the host's logging service, where the deployment keeps a separate copy of the audit lines, with its own cap, for `retention.audit_days`. Every internal error answered to a signed-in caller is audited too, and a caller's first read is on record before any output is sent to it. A run whose dispatch may have reached the host stays queued rather than being recorded as rejected, so a run that executes is never on record as not started. Status polls, `whoami`, and unit listings are not audited; refusals of unauthenticated callers are stored up to a per-minute budget, and those of signed-in callers with no assignment up to 20 an hour each, and counted beyond that ([decisions.md](decisions.md#which-requests-are-audited)). | Records and log lines seen on both hosts (`TestVisibilityAndAudit`). On real deployments of both hosts the separate audit copy held the same audit lines as the main logs (on Azure including a refused request's line), and runs nobody read were finished and audited by a sweep; the Azure audit lines included first-read records ([validation-azure](validation-azure.md#logging-the-audit-workspace), [validation-gcp](validation-gcp.md#audit-log-copy-and-the-request-log-exclusion)). On Azure a line reaches Log Analytics 3 to 8 minutes after it is written. |
| The deployment's own state holds no secret | Secrets are created as containers only (Secret Manager) or through the management plane with a placeholder value (Key Vault). No platform identity has a key or client secret. One exception you opt into: on GCP, an `oauth_client_secret` you set is in state and in the sensitive `login_config` output; Google treats a Desktop client's secret as non-confidential. | By construction; [azure-deploy-check](spikes/azure-deploy-check.md); the permission check fails if any platform identity has a key, client secret, or (GCP) HMAC key (`TestPermissionDriftCheck`). Platform storage refuses account keys on Azure; on GCP, Cloud Storage still accepts HMAC-signed requests from whoever holds an HMAC key, an [accepted exception](#the-gcp-minimal-exceptions). |
| No caller can upload code except through the CLI or the local MCP server | The remote MCP endpoint at `/mcp` accepts only the tools' declared arguments, and no remote tool takes file content. It applies the same token checks as the REST API, refuses callers with no workspace, and refuses browser cross-site requests by their `Origin`. | `internal/api/mcp_test.go`; checked with the MCP Inspector against the local harness ([mcp.md](mcp.md)). On real deployments of both hosts every remote tool has run (`tools/list`, `get_status`, `get_result`, `list_units`, `start_full_drift`), an extra `files` argument was refused by the tool's schema and a request with a foreign `Origin` got 403 on Azure, and the sweep trigger's identity, which has no workspace, got 403 at `/mcp` on both hosts ([validation-azure](validation-azure.md#quickstart-section-by-section), [validation-gcp](validation-gcp.md#quickstart-sections-on-the-minimal-profile)). |

**Proven by attack on both hosts.** The conformance suite (`tests/conformance/`, `make
conformance-azure`, `make conformance-gcp`) attacks each guarantee against a live deployment
and reports every attempt. The latest run on each host and profile (2026-11-23 for the
minimal profiles, 2026-11-26 for the hardened ones) is summarised in [status.md](status.md).
On 2026-11-26 one full run on the hardened profile of each host had no violated and no
inconclusive attempt (Azure: 450 attempts, 448 held; GCP: 427 attempts, 413 held, the rest
documented exceptions, not testable, or skipped with a stated reason). The runs before them
did find violations, which are recorded there. The earlier results: on Azure, the minimal
profile on 2026-11-21 (275 attempts: 274 held, 1 documented exception, runner egress) and on
2026-11-22, once as above and once more with the tests revised (277 attempts: 275 held, 1
documented exception, 1 not testable: the cross-cloud read-only attack, with no state in the
other cloud), and the hardened profile on 2026-11-21 (287 attempts: 284 held, and 3
storage-firewall attempts inconclusive from inside an operator range, which held when run
again from outside it). On GCP, the minimal profile on 2026-11-21 and on 2026-11-22 (277
attempts: 275 held, 2 documented exceptions, HMAC requests and token issuance), then with the
warm runner's attacks (303 attempts: 298 held, 2 documented exceptions, 3 not testable), and
the hardened profile on 2026-11-21 (285 attempts: 281 held, 4 documented exceptions) and on
2026-11-22 with Azure state (285 attempts: 281 held, 3 documented exceptions, and 1 HMAC
attempt inconclusive because of a test defect, which held as a documented exception when run
again after the fix). None of these earlier results has a violated attempt. Other runs, and the
first runs of a series, found defects and test defects; each is recorded with its cause and
fix in [validation-azure.md](validation-azure.md) and [validation-gcp.md](validation-gcp.md).
The secrets test ran plan, both drift checks, and generate. The scheduled permission
check (`.github/workflows/permcheck.yml`, rules in `tests/conformance/permcheck`) ran inside
those suites. The workflow itself ran from GitHub against a GCP deployment on 2026-11-26 with
no findings; on Azure it has not run from GitHub, because it needs the Microsoft Graph
permission `Application.Read.All` with admin consent
([deploy-production.md](deploy-production.md#check-permissions-every-day)).

## Threats

| Threat | From | Control | Left over |
|---|---|---|---|
| Code that runs a command (`run_cmd`, hooks, provisioners, `data "external"`, `data "local_command"`, an `encryption` key provider) | Any caller | Denied by the source check before any tool runs; neither data source can be allowed ([decisions.md](decisions.md#a-data-source-that-runs-a-program-is-refused)). | A gap in the allowlist. The check fails closed on anything it does not know. |
| Code that reads files outside the bundle or the environment (`file("/…")`, `..`, `get_env`) | Any caller | Denied, except names in `catalog.env_allowlist` (empty by default). | — |
| Code that shows the source check one program and runs another, by testing where the bundle is (the text of `get_repo_root()`, `get_terragrunt_dir()`, `path.module`, and the like), or by a `disable` or `enabled` flag the check reads differently | Any caller | The check evaluates paths under a made-up root, and anything that inspects a path's text is unknown to it. Every arm of a conditional or `for` filter it cannot decide is checked; a `generate` block's contents are checked whatever `disable` says; a `dependency` is checked unless `enabled` is false in every case. Its directory functions match what `terragrunt render` reports for a unit, an included file, and a file read with `read_terragrunt_config`, and the functions it evaluates are compared with Terragrunt's on edge cases; where it cannot match one (`replace` with a `/regex/`), the value is unknown. A test runs the whole corpus at roots of different shapes and fails if any finding changes. See [decisions.md](decisions.md#the-source-check-never-relies-on-where-the-bundle-is). | Any other difference between the check's static evaluation and the real tools. Generated text that contains a relative path from a path function (`path_relative_to_include()`) is checked with the check's value of it. |
| OpenTofu files that Terragrunt generates (`generate` and `remote_state` blocks) differing from what the source check worked out | Any caller | The source check evaluates every `generate` block's contents statically. Then, for every Terragrunt unit, with or without a `terraform.source`, the runner has Terragrunt prepare the unit's working directory with a stand-in for OpenTofu that starts nothing, and checks the files there with the OpenTofu rules before `init`; a finding denies the run (`source_policy`) before any provider starts. When Terragrunt reads a dependency's outputs from state, the stand-in starts OpenTofu in the dependency's working directory only after the runner has checked what Terragrunt generated there, and a dependency of a dependency is checked the same way. When the dependency's `remote_state` generates its backend, Terragrunt reads its outputs differently: it runs `init -get=false` and `output -json` in a new directory directly under the dependency's cache, named with random digits and holding only the backend file it generated, and removes it afterwards, so the directory can't be checked first and then allowed. The stand-in starts nothing in the first such directory: it copies it, and the runner checks its own copy of the one backend file with the OpenTofu rules. In a later such directory of that dependency the stand-in starts OpenTofu only for `init` and `output`, only when the directory holds exactly one regular `.tf` file (beside what OpenTofu's own `init` writes there), and only when that file has exactly the bytes that passed; anything else is held back and checked the same way, or denies the run. So OpenTofu never starts on generated code that has not passed the check, and no provider starts there. | Terragrunt writes the generated files again for each later command. Contents that change from one command to the next (for example on `get_terraform_command()`) are checked as they were for `init` (and, for a dependency, for `output`, or, in a temporary output directory, byte for byte); against that stands the source check, which checks every arm of a condition it cannot decide. Which state a backend names is not left to that: the source check refuses a state location that depends on the command, the time, the environment, or a dependency's outputs, and the runner compares the backend OpenTofu recorded at `init` with the approved location before anything reads state (see [decisions.md](decisions.md#the-state-location-is-the-same-for-every-command)). What state a plan identity can read at all is bounded by its read scope in the cloud. |
| Code that reads stored content or secrets through a data source (object content, secret versions, Key Vault secrets and certificates, signed tokens) and puts it in plan output | Any caller | Denied (`tf.data_content`) unless the type is in `catalog.data_source_allowlist`; `terraform_remote_state` is always denied. See [decisions.md](decisions.md#data-sources-that-read-stored-content-or-secrets-are-refused). | Data sources that describe a resource and carry its keys are allowed; a plan identity cannot list keys, so they come back empty. A type added to the allowlist is readable by every caller of every workspace. |
| Code that sends a provider elsewhere: credentials, endpoints, impersonation in a provider block | Any caller | Provider arguments that set credentials, identities, or endpoints are denied. Credentials come only from the platform. | — |
| Code that unmasks a sensitive value (`nonsensitive()`) | Any caller | Denied, including inside `try()`, `dynamic` blocks, heredocs, and JSON syntax. | Transformations that are not unmasking; see residual risks. |
| Code that reads a copy a provider made of a sensitive value, which OpenTofu does not mark: a `terraform_data`'s `output` (stored unmarked by every apply, whatever `input` was), `data "null_data_source"` (its `outputs` are its `inputs`, during the plan), or a `time_static` computed from a secret (its `unix`, `year`, and the rest, during the plan). A function of the copy (`upper(terraform_data.db.output.password)`) is shown in plan output, and exact-value scrubbing does not recognise it | Any caller | Denied by the source check (`tf.unmarked_copy`) before any tool runs: a read of a `terraform_data`'s `output` or of the whole resource (its `input`, `id`, and `triggers_replace` may be read), any `null_data_source`, and a `time_static` whose `rfc3339` may be a secret, judged as a `count` is. The plan text also masks a `terraform_data`'s `output` with its `input`'s mask. See [decisions.md](decisions.md#a-copy-a-provider-makes-of-a-secret-is-refused). | Other providers' copies; see residual risks. |
| Code that shows a secret through the shape of the plan: a `count` computed from a secret (`count = index(local.alphabet, substr(random_password.db.result, 0, 1))` shows a character as a number of instances), or a dynamic block whose number of blocks follows one | Any caller | Denied by the source check (`tf.sensitive_shape`) before any tool runs: the `count` of a resource, data source, or module call may depend only on literals, locals, and variables that cannot carry a secret, and the number of elements of a dynamic block's `for_each` likewise. A value from state, a data source, a module output, `self`, a variable declared sensitive or ephemeral, a variable the check cannot see declared, or a variable a module call or a Terragrunt `inputs` entry sets from such a value (a dependency's outputs, `get_env`) counts as possibly secret, through locals, conditionals, `for` expressions, splats, functions, templates, JSON syntax, generated files, and local modules. After `init`, the runner applies the rule again to the whole module tree, so a downloaded module's `count` is judged by what its caller passes it. OpenTofu itself refuses a sensitive value in a resource's or module's `for_each`, in `lifecycle` `enabled`, and in an import ID or target key; a test with the real OpenTofu fails if that changes. See [decisions.md](decisions.md#a-count-that-could-show-a-secret-is-refused). | The shape of a plan is streamed while it runs, so this has to be stopped before the plan, not filtered after it. The progress and error text of a plan that failed are handled separately ("A failed plan shows no secret" above). |
| An unapproved provider or module | Any caller | Providers come only from the filesystem mirror in the runner image; direct downloads are excluded. The source check also denies providers not in `catalog.providers` and module sources not in `catalog.module_sources` or the bundle. After `init`, and before a unit is planned, the runner source-checks every module `init` downloaded (and what those modules call) and the root Terragrunt downloads for a `terraform.source`, with the same rules; a finding denies the run (`source_policy`, rules `source.downloaded_module` and `source.module_manifest`). When Terragrunt reads a dependency's outputs from state, it initialises the dependency, which downloads the dependency's modules too; those are checked the same way before the planned unit's `init`, and again after it. | The download itself happens before that check: an allowlisted source is fetched, and only then checked. For a dependency whose outputs are read, `output` also runs before its downloaded modules are checked; it reads state and evaluates no module code. On the Azure minimal profile the runner has no egress control while it downloads; on the Azure hardened profile it reaches only allowlisted names. |
| A drift check run on misleading code | A caller with `drift` in the workspace | A drift check runs on a recorded default-branch commit, which any caller with `drift` in the workspace can record by uploading it. Such a caller can already run any bundle under the workspace's read identity, so recording one grants nothing new. Every result names the commit, who uploaded it, and when; the upload is logged and audited; a commit only becomes the workspace's latest when its commit time is later, so the latest never moves backwards; a GitHub Actions caller can record only the commit its token was issued for, and only from a workflow run on a branch (its token's `ref` is `refs/heads/...`) for an event other than a pull request's; a pull request's or a tag's run checks the uploaded commit without recording it. | A caller with `drift` can record a commit that is not really on the default branch (its upload is trusted for that), and others then check that code until a later commit is uploaded. The uploader is shown to them. A recorded commit stays usable after its uploader loses access. Each workspace is assumed to take its code from one repository. |
| Code pointing at another workspace's state | Any caller | Location rule in the runner, on the location `render` reports and again on the backend `init` actually configured; the runner's identity cannot read it anyway. | — |
| A dependency on another workspace's outputs | Any caller | Denied unless the dependency has mock outputs. Same-workspace dependencies are read from real state, without a lock. The CLI renders dependency targets locally to give early feedback, and leaves anything it can't decide to the runner, which applies the rule again with the real state locations. | — |
| A dependency's sensitive output read through a unit that depends on it | Any caller | The receiving variable must be declared sensitive, checked by the runner once Terragrunt has read the outputs; a value that may carry dependency outputs is refused in every Terragrunt setting but an `inputs` value; the values join the scrub set; no error text after the static check is shown. | An output the dependency does not mark sensitive, and `can()` and `try()` in OpenTofu; see residual risks. |
| A secret printed in plan output, an error message, or generated text | Any caller, or a provider | Redaction layers. Raw tool output is never streamed. Error text is shown only from the static check, which runs with no secret in reach; a failure after it shows one fixed line. | See residual risks. |
| Instruction-like text in resource names or values aimed at an AI agent | Anyone who can name a resource | Plan output is data. The structured summary carries values as data, and the MCP tools tell agents not to follow instructions in it. See [mcp.md](mcp.md). | An agent that ignores this. |
| A stolen or forged token | Outside attacker | Issuer, audience, and expiry checked; on Azure only principals assigned the API's `caller` role can get a token at all. | On GCP any Google account can get an ID token (an accepted exception); the API refuses it for having no assignment. With the default gcloud sign-in a developer's token is issued to gcloud's shared client, so a service that accepts gcloud tokens could replay it here within its hour; `allow_gcloud_sign_in = false` with your own OAuth client closes that ([decisions.md](decisions.md#gcp-gcloud-sign-in-is-the-zero-setup-default)). |
| Flooding the API | Anyone | Per-IP limit before authentication, keyed on the address the API's front end appended to `X-Forwarded-For` (entries the client wrote are ignored); authentication before reading a body; body size caps, and a per-route body deadline that cuts off a body that stalls or arrives too slowly; a per-caller request limit and concurrency caps, reserved before a run's bundle is read; service-caller quotas and a per-workspace cap on unfinished service-caller runs (`rate_limits.service_max_concurrent_per_workspace`); `api_max_instances`. Stored audit records of refusals are capped for unauthenticated callers and for signed-in callers with no assignment, and counted beyond the cap ([decisions.md](decisions.md#which-requests-are-audited)). | Cost of refused requests up to those limits. The request limits are counted per API instance, so the effective limit grows with the instance count. With another proxy in front of the API that the API is not told about, every client behind it shares one per-address limit. |
| A compromised Plan API identity | Insider or bug | The API holds no role on state or secrets. On GCP it can start jobs with overrides (any environment variable, arguments, task count, timeout): the runner ignores arguments, refuses a task count other than 1, enforces its own time limit, and relies on IAM, not its environment, for isolation. | It can read every workspace's code and output and rewrite the record store, including assignments. Audit lines in the host's logging service are a second copy it cannot delete. |
| A compromised runner | Code that got past the source check | Read-only on its own state and scopes; create-only on its own output; no record store; no other workspace. | It can read what its workspace's identity can read. On Azure minimal it can send that anywhere; on Azure hardened only to allowlisted names, Azure Storage and Key Vault in the region, and through DNS lookups ([the hardened profile](#the-azure-hardened-profile)); on GCP minimal only to Google APIs, which include Cloud Storage buckets in other projects. |
| A tampered image or tool | Supply chain | Images by digest; tool downloads checked against published checksums; base images pinned by digest; GitHub Actions pinned to commits; releases scanned for critical vulnerabilities, attested, and signed. `image_mirror` keeps a copy of each image in your account by the same digest, so a deleted or unreachable upstream does not stop the platform once the image has been pulled. | Until signed releases exist, adopters build their own images. The mirror is validated offline only. |
| A web page driving the MCP tools with a token it obtained | A malicious site | `/mcp` refuses requests whose `Origin` names another web origin or that a browser marks cross-site. | — |

## Redaction layers

All output a caller receives (plan text, structured summary, policy messages, error text)
passes through these, in this order. If redaction fails, the run fails and returns no text.

1. **Structural.** Plan text and the structured summary are built by the platform from
   `tofu show -json`, not taken from the tool's human output. A value under a sensitivity
   mask, or in an attribute the provider schema marks sensitive, is never rendered; nor is a
   `terraform_data`'s `output` where its `input` is masked, since `output` is a copy that
   OpenTofu does not mark. The human output is not used because it prints `nonsensitive()` results, outputs, file
   contents, and import IDs in cleartext (`internal/summary`).
2. **Exact-value scrubbing.** Every secret the runner loaded (third-party credentials), every
   value of a dependency output whose state marks it sensitive (as soon as Terragrunt has read
   it), and every value under a sensitivity mask in the plan data is replaced with `[REDACTED]`
   wherever it appears, in plain form and as base64, hex, URL-encoded, and JSON-escaped
   text, and line by line for multi-line secrets (`internal/redact/scrub.go`). On GCP this
   layer caught a copy of a password that the tool had not masked.
3. **Secret scanning.** gitleaks runs over the scrubbed text with the platform's own
   configuration, from a directory outside the bundle and with in-file allow comments
   ignored, so a `.gitleaks.toml` or `.gitleaksignore` in a bundle has no effect (and is
   denied by the source check anyway). Anything it finds is added to the scrub set and the
   text is scrubbed again. One form is never reported: a bare reference to an input
   variable assigned to a secret-looking name (`admin_password = var.vm_admin_password`),
   which is what generated configuration writes in place of a sensitive attribute. It is
   an expression, not a value: OpenTofu shows every string value in quotes, and a quoted
   `"var.…"` is still reported.

Error text is shown only where nothing secret could be in it: the static check's, from
`tofu validate` and the preparation and `init` before it, which run before any credential,
state, or dependency output is in reach. It goes through the same layers and is truncated
after redaction, never before. A failure after the static check shows one fixed line, which
no redaction is needed for ([decisions.md](decisions.md#a-failed-plan-shows-only-its-static-errors)).

## Residual risks

- **Transformed secrets.** Hashing, reversing, splitting, or otherwise transforming a secret
  defeats exact-value scrubbing. Code that does this on purpose is an insider with access to
  one workspace; the run is in the audit trail with the bundle's digest.
- **What a failed plan still says.** A unit that fails after its static check shows one fixed
  line and no progress of its plan, whatever the secret values are, so what code can learn of a
  secret by making a plan fail is one bit per unit per run: whether it failed. Code that wants
  more has to run more plans, each in the audit trail with the requester and the bundle's
  digest, and each needs plan rights in the workspace whose state holds the secret. Three
  smaller things remain. A gate after the static check that denies the run (code Terragrunt
  prepared with credentials in reach failed the source check, or a variable that receives a
  sensitive dependency output is not declared sensitive) ends the whole run, so a run's status
  can be `denied` rather than `failed`; the message does not list what was found. Output is
  scrubbed of every loaded secret, so a literal in the code that equals one is replaced: that
  confirms a guess of a whole value, and teaches nothing about one not guessed. And how long a
  unit took, which the event stream shows (timing), can depend on a secret: it is not
  addressed.
- **`can()` and `try()` drop sensitivity on a plan that succeeds.** OpenTofu returns
  `can(...)` as a plain bool whatever it tests, and `try(...)`'s fallback as a plain value when
  the sensitive expression before it fails. So `output "x" { value = can(regex("^a",
  var.password)) }` shows one bit of a sensitive value, a variable declared sensitive
  included, in a plan that succeeds, where the two tiers do not apply. Each such expression
  is one bit (a `try()` with n arguments says which of n succeeded), and a plan may hold as
  many as its code: one plan with a few hundred of them (a `count` or `for_each` of literals,
  each testing one character against one guess) can show a whole secret. Rate limits do not
  bound that; the audit trail does, with the requester and the bundle's digest of every run.
  This holds for every sensitive value, from state, a credential, or a dependency; a test with
  the real OpenTofu pins it (`tests/e2e/depoutput_test.go`). The source check does not refuse
  it: it cannot tell a secret from any other resource attribute without the providers'
  schemas, so it treats every resource and data source attribute as possibly secret, and a
  rule on that basis would refuse ordinary code such as `try(data.x.y.resources[0].id, null)`
  (as in this repository's own modules) or `can(regex(...))` on a module variable a caller
  sets from a resource; narrowed to variables declared sensitive, it would miss the main case,
  a resource attribute such as `random_password.result`.
- **Values a provider computes from a sensitive argument.** OpenTofu marks a value sensitive
  where the provider's schema says so, where an argument's expression is sensitive, where the
  language computes it from a marked value, and, for state, at the paths the state recorded as
  sensitive when it was written (which are those same paths). A value a provider computes is
  not marked, whatever it was computed from, and plan data does not say where a value came
  from, so the platform cannot tell such a copy from any other attribute. Three are refused,
  because the platform knows what they are: `terraform_data`'s `output`, a copy by design that
  every apply stores unmarked, and `null_data_source` and `time_static`, which compute a copy
  during the plan, with no state at all
  ([decisions.md](decisions.md#a-copy-a-provider-makes-of-a-secret-is-refused)). What is left:
  values an apply stored unmarked because a provider computed them from a sensitive argument,
  such as `random_shuffle`'s `result` from a sensitive `input`, and `random_id`'s `hex`,
  `b64_std`, `b64_url`, and `dec` and `random_pet`'s `id` from a sensitive `prefix` (measured
  with the real providers), and, by the same mechanism, `time_offset`'s and `time_rotating`'s
  timestamps from sensitive arguments. Code can read and transform these as it can any
  attribute; only exact-value scrubbing stands in the way (the same value is in the plan data
  under its argument's mask), and a transformation defeats it. Any other provider's resource
  or data source that copies or derives an argument into a computed attribute, during the plan
  or into state, does the same: that is a property of the provider, which the platform cannot
  see. So do not pass a sensitive value to such an argument (a prefix, a list to shuffle, a
  timestamp, a value a data source only reshapes) in code a workspace applies. Code that reads
  such a copy on purpose is in the audit trail with the requester and the bundle's digest.
- **Dependency outputs that are not marked sensitive.** The platform treats a dependency's
  output as secret only when the dependency's state marks it sensitive. An output derived from
  a secret but not marked so is passed and shown like any other value; marking it is that
  workspace's choice. Which outputs are sensitive is learned from what Terragrunt reads through
  the runner's stand-in for OpenTofu; a read the runner could not see denies the run, which
  relies on Terragrunt starting OpenTofu for every output it reads (the runner turns off its
  direct reads from state).
- **The shape rule after init sees no Terragrunt inputs.** The source check knows which
  variables a Terragrunt unit's `inputs` set from a dependency's outputs, and refuses a
  `count` that uses them. The check of what `init` downloaded, which judges a downloaded
  module's `count` by what its caller passes, sees the module tree but not the unit's
  Terragrunt configuration. So for a unit whose root module is itself downloaded (a remote
  `terraform.source`), a variable set from a dependency's output is judged by its declaration
  only.
- **Readable data in plan text.** Plan output shows names, IDs, and settings. A determined
  caller can encode non-secret data their workspace's identity can read into plan text. This
  is limited to one workspace and is audited.
- **Unmarked secrets in generated configuration.** Generated configuration carries every
  attribute of an imported resource that the provider does not mark sensitive or write-only,
  in clear. A provider that keeps a secret in an unmarked attribute (or a value that reveals
  something about one, such as `random_password`'s `length`) leaks it there, unless it is a
  loaded secret, a masked value, or something the secret scanner recognises. See
  [spikes/generate-config.md](spikes/generate-config.md).
- **Short values.** A loaded secret shorter than 4 characters, or a masked value shorter
  than 6, is not scrubbed everywhere (doing so would erase ordinary text). The structural
  layer still never renders masked values.
- **Sensitive booleans and nulls.** A sensitive `true`, `false`, or `null` is never added to
  the scrub set, for the same reason. Where it sits under its sensitivity mask it is not
  rendered, but a copy that code made somewhere unmasked stays visible.
- **Encodings the scrubber does not know.** Exact-value scrubbing covers the value itself,
  its JSON-escaped form, base64 (standard and URL-safe, padded or not, and at any offset
  inside a larger base64 text), hex in either case, and URL-encoding as Go writes it. A copy
  in another encoding stays: base64 of the UTF-16 text (`textencodebase64`), base32, or
  percent-encoding with lower-case hex digits, for example.
- **Attribute names of a sensitive object.** The keys of a sensitive map, and of a sensitive
  value whose type is unknown, are scrubbed like values. The keys of an object are attribute
  names such as `password`, and they are not: scrubbing them everywhere would wreck the
  output.
  These three limits and the one above are pinned by tests in `internal/summary` that fail
  if the behaviour changes.
- **A runner can create output under any run of its own workspace.** A runner's right to
  create output chunks covers its whole workspace, not only the run it is serving. Code that
  got past the source check, and that knew the ID of another run of the same workspace,
  could write that run's output before its own runner did. Run IDs carry 80 random bits and
  a runner can neither list objects nor read run records, so this needs a leaked run ID
  (or, on GCP with the warm runner on, an offer the identity pulled from its own workspace's
  subscription, which names a run ID). The
  boundary between workspaces is not affected. Closing it needs per-run credentials: a
  short-lived credential scoped to one run's prefix, issued when the run is dispatched. That
  is not built; it is accepted for this platform's cost target, and it is what an enterprise
  deployment should add. On Azure a queued run's ID is easier to come by: the runner's
  identity can receive the messages on its own workspace's dispatch queue. The design, and
  what it needs on each host, is in
  [deploy-production.md](deploy-production.md#runner-output-and-per-run-credentials); the
  decision is in [decisions.md](decisions.md#output-of-a-sibling-run-on-the-gcp-host).
- **Output sent to AI providers.** When agents use the platform, redacted plan output goes
  to whatever model provider the agent uses. Enabling agent callers accepts this.
- **Resources that need a key to refresh.** `extra_read_actions` is an allowlist with no
  action that returns a key (on Azure, no list action at all), so such resources refresh with
  those attributes unknown or `null` ([operations.md](operations.md#extra-read-actions)).
- **Shared third-party credentials.** If you map one credential to several workspaces, those
  workspaces share it. That is a reduction in isolation you choose.
- **An Azure plan identity with the platform's subscription as a read scope sees the
  platform's configuration.** Built-in Reader there would also read platform data: both Log
  Analytics workspaces (every workspace's runner logs, the audit copy) and their shared keys,
  the sweep's run history, and the runner jobs' executions. So such a scope gets a custom
  role, Reader's `*/read` minus those actions (Log Analytics query, search, and key reads;
  resource-context log reads; Logic App run and trigger history; Container Apps job
  executions and detectors), the logs also refuse resource-context reads without workspace
  permissions, and a read scope that is the platform's resource group is refused
  ([decisions.md](decisions.md#azure-a-read-scope-that-contains-the-platform-gets-reader-without-platform-data)).
  What is left: the identity still reads every resource's settings in the subscription,
  including the platform's (resource names, workspace queue and job names, the API's
  environment, which holds no secret), every role assignment with its scope and ABAC
  condition (so other workspaces' state locations), and the subscription's activity log.
  None of these holds state, a secret, or run output. `NotActions` subtract from that one
  role only: a role granted to the identity some other way (outside this platform) with
  those actions would give them back. That Azure refuses the subtracted actions to the
  custom role was tried on real deployments on 2026-11-23 and 2026-11-24
  ([validation-azure.md](validation-azure.md#run-of-2026-11-24-hardened-profile)).
- **The Azure warm runner holds the workspace identity while it waits.** With
  `workspaces.<name>.warm_runner` on, one replica of the workspace's runner runs all the
  time as the workspace's user-assigned identity, the job's, with exactly the job's access
  and none added. While it waits only platform code runs in it: it polls the workspace's
  queue and nothing else. It has no ingress and no Dapr, so nothing can connect to it; who
  may read its configuration, open a console, or stream its logs is decided by Azure roles
  on the resource group, as for the job. It serves one run and exits, and its container is
  restarted with a new writable layer, `/dev/shm`, and IPC namespace (measured), which the
  runner checks before it waits again. Those containers share the replica's kernel (its
  sandbox); each replica measured had a kernel of its own. A run it serves passes the same claim and every gate a
  job's does. It deletes a queue message only after it has claimed the run, so a run whose
  claim fails, or whose instance stops first, comes back to the queue for the job. See [decisions.md](decisions.md#azure-the-warm-runner-restarts-in-place).
- **Runner egress on Azure minimal.** See the next section.
- **What the Azure hardened profile's allowlist cannot see.** DNS lookups, the Storage and Key
  Vault service endpoints, and multi-tenant Microsoft names. See
  [the Azure hardened profile](#the-azure-hardened-profile).
- **Runner egress on GCP minimal reaches every Google API.** See
  [the GCP minimal exceptions](#the-gcp-minimal-exceptions).
- **Records are per table or per database.** Table Storage and Firestore cannot limit an
  identity to some rows, which is why runners have no record-store role at all, and why the
  API identity is trusted with all records.
- **Each interactive sign-in has run once.** The gcloud sign-in on GCP was used on real
  deployments, and with `allow_gcloud_sign_in = false` a gcloud token was refused. On
  2026-11-23 the project's owner signed in on real deployments through Entra in the browser
  and with a device code, and through a Google OAuth client of their own, and planned on
  each. One person on one tenant and one Google account is thin evidence: the first Entra
  sign-in found that the API refused every interactive user's token, a defect no app-only
  test token could show (fixed; [validation-azure.md](validation-azure.md#interactive-sign-in-by-the-owner-2026-11-23)).
- **Some caller paths validated offline only.** Service callers have called real
  deployments of both hosts (a drift check of a recorded commit with no checkout and, on
  Azure, a refused `plan`), and on 2026-11-26 one was refused by its hourly quota on each
  host; none has reached its concurrency cap there. An Entra agent identity called a real
  Azure deployment on 2026-11-24 and 2026-11-26
  ([validation-azure.md](validation-azure.md#entra-agent-id-end-to-end)). A real GitHub
  Actions job called a deployment of each host on 2026-11-26: it planned in its workspace
  and was refused another workspace, `generate`, a drift check of a commit its token does
  not name, and a token for another audience. A drift check that succeeds from GitHub, which
  needs the workflow on the default branch, has not run.
- **Unit names across workspaces.** A recorded commit's unit listing returns only the units
  `iac drift` named for the workspace asked for, so other workspaces' unit names in the same
  commit are not shown. The real deployments ran before this fix, when the listing showed
  every unit; the fix is covered by tests, not by a real deployment. See
  [decisions.md](decisions.md#known-limits-found-on-real-deployments) for this and the
  limits found on real deployments.

## The Azure minimal egress exception

On every host and profile, runners should reach only an explicit allowlist of destinations.
There are four documented exceptions to that rule, two on the `minimal` profile and two on
the `hardened` profile: this one, [GCP minimal reaching every Google API](#the-gcp-minimal-exceptions),
and the paths each hardened profile leaves open ([Azure](#the-azure-hardened-profile),
[GCP](#the-gcp-hardened-profile); all four are in
[decisions.md](decisions.md#accepted-limits-of-the-hardened-profiles)). This is the widest:
**the Azure `minimal` profile does not restrict runner egress at all.** A runner on Azure
minimal can open a connection to any internet address.

Why: on Azure, any egress control (a custom virtual network, a NAT gateway, a firewall, or a
proxy) needs a custom-network Container Apps environment, which brings a load balancer and a
public IP with a fixed monthly charge: the hardened profile, which does this, costs about 30 USD
a month at its default proxy size ([cost.md](cost.md#azure-hardened-profile)). A sidecar proxy
in the same job is not a boundary, because containers in a job share a network namespace. The minimal profile's goal is near-zero idle cost.

What still limits a runner on Azure minimal:

- the source check, which denies `data "external"`, `data "local_command"`, `data "http"` to
  hosts outside `catalog.data_http_hosts` (empty by default), provisioners, `run_cmd`, hooks,
  and module sources outside the allowlist;
- providers only from the image's mirror, so no provider can be downloaded;
- the identity, which can read only its own workspace's state and scopes.

What it means: if code got past the source check, it could send whatever that workspace's
identity can read to any address. If that is not acceptable, use the
[hardened profile](#the-azure-hardened-profile) on Azure, or the GCP host. The conformance
suite reports this as a documented exception rather than a pass (`TestRunnerEgressAllowlist`).

## The GCP minimal exceptions

A GCP deployment into one project, with no organization and no billing-account rights, can't
meet four requirements in full. Each is an accepted exception
([decisions.md](decisions.md#accepted-exceptions-on-the-gcp-minimal-profile)):

1. **Runner egress reaches every Google API, and no other host.** Runners reach
   `private.googleapis.com` (199.36.153.8/30) on port 443 and nothing else. So the GCP
   minimal profile supports Google providers only, and the firewall, which works on that
   shared address range, cannot tell your projects from anyone else's: code that got past
   the source check could copy what its workspace's identity can read (its state and read
   scopes) to a bucket in another project. Closing that needs VPC Service Controls, which
   exist only at organization level, or a paid proxy whose fixed cost is above the idle-cost
   limit. What still limits it: the source check, mirror-only providers, and an identity with
   read-only rights in its own workspace.
2. **Cloud Storage accepts HMAC-signed requests.** An HMAC key is Cloud Storage's shared key.
   Only the organization policy `storage.restrictAuthTypes` refuses such requests; setting
   it is a step for adopters with an organization. The deployment creates no HMAC key, and
   the permission check fails if a platform identity has one.
3. **Google issues ID tokens to any identity.** No setting can make Google refuse to issue a
   token for an unassigned account. That is harmless on its own: the API checks every
   token's audience and the caller's assignment.
4. **No budget alert and no log ingestion cap.** A budget needs billing-account permission,
   which the root never asks for; create one in Cloud Billing yourself. Cloud Logging has no
   ingestion cap a project can set: instead the API's request logs are kept out of the
   default log bucket, and the audit lines go to a log bucket of their own, so a flood of
   requests can't push them out.

## Profiles

`minimal` is the default on both hosts. `hardened` is built on both and each has run on a real
deployment ([Azure](validation-azure.md#run-of-2026-11-21-hardened-profile),
[the GCP hardened profile](#the-gcp-hardened-profile)). Principles I to IV hold in both
profiles; the hardened profile adds depth.

| | Minimal | Azure hardened | GCP hardened |
|---|---|---|---|
| Runner egress | Azure: not restricted (the exception above). GCP: Google APIs only, by address range | Only TCP 443 to allowlisted host names, through a proxy that checks the TLS server name and connects to that name itself; nothing else leaves the subnet | Google APIs, plus TCP 443 to exact names you list, through a proxy that checks the TLS server name and connects to that name itself |
| Platform storage | Reachable from the internet; identity-only access (no keys, no public access) | Its firewall admits only the environment's subnet and `hardened.operator_cidrs`; identity still required | As on minimal by default; bucket IP filtering is an opt-in (`hardened.restrict_platform_storage`, off by default), because it needs a role beyond Owner and has not run on a real deployment |
| Secret store | Reachable from the internet; role-based access | Key Vault's firewall admits only the environment's subnet; secrets are set through Azure Resource Manager | No network restriction: Secret Manager has none without VPC Service Controls, which needs an organization |
| The Plan API's ingress | Public, authenticated in the API; `api_allowed_cidrs` optional | The same | The same |
| Rate limits | In the API, per caller, counted per API instance | The same | The same |
| Key Vault purge protection (Azure) | Off by default (`key_vault_purge_protection`), so destroy leaves nothing behind | On by default | — |
| Idle cost | Cents a month | About 30 USD a month with the default proxy size ([cost.md](cost.md#azure-hardened-profile)) | About 10.4 USD a month at list price ([cost.md](cost.md#gcp-hardened-profile)) |

Managed gateway and firewall products are in neither profile: their fixed monthly cost is
above the platform's idle-cost limit.

## The Azure hardened profile

`profile = "hardened"` ([deploy-azure.md](deploy-azure.md#the-hardened-profile),
[modules/azure-hardened](../modules/azure-hardened/README.md)) puts the Container Apps
environment on its own subnet. The subnet's only route sends every packet that is not for the
network or a service endpoint to a small proxy VM, and its network security group lets nothing
but TCP 443 out. The VM redirects TCP 443 to an nginx stream proxy that reads the server name
from the TLS ClientHello, without decrypting, and for a name on the allowlist opens its own
connection to that name; anything else is closed. The VM forwards nothing.

What that closes, each tried against a real deployment by the conformance suite
(`TestRunnerEgressAllowlist`, [validation-azure.md](validation-azure.md#run-of-2026-11-21-hardened-profile)):
a name off the list, an IP literal (no server name), a name off the list sent to an
allowlisted name's address, an allowlisted name on another port, and plain HTTP. An
allowlisted name sent to another address reaches only the allowlisted host, because the proxy
ignores the address the runner dialled.

The allowlist is the platform's own names, the image registry's, each workspace's state
account, GitHub's OIDC host when a repository is trusted, Google's federation and storage
names (`sts.googleapis.com`, `iamcredentials.googleapis.com`, `storage.googleapis.com`,
`oauth2.googleapis.com`) when `gcp_state` is set, and the adopter's
`catalog.egress_destinations`. Names an adopter adds are exact: the root refuses a wildcard.
The platform's only wildcards are four that Microsoft documents for Container Apps behind a
firewall, because it serves those endpoints from subdomains it chooses:
`*.data.mcr.microsoft.com`, `*.login.microsoftonline.com`, `*.login.microsoft.com`, and
`*.identity.azure.net` ([modules/azure-hardened/main.tf](../modules/azure-hardened/main.tf)).

The proxy VM has no public IP and no SSH server running (stopped and masked at first boot; the
package stays installed because the Azure VM agent, which patching needs, depends on it); the only SSH key Azure
holds for it is one whose private key nobody has. It is configured once, by cloud-init, and
patched by Azure. Anyone with a write role on the VM (Contributor or Owner on the resource
group) can still run commands on it through Azure's VM agent, as with any Azure VM; that is the
same group of people who can change the platform itself.

What the allowlist cannot see:

- **DNS.** Runners resolve any name through Azure DNS, so a lookup can carry a few bytes to
  whoever runs that name's DNS servers.
- **Service endpoints.** Traffic to Azure Storage and Key Vault in the region goes straight to
  the service, not through the proxy, for any account or vault. Code holding another account's
  key, SAS, or Entra credentials could write there. An accepted limit, closed only by private
  endpoints, about 22 USD a month for three
  ([decisions.md](decisions.md#accepted-limits-of-the-hardened-profiles)).
- **Multi-tenant names.** The platform needs Entra ID, Azure Resource Manager, Microsoft Graph,
  Microsoft Container Registry, and its image registry. These serve every tenant, so code
  holding another tenant's credentials could use them.
- **The allowlist is shared.** The environment's own image pulls and identity endpoint use the
  same path, so every name the platform needs is also open to runners.

Each needs credentials the bundle would have to carry, past the source check and secret
scanning; together they are the same class of limit as GCP's accepted exception, narrower. The
choices and their cost are in [decisions.md](decisions.md#azure-hardened-profile-what-the-allowlist-cannot-see).

**The API's address filter and the sweep.** On either profile, `api_allowed_cidrs` limits the
addresses that reach the API's ingress. The sweep's Logic App calls the API over that same
ingress, from the Logic Apps outbound addresses of the region, so when the list is set the
root admits those too. They are shared by every Logic App in the region, anyone's: such a
caller passes the address filter, and still needs a token the API accepts. See
[decisions.md](decisions.md#azure-the-api-address-filter-admits-the-regions-logic-apps).

**Audit data is locked against deletion.** On the hardened profile the audit Log Analytics
workspace and the `records` table (audit records) each carry a `CanNotDelete` management
lock. Azure refuses to delete either, or the platform's resource group, until someone with
the right to delete locks (Owner or User Access Administrator) removes the lock, and
Terraform refuses any plan that would remove one (`destroy` included). The locks cover the
control plane only: the API still writes and prunes records, and an Owner can still delete
the storage account itself, which Azure can recover for 14 days. A deleted Log Analytics
workspace stays recoverable for 14 days on this profile. On minimal there is no lock and
`destroy` removes the audit data with everything else
([decisions.md](decisions.md#azure-hardened-profile-audit-data-is-locked-against-deletion)).

## The GCP hardened profile

`profile = "hardened"` in `deploy/gcp` adds `modules/gcp-hardened`. Every difference from the
minimal profile:

| | GCP minimal | GCP hardened |
|---|---|---|
| Runner egress | `private.googleapis.com` on 443; nothing else | The same, plus TCP 443 to the exact names in `catalog.egress_destinations` (and, with Azure state, `login.microsoftonline.com`, `management.azure.com`, and each state account's blob endpoint) through an egress proxy. Another name, an address with no name, a listed name's address under another name, and other ports get no connection. Refusals are logged by the proxy. |
| Plan API egress | Direct to the internet (it fetches token-signing keys) | All traffic through the platform's network: Google APIs on the private path, its token issuers through the proxy (its own list; it cannot use the runners' names), nothing else |
| Platform bucket | Any network, identity-only access | The same by default. With `hardened.restrict_platform_storage = true` (an opt-in, off by default): only the runner and API subnets and `hardened.storage_allowed_cidrs`, even for identities IAM allows (bucket IP filtering). Needs `roles/storage.admin` for the deployer. **Built and tested offline only.** |
| Audit data and `destroy` | `destroy` removes the record store, the platform bucket, and the audit log bucket | `hardened.protect_audit_data` (default on): Firestore delete protection on the record store, no `force_destroy` on the platform bucket, `deletion_policy = "PREVENT"` on the audit log bucket, and a `prevent_destroy` marker that refuses a destroy at plan time; turned off by removing the marker from state and an apply before a destroy. Not locked. Run on a real deployment on 2026-11-24. |
| Firewall logging of denied egress | None: firewall rules logging does not support Direct VPC egress, so the deny rules are not logged; denied connections appear in the subnets' VPC Flow Logs (`reporter: SRC`, no bytes, no `DEST` record) | The same, plus the proxy's own log line for each refused name |
| Secret Manager, Firestore | Any network, identity-only access | The same: neither has a network control a project without an organization can set. An accepted limit, closed only by an organization with VPC Service Controls ([decisions.md](decisions.md#accepted-limits-of-the-hardened-profiles)). |
| Copy to another project's bucket | Possible for code that got past the source check (exception 1) | The same: Google APIs are on the same shared path |
| New component | None | One e2-micro VM: no SSH, no service account, no inbound from the internet, patched automatically, replaced when its list changes |
| Idle cost | About 0.20 USD a month | About 10.4 USD a month at list price; about 0.25 USD within Compute Engine's free tier ([cost.md](cost.md)) |

What the proxy cannot do: it sees the TLS server name, not the HTTP request, so a name
that serves many tenants on one front end is not narrowed to one tenant. Azure Storage
routes by the `Host` header, so a runner allowed `<account>.blob.core.windows.net` can send
requests for another account on the same front end; Entra and Resource Manager serve every
tenant under one name. Code that got past the source check could use that the same way it
could use a Google API (exception 1). See [spikes/gcp-hardened.md](spikes/gcp-hardened.md).

## The GCP warm runner

With `workspaces.<name>.warm_runner` on, a workspace has, besides its job, a Cloud Run worker
pool with one instance of the same runner image, waiting for one run
([deploy-gcp.md](deploy-gcp.md#the-warm-runner)). What that changes:

- **It holds the workspace's identity while it waits.** The instance runs as the
  workspace's service account, so the metadata server gives it that identity's tokens all the
  time, not only during a run. While it waits, only platform code runs in it: the runner
  binary, which pulls from the workspace's subscription and nothing else. No bundle is read
  and no tool runs until it has claimed a run, and it runs exactly the gates and steps a job
  runs. It has no ingress, so nothing can connect to it, and no caller or platform identity
  holds a role on the worker pool; only the deployer (Owner) can change or read it.
- **It never serves two runs.** After its run it exits and Cloud Run starts a new instance
  in a new sandbox (measured: a new instance ID and nothing of the old filesystem,
  `/dev/shm`, or System V IPC objects). The runner also refuses to start if it finds the
  reuse marker it leaves in its filesystem or IPC objects it cannot remove, so a platform
  change that restarted a container in place would stop the warm runner rather than let a
  second run see the first's leftovers.
- **It never runs another workspace's run.** It pulls only from its own workspace's
  subscription (its identity holds `roles/pubsub.subscriber` there and nothing else in
  Pub/Sub), drops an offer that names another workspace or a malformed run ID, and then, like
  the job, refuses a request whose workspace is not its own. The conformance suite puts
  misrouted offers on the channel and checks that nothing is executed for them.
- **Its network path is the job's**: the same subnet, network tag and all-traffic egress, so
  the same firewall rules, private Google APIs path, and on the hardened profile the same
  proxy. The conformance suite compares the two.
- **Offers carry no secret**: a workspace name and a run ID. Only the API may publish them
  (`roles/pubsub.publisher` on the topic); the plan identity can't, so code running as it
  can't make the warm runner execute anything. It can pull offers of its own workspace,
  which reveals their run IDs; see
  [decisions.md](decisions.md#gcp-the-warm-runner-is-a-worker-pool-beside-the-job-not-instead-of-it).
- **Every run is still claimed once.** The job is started for every run and both runners
  create the run's claim object (create-if-absent) before reading anything, so whichever is
  first executes the run and the other does nothing with it.

## Differences between the hosts

| | Azure host | GCP host |
|---|---|---|
| Who can get an API token | Only principals assigned the API application's `caller` role (assignment required) | Default sign-in: anyone with a Google account (the API refuses those without an assignment). With `oauth_client_id`: anyone who can sign in to that client |
| Developer sign-in | Entra ID, browser with PKCE; device code only when enabled | gcloud identity token, or browser with PKCE through your own OAuth client |
| How a local agent is marked | Its token comes from a separate agent client application; `iac mcp` also sends the request header, which the API accepts on both hosts | It declares itself with a request header. Either way it has the developer's access; the mark is for the audit trail, not a boundary |
| Runner egress, minimal | Not restricted | Google APIs only |
| Runner egress, hardened | Allowlisted host names, through a proxy VM | Google APIs directly; every other host only by an allowlisted TLS server name, through a proxy VM |
| Platform storage and secrets, hardened | Firewalls admit the environment's subnet (storage also `hardened.operator_cidrs`) | IAM only by default; as an opt-in, the platform bucket admits the runner and API subnets and `hardened.storage_allowed_cidrs` (bucket IP filtering, `hardened.restrict_platform_storage`; off by default, not yet run on a real deployment); Secret Manager and Firestore are limited by IAM only |
| Runner access to platform storage | Custom role with an attribute-based (ABAC) condition on the path | Managed folder for reads, IAM condition on the object name for creates |
| State scoped to a prefix | Blob Data Reader with an ABAC condition on the path and on list prefixes | Object Viewer on a managed folder |
| Dispatch | One queue per workspace; the runner claims and deletes its message | The API starts the job with one environment override, the run ID |
| Warm runner (optional, per workspace) | A Container App replica as the workspace's identity, taking messages from the same queue as the job; restarted in place after each run | See [deploy-gcp.md](deploy-gcp.md) |
| API network allowlist | `api_allowed_cidrs`, free | None |
| Budget | Optional subscription budget | Refused (needs billing-account rights); create one in Cloud Billing |
| Log ingestion cap | `log_daily_cap_gb` on the platform workspace, `audit_log_daily_cap_gb` on the separate audit workspace | None at project level (any value other than the default is refused); the API's request logs are kept out of the default bucket, and audit lines go to a bucket of their own |
| Scheduled sweep trigger | Consumption Logic App, signing in as `id-<name>-sweep` (only the API's caller app role) | Cloud Scheduler job, signing in as a service account with no role |
| Entra agent identities as callers | Accepted in `service_callers` as `entra:agent:<client id>`, recorded as cloud agents | Not applicable |
| Plan policy can block runs | Yes, `plan_policy_bundle.blocking` | Yes, `plan_policy_bundle.blocking` |
| Secret in the deployment's state | None | Only `oauth_client_secret`, if you set it (non-confidential by Google's definition) |
| Image mirror (`image_mirror`) | A container registry with artifact cache rules, pulled with AcrPull by the platform's identities | Artifact Registry remote repositories, pulled by Cloud Run's service agent |
| Access logs for platform storage, the record store, and secrets | Diagnostic settings to Log Analytics | Data Access audit logs (Cloud Storage, Firestore, Secret Manager) |
| Project or subscription side effects | None outside the resource group, besides Entra applications | Removes Editor from the default compute service account; GCP creates a `default` network when Compute Engine is enabled |

## Accepted limits

Limits of the platform as built that are accepted. Each one's reason, and what to do if you
can't accept it, is in [decisions.md](decisions.md#accepted-limits); the specification lists
the same ones.

- **The hardened profiles leave two paths open.** Azure: the Storage and Key Vault service
  endpoints reach any account or vault in the region, closed only by private endpoints. GCP:
  every Google API stays reachable, and Secret Manager and Firestore have no network
  control, closed only by VPC Service Controls in an organization.
- **The local-agent mark is self-declared on GCP.** It is for the audit trail on both hosts,
  never a boundary.
- **Anyone with `drift` in a workspace can record a commit** that others then check; every
  result names the uploader (see the threat table above).
- **On Azure a run can wait for an execution Container Apps has not marked finished**, up to
  the job's replica timeout; once it was 19 minutes.
- **Destroying a GCP deployment changes project-wide settings** (Data Access audit logs off,
  Editor not given back to the default compute service account) and needs a second pass.
- **The organization-level and billing controls that close the GCP minimal exceptions have
  never been tried**, for want of an organization and billing-account rights.
- **Cloud Run's job-run quota** (60 a minute per project and region by default) bounds a burst
  of runs on GCP.
- **One Container Apps environment per Azure subscription**, in the subscriptions tested.
- **No fixed-address CI runner has deployed the Azure hardened profile**, whose storage
  firewall admits only `hardened.operator_cidrs` and the runners' subnet.

## Built, not yet run on a real deployment

Some parts are built and tested on the local harness, in unit tests, or with offline
Terraform tests, but no real deployment has exercised them yet; others cannot be tested with
the accounts used to build the platform. The list is kept in one place,
[status.md](status.md#built-tested-locally-or-offline-only), so that it cannot disagree with
itself. The ones that matter most to this page:

- the check of downloaded modules has not been seen running on a real deployment;
- a recorded commit's unit listing showing only the workspace's own units is covered by
  tests only;
- drift checks of a unit whose state is in the other cloud have run only from an Azure host,
  on a unit with no drift to find;
- the image mirror and a service caller reaching its concurrency cap are validated offline
  only, and a GitHub Actions drift check that succeeds has not run;
- GCP controls above the project (VPC Service Controls, the organization policy
  `storage.restrictAuthTypes`) and GCP bucket IP filtering have never been tried.

Drift checks and configuration generation have run on both hosts, and the conformance
suite's secrets test covers them there. A drift check runs on a recorded default-branch
commit, passes the same gates as a plan, runs with `-lock=false`, never writes state, and
redacts as a plan does, including the values a refresh found changed outside OpenTofu
(`resource_drift`). The local end-to-end suite (`tests/e2e/drift_test.go`) attacks those
guarantees.
