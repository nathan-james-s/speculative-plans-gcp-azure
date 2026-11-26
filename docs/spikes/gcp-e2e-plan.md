# End-to-end proof on GCP: real images, real Plan API, real runner jobs

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-18 (UTC 2026-11-19). Project: a test project with no organization, used only for this project, region
`us-central1`. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, the `iac` CLI built from this tree,
images built with `make images TAG=e2e` (linux/amd64).

This is the first time a plan ran on a cloud. Before it the GCP root had only been deployed
with placeholder images.

## What was deployed

- **Images**: pushed to an Artifact Registry Docker repository created in the project
  (`<repository>`, label `app=specplan`, 361 MB, inside the 0.5 GB free allotment) and
  referenced by digest in `images`. Nothing went to a public registry. No registry role was
  granted to any platform service account: Cloud Run pulls with its own service agent, whose
  role (`roles/run.serviceAgent`) includes `artifactregistry.repositories.downloadArtifacts`
  for the project. So the root needed no change to use a registry in the project; the README
  now says how.
- **Platform**: `deploy/gcp` unchanged, `tofu apply` with state outside the repository. 43
  resources, 74 seconds, first attempt. One workspace `e2e-dev` with one state location
  (`gcs`, the estate bucket, prefix `e2e/`), `read_scopes` the project itself, one developer
  (the deployer service account), `catalog.providers = ["hashicorp/google",
  "hashicorp/random"]`, `run_timeout_minutes = 10`.
- **Estate** (built for this proof, outside the repository, applied with the deployer):
  - A state bucket with uniform access, versioning, and the `projectViewer` legacy reader
    bindings removed.
  - `sa`: a plain OpenTofu root, backend prefix `e2e/sa`, a service account and a secret
    with no version. Applied. The working copy then changes a description and a label.
  - `fresh`: a plain root, prefix `e2e/fresh`, never applied (no state object).
  - `secretish`: a `random_password` and a `terraform_data` that carries it, prefix
    `e2e/secretish`. Applied; the working copy changes a non-secret attribute.
  - A Terragrunt repository (`root.hcl` with `remote_state` and a generated provider, a
    local module, two units under `e2e/tg/`), one unit applied, one never applied.
  - Two repositories for denials: one with a `local-exec` provisioner, one whose backend
    prefix is `other-team/unit` in the same bucket (not registered to the workspace).
- **Caller**: the real `iac` CLI with `IAC_TOKEN` set to a Google ID token for the deployer
  service account, audience the API URL (`gcloud auth print-identity-token
  --audiences=<api_url>`; the token carries `email` and `email_verified`). The CLI's
  `catalog_file` held the same catalog as the deployment. `iac login` does not exist yet, so
  the token was passed in the environment; nothing else was missing.

## Results

All eight runner executions succeeded as Cloud Run tasks (the runner exits 0 once it has
written the status chunk). Nothing in the platform had to be fixed to get them.

### 1. A real plan, with timing

`iac plan` in `sa` (run `01m7rmypz8dp8va3vyvzyrmr82`), exit code **2**:

```
unit sa -> workspace e2e-dev (from state location)
uploading 5 of 6 files (2036 bytes compressed)
run 01m7rmypz8dp8va3vyvzyrmr82 started in workspace e2e-dev
[sa] starting
[sa] refreshed 1 resources
[sa] google_secret_manager_secret.sample changed outside OpenTofu (update)
[sa] google_secret_manager_secret.sample will update
[sa] google_service_account.sample will update
[sa] 0 to add, 2 to change, 0 to destroy, 0 to import
[sa] done (exit code 2)

=== plan: sa ===
  # google_secret_manager_secret.sample will be updated in-place
  ~ resource "google_secret_manager_secret" "sample" {
      ~ labels = { app = "specplan", stage = "one" } -> { app = "specplan", stage = "two" }
      ...
  # google_service_account.sample will be updated in-place
  ~ resource "google_service_account" "sample" {
      ~ description = "Sample workload identity for the end-to-end plan proof." -> "Sample workload identity for the end-to-end plan proof (changed in the working tree)."
Plan: 0 to add, 2 to change, 0 to destroy.

=== policy: sa ===
result: pass
run 01m7rmypz8dp8va3vyvzyrmr82 (workspace e2e-dev): succeeded, changes present
```

`iac result --json` returned the structured summary: `counts {add 0, change 2, destroy 0,
import 0}`, both resources with `action: update` and `changed_attributes`
(`effective_labels, labels, terraform_labels` and `description`), policy `pass`, run
`exit_code 2`. A local `tofu plan` of the same working copy with the deployer's rights gave
the same two changes.

Times, measured by the CLI from the moment the API answered `POST /v1/runs`:

| Run | To first progress | To result |
|---|---|---|
| `sa` (plain root, state exists) | 43.2 s | 55.9 s |
| `fresh` (no state) | 32.5 s | 46.9 s |
| `secretish` | 105.4 s | 113.9 s |
| Terragrunt `--all`, two units | 111.2 s | 132.4 s |
| `sa --fast`, 10 minutes after the previous run | 102.3 s | 112.9 s |
| denied by the source check | (none) | 67.4 s |
| denied by the location rule | (none) | 84.8 s and 83.5 s |

Announce, upload, and run creation took 1 to 2.5 seconds before that. Almost all of the
wait is Cloud Run starting the job, not the platform:

| Execution | Created to scheduled | Scheduled to container start | Runner's own time |
|---|---|---|---|
| 1 `sa` | 19.2 s | 22.5 s | 14.5 s |
| 2 `fresh` | 8.8 s | 21.7 s | 17.4 s |
| 3 denied (source check) | 11.4 s | 53.2 s | 5.5 s |
| 4 denied (location) | 11.9 s | 68.2 s | 7.1 s |
| 5 denied (location) | 7.3 s | 74.3 s | 4.7 s |
| 6 Terragrunt, two units | 11.3 s | 95.2 s | 26.2 s |
| 7 `secretish` | 11.2 s | 92.5 s | 12.3 s |
| 8 `sa --fast`, 10 minutes later | 12.0 s | 88.9 s | 12.8 s |

(From the Run Admin API's task `createTime`, `scheduledTime`, `startTime`,
`completionTime`.) The first two executions after the deploy started in 22 seconds; every
later one took 53 to 95 seconds, and ten idle minutes did not bring it back down. Why is
not known. Google's Direct VPC egress page lists start-up delays "of a minute or more" as a
known limitation; the minimal profile uses Direct VPC egress so that runners reach Google
APIs only. The runner read its request 1 to 3.5 seconds after the container started.

### 2. State is untouched and no lock object exists

The state bucket has versioning on, so every write would leave a version. Listing all
versions:

| Object | Generation | md5 | Updated | |
|---|---|---|---|---|
| `e2e/sa/default.tfstate` | 1795049733548941 | `GUFwzyx0AODUXUhALn4Gmg==` | 00:55:33 | live |
| `e2e/sa/default.tfstate` | 1795049709748461 | (empty first state) | 00:55:09 | noncurrent |
| `e2e/sa/default.tflock` | two versions | | 00:55:09, 00:55:19 | noncurrent, deleted 00:55:33 |

All of those were written by the deployer's own `tofu apply` at 00:55. The first platform run
was created at 00:57:52. The listing taken after it (00:59:06) and after every later run
shows the same live generation, metageneration 1, and md5, and no `.tflock` version newer
than the deployer's. (The listing meant to be taken just before the first run failed on a
wrong `gcloud` flag; the generation number is the object's creation time, which predates the
run, and for runs 2 to 8 the before and after listings were compared and were identical.)

The Data Access audit log gives the complete list of what the plan identity did to storage
over all eight runs:

| Call | Resource | Count | Result |
|---|---|---|---|
| `storage.objects.get` | state bucket, `default.tfstate` of the three units that have state | 52 (13 for each of four plans) | ok |
| `storage.objects.get` | state bucket, `default.tfstate` of the two units with none | 2 | not found |
| `storage.objects.list` | state bucket | 4 | ok |
| `storage.objects.get` | platform bucket, `ws/e2e-dev/runs/<run>/request.json`, `bundle.tar.zst` | 8 + 8 | ok |
| `storage.objects.create` | platform bucket, `ws/e2e-dev/runs/<run>/out/<n>` | 59 | ok |

No create, update, or delete on the state bucket was attempted, allowed or denied.

### 3. A unit with no state plans through the in-run local backend

`iac plan` in `fresh` (run `01m7rn1q6a0n3mm6c9ec65kmef`): `1 to add`, plan text for the new
service account, exit code 2. The audit log shows one `storage.objects.get` on
`e2e/fresh/default.tfstate` (not found: the runner's `StateExists`) and then no call to the
state bucket at all, where a `tofu init` against the real backend would have listed the
prefix and tried to write a lock (docs/spikes/gcp-readonly-plan.md, case b). No object exists
under `e2e/fresh/`. The Terragrunt unit that was never applied planned the same way in a
multi-unit run beside one that has state.

### 4. Denials on the real system

- **Source check, CLI side**: `iac plan` on the `local-exec` repository stopped locally,
  exit code 3, nothing sent:
  `unit/main.tf:2: tf.provisioner: provisioners run commands; remove the provisioner block`.
- **Source check, runner side**: the same bundle sent with a probe build of the CLI whose
  local check is switched off (built with `go build -overlay`, not in the tree). Run
  `01m7rn3f98n2gnw9aw9z11dmbm`: status `denied`, check `source_policy`, the same finding,
  CLI exit code 3. The run produced one chunk, the status. The audit log shows the runner
  read `request.json` at 01:01:35.195 and the bundle at .243 and wrote the status chunk at
  .358: 163 ms, with no call to the state bucket, IAM, or Secret Manager, so no tool ran.
- **Location rule**: a unit whose backend is `other-team/unit` in the estate bucket. Without
  `--workspace` the CLI said `its state location is not onboarded to any workspace; using
  your only workspace e2e-dev`; with `--workspace e2e-dev` it sent it directly. Both runs
  (`01m7rn5kejh6n84tvvvae8szst`, `01m7rn87rrsqd0bcka4s34j0h7`) ended `denied`, check
  `location_rule`: `Unit "unit" keeps its state in gcs bucket "<name>-state-<hex>"
  prefix "other-team/unit", which is not registered to workspace "e2e-dev".` Exit code 3. The
  runner made no call to the state bucket for either.

### 5. Unauthenticated and unassigned callers

| Caller | Result |
|---|---|
| No token (`iac plan`) | CLI: `not signed in`, exit 4, nothing sent |
| No `Authorization` header (`GET /v1/whoami`) | 401, check `authentication` |
| Garbage bearer | 401 |
| A Google access token instead of an ID token | 401 |
| A valid Google ID token for the same service account with another audience | 401; API log: `audience not accepted`; CLI exit 4 |
| A valid token for a second service account with no assignment: `whoami` | 200, `assignments: []` |
| The same caller, `iac plan` | `could not determine the workspace ... its state location belongs to a workspace you are not assigned to`, exit 5 |
| The same caller, `iac plan --workspace e2e-dev` | 403, check `authorization`, `has no assignment for workspace "e2e-dev"`, exit 4. No job execution was started (the execution count did not change) |
| The same caller, `iac result <the developer's run>` | 404 `not_found` |

### 6. Records, audit, and logs

- Firestore `runs` holds one record per run with requester, workspace, scope, bundle digest,
  status, exit code, policy result, chunk count, and created/started/finished times,
  including a `rejected` record for the unassigned caller's attempt. `audit` holds a
  `queued` and a final record for each run and a `decision: authorization`, `status:
  rejected` record for the unassigned caller.
- Runner logs (stderr) hold exactly one `run finished` line per run (status, exit code,
  policy, run ID, workspace) and, for plans, `cloud credentials not available` for
  `cloud: azure`. API logs hold one `request` line per call (method, path, principal,
  status, duration), `audit` lines, and `authentication failed` with a reason. A search of
  every runner and API log entry for access tokens (`ya29.`), JWTs, `Bearer `, private keys,
  and `client_secret` found none.
- Redaction, checked with a real secret: the `secretish` state holds a 40-character
  `random_password`. The plan text shows `password = (sensitive value)` in `input` and
  `password = "[REDACTED]"` in `output` (the exact-value scrub caught a copy the tool had
  not masked). The password, its base64 and hex forms, and its first half were searched for
  in all ten output chunks, the stored request and bundle, the `RunResult`, and every log
  entry of the run: no match.
- Egress: the subnet's flow logs for the period hold 42 records of connections opened by
  runners, all to 199.36.153.8/30 on TCP 443. (No runner tried to go anywhere else, so this
  shows the allowed path, not a denied one.)

## What was found (nothing blocked the proof)

1. **Job start time dominates.** See the table above. A developer waits 30 to 110 seconds
   for the first progress line on the minimal profile, and a denial that takes the runner
   0.2 seconds takes over a minute to arrive. The source check and the location rule run in
   the runner, so they pay the job start too.
2. **The runner logs nothing when it starts.** Working out where the time went needed the
   Run Admin API's task times and the storage audit log. One start line would do.
3. **`iac plan --all` finds only Terragrunt units.** On a repository of plain roots it fails
   with `locate: no Terragrunt units under .` and exit code 1 (a run error) rather than 5.
4. **The final audit record of a run drops fields.** It has `issuer: ""` and no source
   revision, and for a run the runner denied it says `decision: allowed` with `status:
   denied`.
5. **An unassigned caller can announce a bundle** (`POST /v1/bundles` answered 200, "all 6
   files already uploaded") before being refused at `POST /v1/runs`. It learns only that
   content it already has the hashes of exists.
6. **A progress line reports drift that the plan does not show**:
   `google_secret_manager_secret.sample changed outside OpenTofu (update)` on a secret
   nobody touched. A local plan with full rights prints nothing for it, so it is the tool's
   own refresh noise passed through as a progress event.
7. The runner image's mirror has `hashicorp/google` 8.12.0 only, while `deploy/gcp` itself
   needs `< 8.0`; an estate must use exactly the mirror's versions.

None of these was changed as part of this check; they were left as questions for the shared
code and the design.

## The default network

The project's `default` VPC (created when Compute Engine was enabled, with firewall rules
allowing SSH, RDP, and ICMP from anywhere) was left alone, as asked. Nothing is attached to
it: no instances, instance templates, reserved addresses, forwarding rules, routers,
peerings, or DNS zones; the platform's jobs used `specplan-vpc` only.

## Teardown

In order: the estate units (`terragrunt destroy`, `tofu destroy`), the second service
account used as the unassigned caller, the platform (`tofu destroy`), the estate bucket, and
the Artifact Registry repository.

After the first `tofu destroy` (01:25 UTC) the project held no buckets, jobs, services,
Firestore databases, secrets, DNS zones, registries, or platform service accounts. What was
left, as the README predicts once a job has run: `specplan-vpc`, its subnet
`specplan-runners`, and the address `serverless-ipv4-cloudrun-...` that Cloud Run keeps
reserved in it. Google released the address between 03:24 and 03:27 UTC, about two hours
after the jobs were deleted (the earlier measurement was 1 h 45 min).

The retry of `tofu destroy` then failed for a local reason: `make tf-validate` had run
`terraform init` in `deploy/gcp` in the meantime and rewritten the shared
`.terraform.lock.hcl` for Terraform's registry, so OpenTofu refused to run until
`tofu init` was run again. The next retry, at 03:30 UTC, destroyed the remaining 12
resources. Checked afterwards with the deployer credentials: the only network is `default`,
and the project has no subnets named `specplan-*`, reserved addresses, routers, jobs,
services, buckets, secrets, registries, Firestore databases, DNS zones, topics, live custom
roles, or service accounts other than the deployer and the default compute account.

Left in the project on purpose or by GCP: the enabled APIs, the `default` network, the
soft-deleted custom role `specplan_rd_e2e_dev` (kept by GCP for 7 days), and a
`roles/artifactregistry.serviceAgent` binding for Google's Artifact Registry service agent,
which GCP added when the repository was created.

Cost: a few cents at most (seconds of Cloud Run, a 361 MB repository for about half an
hour, a private DNS zone for half an hour, kilobytes of storage and logs).
