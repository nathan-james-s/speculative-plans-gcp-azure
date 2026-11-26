# Success criteria on real deployments

Measurements of the time to a first plan (SC-001), the time until the CLI reports a run
accepted and until a single-unit plan finishes (SC-002), and 200 concurrent plans with no lock
conflict (SC-005; all three are in the
[specification](../specs/001-speculative-plan-platform/spec.md#measurable-outcomes)), on a
fresh deployment of each host with the commands the guides give.

This page is a record for readers who want the evidence behind those numbers; you do not need
it to deploy. Each section is dated and describes the deployment, code, and settings of that
date, so a name or default may have changed since ("this branch" means the development branch
of the time, whose code is now in the repository). The numbers are as measured and are not
updated. Current defaults are in [decisions.md](decisions.md); the full record of each run is
in [validation-azure.md](validation-azure.md) and [validation-gcp.md](validation-gcp.md).

SC-002 reads: on a warm platform, the CLI reports the run accepted within 10 seconds of the
command, and a single-unit plan of the sample estate finishes in under 4 minutes; with the
optional warm runner switched on for a workspace, the runner's first line comes within 60
seconds. The warm runner was built after the main validation runs. That last clause has since
been measured on a real deployment of each host ([GCP](#sc-002-the-warm-runner),
[Azure](#sc-002-the-azure-warm-runner)). The runner's first line
was first measured without it, against an earlier wording of SC-002 that asked for it within 60 seconds on every plan; those times are kept below as recorded, and
they are what a plan takes today without a warm runner.

The runs of 2026-11-23 on both hosts found the same defect: every plan that read the outputs
of a dependency whose `remote_state` generates its backend was denied, because Terragrunt
reads those outputs in a temporary directory the runner's check of generated code did not
accept. Each host's run fixed it its own way and held with its fix
([validation-azure.md](validation-azure.md#run-of-2026-11-23),
[validation-gcp.md](validation-gcp.md#live-checks-of-the-audit-fixes-2026-11-23)). The two
fixes were then replaced by one, stricter than either: the runner's stand-in for OpenTofu
starts nothing in the first such directory, the runner checks a copy of its backend file, and
OpenTofu then starts in a later one only for `init` and `output` and only on a backend file
with exactly the bytes that passed ([security-model.md](security-model.md#threats)). It is
tested offline with the real Terragrunt and OpenTofu, and **ran on a real deployment of each
host's hardened profile on 2026-11-24**, where it held, together with the check of the
backend OpenTofu actually initialised ([Azure](#the-azure-hardened-profile-2026-11-24),
[GCP](#gcp-host)).

The latest run of each host is of 2026-11-26, on the hardened profile
([Azure](#the-azure-hardened-profile-2026-11-26),
[GCP](#gcp-host)). On each host one full run of the conformance
suite had no violated and no inconclusive attempt, the deploy test ran with OpenTofu and with
Terraform, and a real GitHub Actions job called the deployment.

## Azure host

Measured on 2026-11-22 in a test subscription used only for this project, region `eastus`,
with the deployer's own credentials (a service principal with Owner and
`Application.ReadWrite.OwnedBy`). Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Go 1.27, Docker
on an arm64 machine building `linux/amd64` images. Code: this branch. The subscription had no
Container Apps environment and no resource of the platform before the run.

| Criterion | Target | Measured | Result |
|---|---|---|---|
| SC-001: empty subscription to first successful plan, default profile | under 60 minutes | 15 min 39 s wall clock, 13 min 22 s of it the steps themselves | met |
| SC-002: the CLI reports the run accepted, single unit, warm platform | within 10 s of the command | 0.7 to 1.1 s in all 12 samples | met |
| SC-002: single-unit plan of the sample estate finishes | under 4 minutes | 34 to 66 s in 10 of 12 samples; two outliers of 30 and 20 minutes, the first fixed in the CLI, the second Azure's | met in 10 of 12 |
| SC-002: the runner's first line with the warm runner on | within 60 s | measured later on another deployment ([below](#sc-002-the-azure-warm-runner)): 12 runs back to back, 3.2 to 42.9 s, 5 of them served by the warm instance and 7 by the job; runs 5 minutes or more apart, all served by the warm instance, 3.1 to 5.3 s (47.2 s at 11 minutes, 46.1 s of it the API starting from zero). Without the warm runner: 27 to 59 s (median 37 s) in the same 10 of 12 | met in every sample |
| SC-005: 200 concurrent plans across workspaces, an apply in the middle | zero lock conflicts, apply unaffected | 200 of 200 succeeded in 9 min 39 s, 100 of them plans of the unit whose lock the apply held, some in flight while it ran; no lock conflict; the apply took the lock and finished; the lock was free afterwards ([below](#sc-005-200-concurrent-plans)) | met |

### SC-001: empty subscription to first plan

The README's short path for Azure with the deploy guide's sample estate
([deploy-azure.md](deploy-azure.md#the-sample-estate)): a registry for the images, `make
images`, push, `terraform.tfvars` with the subscription, tenant, region, images by digest,
the registry, one admin, and `deploy_sample_estate = true`, `tofu init && tofu apply`, the
planted secret, the three units with state applied, `iac login --from`, and `iac plan` of
the estate's unit with no state. Each step ran as soon as the one before ended, from a
script, except where noted.

| Step | Time |
|---|---|
| Resource group and Basic container registry (`az group create`, `az acr create`), `az acr login` | 12 s |
| `make images` | 3 s (from this machine's layer cache; without it, with the base images already pulled, 1 min 26 s; a first build also downloads the base images) |
| `docker push` of both images, to the new registry | 2 min 17 s |
| `terraform.tfvars` written (digests from `docker inspect`), `tofu init` | 16 s |
| `tofu apply`: 83 resources, first attempt; the Container Apps environment 3 min 41 s of it | 7 min 41 s |
| Planted secret set; units copied, placeholders replaced, committed; `payments-dev/network`, `payments-dev/app`, and `network-prod/core` applied as the deployer | 42 s |
| `go build -o bin/ ./cmd/iac`; `tofu output -json login_config > login.json`; `iac login --from login.json` (settings and catalog saved; see below) | 18 s |
| (the operator's own pause before the plan) | 2 min 17 s |
| `iac plan payments-dev/fresh`: exit 2, `1 to add`; 48 s of it the API's first start from zero instances, the rest the runner job | 1 min 28 s |
| **Total, wall clock** | **15 min 39 s** |

`iac login --from` saved the settings and the catalog and then waits for a browser sign-in;
the deployer is a service principal, so the plan used a client-credential token for the API in
`IAC_TOKEN` instead. An interactive sign-in adds the time a person takes to sign in. The
planted secret was set through Resource Manager, which needs no data-plane role, rather than
with `az keyvault secret set` after granting yourself a Key Vault role as the deploy guide
shows.

### SC-002: run accepted, first runner line, and whole plan

`iac plan` of `payments-dev/app` with an uncommitted edit (a tag value), on the deployment
above, the API already running (`/healthz` called first), one plan at a time with 20 s
between them. Times are from starting the command. "Run accepted" is the API's line that the
run exists; "first runner line" is the runner's own first progress line, which is the first
line of plan output; the plan text follows when the run ends.

| Sample | Run accepted | First runner line | Plan text | Exit, total |
|---|---|---|---|---|
| 1 | 0.7 s | 58.8 s | 65.8 s | 2, 66.0 s |
| 2 | 0.8 s | 36.9 s | 42.8 s | 2, 43.1 s |
| 3 | 0.7 s | 29 min 56 s | 29 min 56 s | 2, 29 min 57 s (outlier A) |
| 4 | 1.1 s | 31.1 s | 38.2 s | 2, 38.3 s |
| 5 | 0.8 s | 38.8 s | 44.8 s | 2, 45.0 s |
| 6 | 0.7 s | 26.7 s | 33.7 s | 2, 34.0 s |
| 7 | 0.8 s | 30.8 s | 37.8 s | 2, 38.0 s |
| 8 | 0.9 s | 56.9 s | 63.9 s | 2, 64.2 s |
| 9 | 0.9 s | 19 min 45 s | 19 min 53 s | 2, 19 min 53 s (outlier B) |
| 10 | 1.0 s | 50.0 s | 56.0 s | 2, 57.3 s |
| 11 | 0.9 s | 36.9 s | 43.0 s | 2, 43.2 s |
| 12 | 0.9 s | 33.9 s | 40.0 s | 2, 40.2 s |

Against SC-002: "run accepted" came 0.7 to 1.1 s after the command in all 12 samples (met),
and the whole plan took 34.0 to 66.0 s without the two outliers (met in 10 of 12; the outliers
are below). The runner's first line, measured without a warm runner, came
26.7 to 58.8 s after the command (median 36.9 s) in the same 10. Samples 7 to 12 ran with the
CLI fix for outlier A. Other single-unit plans in the same hour (no edit, `--fast`, a unit with no state, `drift`, `generate`) took 33 to 67 s from start to
result. The runner's own work for this unit is about 7 s; the rest is the Container Apps job
starting: the queue scaler polls every 15 s, the image pull took 5 to 7 s, and creating the
container after it 4 to 32 s.

**Outlier A: the CLI waited on a dead connection (fixed).** The runner finished about a
minute after the run was created, and the API sent every chunk and the final status on the open event stream, but none of it
reached the CLI. The CLI's idle timer reconnected after 60 s without data, and the reconnect
was sent on the same HTTP/2 connection, which was dead without having been closed: it waited
29 minutes for the operating system to give the connection up, then reconnected on a new one
and printed the result at once. Fixed in the CLI: its connections to the API now use HTTP/2
health checks (a ping after 15 s without a frame, closed if the ping is not answered in 15 s),
and an event stream's response headers must arrive within 2 minutes. Test:
`TestStreamSurvivesASilentlyDeadConnection` (`internal/cli/deadconn_test.go`) blackholes a
live connection mid-stream and requires every chunk, in order and once, over a new connection
within seconds; without the fix it times out with the reconnect waiting on the dead
connection. Why the connection went silent was not found.

**Outlier B: an execution Azure had not marked finished held the next run back.** Sample 8's
execution ran its runner, which finished the plan and exited (code 0) 53 s after the
execution started, but Container Apps kept the execution "Running" for another 19 min 29 s.
Sample 9's run was queued 22 s after that runner exited; the job's scaler, which counts
running executions against queued messages, reported one job needed and one running, and created none. When the
execution was finally marked "Succeeded", the next one started 8 s later and ran sample 9's
plan in 43 s. The platform can't tell such an execution from a run in progress; the job's
replica timeout (the workspace's `run_timeout_minutes` plus 5 minutes) bounds the wait. Listed
in [decisions.md](decisions.md#known-limits-found-on-real-deployments).

In the same hour, five executions in a row were scheduled and failed 22 s later
(`BackoffLimitExceeded`) before any image pull or container start, 30 s apart; the sixth ran
the waiting run normally, about 2.5 minutes late (an `iac attach` of an interrupted plan, not
one of the samples).

### SC-005: 200 concurrent plans

The conformance suite's `TestPlansNeverContendForTheLock`, in the full suite run of the
quickstart's section 3, on the same environment after it was reconfigured as the suite needs:
the sample estate taken out of the root, the suite's estate root
(`examples/sample-estate/azure` with `conformance = true`) applied, and the root given its two
workspaces and `rate_limits = { requests_per_minute = 6000, max_concurrent_runs = 400 }`, so
that one caller's 200 runs are not refused by the per-caller defaults (120 a minute, 10 at
once). Each workspace's runner job runs at most 10 executions at once
(`workspace_max_concurrent_runs`, the default).

- **200 concurrent plans**, half in each workspace (`payments-dev/fresh` and
  `network-prod/core`), each from its own repository so that no two share a run, submitted by
  the suite's two test callers with their own Entra tokens:
  **200 succeeded, 0 failed, 0 lock conflicts**, in 9 min 10 s from the first submission to
  the last result.
- **An apply in the middle**: 90 s after the first submission, the estate's apply identity
  applied `payments-dev/app` with locking on (`-lock-timeout=0s`, so any held lock would have
  failed it at once) while the plans ran. It took the lock and finished; afterwards the state blob's lease was `available/unlocked`.
- **A plan while an apply holds the lock**: a plan of the same unit while the apply identity
  held the state blob's lease succeeded (exit 2), and the lease stayed held, with the blob's
  ETag unchanged, throughout.

The suite as a whole: 275 attempts, 274 held, 0 violated, 0 inconclusive, 1 documented
exception (the minimal profile's runner egress), 0 not testable, in 24 min 59 s
([validation-azure.md](validation-azure.md#run-of-2026-11-22)).

**The result for SC-005 is a later run with real contention.** In the run above the apply was
of `payments-dev/app` while the 200 plans were of other units, so no plan wanted the lock the
apply held. The test was then changed so that half the plans are of the unit being applied,
and it ran again later on 2026-11-22, on another minimal-profile deployment with the suite's
estate ([validation-azure.md](validation-azure.md#conformance-suite-warm-runner-off)): **200
succeeded in 9 min 39 s, 0 lock conflicts**; 100 plans of `payments-dev/app` were in flight
while the apply of that unit held its lock, one plan ran while the lock was held, the apply
finished, and the lock was free afterwards. That run had 277 attempts: 275 held, 1 documented
exception (runner egress), 1 not testable (the cross-cloud read-only attack, with no state in
the other cloud).

### Not measured

- An interactive sign-in's time (above).
- SC-002 on the hardened profile: the test subscription has no quota for the default proxy VM
  size, and the profile was not deployed for this run. Spot samples on a later hardened
  deployment (below) are not a measurement of the criterion.

### SC-002: the Azure warm runner

Measured on 2026-11-23 on another `minimal` deployment in the same subscription, with the
conformance estate and the warm runner on for `payments-dev`
([validation-azure.md](validation-azure.md#run-of-2026-11-23) has the rest of that run): plans
of `payments-dev/fresh`, the API already running, each timed from the command; "served by" is
the `executor` of the run's claim.

| Spacing | Samples | Run accepted | Runner's first line | Served by |
|---|---|---|---|---|
| back to back | 12 | 0.8 to 1.2 s | 3.2 to 42.9 s (warm: 3.2, 14.1, 25.0, 36.1, 40.9 s; job: 5.1 to 42.9 s) | 5 warm, 7 job |
| 60 s after the previous result | 4 | 1.0 to 1.2 s | 9.2 to 37.0 s | 1 warm, 3 job |
| 5 min | 2 | 1.0, 1.4 s | 3.1, 4.6 s | 2 warm |
| 11 min | 1 | 46.1 s (the API starting from zero) | 47.2 s | warm |
| about 20 min without a run | 1 | 1.2 s | 5.3 s | warm |

Read against SC-002's warm runner clause (first line within 60 seconds): met in every sample.
The instance answers at once only when it is waiting: after each run it exits and Container
Apps restarts it with a back-off that doubles from 10 s to 5 minutes, and runs closer together
than that find it away and are served by the job, or by the instance when it comes back
first. The other headline results of that run: the full conformance suite with the warm runner
on (403 attempts; 9 violations, all fixed and re-run as held, then 401 attempts and none violated on the final state; the 9 came from one regression, one Azure
behaviour of the create action, and three suite defects), a custom plan policy archive
advisory and blocking, Entra Agent ID objects created on a real tenant (no agent token: adding
a credential to a blueprint was refused), and the Plan API's per-address limit across two
client addresses and against a forged `X-Forwarded-For`.

### The Azure hardened profile, 2026-11-24

One `hardened` deployment with the warm runner, a custom policy archive, Entra Agent ID, and
GCS state through the cross-cloud root
([validation-azure.md](validation-azure.md#run-of-2026-11-24-hardened-profile) has the rest).
The proxy ran on `Standard_D1pls_v7` (31.61 USD a month at list price): the plan-time quota
preflight, on its first run against Azure, refused the default size (no quota for its family)
and named that size and its cost. Headline results:

| Check | Result |
|---|---|
| The runner's initialised-backend check and reconciled dependency check, first live run | every plan passed them: units with `azurerm` state, the in-run local backend, a unit reading a same-workspace dependency's outputs from real state (with the real value), and a unit with `gcs` state through the proxy. The real backend records set only allowed settings, and a second `init` left them byte-identical. A bundle whose state key depends on `get_terraform_command()`, sent straight to the API, was denied (`source_policy`) |
| Plans on hardened, warm platform (spot samples, not SC-002's measurement) | accepted in 1.1 to 1.7 s; runner's first line 3.7 to 20.2 s; finished in 5.0 to 26.4 s |
| Conformance suite, warm runner on | 429 attempts: 424 held, 0 violated, 3 inconclusive (the storage firewall checks from inside an operator range; all 4 held when run again from outside it), 1 documented exception (the hardened service endpoints), 1 skipped. The cross-cloud read-only attack held for the first time on Azure (it had no state in the other cloud before); 200 concurrent plans in 9 min 0 s |
| Entra Agent ID with a real agent token | a federated credential added to a blueprint (`201`), a token issued to the agent identity acting on its own, accepted by the API as `entra:agent:<client id>`, `cloud_agent`: plan and drift succeeded in its workspace; another workspace and `generate` refused; audited as `cloud_agent`; Entra would not issue the blueprint itself a token for the API |
| The proxy VM's security updates | found broken and fixed: first boot removed the Azure VM agent with the SSH server package; on the fixed VM an assessment (92 s) and an installation of 9 security updates (93 s) succeeded |
| Two clients and a forged `X-Forwarded-For` | each address got its own limit; forged entries were limited on the real address |
| A 64 MiB bundle at 150 KiB/s | accepted (`204`) after 333 s |
| Destroy | refused up front by the audit locks, as designed, and finished after the deploy guide's steps; a destroy after the state account was deleted planned and ran. With Agent ID it took four passes: a retry setting in the module stalled the agent identities' deletes for 30 minutes (the cause of the earlier run's leftover blueprints too). Fixed, and shown in one pass on a root with the same objects, including the upgrade path |

### The Azure hardened profile, 2026-11-26

One `hardened` deployment with the same opt-ins as on 2026-11-24 (the warm runner, an
advisory policy archive, Entra Agent ID, GCS state) and the same proxy size, and beside it two
minimal deployments made by the deploy test
([validation-azure.md](validation-azure.md#run-of-2026-11-26-hardened-profile) has the rest).
No product code changed during the run; the four defects it found were in the test suites.

| Check | Result |
|---|---|
| Deploy times (not an SC-001 measurement: the images were already built and the variables written) | hardened: 136 resources in 10 min 1 s, first attempt. The deploy test on the minimal profile: with OpenTofu, estate 2 min 5 s and platform 5 min 2 s, smoke plan exit 2 in 36 s; with Terraform and Agent ID on, estate 1 min 47 s and platform 5 min 5 s, smoke plan exit 2 in 28 s |
| The API's first start from zero | the first `GET /healthz` got no answer within the client's 120 s; the next, straight after, `200` in 23 s |
| Conformance suite, warm runner on | **450 attempts: 448 held, 1 documented exception (the hardened service endpoints, as on 2026-11-24), 1 skipped, 0 violated, 0 inconclusive**, in one full run of 44 min 27 s. The first full run had 9 inconclusive attempts, from two defects of the suite (fixed). All 241 denied fixtures held |
| SC-005: 200 concurrent plans with an apply of the same unit | 200 succeeded in 8 min 41 s (first run) and 8 min 58 s (second); 88 and 87 plans of `payments-dev/app` finished after the apply of that unit started; the lock was free afterwards |
| Plans on hardened (spot samples, not SC-002's measurement) | a single unit with an uncommitted edit: exit 2 in 34.6 s; `--all` over five units: 45 s; an agent identity's plan: 28.7 s |
| Deploy test, offboarding and leftover check | passed with both tools: the offboarded workspace's plan refused (exit 4) and its plan identity gone within a minute; nothing left against the subscription as it was before. The Terraform run with Agent ID was destroyed in one pass (platform 33 min 0 s), with no blueprint or agent identity left |
| GitHub Actions | a real job of this repository signed in with its own OIDC token as `cloud_agent` and planned (exit 2); another workspace's unit, `generate`, a drift check of a commit the token does not name, and a token for another audience were refused (exit 4). The scheduled permission check signed in but stopped at its first Microsoft Graph read (403); it needs `Application.Read.All` with admin consent |

## GCP host

Measured on 2026-11-22 (UTC) on a fresh `minimal` deployment of `deploy/gcp` with the sample
estate, in the organization-less test project of the earlier GCP validations, region
`us-central1`, from a laptop. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Go 1.27, Docker. Every
command ran with the deployer's service-account credential and a dedicated gcloud
configuration. The rest of that run (the quickstart's sections, the conformance suite) is in
[validation-gcp.md](validation-gcp.md#minimal-profile-quickstart-and-success-criteria-2026-11-22).

| Criterion | Target | Measured | Met |
|---|---|---|---|
| SC-001, empty project to a first successful plan | under 60 minutes | 12 min 1 s of commands, about 13.5 min with an uncached image build; reading and editing not timed | yes, with the caveats below |
| SC-002, the CLI reports the run accepted, single unit, warm platform | within 10 s of the command | 1.7 to 4.8 s in every run measured | yes |
| SC-002, a single-unit plan of the sample estate finishes | under 4 minutes | 78.9 to 97.0 s in 7 of the 8 samples and in all nine later runs (up to 101.0 s for four units in one run); one sample's output reached the CLI only after 29 minutes, a CLI fault since fixed (see below) | yes, after the CLI fix; 7 of 8 samples before it |
| SC-002, the runner's first line with the warm runner on | within 60 s | 3.0 to 7.8 s in all 14 samples on a later deployment (12 spaced 0 s to 10.5 min apart, three of them after 10.5 minutes idle, and two started together), all served by the warm instance; see [below](#sc-002-the-warm-runner). 3.7 to 7.8 s in 6 more samples on a deployment of 2026-11-23 ([validation-gcp.md](validation-gcp.md#the-warm-runner)), and 3.4 to 6.1 s in 6 on the hardened profile on 2026-11-24 ([validation-gcp.md](validation-gcp.md#the-warm-runner-on-the-hardened-profile)). Without it: 66 to 86 s after the command | yes |
| SC-005, 200 concurrent plans across workspaces | zero lock conflicts, no effect on a concurrent apply | 200 of 200 succeeded in 4 min 57 s on a later deployment, 100 of them plans of the unit the concurrent apply was applying, some in flight while it ran; no plan took or waited for a lock; the apply succeeded and the lock was free afterwards ([below](#sc-005-200-concurrent-plans-1)) | yes |

The hardened profile on 2026-11-26, the last live run of the GCP host: one `hardened`
deployment with the sample estate, its warm runner at the default size (1 vCPU and 1 GiB), and
an advisory policy archive, and beside it four minimal deployments made by the deploy test
([validation-gcp.md](validation-gcp.md#run-of-2026-11-26) has the rest). It was the first live
run of the runner's tightened create condition, which held.

| Check | Result |
|---|---|
| Deploy times (not an SC-001 measurement: the images were already built and the variables written) | hardened: 109 resources in 4 min 53 s, first attempt. The deploy test on the minimal profile: estate and platform 4 min 14 s to 4 min 37 s with OpenTofu, 4 min 15 s with Terraform; smoke plan exit 2 after 56 s to 1 min 36 s. Each destroy took 1 h 11 min to 1 h 24 min, almost all of it waiting for Cloud Run to release the runner network |
| Conformance suite, warm runner on | **427 attempts: 413 held, 6 documented exceptions, 4 not testable, 4 skipped, 0 violated, 0 inconclusive**, in one full run of 38 min 19 s. The first full run had 1 violated attempt (the permission drift check did not know the tightened create condition; fixed in the check) and 8 inconclusive ones (two defects of the suite, fixed). All 241 denied fixtures held, among them 71 checker evasions |
| SC-005: 200 concurrent plans with an apply of the same unit | 200 succeeded in 4 min 4 s; 64 plans of `payments-dev/app` finished after its apply started; the apply succeeded and the lock was free afterwards; no run was refused by the job run quota |
| The warm runner at its default size | 22 attempts held (a burst of 20 runs each executed once, 5 by the warm instance and 15 by the job); a plan on the warm instance finished with exit 2 in 13 s |
| Plans on hardened (spot samples, not SC-002's measurement) | a single unit with an uncommitted edit: exit 2 in 15 s; `--all` over four units: 31 s |
| Deploy test, onboarding, offboarding and leftover check | passed with OpenTofu after three defects of the test were fixed; with Terraform the onboarding and offboarding held, and the leftover check, run afterwards with the fixed check, found only the documented survivors |
| GitHub Actions | a real job of this repository signed in with its own OIDC token as `cloud_agent` and planned (exit 2); another workspace's unit, `generate`, a drift check of a commit the token does not name, and a token for another audience were refused (exit 4). The scheduled permission check ran from GitHub through a workload identity pool and reported no findings (2 workspaces, 3 callers, 75 grants) |

The hardened profile with the warm runner on 2026-11-24
([validation-gcp.md](validation-gcp.md#hardened-profile-with-the-warm-runner-2026-11-24)):

| Check | Result |
|---|---|
| The runner's check of the initialised backend (contract step 6c) on real `gcs` state | held: plans of units with state succeeded on the warm instance and on a job; the record a real `init` writes (`bucket`, `prefix`, eight other settings `null`) passes, and a re-init left it byte-identical; a test now holds that shape |
| A plan that reads a same-workspace dependency's outputs from real state, through the reconciled dependency check | held: the plan used the dependency's real `subnet_id`; the runner logged 2 preparation rounds, one dependency output directory checked and its backend file pinned, and the dependency's backend compared with its location; the state was unchanged; `cmp` is in the runner image |
| A bundle whose state location depends on `get_terraform_command()`, through the API with no client check | denied by the runner's source check (`backend.non_literal`) before any tool ran |
| Conformance suite, hardened profile, warm runner on | 403 attempts: 388 held, 6 documented exceptions (the hardened egress exceptions, platform storage without the network restriction, HMAC requests, ID tokens for any identity), 4 not testable (the write to another project's bucket, the other workspace's offer channel twice, cross-cloud state), 4 skipped, 0 inconclusive, 1 violated: the permission drift check rightly reported the deployer, then in `admins`, as a caller with Owner; 2 of 2 held with `admins = []`. All 234 denied fixtures (67 checker evasions, and every fixture whose state location could differ between render and init) and 7 of 7 policy archive attacks held; 200 concurrent plans succeeded in 5 min 33 s with no lock conflict |
| The warm runner behind the proxy | the job's network path; an allowlisted name answered and a name off the list got nothing (the proxy's `status=502`); 21 runs each claimed once, every job execution yielded; first line 3.4 to 6.1 s in 6 spaced samples |
| The Plan API behind the proxy | two addresses got separate per-address limits, forged `X-Forwarded-For` bought nothing (950 requests logged under the 2 real addresses only); a 49 MiB bundle uploaded in three parts and planned |
| Findings | a plain `destroy` with `protect_audit_data` on deleted 87 of 106 resources before the three protected ones refused (fixed: a `prevent_destroy` marker now refuses it at plan time, shown with OpenTofu and with Terraform); a policy archive packed with plain `tar` on macOS carried AppleDouble files the runner refuses (instructions fixed); while a changed egress list replaces the proxy, a new API instance refuses signed-in callers for about a minute (recorded, not changed) |
| Not testable | the storage restriction opt-in (needs `roles/storage.admin`), VPC Service Controls (no organization), a write to a bucket in another project (one project), a new project's default APIs (no new project) |

Live checks of the audit fixes on 2026-11-23, on another `minimal` deployment with the warm
runner and a custom plan policy archive
([validation-gcp.md](validation-gcp.md#live-checks-of-the-audit-fixes-2026-11-23)):

| Check | Result |
|---|---|
| A blocking custom policy archive | denied the run its rule names (check `plan_policy`); a replaced stored object failed the next run on its digest; the runner identity read that one object and nothing beside it. A replacement through Terraform deleted the archive (create-before-destroy forced by a module-wide `depends_on`): fixed |
| Two clients from different addresses, and a forged `X-Forwarded-For` | Cloud Run appends exactly one entry (the client's address); each address got its own per-address limit (150 burst each), and 300 requests that forged a different address each time were limited as their real address |
| A maximum-size bundle upload | cut off by Cloud Run's front end at 32 MiB (413, after the whole body; 31.8 MiB stored, also at 200 KB/s over 169 s): the CLI now uploads in parts of at most 24 MiB, and a 64 MiB bundle planned |
| Refusals of an unassigned signed-in caller | 200 refusals: 20 records and one summary record with `suppressed: 180` |
| The dispatcher contract and host clients against the real services | 8 integration tests passed, including the refused dispatch (`ErrNotStarted`) and the API host without a Secret Manager client |
| The warm runner | first line 3.7 to 7.8 s in 6 samples, each run executed once (every job execution yielded to the claim); a failing warm instance restarted about once a minute, against about 20 a minute before the pause |
| Conformance suite, warm runner on | run 1: 384 attempts, 369 held, 3 violated (the two defects above that the suite found: a dependency whose `remote_state` generates its backend could not be read, a product defect, fixed; the drift check did not know the policy archive's grant, a test defect, fixed); run 2 with the fixes: 371 held, 1 violated (of 200 concurrent plans, one refused by Cloud Run's job run quota, one client connection failure); that test alone after a quiet interval: 5 of 5 held, 200 of 200 plans. All 67 checker-evasion fixtures and all 223 denied fixtures sent through the API held; the write to another project's bucket is not testable with one project; 5 rows skipped with their reason |
| A dependency whose `remote_state` generates its backend | every plan reading its outputs was denied (Terragrunt reads them in a temporary directory the runner's check of generated code did not accept): fixed, and held on the deployment afterwards; that fix has since been replaced by the one described at the top of this page |

### SC-001: empty project to a first plan

The steps of the README's GCP path ("Deploy on GCP: the short path") with the sample estate
instead of an adopter's own workspace, timed by the clock of the machine that ran them:

| Step | Command | Time |
|---|---|---|
| Registry | `gcloud artifacts repositories create` (label `app=specplan`) | 3 s |
| Images | `make images` | 1 s from Docker's cache; 1 min 27 s with `--no-cache` (22 s Plan API, 65 s runner), base images already pulled |
| Push | `docker push` of both images, then their digests | 2 min 18 s |
| Variables | `terraform.tfvars` with project, region, images by digest, `admins`, `deploy_sample_estate = true`, and raised `rate_limits` for SC-005 | written by a script; not timed |
| Deploy | `tofu init`, then `tofu apply`: 88 resources, first attempt | 2 s, then 6 min 46 s |
| Sample estate | copy and fill the placeholders, set the planted secret, apply the three units with state as the stand-in apply identity ([examples/sample-estate/gcp](../examples/sample-estate/gcp/README.md)) | 30 s |
| Sign in | `tofu output -json login_config`, `iac login --from`, `iac whoami` | 2 s |
| First plan | `iac plan live/payments-dev/fresh`: exit 2, one resource to add | 1 min 42 s (the runner's first line after 1 min 37 s) |
| **Total** | | **12 min 1 s** (00:55:15 to 01:07:16) |

What this does not cover: the project was not new. Its APIs were already enabled by
earlier deployments, so the apply did not wait for them; the operator knew the steps and the
variables; reading the README and writing `terraform.tfvars` by hand were not timed; and the
provider plugins and base images were already on the machine. A first-time adopter adds that
reading and editing time and a few minutes for API enablement and downloads. With about 47
minutes of margin, the criterion holds unless reading the guide takes most of an hour.

### SC-002: run accepted, first runner line, and whole plan

Eight single-unit plans one after another on the warm deployment (each started when the
previous one ended), timed from the command's start. "Run accepted" is the CLI's "run accepted;
waiting for the runner to start" line, printed once the run exists; the runner's first line is
`[<unit>] starting`.

| # | Unit | Run accepted | Runner's first line | Result | Exit |
|---|---|---|---|---|---|
| 1 | `payments-dev/app` | 2.7 s | 69.7 s | 84.3 s | 2 |
| 2 | `payments-dev/network` | 2.3 s | 81.3 s | 93.9 s | 0 |
| 3 | `network-prod/core` | 2.3 s | 74.3 s | 88.0 s | 0 |
| 4 | `payments-dev/api` | 2.2 s | 77.3 s | 87.9 s | 2 |
| 5 | `payments-dev/fresh` | 2.1 s | 1795.0 s (see below) | 1795.9 s | 2 |
| 6 | `payments-dev/app` | 3.5 s | 83.3 s | 97.0 s | 2 |
| 7 | `payments-dev/network` | 2.3 s | 83.4 s | 93.1 s | 0 |
| 8 | `network-prod/core` | 2.3 s | 85.3 s | 96.0 s | 0 |

Nine more runs of the quickstart's plans, drift checks, and generate on the same deployment
gave the same picture: run accepted after 1.7 to 3.5 s, the runner's first line after 66.3 to
86.0 s, the result after 78.9 to 101.0 s (the plan of all four `payments-dev` units in one
run: 101.0 s). The first plan after the deploy saw its runner's first line after 96.8 s, and
the first run of a workspace onboarded later after 25.7 s.

Read against SC-002:

- **Run accepted within 10 seconds: met.** The CLI's "run accepted" line arrives within 5
  seconds every time (1.7 to 4.8 s). It says the run exists and is waiting for its runner.
- **A single-unit plan finishes in under 4 minutes: met** with the fixed CLI: 79 to 97 seconds
  in the samples and the later runs. Plan 5, below, showed its output only after 29 minutes,
  because of a CLI fault that is now fixed.
- **The runner's first line within 60 seconds with the warm runner on: met** on a later
  deployment, 3.0 to 7.8 seconds ([below](#sc-002-the-warm-runner)). Without a warm runner the
  runner's first line took 66 to 86 seconds on a warm
  deployment, which would not meet 60 seconds; the earlier wording of SC-002 asked for that on
  every plan, and on GCP it was not met. The time is Cloud Run starting the job's container: the
  executions were scheduled 5 to 12 seconds after the run was created, and the runner logged
  its own start about 70 seconds after that. The runner's work for a unit of the sample takes
  10 to 15 seconds. The earlier run of 2026-11-21 measured 54.6 to 64.2 s for the same line.

Plan 5's run finished on the server 75 seconds after it was created, but the CLI showed none
of its output for 29 minutes: the API answered the event stream in full, and the response
never reached the CLI. The CLI reconnects when a stream is idle for 60 seconds, but its timer
started only once response headers arrived, and a connection that never delivered them was
left to the operating system's TCP timeout. Fixed: the timer now covers the wait for headers,
so such a connection is reopened after 60 seconds (`TestStreamWithNoResponseReconnects` in
`internal/cli`, which fails on the old code). The nine quickstart runs above and everything
after them used the fixed CLI; the stall was not seen again.

### SC-002: the warm runner

Measured later on 2026-11-22 on another `minimal` deployment of `deploy/gcp` built from the
branch with the warm runner, in the same project and region, with the sample estate and
`sample_estate_warm_runner = true` (the warm runner on for `payments-dev`;
[validation-gcp.md](validation-gcp.md#the-warm-runner-2026-11-22) has the rest of that run).
Each sample is one `iac plan` of one unit, timed from the command's start by a script that
stamped every line the CLI printed; "executed by" is the `executor` of the run's claim object.

| # | When (UTC) | Spacing | Unit | Run accepted | Runner's first line | Result | Executed by |
|---|---|---|---|---|---|---|---|
| 1 | 07:32:50 | first run after the apply | `payments-dev/fresh` | 3.6 s | 7.8 s | 13.4 s, exit 2 | warm instance |
| 2 | 07:34:20 | 60 s after the previous result | `payments-dev/fresh` | 2.4 s | 3.6 s | 8.1 s, exit 2 | warm instance |
| 3 | 07:35:29 | 60 s after the previous result | `payments-dev/app` | 2.3 s | 4.5 s | 13.1 s, exit 2 | warm instance |
| 4 | 07:36:43 | 60 s after the previous result | `payments-dev/fresh` | 2.2 s | 3.5 s | 6.0 s, exit 2 | warm instance |
| 5 | 07:37:10 | 20 s after the previous result | `payments-dev/fresh` | 1.8 s | 3.0 s | 5.7 s, exit 2 | warm instance |
| 6 | 07:37:37 | 20 s after the previous result | `payments-dev/app` | 1.9 s | 3.1 s | 10.8 s, exit 2 | warm instance |
| 7 | 07:38:09 | 20 s after the previous result | `payments-dev/fresh` | 1.9 s | 3.2 s | 5.7 s, exit 2 | warm instance |
| 8 | 07:38:15 | right after the previous result | `payments-dev/fresh` | 1.9 s | 3.1 s | 5.5 s, exit 2 | warm instance |
| 9 | 07:38:22 | right after the previous result | `payments-dev/fresh` | 1.7 s | 4.9 s | 7.4 s, exit 2 | warm instance |
| 10 | 07:49:01 | after 10.5 min with no run | `payments-dev/fresh` | 2.6 s | 4.8 s | 6.5 s, exit 2 | warm instance |
| 11 | 07:59:38 | after 10.5 min with no run | `payments-dev/app` | 2.2 s | 4.4 s | 15.1 s, exit 2 | warm instance |
| 12 | 08:10:25 | after 10.5 min with no run | `payments-dev/fresh` | 2.4 s | 5.6 s | 9.2 s, exit 2 | warm instance |
| 13 | 08:10:39 | two plans started 1 s apart | `payments-dev/fresh` | 1.9 s | 4.1 s | 7.7 s, exit 2 | warm instance |
| 14 | 08:10:40 | two plans started 1 s apart | `payments-dev/app` | 1.7 s | 11.0 s | 18.6 s, exit 2 | warm instance |

Read against SC-002's warm runner clause (first line within 60 seconds): **met in all 14
samples, 3.0 to 7.8 seconds**, against 66 to 86 seconds without the warm runner; whole
single-unit plans took 5.5 to 18.6 seconds. Every sample was served by the warm instance,
including the two started together: the first one's instance finished in about 5 seconds, the
next instance started about 3 seconds after it exited, and found the second offer still
waiting in the subscription, about 50 seconds before the job could have claimed it. The job
was started for every one of these runs as well: each of its executions logged "another runner
has the run" and exited 0, 11 to 95 seconds after it started. The API's publish of each offer
took 21 to 91 ms, after Cloud Run had accepted the job's execution; a waiting instance had
claimed the run 0.15 to 1.3 seconds after the publish (1.8 s when the next instance was still
starting, and 8.3 s for the second of the pair, which waited for the next instance). Runs served by the job, when the warm instance is busy, are
counted in the conformance suite's burst of 20 runs
([validation-gcp.md](validation-gcp.md#the-warm-runner-2026-11-22)).

### SC-005: 200 concurrent plans

Measured by the conformance suite's `TestPlansNeverContendForTheLock`
([tests/conformance/concurrency_test.go](../tests/conformance/concurrency_test.go)), in a run of
`make conformance-gcp` against the same deployment (02:12 to 02:46 UTC; every attempt of the
suite held or was a documented exception). The deployment's per-caller limits were raised
for it (`requests_per_minute = 3000`, `max_concurrent_runs = 150`,
`workspace_max_concurrent_runs = 100`), as in the earlier runs, because the suite starts all
200 as one caller; with the defaults most of the 200 would be refused by the platform's own
rate limit, which is not a lock conflict but is not what SC-005 measures.

| Attempt | Result |
|---|---|
| A plan of `payments-dev/app` while the apply identity holds that state's lock | succeeded, exit 2; the lock stayed held throughout |
| 200 plans at once across `payments-dev` and `network-prod`, while the apply identity applies `payments-dev/app` with `-lock-timeout=0s` | **200 succeeded** in 7 min 13 s; no run failed, was refused, or reported a lock |
| That apply | succeeded: no plan held the lock it needed |
| The state lock after the plans and the apply | free; the state's generation as before |

**The result for SC-005 is a later run with real contention.** In the run above the 200
plans were of other units than the one applied, so none wanted the lock the apply held. The
test was then changed so that half the plans are of the unit being applied, and it ran in
each of the four conformance runs on the warm-runner deployment later on 2026-11-22
([validation-gcp.md](validation-gcp.md#conformance-suite)): in the last of them, **200
succeeded in 4 min 57 s with no lock conflict**, plans of `payments-dev/app` were in flight
while the apply of that unit ran, the apply succeeded, and every attempt of the test held. (In
the third run 3 of the 200 were refused by Cloud Run's job-run quota, not by a lock; see
[validation-gcp.md](validation-gcp.md#found-not-changed-the-job-run-quota-bounds-a-burst).)

Zero lock conflicts follows from how plans run as well as from this count: the runner plans
with `-lock=false`, and the plan identity cannot write the lock object at all (403 in
`TestPlanIdentityIsReadOnly`), so a plan neither takes nor waits for the lock an apply uses.
The 200 runs went through the API like any caller's, each as its own Cloud Run job
execution. The same test on a `hardened` deployment later the same day (runners and the API
behind the egress proxy, a third workspace with Azure state present): 200 of 200 succeeded in
8 min 50 s, the concurrent apply succeeded, and the lock was free afterwards
([validation-gcp.md](validation-gcp.md#conformance-suite-on-this-deployment)).
