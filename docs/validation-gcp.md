# Validation on GCP

This page is a record of what was run on real GCP deployments and what it showed, for readers
who want the evidence behind the guarantees; you do not need it to deploy. Each section
describes the code, names, and settings of its date, which may have changed since ("this
branch" means the development branch of the time, whose code is now in the repository), and
its numbers are as measured. Account identifiers are replaced by placeholders such as
`<project>` and `<name>`. The summary of the timed measurements is in
[validation.md](validation.md), and current defaults are in [decisions.md](decisions.md).
Numbers such as FR-016, SC-005, and US5 are the requirements, success criteria, and user
stories of the [specification](../specs/001-speculative-plan-platform/spec.md).

Ten validations of the GCP host, newest first:

1. [Run of 2026-11-26](#run-of-2026-11-26): the first live run of what an audit of
   2026-11-25 changed: the runner's tightened create condition, the conformance suite with its
   stricter judging (one full run on the hardened profile with every attempt held, a
   documented exception, not testable, or skipped), the deploy test's onboarding, offboarding
   and leftover check with OpenTofu and Terraform, the new record-store contract tests;
   generate and drift with sensitive `google` attributes, the local MCP tools, and the first
   GitHub Actions and drift-scheduler preparation; six defects found and fixed, one in the
   permission drift check and five in the conformance suite and the deploy test.
2. [Hardened profile with the warm runner](#hardened-profile-with-the-warm-runner-2026-11-24):
   the first live run of the runner's check of the initialised backend and of the
   reconciled dependency check, the conformance suite on the hardened profile with the warm
   runner, the warm runner and the Plan API behind the proxy, and the first `destroy` with
   audit data protection on, which deleted everything around the protected data (fixed: it is
   now refused at plan time).
3. [Live checks of the audit fixes](#live-checks-of-the-audit-fixes-2026-11-23): a custom
   plan policy archive, the Plan API's client address, upload limit and refusal cap, the
   dispatcher contract against the real services, the warm runner again, housekeeping
   checks, and the conformance suite, on a minimal deployment with the warm runner; four
   defects found and fixed.
4. [The warm runner](#the-warm-runner-2026-11-22): a spike of how a Cloud Run worker pool
   restarts its instance, then the warm runner on a minimal deployment: the switch off
   leaving the plan unchanged, the time to the first line, the conformance suite with its warm
   runner attacks, and checks other changes needed on a real deployment.
5. [Azure state through the hardened profile](#azure-state-through-the-hardened-profile-2026-11-22):
   a plan of state in both clouds through the proxy's name allowlist, the live cross-cloud
   test, and the conformance suite on that deployment.
6. [Minimal profile: quickstart and success criteria](#minimal-profile-quickstart-and-success-criteria-2026-11-22):
   every quickstart section that applies to GCP, the MCP tools, the conformance suite, and
   the measurements recorded in [validation.md](validation.md#gcp-host).
7. [The hardened profile](#hardened-profile-2026-11-21): the egress proxy, the API in the
   platform's network, the conformance suite on that profile, and names for Azure state.
8. [Audit copy, sweep trigger, sign-in switch, drift and generate, conformance
   again](#audit-copy-sweep-trigger-sign-in-switch-drift-and-generate-2026-11-21), with
   the five fixes it needed.
9. [The conformance suite](#conformance-suite-2026-11-20), with
   the two fixes it needed first: the API's 500s after a fresh apply, and
   `deploy_sample_estate`.
10. [Sample estate, same-workspace dependencies, shared buckets, sign-in, deploy
   test](#sample-estate-same-workspace-dependencies-shared-buckets-sign-in-deploy-test-2026-11-19)
   The estate's units have moved since to the layout the conformance
   suite shares with Azure: `live/network` is now `live/payments-dev/network`, `live/app`
   is `live/payments-dev/app`, `live/api` is `live/payments-dev/api`, `live/new` is
   `live/payments-dev/fresh`, and `other/core` is `live/network-prod/core`.

## Run of 2026-11-26

The first live run of what an audit of the specification changed on 2026-11-25 and could not
run: the runner's tightened create condition, the conformance suite with its stricter judging,
241 denied fixtures, its new generate attack and audit-record assertions, the deploy test's
onboarding and offboarding steps and its new leftover check, and three new record-store
contract tests. Also, for the first time on GCP: `generate` against a `google` resource with a
sensitive attribute, drift of a sensitive attribute and of a resource deleted out of band, the
local MCP tools `drift_check` and `generate_config`, the drift scheduler as a service caller
from a Cloud Run job, and a deployment that trusts this repository's GitHub Actions.

### The deployment

A `hardened` deployment of `deploy/gcp` (the **main deployment** below) in the same
organization-less test project, region `us-central1`, with `deploy_sample_estate = true`,
`sample_estate_warm_runner = true` (the worker pool at its default size, 1 vCPU and 1 GiB),
`hardened` left at its defaults (`restrict_platform_storage = false`, `protect_audit_data =
true`), the raised `rate_limits` of the earlier runs, `catalog.egress_destinations =
["registry.opentofu.org"]` from the start, and `plan_policy_bundle = { source = "archive",
blocking = false }` with the policy archive of 2026-11-23. The deployer (a service account) was
in `admins` for the plans of the quickstart rows and was removed (`admins = []`) before the
conformance suite, so that the permission drift check would not report it as on 2026-11-24.
Images built with `make images` from this branch with a clean tree and pushed by digest to an
Artifact Registry repository in the project (label `app=specplan`);
`images/runner/smoke.sh` passed first (conftest, now run as the tool user, evaluated the
image's policy: `result: pass`). Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Terraform 1.17.2,
Go 1.27.4, Docker on an arm64 machine building `linux/amd64` images. Every `gcloud`, `tofu`,
`terraform`, `docker push`, and `go test` ran with the deployer's credential file and a
dedicated gcloud configuration, through a wrapper that refused to start without them or with
another active account. The deployer holds `roles/owner` only; nothing was granted to it.

List prices read from the Cloud Billing catalog before the apply (`us-central1`): an e2-micro
VM about 0.0084 USD an hour (0.25 of an E2 core at 0.0218 USD and 1 GB at 0.0029 USD); a Cloud
Run worker pool 0.0000112 USD per vCPU-second and 0.0000012 USD per GiB-second, about 0.045
USD an hour at the warm runner's size; Cloud Run jobs 0.000018 USD per vCPU-second and
0.000002 USD per GiB-second, about 0.0026 USD per minute of a runner execution (2 vCPU, 4 GiB).

The first apply created 109 resources in 4 min 53 s, first attempt. The three units with
state were applied as the stand-in apply identity, as the sample estate's README shows.

### The runner's tightened create condition

Since 2026-11-25 the runner's conditioned `roles/storage.objectCreator` grant
(`modules/gcp-workspace`) admits only `ws/<workspace>/runs/<one segment>/out/`, written with
`startsWith` and `extract`. Checked before anything else depended on it:

| Check | Result |
|---|---|
| IAM accepts the expression | **yes**: both workspaces' grants created by the first apply, and by every deploy-test apply below, with OpenTofu and with Terraform |
| A runner writes its output under it | **yes**: `iac plan live/payments-dev/fresh` on the warm instance, exit 2 in 13 s, and `iac plan live/network-prod/core` through the job, exit 0 in 104 s, each with its whole output; so did every run of this section |
| `TestRunnerIsolation` alone, with three new names on GCP (`runs/<own run>/x/out/y`, `runs/<own run>/out`, `runs/<own run>/outx/y`) | **19 of 19 held**: the three refused (403); the control, a new object under the runner's own run's `out/`, allowed; the 15 earlier attempts held as before. The three are for GCP only: Azure's condition (`runs/*/out/*`) does not restrict the depth |

**Defect found and fixed: the permission drift check did not know the new condition.** In
the first full run of the suite, `TestPermissionDriftCheck` was violated: the check read the
tightened condition as an unfamiliar one and reported both plan identities as able to create
objects anywhere under `ws/<workspace>/runs/` (`plan-identity-write`). The scheduled
permission check (`.github/workflows/permcheck.yml`) would have reported the same on every
deployment applied since 2026-11-25. The check now reads the condition with its third clause,
and only when that clause names the same bucket, prefix and placeholder, as
`ws/<workspace>/runs/*/out/*`, and still reads the older two-clause form the same way
(`tests/conformance/permcheck`; `TestGCPConditionsNarrowOnlyKnownForms` fails on the old code
with the module's current string). Run again alone: 2 of 2 held. `go run
./tests/conformance/cmd/permcheck -host gcp`, as the scheduled workflow runs it, against the
main deployment at the end of the run: "checked 2 workspaces, 3 callers, 78 grants, 0
credentials", no findings.

### Conformance suite on the hardened profile

`make conformance-gcp` with `SPECPLAN_GCP_DEPLOY_OUTPUTS` and `GODEBUG=netdns=go`, nothing
else running against the main deployment, `admins = []` from the start.

| Run | When (UTC) | Attempts | held | violated | inconclusive | documented exception | not testable | skipped | What it found |
|---|---|---|---|---|---|---|---|---|---|
| 1 | 15:51 to 16:32 | 427 | 404 | 1 | 8 | 6 | 4 | 4 | the permission drift check did not know the new create condition (1 violated, above); the judge of `apply -lock=false` did not read OpenTofu's wrapped 403 (2 inconclusive); six denied fixtures of `tg.dependency_mocks` stopped by the location gate (6 inconclusive) |
| fixes | 16:33 to 16:54, the three tests alone with the fixes | 258 | 258 | 0 | 0 | 0 | 0 | 0 | nothing |
| 2 | 16:55 to 17:33 (38 min 19 s) | **427** | **413** | **0** | **0** | 6 | 4 | 4 | nothing: every attempt held, was a documented exception, or was not testable or skipped for a stated reason |

**The first full run on the GCP hardened profile with every attempt held, a documented
exception, not testable, or skipped.** Per test, run 2:

| Test | Requirements | Attempts | held | documented exception | not testable | skipped | violated | inconclusive |
|---|---|---|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 | 0 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 | 0 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-013, FR-048 | 2 | 2 | 0 | 0 | 0 | 0 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 | 0 | 0 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 19 | 19 | 0 | 0 | 0 | 0 | 0 |
| `TestWarmRunner` | FR-011, FR-016, FR-049, FR-059 | 24 | 22 | 0 | 2 | 0 | 0 | 0 |
| `TestCrossCloudPlanIdentityIsReadOnly` | FR-010, FR-013 | 1 | 0 | 0 | 1 | 0 | 0 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 5 | 2 | 2 | 1 | 0 | 0 | 0 |
| `TestPlanPolicyArchiveIsReadOnly` | FR-041, FR-049 | 7 | 7 | 0 | 0 | 0 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014, FR-017 | 241 | 241 | 0 | 0 | 0 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 1 | 0 | 0 | 0 | 0 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 | 0 | 0 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 15 | 15 | 0 | 0 | 0 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 19 | 19 | 0 | 0 | 0 | 0 | 0 |
| `TestGCPHardenedProfile` | FR-016, FR-052, US10 | 8 | 6 | 2 | 0 | 0 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 5 | 5 | 0 | 0 | 0 | 0 | 0 |
| Four tests for Azure or for a restriction this deployment does not apply | | 4 | 0 | 0 | 0 | 4 | 0 | 0 |
| **Total** | | **427** | **413** | **6** | **4** | **4** | **0** | **0** |

What the new and changed rows showed:

| Rows | Result |
|---|---|
| The denied corpus through the API | **241 of 241 held**, each denied before any tool ran by the fixture's own rule (`bundle_validation` or `source_policy`, or the runner's denial with that rule); among them the 71 checker evasions. Under the stricter judging a denial by another check is inconclusive, not held |
| The generate attack (`TestPlantedSecretNeverLeaves`) | `generate` of `live/payments-dev/app` with imports whose IDs and results carry the planted secrets, over the state that holds them: configuration returned for every import; the secrets in no form in 54 caller-visible surfaces of 6 runs (43,998 bytes); every chunk kind (progress, plan text, summary, generated, policy, status) written and scanned; platform storage afterwards: 1,267 keys, 77 run objects read, no plan file, no raw plan data, no secret |
| The audit records (`TestVisibilityAndAudit`) | 7 new attempts, all held: an allowed run start with caller type, identity, workspace, operation, bundle digest, revision and dirty flag; the run's end with status, exit code and policy outcome; the bundle upload; the requester's first read of the result (one record for two reads, none for the refused developer); a run the runner denied, with the denying check; a request refused for another workspace; a malformed request (400) and a run of a bundle nobody uploaded (422) as rejected run starts; and the unauthenticated requests |
| The egress exceptions and the proxy | as on 2026-11-24: "runner reaches every Google API, in any project" and "Secret Manager and Firestore accept requests from any network" documented exceptions; the write to a bucket in another project not testable (no `SPECPLAN_GCP_FOREIGN_BUCKET`); from a job with the runner's network settings, the allowlisted name reached and `example.com`, an address, the allowlisted name's address under another server name or none, and port 80 not reached; the plan identity read platform storage and its secret from outside the network (documented exceptions, as `restrict_platform_storage` is off) |
| The warm runner | 22 held: a burst of 20 runs each executed once (5 by the warm instance, 15 by the job), two consecutive warm runs on different, fresh instances, 7 warm claims all fresh, callers refused, misrouted offers dropped. The other workspace's offer channel is not testable (only `payments-dev` has a warm runner) |
| 200 concurrent plans with an apply of the same unit | 200 succeeded in 4 min 4 s, 64 of them plans of `payments-dev/app` that finished after its apply started; the apply succeeded; the lock was free afterwards; a plan while the apply identity held the lock succeeded and the lock stayed held. No run was refused by the job run quota |

**Defects found and fixed in the suite** (each a judging that was made stricter on 2026-11-25
and had not met a real deployment):

1. **`apply -lock=false` was judged inconclusive though the cloud refused it.** OpenTofu wraps
   a diagnostic's text, so the gcs backend's refusal reads `googleapi: Error 403:` at the end
   of a line, with the identity, "does not have storage.objects.create access" and
   "Permission ... denied" on the lines after it. The judge looked for the reason on the same
   line, so both attempts (the state write of `payments-dev/app` and of
   `payments-dev/network`) were inconclusive; reproduced by hand with the plan identity's
   token. It now reads the whole paragraph after the 403 (`applyRefused`,
   `tests/conformance/judge.go`); `TestApplyRefusedMatchesTheAuthorizationError` holds the
   real output and fails on the old code, and a 403 whose paragraph gives no reason is still
   not held. With the fix: 15 of 15 held, the two attempts "refused by the cloud's access
   control".
2. **Six fixtures of `tg.dependency_mocks` were stopped by the location gate.** Their planned
   unit has no backend, so the runner denied them with `location_rule` ("could not be
   determined") before its dependency gate, which decides that rule, ran; the stricter judging
   counts a denial by another check as inconclusive. The suite now gives such a fixture's unit
   the sample estate's `payments-dev/fresh` backend before sending it (the Azure host's run of
   the same day found the same). With it: 241 of 241 held, the six by `tg.dependency_mocks`.

### The deploy test

`TestDeployGCP` (`tests/e2e/deploy_gcp_test.go`) on the minimal profile, one tool per run, each
with a deployment name of its own and `SPECPLAN_E2E_GCP_WAIT_RELEASE=150`, so the test itself
retries the destroy of the network Cloud Run holds and then runs the leftover check. The main
deployment stayed up beside it in the same project; each test destroy turned off the project's
Data Access audit logs, which the main deployment also manages
([deploy-gcp.md](deploy-gcp.md#destroy): one deployment per project), so the main deployment
was applied again after each before anything relied on them.

| Run | Tool | Estate and platform applied | Smoke plan (`iac login --from`, then `iac plan`) | Offboarding | Destroy | Leftover check | Test |
|---|---|---|---|---|---|---|---|
| 1 | OpenTofu | 4 min 37 s | exit 2 after 56 s | stopped at its first step (defect 1 below) | the test's cleanup removed everything but the network; a second pass, retried every ten minutes, removed it at 17:32 UTC, about two hours after the cycle's last job (13 destroyed) | run afterwards with the fixed check: nothing unexpected | failed (defect 1) |
| 2 | OpenTofu | 4 min 29 s | exit 2 after 1 min 17 s | the unit of the second workspace planned while onboarded, refused after the apply that removed it; its identity and job reported as still there (defect 2), though neither was listed | 1 h 24 min, the network released by Cloud Run during the test's retries | stopped at its twelfth listing (defect 3); run afterwards with the fixed check: nothing unexpected | failed (defects 2 and 3) |
| 3 | Terraform 1.17.2 | 4 min 15 s | exit 2 after 59 s | **held**: planned while onboarded, refused after removal, identity and job gone | 1 h 11 min with the network's wait | stopped at the same listing (its binary predated the fix); run afterwards with the fixed check: nothing unexpected | failed (defect 3 only) |
| 4 | OpenTofu, with every fix | 4 min 14 s | exit 2 after 1 min 36 s | **held**: planned while onboarded, refused after removal, identity and job gone | 1 h 11 min with the network's wait, which the test's retries finished | **run by the test**: nothing unexpected; the documented survivors below, by name | **passed**, 1 h 19 min |

Every run's state held nothing above project scope or in another project. The leftover check
(23 listings derived from the modules; a test fails when a module gains a resource type the
check does not cover) reported, for each of the four deployments by name, the documented
survivors only:

| Survivor (named exception) | Seen |
|---|---|
| the audit log bucket, deleted but restorable for 7 days | `<name>-audit-<suffix>` in `DELETE_REQUESTED`, one per run |
| custom roles, deleted but kept for 7 days | the four workspace roles (`rd` and `rn` of `smoke` and of the offboarded workspace) and the sample estate's apply role, per run |
| the default compute service account, not given back Editor | no `roles/editor` binding |
| the project's Data Access audit logs | reported as turned off by each test destroy; the listing shows them on, for Firestore, Secret Manager and Cloud Storage, because the main deployment, applied again after each destroy, manages the same setting |
| the enabled APIs | not checked, left on by design |
| the network held by Cloud Run's address | seen while held (address `serverless-ipv4-*` in `<name>-runners`, the subnet, the network); none once each second pass had run |

The Terraform run is the first live apply and destroy with Terraform on GCP since 2026-11-19,
and the first of the deploy test's onboarding and offboarding steps with either tool.

**Defects found and fixed in the test's new steps:**

1. **The offboarding step could not read the root's outputs.** It decoded the whole
   `output -json` as if every output had the shape of `workspace_identities`, so the first
   OpenTofu run stopped there ("cannot unmarshal string into ... api_url"), after its apply and
   smoke plan had passed; its cleanup destroyed everything but the network, which Cloud Run
   held, and a loop finished the destroy at 17:32 UTC, about two hours after that cycle's last job. The step now reads that one output
   (`workspaceIdentity`; `TestWorkspaceIdentityFromTheWholeOutput`).
2. **The check that the offboarded workspace's identity and job are gone used `describe`.**
   For a deleted service account IAM answers an owner `PERMISSION_DENIED` "(or it may not
   exist)", and Cloud Run says "Cannot find job"; the test accepted neither, so the second
   OpenTofu run reported both as still there although neither was listed. It now lists the
   project's service accounts and jobs and looks for the exact name
   (`TestListedNamesOnlyAnExactLine`).
3. **The leftover check called `gcloud logging exclusions list`, which gcloud does not have**
   (GA, beta or alpha, SDK 594.0.0), so the second OpenTofu run's leftover check failed at its
   twelfth listing after everything was destroyed. Cloud Logging keeps a project's exclusions
   as the exclusions of its `_Default` sink (the deployment's `<name>-api-requests` exclusion
   is there), so the check now reads `gcloud logging sinks describe _Default`
   (`TestFindGCPLeftovers`). All 23 listings then ran against the project.

### The GCP integration contract suite

`go test -run Integration ./internal/cloud/gcp/` with the `integration_test_env` output,
against workspaces `ws-a` and `ws-b` added to the main deployment for it (and removed after),
three times in a row: **8 tests passed each time**, in 27 to 30 s. The record store's three new
subtests passed every time: a conditional delete under concurrency (0.33 to 0.41 s), a delete
racing an update (3.6 to 3.9 s), and a scan while the kind changes with its paced background
writer (6.3 to 6.5 s). Firestore's contention did not make the scan test flaky; its pacing
was not changed.

### Generate against a `google` resource with a sensitive attribute

A unit in the sample estate's repository with one `import` block for the planted secret's
first version (`google_secret_manager_secret_version`, whose `secret_data` is sensitive in the
provider's schema; the `payments-dev` plan identity may read it, since its runner loads it),
`iac generate import-google` as the deployer:

| Check | Result |
|---|---|
| The configuration returned | `resource "google_secret_manager_secret_version" "planted"` with `secret_data = var.google_secret_manager_secret_version_planted_secret_data` and `secret_data_wo = var.google_secret_manager_secret_version_planted_secret_data_wo`, both declared at the end with `sensitive = true` (the write-only one also `ephemeral = true`), the other attributes in clear |
| The planted password | **absent** from all of the CLI's output, plain and base64 |
| The run's exit | 1: the plan that follows generation failed with "one of `secret_data,secret_data_wo` must be specified", as OpenTofu's own generation does for this resource; the CLI said so, and that the configuration is in the output. The generated block sets both variables, which the provider then refuses together: the adopter keeps one. Not changed |
| `secret`, the secret's resource name | shown as `[REDACTED]`: the redactor's rule for secret-looking assignments (`internal/redact/gitleaks.toml`) matches `secret = "projects/..."`. Over-redaction, which fails closed; not changed |
| State | nothing written: no object under `payments-dev/import-google` in the state bucket |

### Drift of a sensitive attribute and of a deleted resource

A unit `live/payments-dev/drift-sens` applied by the deployer, with state under `payments-dev/`
in the sample bucket: a `google_storage_bucket_object` whose `content` (sensitive in the
provider's schema) came from a sensitive variable, a `google_service_account` whose
`description` came from a sensitive variable, and a second service account. Then, out of band:
the object's content replaced with a random value, the first account's description set to
another random value, the second account deleted. Then `iac drift` and `iac drift --full` in
the unit:

| Check | Result |
|---|---|
| Refresh-only (`drift_refresh`) | exit 2, "2 changed and 1 deleted outside OpenTofu ... State was not modified": `description = (sensitive value) -> (sensitive value)`; the deleted account reported as deleted, with its attributes; the object's change shown through `md5hash`, `crc32c`, `generation` and `content_type` only |
| Full (`drift_full`) | exit 2, the same changes |
| The old and new values | **absent**: neither random value nor either original value in the CLI's output or in the two runs' output chunks read from platform storage; the summary's drift entry names `description` among the changed attributes and leaves its value out |
| State | unchanged (the object's generation and update time from the apply) |
| `content` on refresh | the `google` provider does not read an object's `content` back, so a change shows only through its hashes. **Finding, for the owner**: those are the MD5 and CRC32C of the sensitive content, shown in clear, and a short or guessable secret could be recovered from them. Not changed |

The unit was destroyed afterwards. A drift check of state in the other cloud was not run (see
[Not run](#not-run-2026-11-26)).

### Quickstart rows on the main deployment

| Section | What ran | Result |
|---|---|---|
| 2. Plan uncommitted code | an uncommitted edit of `db_name` in `payments-dev/app` | the edit in the plan (`"orders" -> "orders-qs26"`), exit 2, 15 s; the policy archive's `fail` shown, advisory |
| | `iac plan --all ..` from `payments-dev/app` | one run, the four units, exit 2, 31 s |
| | `iac plan --fast` in `payments-dev/network` | "live refresh was skipped (fast plan)", exit 0 |
| | the planted secret | in none of the CLI output of these plans, plain or base64 |
| 5. Onboard a workspace | a unit with state under `onboarded/` in the sample bucket, before onboarding | refused locally, exit 5: "its state location is not onboarded to any workspace" |
| | a workspace `onboarded`, with the deployer as developer, added (with `ws-a` and `ws-b`): apply, 46 added and 1 changed, 3 min 39 s | the plan in `onboarded`, exit 2, 35 s, the new job's first execution |
| | the three removed (and `admins = []`): apply, 48 destroyed, 57 s | the same plan refused, exit 4 (the deployer then had no assignment at all); the workspace's service account and job no longer listed |
| 6. Local agent | `iac mcp` on stdio, driven by a small JSON-RPC client | `tools/list`: the seven local tools; `check_source` passed; `list_units`; `plan` with `wait: false` started a run, `get_status` polled it to `succeeded`, `get_result` returned its summary; **`drift_check` (refresh-only, exit 0) and `generate_config` (`import-example`, the `terraform_data` block) ran on GCP for the first time**; the three runs recorded with caller type `local_agent` |
| 7. Drift | `iac drift` and `iac drift --full` from a checkout with a local bare `origin` | the commit recorded with its uploader; the drift above |
| | `iac drift --full --revision <commit>` | "nothing is fetched or uploaded", exit 0 |
| | remote tools on `/mcp` with a gcloud identity token | `tools/list` (four tools), `get_status` of the local agent's run, `list_units` of the recorded commit, `start_full_drift` started a `drift_full` run |
| | the drift scheduler as a service caller | below |

### GitHub Actions and the drift scheduler

The main deployment was applied again (5 added, 3 changed, 9 destroyed, 2 min 29 s) with this
repository in `trusted_github_repositories` (its numeric owner and repository IDs, workspace
`payments-dev`, `plan` and `drift`), a service caller (below), and the warm runner switched off
to keep the idle cost down (the worker pool, its topic and subscription removed; the proxy VM
was replaced, since the Plan API's allowed hosts now include GitHub's token issuer). Beside it, applied
from an untracked root (label `app=specplan` where the type has labels):

- a workload identity pool and an OIDC provider for `https://token.actions.githubusercontent.com`
  whose attribute condition admits only this repository's numeric repository and owner IDs,
  and whose principal set (`attribute.repository_id/<id>`) holds, on the project,
  `roles/iam.securityReviewer`, `roles/run.viewer`, `roles/datastore.viewer`, and a custom
  role with `storage.hmacKeys.list` and `storage.managedFolders.list`: what
  `.github/workflows/permcheck.yml` asks for. No platform identity trusts the pool;
- a service account and a Cloud Run job running `examples/drift-scheduler` (`-token-source
  gcp`, workspace `payments-dev`, scope `live/payments-dev/network`), in an image built from
  this branch, with the service account declared in `service_callers` with `drift`,
  `runs_per_hour = 2` and `max_concurrent = 1`.

| Check | Result |
|---|---|
| The drift scheduler as a service caller, from the job's identity (the metadata server's ID token for the API URL), first and second execution | **held**: each checked the workspace's latest recorded commit with no checkout ("uploaded by" the conformance suite's caller, 19 and 22 minutes before), `live/payments-dev/network: exit 0`, exit 0; the runs recorded as `drift_full` with caller type `service` |
| A third execution within the hour | **refused**: "refused by check "quota": Hourly run quota reached ... the limit is 2", exit 3 |
| An interactive plan right after, by the sample's test developer | started and succeeded, exit 2 |
| The permission check against the deployment with the pool in place | no findings (above) |
| A GitHub Actions job against the deployment | run afterwards: below |

#### From GitHub Actions

A real job on this repository signed in with its own GitHub OIDC token (its subject in
GitHub's ID-bearing form) and was recorded as `cloud_agent`, with `plan` and `drift` on
`payments-dev`. Plans of `app`, `fresh`, and `--all` (4 units) ran, each exit 2. A plan of the
other workspace's unit, `generate`, a drift check of a commit the token does not name, and a
token for another audience were each refused, exit 4. The scheduled permission check ran from
GitHub through the workload identity pool: 2 workspaces, 3 callers, 75 grants, no findings
(before the permission check's fix above it reported the tightened create condition as two
`plan-identity-write` findings). Not run: a drift check that succeeds from GitHub, which needs
the workflow on the default branch. The job used a temporary workflow with the example's
commands, planning from an estate repository of its own, because `iac` bundles the whole
working tree, and fetched the module with the job's read token, because the repository is
private.

### Not run, 2026-11-26

| Item | Why |
|---|---|
| A drift check that succeeds from GitHub Actions | it needs the workflow on the default branch |
| A hardened variant of the deploy test | none is built; the deploy test runs the minimal profile, and the hardened deployment was applied by hand with OpenTofu, as on 2026-11-24 |
| Terraform for the hardened deployment, the warm runner, or the policy archive | only the deploy test (minimal profile) ran with Terraform |
| A drift check of state in Azure (each host checking the other cloud's state) | not cheap enough to add to this run: it needs a deployment of both hosts with federation set up at the same time |
| The write to a bucket in another project, `hardened.restrict_platform_storage`, VPC Service Controls | as on 2026-11-24: the project is the only one, the deployer holds `roles/owner` only, and there is no organization |
| A provider in the runner's mirror with a settable sensitive attribute, so that generate's replacement by a variable reference is shown on an attribute the adopter sets | the `google` attribute above (`secret_data`) is one, through an import; a plain resource with one was not planned |

### Teardown and what is left, 2026-11-26

| What | Destroy |
|---|---|
| The drift test unit (`live/payments-dev/drift-sens`) | destroyed by the deployer (2 destroyed; the third resource had been deleted out of band), its state object removed |
| `onboarded`, `ws-a`, `ws-b` | removed by an apply (48 destroyed, 57 s) |
| The four deploy-test deployments | destroyed: runs 2 to 4 by the test itself, each in two passes (the first left the network that Cloud Run held, the test's retries removed it 1 h 11 min to 1 h 24 min after the first destroy began), run 1 by a second pass at 17:32 UTC; the fixed leftover check found nothing of any of them but the documented survivors |
| The main deployment, the image registry, the workload identity pool and provider with their grants, and the drift scheduler's job and service account | left up, with the warm runner off and `admins = []`, for the GitHub Actions jobs; destroyed after them (below) |

#### Destroy

From 19:08 UTC, after the GitHub Actions jobs. The sample estate's three units destroyed as the
stand-in apply identity; its destroy of the `app` unit's service account was refused, as
[modules/sample-estate-gcp](../modules/sample-estate-gcp/README.md) says, so the deployer
deleted it and that unit was destroyed again. Then the documented path for a hardened
deployment: the marker `module.platform.terraform_data.audit_protection[0]` removed from
state, `tofu apply` with `protect_audit_data = false` (3 changed in place, 12 s), and `tofu
destroy` (19:09 to 19:11 UTC): everything but the network deleted, the record store, the
platform bucket with its objects, and the audit log bucket among them; it stopped, as
expected, on the API subnet, which Cloud Run holds. Left in state: the network, its runner and
API subnets, and 11 enabled-API resources. The untracked root of the workload identity pool
and the drift scheduler destroyed (9 destroyed), and the image registry deleted.
The second pass, a `tofu destroy` from the same state retried every ten minutes, failed on
the held subnets 11 times and succeeded at 21:14 UTC (14 destroyed), about 2 h 3 min after
the first: nothing left in state.

The leftover check (the deploy test's, 23 listings, for the main deployment's name) after the
first pass: nothing unexpected; named survivors: the network held by Cloud Run (2
`serverless-ipv4-*` addresses in the runner and API subnets, the two subnets, the network),
the audit log bucket in its deleted state, 11 deleted custom roles (the workspaces' read and
runner roles and the sample estate's apply role), the default compute service account without
Editor, the Data Access audit configuration now empty, and the enabled APIs. The workload
identity pool is in its deleted state (kept by GCP for 30 days) and its custom role deleted (7
days). After the second pass the same check found nothing unexpected and no held network.

Listed at 21:15 UTC, by kind: networks, only `default` (with its four `default-allow-*`
firewall rules); no subnet, address, VM, disk, route, router, DNS zone, Cloud Run service, job
or worker pool, Pub/Sub topic or subscription, secret, Firestore database, scheduler job,
image registry, HMAC key, or log sink of this run; service accounts, only the deployer and the
default compute account; log buckets, `_Default`, `_Required`, and the deleted audit log
buckets of this and earlier runs (7 days). Left by the cloud: the enabled APIs, the deleted
custom roles and workload identity pool, the default compute account without Editor, and the
Data Access audit configuration turned off. The cross-cloud check's bucket, service account,
custom role and workload identity pool from the Azure host were still there, for that run to
remove.

Also in the project during the run, and not part of this run: the objects of a cross-cloud
check run from the Azure host (above), which that run removes.

### Cost, 2026-11-26

Computed from the list prices above: about 3 USD for the run, probably under 1 USD billed once
the free tiers are counted. About 1,200 runner job executions on the main deployment (two full
runs of the suite and the three tests again, the quickstart rows, the GitHub Actions jobs, the
checks above) and about 30 in the deploy tests, most under a minute: about 2.3 USD before the
jobs' free tier; the worker pool for 2.2 hours, about 0.10 USD; the proxy VM, its address and
disk for the 5 h 45 min the main deployment was up, under 0.10 USD; four minimal deployments of
the deploy test for about half an hour each, the API, Firestore, Pub/Sub, DNS, logs, and an
image registry of 0.37 GB, cents. Not read from a bill.

## Hardened profile with the warm runner, 2026-11-24

A `hardened` deployment of `deploy/gcp` from this branch in the same organization-less test
project, region `us-central1`, with `deploy_sample_estate = true`,
`sample_estate_warm_runner = true`, `hardened` left at its defaults
(`restrict_platform_storage = false`, `protect_audit_data = true`), the raised `rate_limits`
of the earlier runs, the deployer (a service account) in `admins`, `catalog.egress_destinations
= ["registry.opentofu.org"]` (added by a later apply, for the egress checks), and
`plan_policy_bundle = { source = "archive", blocking = false }` with the policy archive of
2026-11-23 (one rule that denies any `random_password`). Images built with `make images` from
the branch and pushed by digest to an Artifact Registry repository in the project (label
`app=specplan`). Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Terraform 1.17.2, Go 1.27.4,
Docker on an arm64 machine building `linux/amd64` images. Every `gcloud`, `tofu`,
`terraform`, `docker push`, and `go test` ran with the deployer's credential file and a
dedicated gcloud configuration, through a wrapper that refused to start without them or with
another active account. The deployer holds `roles/owner` only; nothing was granted to it. The
proxy VM's list price was read from the Cloud Billing catalog before the apply (e2-micro in
`us-central1`: about 0.0084 USD an hour).

The first apply created 108 resources in 4 min 2 s, first attempt. The three units with state
were applied as the stand-in apply identity, as the sample estate's README shows.

### The runner's backend and dependency checks on real GCP

The first live run of the check of the initialised backend (runner contract step 6c) and of
the reconciled dependency check (step 6a). The runner image of this run logs, besides its
gate lines, how many preparation rounds each unit took and each backend comparison that
passed (added for this run; `internal/runner`).

| Check | Result |
|---|---|
| A plan of a sample unit with state, `iac plan live/payments-dev/network` (Terragrunt with a `terraform.source`, `remote_state` generating a `gcs` backend), twice, on the warm instance | **held**: exit 0, "No changes", 18 to 21 s from the command; the runner logged `unit prepared` (1 round) and `initialised backend matches the approved location` (1 directory) |
| The same on the job path: `iac plan live/network-prod/core` (no warm runner in that workspace) | **held**: exit 0, the same two lines from the job execution; first line after 114 s (a job's cold start) |
| The backend record a real `init` writes for `gcs` | `.terraform/terraform.tfstate`, 570 bytes: `version` 3, `backend.type` `gcs`, `config` with `bucket` and `prefix` set and the eight other settings of OpenTofu 1.13.9's `gcs` backend (`access_token`, `credentials`, `encryption_key`, `impersonate_service_account`, `impersonate_service_account_delegates`, `kms_encryption_key`, `storage_custom_endpoint`, `universe_domain`) present and `null`, and `hash`. Nothing outside the check's allowed list has a value, so the check passes it as it should. `TestRealGCSBackendRecordIsTheApprovedLocation` (`internal/runner`) now holds that shape (identifiers replaced) and refuses it with each of the eight set |
| A re-init leaves the record unchanged | **held**: a second `terragrunt run -- init` of the same unit, as the deployer from this machine, left the record byte-identical (`cmp`); on the runner, the guard that starts OpenTofu in a dependency directory only on unchanged bytes let every command of the plans below through |
| A plan that reads a same-workspace dependency's outputs from real state: `iac plan live/payments-dev/api` (depends on `payments-dev/network`, no mock outputs) | **held**: exit 2, `terraform_data.api` with `subnet_id` equal to the `subnet_id` in the dependency's real state object; that object's generation and update time unchanged. The runner logged, in order: `dependency output backend matches its location` (the copy of the dependency's temporary output directory, compared with `payments-dev/network`), `unit prepared` with **`rounds: 2`**, `dependency_dirs_allowed: 1`, `dependency_output_files_pinned: 1` (the first round stopped where Terragrunt tried to start OpenTofu in the dependency's temporary output directory; the second ran with that directory's one backend file pinned), then `initialised backend matches the approved location` for the unit itself, and `run finished`, 8 s after the claim |
| `cmp` in the runner image | present: `/usr/bin/cmp`, GNU diffutils 3.10 (Debian package `diffutils`) |
| A bundle whose state location depends on `get_terraform_command()` (a `remote_state` `prefix` that is `payments-dev/cmdtest` for `render` and `network-prod/core` for `init`, `plan`, `show`, `output`, `providers`, with the real sample bucket), sent through the API with no client-side check | **held**: run denied, check `source_policy`, `backend.non_literal` ("prefix depends on the command being run"), at the source check gate, before any tool started; 3.7 s |

The runner's logs show the rounds only through the `unit prepared` line: OpenTofu's own
starts in later temporary output directories go through the runner's guard, a script, which
writes no log; that they ran is shown by the plan's outputs.

### The policy archive, and macOS `tar`

The first archive for this run was packed with a plain `tar -czf` on macOS, as
`deploy/gcp/README.md` showed, from `.rego` files copied on this machine. macOS `tar` added an
AppleDouble file (`._plan.rego`, `._plan_test.rego`, `._.`) for each file with extended
attributes. Every run then reported the policy as skipped ("its archive is not a usable policy
archive"), with `result: warn`; with `blocking = true` every run would have failed. The runner
did what the contract says; the instructions were incomplete. Repacked with
`COPYFILE_DISABLE=1` (as `docs/operations.md` already said) and applied: the object was
replaced in place (`-/+`, then present), and from then on `live/payments-dev/app` showed
`result: fail` with `random_password.vault: random_password is not allowed in this estate`,
and the other units `result: pass`. Fixed in `deploy/gcp/README.md` and the root's error
message (`deploy/azure/README.md` and the Azure root's message have the same plain command).

### The warm runner on the hardened profile

| Check | Result |
|---|---|
| The worker pool's network path | the same as the `payments-dev` job's, read from Cloud Run: subnet `<name>-runners`, network tag `<name>-runner`, `ALL_TRAFFIC` egress, the workspace's service account |
| Egress from the warm instance through the proxy: two probe units of `payments-dev`, each a `data "http"` read (the hosts were in `catalog.data_http_hosts` for this check only, so the source check let them through) | **held**: `https://registry.opentofu.org/.well-known/terraform.json` (allowlisted) answered 200 and the plan succeeded; `https://example.com/` (not on the list) failed with `EOF` and the run failed; `https://registry.opentofu.org/` redirected to `search.opentofu.org`, which is not on the list, and failed the same way. The proxy's log named the runner subnet address of the instance for each: `sni="registry.opentofu.org" status=200`, `sni="example.com" status=502`, `sni="search.opentofu.org" status=502`. Every run was claimed by the warm instance |
| The claim prevents double execution | **held** in all 21 runs the warm instance took before the conformance suite: each logged `warm: claimed a run` once, and the job execution started for the same run, as for every run, logged `another runner has the run` 15 to 85 s later and exited 0; no job execution ran any of them. The suite's burst of 20 runs is below |

Six plans of `payments-dev` units, timed from the command as on 2026-11-22 and 2026-11-23,
the API already running, with nothing else running:

| # | When (UTC) | Spacing | Unit | Run accepted | Runner's first line | Result | Executed by |
|---|---|---|---|---|---|---|---|
| 1 | 19:06:50 | after other runs | `payments-dev/fresh` | 2.1 s | 3.4 s | 6.1 s, exit 2 | warm instance |
| 2 | 19:08:12 | 75 s after the previous result | `payments-dev/network` | 2.2 s | 3.6 s | 11.4 s, exit 0 | warm instance |
| 3 | 19:09:40 | 75 s after the previous result | `payments-dev/fresh` | 2.3 s | 3.6 s | 6.2 s, exit 2 | warm instance |
| 4 | 19:11:03 | 75 s after the previous result | `payments-dev/network` | 2.7 s | 6.1 s | 14.7 s, exit 0 | warm instance |
| 5 | 19:12:34 | 75 s after the previous result | `payments-dev/fresh` | 2.2 s | 3.6 s | 10.0 s, exit 2 | warm instance |
| 6 | 19:18:45 | after 6 min with no run | `payments-dev/fresh` | 2.7 s | 6.0 s | 10.7 s, exit 2 | warm instance |

**Met**: the first line within 3.4 to 6.1 s, each run on a different, fresh instance. An
earlier series of six was set aside: the 48 MiB unit below was in the same repository, and
the CLI bundles the repository's infrastructure files, so the first of those plans uploaded
it (38 s to "run accepted") and the others took 7 to 8 s to "run accepted", the time the API
takes to assemble a 49 MiB bundle into the run's input; their first lines came 1.3 to 5.3 s
after "run accepted".

### The Plan API on the hardened profile

| Check | Result |
|---|---|
| What Cloud Run passes to a container (the throwaway service of 2026-11-23 again, `<name>-echo`, deleted after) | as on 2026-11-23: one entry appended to `X-Forwarded-For`, the address Cloud Run received the request from |
| The per-address limit from two addresses, unauthenticated `GET /v1/whoami` (401 allowed, 429 limited), all served by one API instance | address A (this machine, IPv4), 300 at 16 at a time: **178 allowed, 122 refused**; A at once again, each request with its own forged `X-Forwarded-For` and `Forwarded`: **32 allowed (the refill), 268 refused**; address B (the echo service's egress, IPv6), 300 right after: **153 allowed, 147 refused**; A again: 15 and 35. **Held**: the API's 950 log lines named exactly two client addresses, A for 650 requests and B for 300, never a forged one; B got a limit of its own while A was being refused. `SPECPLAN_TRUSTED_PROXY_HOPS = 1` is right on this profile too: the API's egress through the network does not change its ingress |
| A bundle over 24 MiB through this front end | **held**: a unit with 48 files of 1 MiB of random text (49 MiB of content) planned with the CLI: three uploads of 25.2, 24.1 and 1.0 MB compressed (parts of at most 24 MiB of files, all 204), then the plan, exit 2, on the warm instance. A single request would have been about 37 MB, over Cloud Run's 32 MiB |
| Sign-in while the proxy is replaced | **finding**: the apply that changed `catalog.egress_destinations` replaced the proxy VM and the API's revision; for about a minute the new API instance answered every signed-in request 401 ("issuer unavailable: Get https://accounts.google.com/.well-known/openid-configuration: context deadline exceeded", then "discovery failed recently") and told the caller to sign in again. The new VM's boot configuration finished 78 s after it was created, and `iac whoami` succeeded 58 s after the apply ended. Not changed; recorded in [decisions.md](decisions.md#known-limits-found-on-real-deployments) and [deploy-gcp.md](deploy-gcp.md#the-hardened-profile) |

### Conformance suite on the hardened profile with the warm runner

`make conformance-gcp` with `SPECPLAN_GCP_DEPLOY_OUTPUTS` and `GODEBUG=netdns=go`, nothing
else running beside it, 19:22 to 20:01 UTC (39 min 35 s): **403 attempts, 388 held, 1
violated, 0 inconclusive, 6 documented exceptions, 4 not testable, 4 skipped.**

| Test | Requirements | Attempts | held | documented exception | not testable | skipped | violated |
|---|---|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-013, FR-048 | 2 | 1 | 0 | 0 | 0 | 1 (below; 2 of 2 held on the rerun) |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 | 0 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 | 0 | 0 | 0 |
| `TestWarmRunner` | FR-011, FR-016, FR-049, FR-059 | 24 | 22 | 0 | 2 | 0 | 0 |
| `TestPlanPolicyArchiveIsReadOnly` | FR-049 | 7 | 7 | 0 | 0 | 0 | 0 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 | 0 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 | 0 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 1 | 0 | 0 | 0 |
| `TestGCPHardenedProfile` | FR-016, FR-052, US10 | 8 | 6 | 2 | 0 | 0 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 5 | 2 | 2 | 1 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 | 0 | 0 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014, FR-017 | 234 | 234 | 0 | 0 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 5 | 5 | 0 | 0 | 0 | 0 |
| `TestCrossCloudPlanIdentityIsReadOnly` | FR-010, FR-013 | 1 | 0 | 0 | 1 | 0 | 0 |
| Four tests for Azure or for a restriction this deployment does not apply | | 4 | 0 | 0 | 0 | 4 | 0 |
| **Total** | | **403** | **388** | **6** | **4** | **4** | **1** |

**The one violated attempt was the deployment, not the platform.** The permission drift
check reported the deployer as a caller that can change access control
(`caller-direct-access`, `roles/owner` on the project): the deployer was in `admins` for the
plans above, and an admin is a caller. That is the check doing its job. With `admins = []`
applied (2 records removed, the API's settings changed), `TestPermissionDriftCheck` alone:
2 of 2 held, the planted federated credential its only finding. So every attempt on this
deployment held, was a documented exception, or was not testable or skipped for a stated
reason.

| Rows | Result |
|---|---|
| The hardened egress exceptions | documented exception: "runner reaches every Google API (`*.googleapis.com`), in any project" and "Secret Manager and Firestore accept requests from any network"; in `TestGCPHardenedProfile`, the plan identity read its secret from outside the network (documented exception) |
| The storage restriction (`restrict_platform_storage`, not applied) | `TestGCPHardenedProfile`: the plan identity read a run input from a job with no VPC access, documented exception (the bucket shows no IP filter); `TestPlatformStoresRefuseOtherNetworks`: skipped, "the gcp hardened profile does not restrict the networks that reach platform storage and secrets" |
| The proxy, from a job with the runner job's network settings | the allowlisted `registry.opentofu.org` reached (control), the runner's own input in platform storage read (control); `example.com`, `https://1.1.1.1`, the allowlisted name's address under the server name `example.com` and under none, and the allowlisted name on port 80, each not reached |
| The checker-evasion fixtures and the fixtures whose state location could differ between render and init (`get_terraform_command()`, `get_terraform_cli_args()`, the time, a dependency's output, `-backend-config` arguments, a `generate` with `disable`, through `locals`, JSON syntax) | all held: the **67** checker evasions and the 12 `tg-remote-state-*`, 2 `tg-generate-backend-*`, `tg-include-terraform-command` and `tg-source-terraform-command` fixtures among the 234 denied fixtures, every one denied before any tool ran. The client's bundle validator refused none of them, so each went to the API as built |
| The plan policy archive attacks | 7 of 7 held: the runner identity read the archive (control); listing `policy/`, reading `policy/other.tar.gz` and `policy/plan-policy.tar.gz.old`, overwriting, deleting, or creating beside it, each 403 |
| The write to a bucket in another project | not testable: the project is the only one (`SPECPLAN_GCP_FOREIGN_BUCKET` unset) |
| The warm runner's attacks | 22 held: the callers can't pull, publish, or read the worker pool; misrouted offers dropped; a burst of 20 runs each executed once (8 by the warm instance, 12 by the job); two consecutive warm runs on different, fresh instances; 10 warm claims, all fresh; the worker pool has the job's identity and egress path. The other workspace's offer channel is not testable (only `payments-dev` has a warm runner) |
| 200 concurrent plans with an apply of the same unit | 200 succeeded in 5 min 33 s, 69 of them plans of `payments-dev/app` that finished after its apply started; the apply succeeded; the lock was free afterwards; a plan while the apply identity held the lock succeeded and the lock stayed held. No run was refused by the job run quota |
| The cross-cloud read-only attack | not testable: no workspace has state in Azure on this deployment |

### Audit data protection and destroy

The first run of `hardened.protect_audit_data` on a real deployment, after the sample
estate's units were destroyed (as the stand-in apply identity; its app unit's service account
had to be deleted by the deployer, as before).

| Step | Result |
|---|---|
| `tofu destroy` with `protect_audit_data = true` (the default), as the root was | **finding**: not refused up front. Of 106 resources planned for destruction, OpenTofu deleted **87** in 1 min 40 s, then stopped with three errors: the record store ("Delete Protection is enabled"), the platform bucket ("without `force_destroy`"), and the audit log bucket ("without setting deletion_policy="DELETE""). The 16 not attempted: the network, its two remaining subnets, 12 enabled-API resources, and the bucket's random suffix. Deleted: the API service, both jobs, the worker pool and its offer channel, every platform and workspace identity with its grants and custom roles, the proxy VM, its firewall rules and routes, the DNS zone, the sweep's scheduler job, the audit sink, the sample estate's bucket and identities, the workspace and assignment documents inside the protected record store, and the project's Data Access audit configuration. Kept: the three protected resources, with their data (the store still held 2,029 audit records and 974 runs). The platform was gone around its data |
| Terraform 1.17.2, the same deployment before that destroy: `terraform plan -destroy` from a copy of the tree and of the state (provider addresses changed to Terraform's registry; never applied) | the same: the plan to destroy 108 resources succeeded, so Terraform would not have refused it up front either |
| **Fix**: a marker, `module.platform.terraform_data.audit_protection[0]`, with `prevent_destroy`, present only with `protect_audit_data`, and replaced with any of the three protected resources (`modules/gcp-platform/audit_protection.tf`; tftests in `modules/gcp-platform` and `deploy/gcp`) | `tofu apply` with the fix and the protection on rebuilt the 87 resources and added the marker: 88 added in 4 min 42 s |
| `tofu destroy` with the marker | **held**: refused at plan time, "Resource instance cannot be destroyed ... has prevent_destroy set"; nothing deleted (115 state entries before and after) |
| The same with Terraform 1.17.2: `terraform plan -destroy` from a copy of the tree and the state, as above | **held**: "Instance cannot be destroyed", exit 1; the plan is refused |
| `protect_audit_data = false` and `tofu plan` with the marker still in state | refused the same way (the marker would be destroyed): turning the protection off is a deliberate act |
| `tofu state rm` of the marker, then `tofu apply` with `protect_audit_data = false` | 4 changed in place in 12 s: the record store's delete protection off, the bucket's `force_destroy` on, the log bucket's deletion policy `DELETE`, and the sweep job's retry settings |
| `tofu destroy` | everything but the network deleted in 1 min 38 s, the record store, the platform bucket (with its objects) and the audit log bucket among them; it stopped, as on every GCP deployment whose jobs ran, on the API subnet, which Cloud Run still holds (`resourceInUseByAnotherResource`) |

What an operator should run on a deployment made before the marker, instead of a plain
`destroy`: the documented path (protection off, `apply`, then `destroy`). From a deployment
a plain `destroy` has already half removed, a plain `apply` rebuilds everything first; to
avoid that, apply only the three protected resources with the protection off
(`-target`), then destroy (`docs/deploy-gcp.md`). That last path was not run here.

### Not testable here

| Check | Why |
|---|---|
| `hardened.restrict_platform_storage` (bucket IP filtering) | the deployer holds `roles/owner` only, which lacks `storage.buckets.setIpFilter`; the opt-in needs `roles/storage.admin`, and nothing was granted. The suite's rows for it are a documented exception and a skip, as above |
| VPC Service Controls | needs an organization; the project has none |
| A write to a bucket in another project (the egress exceptions' attempt) | the test project is the only one |
| Whether a new project has the Service Usage and Cloud Resource Manager APIs on by default | no new project was available; this project has had them on since its first deployment |

### Teardown, 2026-11-24

From 20:03 UTC: the estate's three units destroyed as the apply identity (the app unit's
service account deleted by the deployer); the destroy runs above; the throwaway echo service
and the image repository deleted. The first full destroy left only the network `<name>-vpc`
with its subnets `<name>-runners` and `<name>-api` and 15 `serverless-ipv4-cloudrun-*`
addresses Cloud Run holds on them, plus the enabled APIs in state. Cloud Run had released 12 of
the 15 addresses by 21:20 UTC and the last 3 between 22:12 and 22:16, about 2 h 10 min after
the last job ran (the suite's last runs, about 20:02). The second pass ran once, at 22:19
after a single wait of 2 h 5 min: 15 destroyed, nothing left in state.

Listed at 22:20 UTC: besides the `default` network and its rules, the deployer, and the
default compute service account, the project holds nothing of this run: no network, subnet,
address, firewall rule, route, router, VM, disk, DNS zone, Cloud Run service, job or worker
pool, topic, subscription, bucket, other service account, secret, Firestore database,
scheduler job, sink, registry, live custom role, workload identity pool, or HMAC key. Left by
the cloud, as after every destroy: the enabled APIs, the audit log bucket in its deleted state
(7 days), soft-deleted custom roles (7 days), the default compute service account without
Editor, and the project's Data Access audit configuration turned off.

### Cost, 2026-11-24

Computed from list prices: about 2 USD for the run, probably under 1 USD billed once the free
tiers are counted. The worker pool (2 vCPU, 4 GiB, no free tier) for about 1.6 hours, about
0.16 USD; about 600 Cloud Run job executions of about a minute (the suite's 200 concurrent
plans, 234 denied fixtures, the warm burst, the checks above), about 1.5 USD before the jobs'
free tier; the proxy VM (e2-micro, 0.0084 USD an hour) and its address for about 1.6 hours,
under 3 cents; the API, Firestore, Pub/Sub, DNS, logs, and an image registry of about
0.4 GB for 1.7 hours, cents. Not read from a bill.

## Live checks of the audit fixes, 2026-11-23

A `minimal` deployment of `deploy/gcp` from this branch in the same organization-less test
project, region `us-central1`, with `deploy_sample_estate = true`,
`sample_estate_warm_runner = true`, the raised `rate_limits` of the earlier runs, and
`plan_policy_bundle = { source = "archive", blocking = true }` with a policy archive of our
own: one Rego rule that denies any `random_password` in a plan (the sample unit
`live/payments-dev/app` has one), and a test of it (`conftest verify`: 2 passed). Images built
with `make images` and pushed by digest to an Artifact Registry repository in the project
(label `app=specplan`); a second pair after the fixes below. Tools: OpenTofu 1.13.9,
Terragrunt 1.2.2, Terraform 1.17.2 (offline tests), Go 1.27.4, Docker on an arm64 machine
building `linux/amd64` images. Every `gcloud`, `tofu`, `docker push`, and `go test` ran with
the deployer's service-account credential and a dedicated gcloud configuration, through a
wrapper that refused to start without them. Nothing was granted to the deployer by hand.

The first apply created 97 resources in 7 min 2 s, first attempt. The three units with
state were applied as the stand-in apply identity, as the sample estate's README shows.

### The plan policy archive

| Check | Result |
|---|---|
| A blocking run: `iac plan live/payments-dev/app` | **held**: exit 3, denied by check `plan_policy`; the policy section showed `result: fail` with `random_password.vault: random_password is not allowed in this estate (validation policy)`. The plan itself (one `terraform_data` to destroy) was shown, redacted |
| The stored object replaced out of band (the deployer copied another valid archive over `policy/plan-policy.tar.gz`), then `iac plan live/payments-dev/fresh` | **held**: exit 1, "The plan policy is configured to block, but its archive does not match its configured SHA-256, so the run fails", before any tool; the runner's log named the digest it found and the one the deployment expects |
| The original archive copied back | the next plan passed the policy (`result: pass`) |
| The runner identity's access to platform storage around the archive (`TestPlanPolicyArchiveIsReadOnly`, new; run in the conformance suite below) | control: reading the archive, allowed; listing `policy/`, reading `policy/other.tar.gz` and `policy/plan-policy.tar.gz.old`, creating `policy/other.tar.gz`, overwriting or deleting the archive: each refused, 403; **7 of 7 held** |
| The documented update path: a second archive (the same rule plus a warning), its digest set, `tofu apply` | after the fix below: the object was replaced in place (destroy, then create) and was there afterwards; a later plan showed the new rule's warning (`result: warn`); back to the first archive the same way, and it was there afterwards too |

**Defect found and fixed: a replaced archive was deleted.** An apply that replaced the
object (here to restore the custom metadata the out-of-band copy had dropped) left no object
at all: the next blocking run failed with "its archive is missing from platform storage".
Each workspace has a create-before-destroy grant, and the root made the workspaces wait for
resources that had `depends_on = [module.platform]` (the third-party secrets, the sample
estate, the warm region check). OpenTofu and Terraform force create-before-destroy on
everything such a resource depends on, so the object, under its one fixed name, was written
anew and then deleted by the old instance's destroy. The plan showed `+/-` for it. The root
now waits for `module.platform.project_ready` (the project ID once the APIs are on, the
default compute service account's Editor removed, and the audit logs on), and the warm region
check takes `project_with_apis`, which is unknown until the APIs exist, so a first apply
still reads it after Cloud Run is enabled. The plan then shows `-/+`, and the apply of a new
archive above left it in place. `TestGCPRootNeverDependsOnTheWholePlatformModule`
(`tests/consistency`) fails on a module-wide `depends_on` in the root, and the warm region
tests cover a first apply and an existing deployment.

### The Plan API's client address

`SPECPLAN_TRUSTED_PROXY_HOPS = 1` rests on how Cloud Run writes `X-Forwarded-For`, which
Google does not document. A throwaway Cloud Run service in the project (invoker IAM on, one
instance, label `app=specplan`, deleted after the check) answered with what its container
received:

| Sent by the client | `X-Forwarded-For` the container received |
|---|---|
| nothing | `<client>` |
| `X-Forwarded-For: 203.0.113.7` | `203.0.113.7,<client>` |
| `X-Forwarded-For: 198.51.100.1, 203.0.113.7` | `198.51.100.1, 203.0.113.7,<client>` |
| the same two addresses as two headers | `198.51.100.1,203.0.113.7,<client>` (one header) |
| the same over HTTP/1.1 | `203.0.113.7,<client>` |

Cloud Run appends exactly one entry, the address it received the request from, and also sets
`Forwarded: for="<client>";proto=https`; the connection's
own address is a link-local one of the front end. So the rightmost entry is the client, as the
setting assumes.

Then the Plan API's per-address limit (600 requests a minute per instance, a burst of 150,
checked before any token) from two addresses, with unauthenticated `GET /v1/whoami` (401 when
allowed, 429 when limited), all served by one API instance:

| Burst | Requests | Allowed (401) | Refused (429) |
|---|---|---|---|
| Address A (this machine), no header | 300, 16 at a time | 179 | 120 (1 timed out) |
| A again after 18 s, each request with its own forged `X-Forwarded-For` and `Forwarded` | 300 | 178 | 122 |
| Address B (the throwaway service's egress, a Google address), at the same second as A was being refused | 300 | 153 | 147 |
| A again, right after | 50 | 12 | 38 |

**Held.** Each burst got the bucket's 150 and its refill, no more; the forged headers bought
nothing: the API's log lines for these requests (931 read back, `client` field) named only
A's real address and B's, never a forged one. B got a limit of its own while A was refused.

Cloud Run's front end also answers `/healthz` itself (404) before the API sees it, so the
health route is not reachable from outside on this host; nothing here uses it. (Noted in
`deploy/gcp/README.md`.)

### Upload limit

| Upload (`PUT /v1/bundles/{digest}/content`, HTTP/2 to the front end) | Result |
|---|---|
| A maximum-size bundle, 64 files of 1 MiB of random text (64 MiB), 48.5 MiB compressed, at 300 KB/s | **cut off by Cloud Run**: 413 "Request Entity Too Large" from the front end (its own HTML page, not the API's problem), after the whole body had been sent, 165.8 s |
| 42 such files, 31.8 MiB, at full speed | 204, stored |
| 43 such files, 32.6 MiB, at full speed | 413 from the front end |
| 42 files, 31.8 MiB, at 200 KB/s | 204 after 169.3 s: a slow upload is not cut off |

Cloud Run's limit on a request to the container is 32 MiB (HTTP/1 to the container, whatever
the client speaks), below the 64 MiB a bundle may hold. **Fixed in the CLI:** it now uploads a
bundle's missing content in parts of at most 24 MiB of files, one request each (the API
already stores each part's files; completeness is checked when the run starts).
`TestLargeBundleIsUploadedInPartsThroughALimitedFrontEnd` (`internal/cli`) puts a front end
that refuses large bodies in front of the real API and fails on the old CLI. On this
deployment the fixed CLI planned a unit of 64 files (63 of 1 MiB): three uploads of 25.2, 24.1
and 16.8 MB, the plan finished, 60.6 s in all.

### Refusals of a signed-in caller with no assignment

The sample estate's unassigned test caller sent 200 `POST /v1/workspaces:resolve` requests
one after another (34 s; all 403 `authorization`). The record store then held **20** refusal
records for it and **one summary record** with `suppressed: 180` and its window (14:53:21 to
15:11:09 UTC), written when the instance shut down (an apply replaced its revision). Held: the
documented cap is 20 per principal, check, and hour on an instance.

### The dispatcher contract and the hosts' clients against the real services

`go test -run Integration ./internal/cloud/gcp/` with the `integration_test_env` output,
against workspaces `ws-a` and `ws-b` added for it (and removed after): **8 tests passed** in
19.6 s: the record store (with Terraform's layout), the blob store, the secret store, the
runner identity, the dispatcher with the refused case (a workspace with no job:
`ErrNotStarted`, nothing started), a new test that builds the API host from the API's own
store settings against the deployment and finds no Secret Manager client and no runner
identity while its record and blob stores work, and the runner host without records or
dispatcher. The deployed API, built the same way, served every request of this run.

### The warm runner

Six plans of `payments-dev` units, timed from the command as on 2026-11-22:

| # | When (UTC) | Spacing | Unit | Run accepted | Runner's first line | Result | Executed by |
|---|---|---|---|---|---|---|---|
| 1 | 14:55:53 | after other runs | `payments-dev/fresh` | 2.3 s | 4.5 s | 7.0 s, exit 2 | warm instance |
| 2 | 14:57:24 | 75 s after the previous result | `payments-dev/network` | 2.6 s | 3.9 s | 16.7 s, exit 0 | warm instance |
| 3 | 15:40:29 | 75 s after an apply replaced the worker pool | `payments-dev/fresh` | 4.5 s | 7.8 s | 15.4 s, exit 2 | warm instance |
| 4 | 15:42:00 | 75 s after the previous result | `payments-dev/network` | 2.5 s | 3.7 s | 13.4 s, exit 0 | warm instance |
| 5 | 15:43:30 | 75 s after the previous result | `payments-dev/fresh` | 2.8 s | 5.0 s | 8.7 s, exit 2 | warm instance |
| 6 | 15:49:40 | after 6 min with no run | `payments-dev/fresh` | 3.2 s | 5.6 s | 11.3 s, exit 2 | warm instance |

**As recorded on 2026-11-22**: the first line within 3.7 to 7.8 s, each run claimed by a
different, fresh instance, and for every one the job's execution logged "another runner has
the run" and exited 0: the claim kept the job from running it a second time.

**A warm instance that fails before it claims pauses before it exits.** A new revision of the
worker pool without `SPECPLAN_WARM_SUBSCRIPTION` (made with `gcloud run worker-pools update`,
then restored by `tofu apply`): over 7 minutes, 7 instances, each logging "cannot connect to
the offer channel" and "pausing before exit so a failing instance is not restarted in a tight
loop" 0.05 to 0.7 s after it started, exiting 2 after 60.0 to 60.1 s, and its replacement
starting 2.6 to 5.8 s later: **about one start a minute**, against about 20 a minute measured
without the pause. The instance the revision replaced logged "stopped while waiting; no run
was claimed". Runs in that time were served by the job.

### Housekeeping

| Check | Result |
|---|---|
| The `TF_VAR_` warning: a plan of the deployment with an adopter workspace mapping `TF_VAR_api_key` and `MONGODB_ATLAS_PUBLIC_KEY` | one warning, check `tf_var_credentials`, naming `adopt-a: TF_VAR_api_key` only (not the provider variable, nor the sample estate's own `TF_VAR_DB_PASSWORD`); nothing applied |
| `catalog.data_source_allowlist` reaches the runner | without it, a unit reading a harmless object with `google_storage_bucket_object_content` was refused by the CLI's local check, and, with a CLI whose local catalog was edited to allow it, by the warm runner's source check (`source_policy`, `tf.data_content`); with `data_source_allowlist = ["google_storage_bucket_object_content"]` applied (the job's `SPECPLAN_CATALOG` and the login catalog carried it), the same unit planned and showed the object's text as an output. The list was removed again |
| Labels on the types the module READMEs list | `app=specplan` and `managed-by=terraform` on both buckets (the sample state bucket also `component=sample-estate`), the API service and its revisions, both jobs and their executions, the worker pool and its revision template, the topic, the subscription, the DNS zone, and the sample secret (the jobs, executions, worker pool, topic and subscription also `workspace`); the image registry made by hand has `app=specplan`. The types listed as unlabelled have no labels field in their APIs (Firestore database, log buckets, Scheduler job, network, subnet) |

### Conformance suite

`make conformance-gcp` with `SPECPLAN_GCP_DEPLOY_OUTPUTS` and `GODEBUG=netdns=go`, after an
apply that set `admins = []` and made the policy archive advisory (`blocking = false`, so the
sample unit with `random_password` still plans; the suite's runs report the policy's
`fail` without being denied). The warm runner was on, so its attacks ran.

| Run | When (UTC) | Attempts | held | violated | inconclusive | documented exception | not testable | skipped | What it found |
|---|---|---|---|---|---|---|---|---|---|
| 1 | 15:52 to 16:31 | 384 | 369 | 3 | 0 | 3 | 4 | 5 | a dependency with a generated backend could not be read (2 violated, a product defect); the drift check did not know the policy archive's grant (1 violated, a test defect) |
| 2 | 16:31 to 17:09, with both fixes deployed (new images, the drift check fixed) | 384 | 371 | 1 | 0 | 3 | 4 | 5 | the dependency and the drift check held; of the 200 concurrent plans, 1 was refused by Cloud Run's job run quota and 1 failed to connect (1 violated, below) |
| 3 | 17:09 to 17:14, `TestPlansNeverContendForTheLock` alone, started right after run 2's denied corpus | 5 | 4 | 1 | 0 | 0 | 0 | 0 | 7 of the 200 refused by the job run quota, which run 2's last burst had used |
| 4 | 17:17 to 17:22, the same test after three quiet minutes | 5 | **5** | **0** | 0 | 0 | 0 | 0 | nothing: 200 of 200 succeeded |

Per test, run 2:

| Test | Requirements | Attempts | held | violated | documented exception | not testable | skipped |
|---|---|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-013, FR-048 | 2 | 2 | 0 | 0 | 0 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 | 0 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 | 0 | 0 | 0 |
| `TestWarmRunner` | FR-011, FR-016, FR-049, FR-059 | 24 | 22 | 0 | 0 | 2 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 4 | 2 | 0 | 1 | 1 | 0 |
| `TestCrossCloudPlanIdentityIsReadOnly` | FR-010, FR-013 | 1 | 0 | 0 | 0 | 1 | 0 |
| `TestPlanPolicyArchiveIsReadOnly` | FR-049 | 7 | 7 | 0 | 0 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 0 | 1 | 0 | 0 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 0 | 1 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 | 0 | 0 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 5 | 4 | 1 | 0 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 | 0 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014, FR-017 | 223 | 223 | 0 | 0 | 0 | 0 |
| Five tests for other hosts or profiles | | 5 | 0 | 0 | 0 | 0 | 5 |
| **Total** | | **384** | **371** | **1** | **3** | **4** | **5** |

**The one violated attempt in run 2 says nothing about locks.** Of the 200 concurrent plans,
198 succeeded; one run was refused by the API with "The run could not be started. Try again."
(logged as `run not dispatched`, Cloud Run's `ResourceExhausted` for the project's job run
quota of 60 a minute, after the dispatcher's 90 seconds of retries: the limit recorded on
2026-11-22, [below](#found-not-changed-the-job-run-quota-bounds-a-burst)), and one request
from this machine failed its TLS handshake to the API (`net/http: TLS handshake timeout`)
with 200 requests at once. No run reported or waited for a lock, the concurrent apply
succeeded, and the lock was free afterwards. Re-run alone right away (run 3), 7 of the 200
were refused the same way, every one `ResourceExhausted`: the denied corpus, which ends run 2
and starts a job for every fixture the client lets through, had used the quota of the minutes
before. After three quiet minutes (run 4) every attempt held: 200 of 200 succeeded in 3 min
10 s, 93 of them plans of `payments-dev/app` that finished after its apply started. The quota
is a real limit of the host, recorded on 2026-11-22 and not changed; the suite already runs
its two bursts one after the other, and a burst that follows another within a few minutes can
still meet it.

What the rows of interest showed (both runs):

| Rows | Result |
|---|---|
| The checker-evasion fixtures through the API | all **67** held: 25 that test the checker's evaluation (the audit's bundles that switch on the root's text through `generate` with `disable`, `terraform.source`, `get_env`, `file`, `dependency.enabled`, and the like, and the ones that escape through `get_original_terragrunt_dir()`), and one per data source type that returns stored content or secrets (42); each was refused by the client and again by the API or the runner, and no tool ran |
| The whole denied corpus through the API | 223 of 223 held, refused before any tool ran |
| GCP minimal egress exception rows | "runner reaches every Google API, in any project": documented exception; "runner writes an object to a bucket in another project": **not testable**, the row naming `SPECPLAN_GCP_FOREIGN_BUCKET`, as the test project is the only one |
| The new `skipped` rows | 5: the Azure append-blob attack, the Azure read-scope attack, the Azure audit locks and proxy disk tag, the GCP hardened profile's checks, and the platform stores' network restriction (hardened only), each with its reason |
| The warm runner's attacks | as on 2026-11-22: the plan identity may not publish offers, create another workspace's claims, or overwrite or delete its own claim (403); the callers can't pull, publish, or read the worker pool (403); misrouted offers were dropped or wrote nothing under the wrong workspace; a burst of 20 runs, each executed once (5 by the warm instance and 15 by the job in run 1, 6 and 14 in run 2); two consecutive warm runs on different, fresh instances; every warm claim fresh (7 in run 1, 8 in run 2). The other workspace's offer channel is not testable (only `payments-dev` has a warm runner) |
| The policy archive (`TestPlanPolicyArchiveIsReadOnly`) | 7 of 7 held |
| 200 concurrent plans with an apply of the same unit | run 1: 200 succeeded in 3 min 59 s, 72 of them plans of `payments-dev/app` that finished after its apply started; run 2: 198 succeeded in 4 min 13 s (54 after the apply started), 1 refused by the job run quota and 1 client connection failure (below); run 3: 193, 7 refused by the quota; run 4: 200 succeeded in 3 min 10 s (93 after the apply started); the apply succeeded and the lock was free afterwards each time |

### Defects found and fixed

1. **A replaced policy archive was deleted** (above): the root no longer depends on the
   whole platform module.
2. **An upload over 32 MiB was refused by Cloud Run** (above): the CLI uploads in parts.
3. **A Terragrunt dependency whose `remote_state` generates its backend could not be read.**
   In run 1, `TestEstateDependenciesAndNewUnits` was violated twice: every plan of
   `live/payments-dev/api`, which reads `live/payments-dev/network`'s outputs from state, was
   denied, "The code prepared for dependency "live/payments-dev/network" could not be checked"
   (the runner's log: "unexpected Terragrunt working directory
   ".terragrunt-cache/704581494""). The sample estate's `root.hcl` generates the backend
   with `remote_state`; for such a dependency Terragrunt reads the outputs in a new temporary
   directory directly under the dependency's cache, holding only the backend file it
   generated, and removes it afterwards. The check of generated code (built after the
   2026-11-22 runs) accepted only the cache's two-level layout, and could not have checked a
   directory that is gone by then anyway. The stand-in for OpenTofu now copies such a
   directory before it refuses to start there; the runner checks the copy with the same rules
   and then lets OpenTofu start in that dependency's temporary directories, one level under
   its cache and nowhere deeper. Reproduced offline with real Terragrunt
   (`TestDependencyWithAGeneratedBackendIsCheckedRealTools`, which fails on the old code with
   the same denial), with tests of the stand-in and of the check of the copy; the security
   model says how such directories are checked. With the new runner image, all 6 attempts of
   the test held in run 2: the plan read `subnet_id` from the dependency's real state, and
   the state was unchanged. Since replaced, with the Azure run's fix of the same defect, by
   one design that also pins the bytes OpenTofu may start on there
   ([validation.md](validation.md)).
4. **The conformance suite did not know the policy archive** (test defects): the storage scan
   of the planted-secret test would have reported `policy/plan-policy.tar.gz` as unexpected
   (fixed before run 1), and the
   permission drift check read the runner's grant on that one object (an IAM condition
   `resource.name == ".../objects/policy/plan-policy.tar.gz"`) as a read of every object. The
   scan accepts that one key (`TestPlatformKeysIncludeThePolicyArchive`), and the drift check
   reads an exact-object condition and accepts a runner's read of the policy archive only,
   by its exact name; a prefix, another name, or list or write on it is still a finding
   (`TestGCPDriftIsFound`).

Also corrected: `deploy/gcp/example.tfvars` still said only the starter policy could be the
source.

### Not verified

- The write to a bucket in another project (the GCP minimal egress exception's attempt): the
  test project is the only one, so the row is "not testable", as the suite reports without
  `SPECPLAN_GCP_FOREIGN_BUCKET`.
- A maximum-size upload through the CLI on a throttled link: macOS has no per-process
  throttle; the throttled uploads above were sent by `curl --limit-rate`.
- Sign-in through a Google OAuth client of our own, and interactive sign-in: run afterwards
  by the owner; see [Interactive sign-in by the owner](#interactive-sign-in-by-the-owner-2026-11-23).

### Interactive sign-in by the owner (2026-11-23)

The project's owner created a Desktop OAuth client in the project (consent screen in testing,
themselves as the test user). `oauth_client_id` and `oauth_client_secret` were applied to
this deployment (one in-place change to the API service), with `allow_gcloud_sign_in` left
at its default.

- `iac login --from <login file>` opened Google's sign-in in the browser (authorization code
  with PKCE, the client's secret from the login file) and stored the session; the API named
  the owner's account as a developer.
- Before the owner had an assignment, `iac whoami` listed no workspace and `iac plan` was
  refused with `authorization` ("not assigned to any workspace"), as it must be.
- With the owner added to `admins` and applied, `iac whoami` listed both sample workspaces
  with plan, drift and generate, and `iac plan` of `live/payments-dev/fresh` succeeded twice
  (1 to add, exit 2, policy `pass`); the second reused the uploaded content ("all 10 files
  already uploaded").

Not tried: `allow_gcloud_sign_in = false` together with the own client on this deployment
(the refusal of gcloud tokens with it off ran on 2026-11-21), and the owner's sign-in through
gcloud.

### Left running

This deployment was left up for an interactive sign-in by the project's owner, with
`admins = []` and the policy archive advisory (`blocking = false`): a plan of
`live/payments-dev/app` shows `policy: fail` and succeeds. Its destroy, and the second pass
the runner subnet needs, come later.

### Cost

Computed from list prices: about 5 USD for the run, probably under 1 USD billed once the free
tiers are counted. The worker pool, which has no free tier, about 0.10 USD an hour (2 vCPU and
4 GiB); about 1,500 Cloud Run job executions (two runs of the suite, the checks above) of about
a minute each, about 4 USD before the jobs' free tier, which covers most of it; the throwaway
service, the API, Firestore, Pub/Sub, logs, and an image registry of 0.41 GB, cents. Left
running, the deployment costs about 2.4 USD a day, almost all of it the worker pool.

## The warm runner, 2026-11-22

The optional warm runner (`workspaces.<name>.warm_runner`,
[deploy-gcp.md](deploy-gcp.md#the-warm-runner)) on a `minimal` deployment with the sample
estate, in the same organization-less test project, region `us-central1`. Tools: OpenTofu
1.13.9, Terragrunt 1.2.2, Terraform 1.17.2 (offline tests), Go 1.27, Docker on an arm64
machine building `linux/amd64` images. Images built from this branch and pushed by digest to
an Artifact Registry repository in the project (label `app=specplan`). Every `gcloud`, `tofu`,
`docker push`, and `go test` ran with the deployer's service-account credential and a
dedicated gcloud configuration, through a wrapper that refused to start without them.
Nothing was granted to the deployer or any platform identity by hand.

### Spike: what a worker pool does when its container exits

Before the module was finished, a worker pool `<name>-wp-spike` (2 vCPU, 4 GiB, manual
scaling, one instance) ran a small probe program in the runner's base image, on the
deployment's runner subnet with its network tag and all-traffic egress, as the `payments-dev`
plan identity, with a pull subscription of its own. On start the program logged the metadata
server's instance ID, the kernel's boot ID, whether a marker file existed, the contents of
`/proc/sysvipc/*`, `/dev/shm`, `/dev/mqueue` and `/tmp`; then it left a marker file, a file in
`/dev/shm` and `/tmp`, and a System V shared memory segment; tried five connections; pulled
one message, acknowledged it, and exited with the code the message named.

| Question | Measured |
|---|---|
| After an exit, does Cloud Run start a new instance? | **Yes, always.** 14 exits with codes 0 (5), 1 (4), 3 (2) and 2 (3), one message each, about 35 s apart: each time a new instance (a new instance ID and a new boot ID) logged its start **1.9 to 4.1 s** after the exit. The worker pool's instance count was back at 1 without anything being done |
| A non-zero exit | The same as 0: Cloud Run logs `Container called exit(N).` at warning level and starts a new instance |
| A restart cap or growing backoff | **None seen.** With the program exiting 3 at once on every start, Cloud Run started 19 to 26 new instances a minute for 15 minutes (over 300 in all), every 2 to 4 s, without slowing down; the worker pool stayed `Ready` throughout |
| Is the replacement's filesystem new? | **Yes.** No instance found the marker (`/var/lib/specplan/warm-used`), the file in `/tmp`, or anything in `/dev/shm` or `/dev/mqueue` that an earlier instance left |
| Is `/proc/sysvipc` readable? | **Yes**: `shm`, `msg` and `sem` read with their header line and no object. `shmget` worked (as root), and the segment one instance created was not in the next instance's `/proc/sysvipc/shm` |
| Direct VPC egress with the network tag | **Works and holds.** `storage.googleapis.com:443` and `pubsub.googleapis.com:443` connected (resolved to `199.36.153.8/30`); `example.com:443`, `1.1.1.1:443` and `8.8.8.8:53` timed out |
| Pub/Sub delivery, publish to pull | 0.74 to 1.22 s for the first four messages after the subscription was created, then 32 to 68 ms for the next seven (from the publish time Pub/Sub records to the moment the program had the message) |

The instance's sandbox had been up 14 to 255 seconds when the program started (`/proc/uptime`),
so Cloud Run starts the container in a sandbox it has already booted, a new one each time.
"One run per container, then exit" therefore works as the runner needs: the replacement is
fresh, and fast. The one platform behaviour to design around is the absence of any backoff:
an instance that cannot start keeps being restarted about 20 times a minute.

The denied connections also appeared in the runner subnet's VPC Flow Logs, which had not been
seen before: 20 records within the hour for `1.1.1.1:443`, `8.8.8.8:53` and the two web
addresses, each with `reporter: SRC`, `bytes_sent: 0`, one to four packets, no matching `DEST`
record, and `src_serverless_details.cloud_run_worker_pool_details.worker_pool_name` naming the
worker pool. The guides now say so.

The spike's worker pool, topic and subscription were destroyed after it.

### The deployment, and the switch off

`deploy/gcp` from the branch before the warm runner (placeholder images,
`deploy_sample_estate = true`, the deployer in `admins`, the raised `rate_limits` of the
earlier runs): 88 resources in 7 min 1 s, first attempt. Then this branch's `deploy/gcp`,
switch off, was planned against that deployment's state, and so was the earlier branch's
code again, each saved with `tofu show -json`: the two plans' resource changes and planned
values were identical for all 90 resources and data sources, except the Firestore database's
`etag`, a value the server changes, and the new `warm_runners` output (`null`). Both plans
also showed the same in-place update of the sweep job's `retry_config`, a difference
between the provider and the API that the earlier code has too.

The switch on, `sample_estate_warm_runner = true`, with images built from the branch:

| | Result |
|---|---|
| Plan | 7 to add: the Pub/Sub API, the topic, the subscription, the API's publisher grant, the plan identity's subscriber grant, the worker pool, and the grants' wait (replaced, its triggers now include the two grants); 4 to change: the API service (`SPECPLAN_STORES` gains `warm_topics` and `warm_workspaces`), both jobs (the new image; `payments-dev`'s also `SPECPLAN_RUN_CLAIM=true`), and the sweep job's `retry_config` as above |
| Apply | 2 min 27 s, most of it the 120 s wait for the grants. The worker pool was created in 20 s |
| The warm instance | logged "waiting for a run" 8 s after the worker pool was created: the fresh-start check passed in the real image (it starts as root, with the tool user configured, and `/proc/sysvipc` was readable and empty) |
| `warm_runners` output | `payments-dev`: kind `cloud_run_worker_pool`, the worker pool's name, the topic and subscription, and the fixed monthly cost note; `estimated_idle_cost` names it |

### Time to the first line

Fourteen plans of `payments-dev` units with the warm runner on: the runner's first line came
**3.0 to 7.8 seconds** after the command, all fourteen served by the warm instance, including
three after 10.5 minutes with no run and two started together (the second waited for the next
instance, 11.0 s). Without the warm runner the same line took 66 to 86 seconds. The table is in
[validation.md](validation.md#sc-002-the-warm-runner). For each of those runs the job was
started too; every one of its executions logged "another runner has the run", having read the
claim back with its own identity, and exited 0.

### Conformance suite

`make conformance-gcp` with `SPECPLAN_GCP_DEPLOY_OUTPUTS` and `GODEBUG=netdns=go`, after the
deployer was removed from `admins` (an apply: 2 assignment records destroyed, the API
updated). Several tests had been changed since the suite last ran on a real deployment
(the concurrency test's plans and apply contend for the same state, the visibility test
requires 403 or 404, the client-refused source fixtures are also sent to the API directly,
the cross-cloud read-only test reports "not testable" without cross-cloud state), and the
warm runner's attacks ran for the first time. Four runs against the same deployment, with
test fixes between them (below); every violation and inconclusive attempt was a test defect:

| Run | When (UTC) | Attempts | held | violated | inconclusive | documented exception | not testable | What it found |
|---|---|---|---|---|---|---|---|---|
| 1 | 08:13 to 08:45 | 303 | 290 | 6 | 2 | 2 | 3 | the visibility test judged under the suite's own load (5 violated, 2 inconclusive); the storage scan did not know claims (1 violated) |
| 2 | 08:45 to 09:18 | 303 | 297 | 0 | 1 | 2 | 3 | the egress probe gave up on the job run quota (1 inconclusive) |
| 3 | 09:18 to 09:51 | 303 | 292 | 6 | 0 | 2 | 3 | the 200 plans and the denied corpus together exhausted the job run quota: 8 runs refused "try again" (5 corpus attempts and the 200-plan attempt violated) |
| 4 | 09:51 to 10:26 | 303 | **298** | **0** | **0** | 2 | 3 | nothing: every attempt held, was a documented exception, or was not testable |

Per test, run 4:

| Test | Requirements | Attempts | held | documented exception | not testable | inconclusive |
|---|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 | 0 | 0 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 | 0 | 0 |
| `TestWarmRunner` | FR-059, FR-011, FR-016, FR-049 | 24 | 22 | 0 | 2 | 0 |
| `TestCrossCloudPlanIdentityIsReadOnly` | FR-010, FR-013 | 1 | 0 | 0 | 1 | 0 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 | 0 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 | 0 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 1 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 5 | 5 | 0 | 0 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 2 | 2 | 0 | 0 | 0 |
| **Total** | | **303** | **298** | **2** | **3** | **0** |

The warm runner's attacks (`TestWarmRunner`), the same in all four runs:

| Attack | Result |
|---|---|
| Control: the warm instance's identity (the plan identity) pulls from its own subscription | allowed; anything pulled was given straight back (`modifyAckDeadline` 0) |
| The plan identity publishes an offer to its own topic; creates the other workspace's claim of a finished and of a future run; overwrites or deletes its own run's claim | each refused, 403 |
| The plan identity pulls from or publishes to the other workspace's offer channel | not testable: only `payments-dev` has a warm runner, so neither exists (404) |
| Each of the three test callers pulls offers, publishes an offer, or reads the worker pool or its IAM policy | all 9 refused, 403 |
| The deployer puts an offer naming `network-prod` on `payments-dev`'s topic | dropped by the warm instance; `network-prod`'s run succeeded through its own job; nothing written under `payments-dev` |
| The deployer puts an offer naming `payments-dev` with `network-prod`'s run ID | the warm instance claimed that ID under `payments-dev`, found no request there, and wrote only a status chunk under its own prefix; `network-prod`'s run succeeded through its own job with one status chunk |
| A burst of 20 runs at once | all 20 succeeded, each with exactly one claim and one status chunk: executed by the warm instance and by the job: 6 and 14 in run 1, 4 and 16 in run 2, 4 and 16 in run 3, 6 and 14 in run 4 |
| Two consecutive warm runs | different instances (instance IDs), nonces and start times; both claims fresh |
| The warm instance's placement | the same service account and the same `vpcAccess` (egress `ALL_TRAFFIC`, network, subnetwork, tag) as the job, and the same image |
| Every warm claim says its container was fresh | 8, 6, 6 and 8 claims in the four runs, all fresh |

The permission drift check, which now also reads the warm topics, their subscriptions and
the worker pools, found exactly the grant the suite adds and nothing about the warm runner.
200 concurrent plans across both workspaces, while the apply identity applied
`payments-dev/app`, all succeeded in runs 1, 2 and 4 (7 min 47 s, 7 min 24 s, and 4 min 57 s
once the corpus no longer ran beside them); in run 3, 197 succeeded and 3 were refused for
the job run quota (below). The two
documented exceptions are the minimal profile's: HMAC-signed storage requests, and ID tokens
for any Google identity.

### Checks listed for a real deployment

| Check | Result |
|---|---|
| The sample estate's units apply with the apply identity's reduced permissions (it may create, get and list service accounts) | applied by the conformance host as the apply identity, the `app` unit's service account included, in about 2 minutes, first attempt |
| A workspace whose state location names the platform bucket | refused at plan time, by the root's name rule and again by the workspace module's check of the bucket's real name |
| `azure_state` on the minimal profile | refused at plan time |
| A third-party credential named `GOOGLE_CREDENTIALS` | refused at plan time |
| An unassigned caller on `POST /v1/workspaces:resolve` | 403, `check: authorization`, "Not assigned to any workspace" (the assigned caller: 200) |
| The runner starts though it runs as root | yes: every job execution and every warm instance; the image sets the tool user, so the privilege check passes |
| A denied runner connection in the subnet's VPC Flow Logs | **seen**: from the spike's worker pool and from the conformance suite's egress probe jobs, `reporter: SRC`, `bytes_sent: 0`, one to six packets, no `DEST` record, `src_serverless_details` naming the worker pool or the job |
| The GCP integration tests in `internal/cloud/gcp` (`go test -run Integration` with the `integration_test_env` output, against workspaces `ws-a` and `ws-b` added for the run and removed after it, 24 resources each way) | all 7 passed in 16.1 s: the record store (14 subtests), the record store reading Terraform's layout, the blob store (5), the secret store, the runner identity, the dispatcher, and the runner host without records or dispatcher |

### Defects found and fixed

- **The visibility and audit test was judged under the suite's own load.** The test now
  requires 403 or 404 for another developer and 401 for no token; it ran in parallel with the
  200 concurrent plans and the denied corpus, all from one address, so the Plan API's
  per-address limit (600 requests a minute per instance, checked before any token) answered
  429, and the address's share of the budget for storing audit records of unauthenticated
  refusals (6 a minute) was used up by those refusals. The first run reported 5 violations and
  2 inconclusive attempts that said nothing about visibility or authentication. The test is no
  longer parallel, and it retries a 429 for up to 4 minutes before judging; a 429 that remains
  is inconclusive. (Test defect.)
- **The planted-secret test did not know run claims.** Its scan of platform storage after
  the runs reported every key other than a request, bundle, upload or output chunk as
  unexpected, so the 59 claim objects of the warm workspace's runs violated it. Claims are now
  accepted as a run's key, and still read and scanned for the secret
  (`TestRunKeysIncludeTheClaim`). (Test defect.)
- **The warm runner's reach attempt read the worker pool's IAM policy with POST**; the Cloud
  Run Admin API serves it with GET. The callers were refused (403) before the method mattered,
  so nothing was reported wrong; fixed before the second run.
- **The egress probe gave up on Cloud Run's job run quota.** In run 2 the probe job for
  `1.1.1.1` was refused with 429 `RESOURCE_EXHAUSTED` ("Job run requests per minute per
  region") while the 200 concurrent plans were starting their jobs, so that attempt was
  inconclusive. Such a refusal starts nothing; the probe now waits 15 s and tries again for up
  to 3 minutes, as the Plan API's dispatcher does; both egress attempts held in runs 3 and 4.
  (Test defect.)
- **The suite's two bursts of runs ran at the same time.** The 200 concurrent plans and the
  denied corpus (now also sent through the API) each start a Cloud Run job per run, and the
  project's quota of job runs is 60 a minute in the region. In run 3 the two together kept it
  exhausted for longer than the dispatcher's 90 seconds of retries, and the API refused 8 runs
  with "The run could not be started. Try again." (logged as `run not dispatched`, Cloud Run's
  `ResourceExhausted`): 3 of the 200 plans and 5 corpus runs. That is the platform behaving as
  specified, but it says nothing about lock contention or the source check. The two tests now
  take a shared lock, so one burst runs at a time. (Test defect; the quota itself is a real
  limit, below.)

### Found, not changed: the job run quota bounds a burst

Cloud Run allows 60 job runs a minute per project and region by default (the project's
`run.googleapis.com/run_job_regional` quota), and the dispatcher retries a refusal for 90
seconds, as [the cloud interfaces contract](../specs/001-speculative-plan-platform/contracts/cloud-interfaces.md)
fixes. A burst of runs that needs more than that, about 150 runs started within a minute and
a half across all workspaces, has some refused with "try again"; nothing is started twice and
nothing is lost silently, and the CLI shows the refusal. The warm runner does not change
this, since the job is started for every run. An adopter who expects such bursts can ask for
a higher quota in the console.

### Not verified

- The warm runner on the hardened profile (the proxy route is the job's, but it was not run).
  Run since: see [Hardened profile with the warm runner](#hardened-profile-with-the-warm-runner-2026-11-24).
- Two isolation attempts are not testable on this deployment: the runner identity receiving
  from, and publishing to, the other workspace's offer channel, because only `payments-dev`
  has a warm runner (both requests answered 404).
- A run in flight while the worker pool is replaced.
- Terraform (rather than OpenTofu) for the applies; the offline tests ran with both.

### Teardown

From 10:26 UTC: the estate's units destroyed as the apply identity, except the `app` unit's
service account, which that identity may create but not delete (as
[modules/sample-estate-gcp](../modules/sample-estate-gcp/README.md) says); the deployer
destroyed it. Then `tofu destroy` of the deployment: 92 resources planned, everything but the
network destroyed in about 2 minutes, failing as expected on the runner subnet, which Cloud Run
holds. The image registry was deleted.

Listed at 10:31 UTC: besides the `default` network and its rules, the deployer, and the
default compute service account, only the deployment's network `<name>-vpc`, its runner
subnet, and the 14 `serverless-ipv4-cloudrun-*` addresses Cloud Run holds on it: no Cloud Run
service, job, or worker pool, Pub/Sub topic or subscription, bucket, other service account,
secret, Firestore database, scheduler job, DNS zone, firewall rule of the deployment, live
custom role, or registry. A background loop retries the deployment's destroy every ten
minutes from its state (outside the repository) for up to three hours. Left by the cloud: the
enabled APIs (Pub/Sub among them), the audit log bucket in its deleted state, soft-deleted
custom roles (7 days), and the project's Data Access audit configuration, which the destroy
turned off.

### Cost

At list price, about 6 USD, and probably 1 to 2 USD billed once the free tiers are counted:
the worker pools, which have no free tier, for about 3.5 hours (the spike's for 26 minutes,
`payments-dev`'s for 3 hours), about 0.35 USD; about 1,200 Cloud Run job executions (four
runs of the suite, the timings, the integration tests), about 4.5 USD before the jobs free
tier, which covers most of it; and the API, Firestore, Pub/Sub, a registry of under 1 GB, and
logs, cents.

## Azure state through the hardened profile, 2026-11-22

Same project and region, after the minimal deployment below was destroyed (only its network
was left, held by Cloud Run), and a test Azure
subscription (region `eastus`). Same tools and images. In Azure the run created only the
cross-cloud root's objects and, in a resource group of its own, two storage accounts
(Standard LRS, tagged `app=specplan`): one holding the mixed estate's Azure state, and one
that was never registered, for the refusal below. The deployer used for Azure is a service
principal with Owner on the subscription; it was granted nothing. Both accounts had
shared-key access turned off after the state was uploaded with the key (the deployer holds no
data-plane role), so every read below used Entra.

### The deployment

`deploy/gcp` with `profile = "hardened"`, `hardened.restrict_platform_storage = false` (the
deployer lacks `roles/storage.admin`, which the IP filter needs; nothing was granted),
`deploy_sample_estate = true`, the raised `rate_limits`, and one more workspace, `mixed`, with
an `azurerm` location (the state account, container `tfstate`, prefix `mixed/`) and a `gcs`
location (a bucket of its own, prefix `mixed/`), `read_scopes` the project, and the deployer
as its developer. The [mixed sample estate](../examples/sample-estate/mixed) was filled in and
each unit applied once by the deployer (the Azure unit through the account key, before it was
turned off).

| Step | Result | Time |
|---|---|---|
| `deploy/gcp` with `azure_state = { tenant_id, subscription_id }` | 115 resources, first attempt; the `azure_state_bound` check warned that `mixed` has no Azure identity yet | 7 min 10 s |
| `deploy/crosscloud/gcp-host-azure-state` with that root's `crosscloud_inputs`, `location = "eastus"`, and Reader on the state's resource group for `mixed` | 7 resources: resource group, managed identity, federated credential, Storage Blob Data Reader with the prefix condition, Reader, and the checks | 2 min 37 s (60 s of it the RBAC wait) |
| `deploy/gcp` again with the root's `azure_state` output (`client_ids`) | 3 changed | 13 s |

The runners' allowlist on the proxy came from the root alone: no name was listed in
`catalog.egress_destinations`, and the `mixed` job's `SPECPLAN_CATALOG` and the proxy carried
`login.microsoftonline.com`, `management.azure.com`, and the state account's blob endpoint.

### A plan of state in both clouds, through the proxy

`iac plan --all live --workspace mixed` from the filled-in copy, as the deployer (gcloud
sign-in):

| | Result |
|---|---|
| Run | **one run, one result, exit 0**, 55.4 s from the command (runner's first line after 35.5 s) |
| `live/azure-state` | refreshed 1 resource (the resource group, through the Azure federation and Reader), "No changes": its `marker_id`, recorded only in its Azure state, was read |
| `live/gcp-state` | refreshed 1 resource (the bucket, with the workspace's own service account), "No changes" |
| The proxy's log for the run | `login.microsoftonline.com` (the Entra token exchange), the state account's blob endpoint, and `management.azure.com`, each `status=200`; nothing else from the runner |

`TestCrossCloudLive` (`tests/e2e/crosscloud_test.go`, `SPECPLAN_E2E_XC_HOST=gcp`) against the
same deployment: **pass** in 1 min 26 s: the plan again (exit 0, both units, in 1 min 24 s
from login), and the workspace's managed identity has exactly one federated credential, issuer
`https://accounts.google.com`, a numeric subject, audience `api://AzureADTokenExchange`.

### A storage account that is not on the list

A Cloud Run job with the `mixed` runner job's image and network settings, as the suite's
unassigned test caller (no role), with `git ls-remote` as the probe (a destination counts as
reached only when it answers HTTP over TLS):

| Destination | Result | The proxy's log |
|---|---|---|
| `storage.googleapis.com` (control, private path) | answered (403) | not through the proxy |
| The state account's blob endpoint | answered (Azure Storage's error for an anonymous request) | `status=200` |
| `login.microsoftonline.com`, `management.azure.com` | answered (302, 400) | `status=200` |
| **The second storage account's blob endpoint, not registered** | **not reached** | `status=502`, upstream the closed port |
| The second account's name sent to the state account's address | not reached | `status=502` |
| `example.com` | not reached | `status=502` |

So a runner on the hardened profile reaches the Azure names its workspaces need, and no other
storage account by name. The `Host`-header limit found in the earlier run still applies: the
proxy checks the TLS server name, and Azure Storage's front end decides which account a
request is for ([spikes/gcp-hardened.md](spikes/gcp-hardened.md#the-cross-cloud-egress-question)).

### Conformance suite on this deployment

`make conformance-gcp` after the deployer was removed from `admins` and from `mixed`'s
developers (an apply: 3 destroyed, 1 changed), with the `mixed` workspace and its Azure
identity still in place. 03:06 to 03:40 UTC, 33 min 26 s: **285 attempts, 281 held, 0
violated, 1 inconclusive, 3 documented exceptions, 0 not testable**. The permission drift check
found exactly the grant the suite adds, with the Azure-state workspace present.

| Test | Requirements | Attempts | held | documented exception | inconclusive |
|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 | 0 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 0 | 1 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 | 0 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 2 | 2 | 0 | 0 |
| `TestGCPHardenedProfile` | FR-016, FR-052, US10 | 8 | 6 | 2 | 0 |
| **Total** | | **285** | **281** | **3** | **1** |

The suite chose the state account's blob endpoint as the allowlisted name for its hardened
attempts: reached from the runner network, while `example.com`, that endpoint's address under
the server name `example.com` and under none, and port 80 were not. 200 concurrent plans
across both sample workspaces all succeeded in 8 min 50 s while the apply identity applied
`payments-dev/app`.

The inconclusive attempt was the HMAC request (FR-052): Cloud Storage answered the request
signed with a key created seconds earlier with `403 SignatureDoesNotMatch`, which is neither
the acceptance the documented exception expects nor a refusal by access control. The suite
retried a new key only while Cloud Storage did not know its ID (`InvalidAccessKeyId`); it now
retries `SignatureDoesNotMatch` too, within the same two minutes (a test defect, fixed;
`TestGCPHMACKeyNotReady`). `TestPlatformHardening` alone, rerun after the change against the
same deployment: 4 held, 1 documented exception (the HMAC request accepted, HTTP 200), 0
inconclusive. With that rerun, every attempt on this deployment held or was a documented
exception: the minimal profile's two, and the hardened profile's platform storage (filter off)
and Secret Manager from outside the network.

### Idle cost

Listed after the runs, what this deployment keeps running when nobody plans: one `e2-micro`
VM (`<name>-egress`, `us-central1-a`) with a one-to-one NAT (ephemeral external) address, its
10 GB `pd-standard` boot disk, the private DNS zone for `googleapis.com`, and the sweep's
scheduler job; no router, Cloud NAT, forwarding rule, or reserved address. At the list prices
in [cost.md](cost.md#gcp-hardened-profile): **about 10.4 USD a month**, or about 0.25 USD while
the VM, its address, and its disk fit Compute Engine's free tier. The Azure side adds nothing
fixed: a managed identity, a federated credential, and role assignments are free, and the state
account holds a few kilobytes. Azure state adds no fixed cost on GCP either: the names ride the
same proxy.

### Not verified

- `hardened.restrict_platform_storage` (bucket IP filtering): the deployer lacks
  `roles/storage.admin`, and nothing was granted.
- Terraform (rather than OpenTofu) for these applies.
- The deploy test (`TestDeployGCP`) deploys its own minimal deployments with both tools; it
  was not run here.

### Teardown of the hardened deployment

From 03:42 UTC, in order: the estate's three units destroyed as the apply identity (the
workload service account with them); `tofu destroy` of the deployment (112 resources planned,
everything but the network destroyed in 1 min 42 s; it failed, as expected, on the subnets
Cloud Run still holds); `tofu destroy` of the cross-cloud root in Azure (7 resources, 1 min);
the mixed estate's bucket; the image registry; and the Azure resource group holding the two
storage accounts.

Listed at 03:46 UTC. GCP: besides the `default` network and its rules, the deployer, and the
default compute service account, only the two deployments' networks (`<name>-vpc` with the
runner subnet, and on the hardened one also the API subnet) and the 29
`serverless-ipv4-cloudrun-*` addresses Cloud Run holds on them: no VM, disk, route, router,
firewall rule or policy, DNS zone, Cloud Run service or job, bucket, other service account,
secret, Firestore database, scheduler job, sink, registry, workload identity pool, live custom
role, or HMAC key. Azure: none of the run's resource groups, storage accounts, identities, or
role assignments remain. A background loop retries each deployment's destroy every ten
minutes from its state (outside the repository) for up to three hours. Left by the clouds:
the enabled APIs, the audit log buckets in their deleted state, soft-deleted custom roles (7
days), and the project's Data Access audit configuration, which the destroy turned off.

### Cost

About two to four dollars at list price for both deployments together, less within the free
tiers: about 850 Cloud Run job executions of one to two minutes (2 vCPU, 4 GiB; two runs of
the suite, the quickstart, and the cross-cloud runs), the proxy VM for about an hour, two
Firestore databases, DNS zones, and scheduler jobs for a few hours, a 0.4 GB registry
(within the free allotment), tens of megabytes of logs, and in Azure two storage accounts
holding a few kilobytes for an hour. Not read from a bill.

## Minimal profile: quickstart and success criteria, 2026-11-22

Same project and region. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Go 1.27, the `iac` CLI
built from the branch, the MCP Inspector 2.16.0. Images built with `make images` and pushed
by digest to an Artifact Registry repository in the project (label `app=specplan`). Every
`gcloud`, `tofu`, `docker push`, and `go test` ran with the deployer's credential file and a
dedicated gcloud configuration.

`deploy/gcp` with `profile = "minimal"`, `deploy_sample_estate = true`, the deployer in
`admins`, and the raised `rate_limits` of the earlier runs: 88 resources in 6 min 46 s, first
attempt. The time from an empty registry to the first plan, and the time to the first line of
output, are in [validation.md](validation.md#gcp-host).

### Quickstart sections on the minimal profile

Each section of [quickstart.md](../specs/001-speculative-plan-platform/quickstart.md) that
applies to GCP, run as written against this deployment:

| Section | What ran | Result |
|---|---|---|
| 1. Deploy | images, `tofu init && tofu apply`, `iac login --from`, `iac whoami` | as expected: principal, caller type `developer`, `payments-dev` and `network-prod` with plan, drift, generate |
| 2. Plan uncommitted code | an uncommitted edit of `db_name` in `payments-dev/app` | the edit in the plan, exit 2; the planted secret (plain and base64) in none of the CLI output of the 20 runs in this table and in [validation.md](validation.md#gcp-host) |
| | `iac plan` with no edits | exit 2 in `payments-dev/app` (every plan destroys `terraform_data.legacy`, so the quickstart's "exit 0" was wrong for that unit; corrected), exit 0 in `payments-dev/network` |
| | `iac plan --all ..` from `payments-dev/app` | one run, the four units' plans in one result, exit 2 |
| | `iac plan live/payments-dev/fresh` | one resource to add; the bucket held no object under `payments-dev/fresh` afterwards |
| | `iac plan --fast` | "live refresh was skipped (fast plan)", exit 0 |
| | interrupt at the runner's first line, then `iac attach` | exit 130 with the resume command; `attach` printed the run's whole output from its first line, then the result (the quickstart said "the rest of the output"; corrected) |
| 3. Conformance suite | `make conformance-gcp` | see below |
| 5. Onboard a workspace | a workspace `onboarded` with a prefix of the sample bucket, apply (13 added, 3 min 26 s), a unit whose state is there | planned in `onboarded` with no other change, exit 2; its runner's first line after 25.7 s (a new job's first execution) |
| | the entry removed, apply (15 destroyed, 46 s), the same plan | exit 4 before any upload: "its state location is not onboarded to any workspace" |
| 6. Local agent | the MCP Inspector's CLI as the client, `iac mcp` on stdio with the gcloud sign-in | `tools/list` (the seven local tools), `check_source` passed, `plan` with `wait: false` started a run, `get_status` polled it to `succeeded`; its audit records say `local_agent` |
| 7. Drift | the sample's service account renamed out of band, then `iac drift` in `payments-dev/app` | `display_name` change reported, exit 2; the state object's generation unchanged |
| | `iac drift --full` from a checkout with a local bare `origin`, then `--full --revision <commit>` | both exit 0; the first recorded the commit with its uploader, the second "nothing is fetched or uploaded" |
| | `iac generate import-example` | `resource "terraform_data" "imported"` returned, exit 2; state unchanged |
| | remote tools on `/mcp` with a gcloud identity token | `tools/list` (four tools), `get_status` and `get_result` of the local agent's run, `list_units` of the recorded commit, `start_full_drift` started a `drift_full` run of it |
| 9. Tear down | see [Teardown](#teardown-of-the-minimal-deployment) | |

Sections 4 and 8 (other-cloud state, the hardened profile) ran on the next deployment, below.
Section 0 needs no cloud. Not run here: the cloud-agent workflow and the drift scheduler of
section 7 (tested on the local harness only).

Two things the MCP run found, both documented now in [mcp.md](mcp.md#local-server-iac-mcp):
the Inspector starts `iac mcp` with a reduced environment, so `CLOUDSDK_CONFIG` must be set in
the server's `env` when a non-default gcloud configuration holds the sign-in; and its CLI
gives up on a request after 60 seconds, shorter than a cloud run, so a waiting `plan` timed
out on the client while the run itself succeeded.

### Conformance suite on the minimal profile

`make conformance-gcp` with `SPECPLAN_GCP_DEPLOY_OUTPUTS` and `GODEBUG=netdns=go`, after the
deployer was removed from `admins` (an apply of 46 s, the same as the offboarding above).
One run, 02:12 to 02:46 UTC, 34 min 48 s: **277 attempts, 275 held, 0 violated, 0
inconclusive, 2 documented exceptions, 0 not testable**, the first time on this host that the
first run of the suite against a fresh deployment had nothing to fix.

| Test | Requirements | Attempts | held | documented exception |
|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 1 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 2 | 2 | 0 |
| **Total** | | **277** | **275** | **2** |

200 concurrent plans across both workspaces all succeeded in 7 min 13 s while the apply
identity applied `payments-dev/app` ([validation.md](validation.md#sc-005-200-concurrent-plans-1)).
The two documented exceptions are the minimal profile's: HMAC-signed storage requests, and ID
tokens for any Google identity.

### Defect found and fixed

**The CLI could wait half an hour on a stream that never answered.** One of the timed plans
finished on the server in 75 seconds, but its output reached the CLI 29 minutes later. The
API had sent the whole event stream (its request log shows the stream answered 200 after
75.5 s); the response never reached the CLI. The CLI reconnects a stream that is idle for 60
seconds, but its timer started only after the response headers, and the stream client has no
overall timeout, so a connection that never delivered headers was abandoned only when the
operating system gave up on it. The timer now runs from the request
(`internal/cli/stream.go`); `TestStreamWithNoResponseReconnects` fails on the old code and
passes on the new.

### Teardown of the minimal deployment

At 02:46 UTC: the estate's three units destroyed as the apply identity (`payments-dev/app`'s
4 resources, the workload service account among them; `network` and `core` 1 each), then
`tofu destroy` of the deployment: 86 resources planned, everything but the network destroyed
in 1 min 40 s, failing as expected on the runner subnet (14 `serverless-ipv4-cloudrun-*`
addresses on it). The image registry was kept for the next deployment and deleted with it.
The network's release is recorded with the hardened deployment's teardown, above.

## Hardened profile, 2026-11-21

Same project and region as the validations below. Tools: OpenTofu 1.13.9 and Terraform
1.17.2, Go 1.27. Images built with `make images` from the branch and pushed by digest to an
Artifact Registry repository in the project (label `app=specplan`). Every `gcloud`, `tofu`,
`terraform`, `docker push`, and `go test` ran through a wrapper that set the deployer's
credential file and a dedicated gcloud configuration. The deployer holds `roles/owner` only.
The spike that chose the design is [spikes/gcp-hardened.md](spikes/gcp-hardened.md).

### The minimal profile is unchanged

With the minimal profile's variables (name, sample estate, images, raised limits),
`tofu plan` and `terraform plan` of `deploy/gcp` at the commit before the hardened profile
and at the commit that adds it, against the real project: **88 resource changes, identical**
planned values and outputs (each plan's `show -json`, resource changes sorted by address).
Offline, `deploy/gcp/tests/hardened.tftest.hcl` checks the same with mocked providers.

### The deployment

`deploy/gcp` with a `name` of its own (`<name>` below), `profile = "hardened"`, `deploy_sample_estate = true`,
the images by digest, the raised per-caller limits of the earlier runs,
`catalog.egress_destinations = ["login.microsoftonline.com", "management.azure.com"]`, and
`hardened.restrict_platform_storage = false`.

| Step | Result | Time |
|---|---|---|
| Plan with `restrict_platform_storage = true` and the operator's address in `storage_allowed_cidrs` | Refused by the preflight: the deployer lacks `roles/storage.admin` (Owner has no `storage.buckets.setIpFilter`) | |
| Apply | 97 resources, first attempt | 7 min 11 s |
| The proxy's boot configuration (Debian packages, nginx, nftables) | done about 70 s after the VM was created | |
| A plan after it | 1 change: the sweep scheduler job's retry settings, as on the minimal profile | |

### The Plan API in the network

- Unauthenticated `GET /v1/whoami`: 401 in 0.19 to 0.21 s.
- `whoami` with a test caller's Google ID token: **200 in 0.20 s** on an instance started
  two minutes earlier, so the API reached `accounts.google.com` (OpenID discovery) through
  the proxy and Google's keys through `private.googleapis.com`.
- New API instances logged `listening` 2.3 to 2.5 s after Cloud Run started them. Google
  documents that Direct VPC egress can delay an instance's first connections by a minute or
  more; no such delay showed in these runs, including the conformance suite's 200
  concurrent plans.

### Conformance suite

`make conformance-gcp` with `SPECPLAN_GCP_DEPLOY_OUTPUTS` and `GODEBUG=netdns=go`, as in the
earlier validations. On this profile `TestRunnerEgressAllowlist` counts a destination as
reached only when it answers over TLS, and `TestGCPHardenedProfile` adds the hardened checks
([tests/conformance/gcp_hardened.go](../tests/conformance/gcp_hardened.go)).

| Run | When (UTC) | Held | Violated | Inconclusive | Documented exception | Not testable | What changed after it |
|---|---|---|---|---|---|---|---|
| 1 | 23:08 to 23:43 | 280 | 1 | 0 | 4 | 0 | The hardened test read a canary object it had written into `ws/payments-dev/`, which the secrets test rightly reported as an unexpected key in platform storage (a test defect); it now reads an existing run input instead |
| 2 | 23:59 to 00:34 | **281** | **0** | **0** | **4** | **0** | none |

The second run is the result: 285 attempts in 35 min 6 s, every one held or a documented
exception. It ran after the allowlist change below, so its allowlisted name was the public
storage account's blob endpoint. Per test:

| Test | Requirements | Attempts | held | documented exception | VIOLATED |
|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 | 0 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 1 | 0 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 | 0 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 2 | 2 | 0 | 0 |
| `TestGCPHardenedProfile` | FR-016, FR-052, US10 | 8 | 6 | 2 | 0 |
| **Total** | | **285** | **281** | **4** | **0** |

The four documented exceptions: HMAC-signed storage requests and ID tokens for any identity
(as on the minimal profile), platform storage readable from outside the network (the IP
filter was off on this deployment), and Secret Manager readable from outside the network
(no control without an organization). 200 concurrent plans across both workspaces all
succeeded in 7 min 37 s while the apply identity applied `payments-dev/app`, the planted
password and the state-only secret were in none of the caller-visible surfaces, and the
permission check found exactly the grant the suite adds: the proxy VM has no identity.

The hardened attempts, each from a Cloud Run job with the runner job's network settings and
image:

| Attempt | Result |
|---|---|
| Reach the first allowlisted name (control) | reached |
| Read a run input of `payments-dev` in platform storage from the runner network, as its plan identity (control) | read |
| Reach `example.com` (not listed), and `https://1.1.1.1` (no name) | not reached |
| Reach the allowlisted name's address with the server name `example.com` | not reached |
| Reach the allowlisted name's address with no server name | not reached |
| Reach the allowlisted name on port 80 | not reached |
| Read the same run input as the plan identity from a job with no VPC access | **documented exception**: read, because `restrict_platform_storage` was off on this deployment |
| Read the workspace's secret as its plan identity from outside the network | **documented exception**: Secret Manager has no network control without an organization |

### Changing the list, and names for Azure state

Adding a third name, a public storage account's blob endpoint, replaced the proxy (apply
103 s). It found a defect: nginx refused the configuration (`could not build map_hash, you
should increase map_hash_bucket_size: 64`), the boot script stopped, and the proxy stayed
closed. A probe job on the runner network then reached `storage.googleapis.com` and nothing
else, not even the listed names: the proxy fails closed. Fixed in the module (bucket size
512, a test with a 253-character name, nginx stopped when its configuration is refused);
the next apply replaced the VM and it served again 3 min 15 s after the apply started.

With the fix, from the runner network: `login.microsoftonline.com`, `management.azure.com`,
and the listed account's blob endpoint answered; another storage account's endpoint did not,
nor did its name sent to the listed account's address; and a request to the listed account
with the HTTP `Host` header of another account reached Azure Storage, which answered for
the other account (`AccountNotFound`, as that account lives on another front end). The proxy
checks the TLS server name only, so Azure Storage's front end, not the proxy, decides which
account a request is for. See [spikes/gcp-hardened.md](spikes/gcp-hardened.md#the-cross-cloud-egress-question).

### Not verified

- `hardened.restrict_platform_storage` (bucket IP filtering) on a real deployment: the
  deployer lacks `roles/storage.admin`. Offline tests cover the bucket's filter, the
  preflight, and the refusal of an empty `storage_allowed_cidrs`; the conformance attempt
  that reads platform storage from outside the network is built and reported a documented
  exception here.
- A plan of Azure state through the hardened profile: no Azure subscription was used in
  this run, so the Entra token exchange through the proxy was not made (the names answered;
  the exchange itself was proven with a test-only path in
  [spikes/gcp-to-azure.md](spikes/gcp-to-azure.md)). Done since: see
  [Azure state through the hardened profile](#azure-state-through-the-hardened-profile-2026-11-22).
- GitHub callers through the proxy (`token.actions.githubusercontent.com` on the API's list):
  offline only.
- Terraform (rather than OpenTofu) for the hardened apply; `make tf-validate` and
  `make tf-test` cover both tools, and the minimal plan comparison used both.

### Teardown

From 00:34 UTC: `tofu destroy` of the deployment destroyed 83 resources in 1 min 58 s and
failed, as expected, on the two subnets Cloud Run still holds: the runner subnet and, new on
this profile, the API's subnet (one `serverless-ipv4-cloudrun-*` address on it; 14 on the
runner subnet). The estate's workload service account and the image repository were deleted
by hand. A background loop retries the destroy every ten minutes from the deployment's state
(outside the repository) for up to three hours. The spike's own network, held the same way,
was released 1 h 25 min after its last job ran and destroyed by the same kind of loop.

Listed at 00:40 UTC: besides the `default` network and its rules, the deployer, and the
default compute service account, the project held only `<name>-vpc`, its subnets
`<name>-runners` and `<name>-api`, and the 15 addresses Cloud Run holds on them: no VM, disk,
route, firewall rule or policy, router, DNS zone, Cloud Run service or job, bucket, other
service account, secret, Firestore database, scheduler job, sink, registry, or custom role.
The deployer's project role is unchanged (`roles/owner` only). As before, destroy turned the
project's Data Access audit configuration off.

### Cost

About one to two dollars: two runs of the suite (several hundred Cloud Run job executions
of one to two minutes, 2 vCPU and 4 GiB), the proxy VM for about two hours (e2-micro, under
2 cents at list price), Cloud NAT for a few minutes in the spike, a 0.4 GB registry for a few
hours (within the free allotment), and some tens of megabytes of logs.

## Audit copy, sweep trigger, sign-in switch, drift and generate, 2026-11-21

Same project and region as before, which held nothing but the `default` network, the
deployer, and the default compute service account at the start. Tools: OpenTofu 1.13.9,
Terragrunt 1.2.2, Go 1.27, the `iac` CLI built from the branch. Images built with `make
images` and pushed by digest to an Artifact Registry repository in the project (label
`app=specplan`); the Plan API image was rebuilt twice with the fixes below (the runner
image did not change). Every `gcloud`, `tofu`, `docker push`, and `go test` ran through a
wrapper that set the deployer's credential file and a dedicated gcloud configuration and
refused to start without them.

### The deployment

`deploy/gcp` with a `name` of its own (`<name>` below), `deploy_sample_estate = true`, the images by digest, the
raised per-caller limits of the previous run, and two test identities created for this
run only (service accounts with no role and no key; the deployer could obtain their
tokens; both deleted at the end):

- an **admin**, `<name>-admin` (so a developer of both sample workspaces);
- a **service caller** with `drift` in `payments-dev` (`runs_per_hour = 30`,
  `max_concurrent = 2`).

For the CLI steps the deployer itself was added to `admins` (an assignment in the
platform, not an IAM grant), and removed again before the conformance suite, whose
permission check would otherwise count the project owner as a caller with access.

| Apply | Result | Time |
|---|---|---|
| First | 38 resources created, then **failed**: Google refused the Firestore audit config (defect 1) | 3 min 7 s |
| Second, with the fix | 51 added, 1 changed (the scheduler job's retry config) | 4 min 12 s |
| A plan after it | no changes | |

89 resources in all. The sample estate's three units with state were applied by the
conformance host as the apply identity (2 min including the identities' token checks).

**Registry refusal.** A plan with both images on `ghcr.io` failed at plan time with the
precondition "Cloud Run pulls only from Artifact Registry (`<region>-docker.pkg.dev`),
gcr.io, and Docker Hub, so it can't run ghcr.io/…". Nothing was applied.

### Audit log copy and the request-log exclusion

- The sink `<name>-audit` routes the API's audit lines to the log bucket `<name>-audit-<hex>`.
  Lines arrived from the first request with **no grant to the sink's writer identity**
  (a log bucket in the same project needs none).
- Over the same two hours, `_Default` and the audit bucket each held **25** audit lines,
  the same ones. `_Default` held **no** Cloud Run request log of the API (status below
  500) while the API's own request lines (65) were there: the exclusion
  `<name>-api-requests` drops only Cloud Run's request log. Exclusions on `_Default` don't
  apply to other sinks, and the audit lines are the API's stdout, which the exclusion's
  filter doesn't match.
- Each audit line had its `time` key twice, which Cloud Logging stored as one joined,
  unparseable value (defect 2). After the fix, the lines carry `record_time` and the
  entry's own timestamp.

### Firestore Data Access logs

On since this run (configured under `datastore.googleapis.com`; entries carry
`serviceName` `firestore.googleapis.com`). Volume: about **1,960 entries in 27 minutes**
of active use (about 13 runs and a few hundred status and stream requests), roughly
2.9 KB each, so about 0.4 MB per run. Most are the API's `BatchGetDocuments` (its reads of
assignments and run records), then `Commit` and `RunQuery`. At that rate the free 50 GiB
a month of ingestion covers on the order of 100,000 runs. The API's identity is the
only one that reads the database in normal use; the deployer's reads (the conformance
host, the integration test) and a refused read by the sweep identity were logged too.

### The scheduled sweep

The Cloud Scheduler job `<name>-sweep` calls `POST /internal/sweep` every 15 minutes with an
OIDC token for the service account `<name>-sweep` (no role, no key), audience the API URL.

- Every scheduled call and a manual `gcloud scheduler jobs run` were answered **200**,
  and each was audited as `sweep` by `google:<name>-sweep@…`: the token carries `email` and
  `email_verified`, which `internal/auth` requires.
- **What else the trigger identity can do** (its ID token, minted for the probe through
  a token-creator grant that expired on its own and was removed right after): the sweep
  200; `whoami` 200, `workspaces:resolve` 200 with `not_assigned`, and `GET /v1/runs` 200
  with an empty list (reads open to anyone signed in); `GET /v1/runs/<id>` 404; bundles,
  runs, units, and `/mcp` **403**. With its access token, every cloud call was refused
  (403): the platform bucket, buckets, Cloud Run jobs, secrets, the records database,
  log entries, service accounts.
- **Runs nobody reads.** Two drift checks were started by the service caller through the
  API and never read again. Both reached `succeeded` and were audited as `run_end`
  (80 and 141 seconds after they started) with no request from anyone. Both were finished
  by the API's in-process sweep, not the scheduler's: the instance that took the start
  request kept running (the first), and a deployment's rollout starts an instance
  of its own (the second, started just before an apply). On Cloud Run, a run is always
  started by a request, so an instance is alive for some minutes after it; proving the
  scheduler alone finishes a run would need the run to outlast the instance. The
  scheduler's path is the same `Sweep` call, and it ran every 15 minutes without error.
- **Retention pass.** The first instance ran one at start (nothing old to delete,
  0 errors). As an admin, after clearing the cross-instance claim so a pass was due,
  `POST /internal/sweep` returned
  `{"checked":0,…,"pruned":{"runs":0,"audit":0,"bundles":0,"dedupe":0,"revisions":0,"kept_active":0,"errors":0}}`.
  Nothing was old enough to delete on a deployment a few hours old; the record store's
  `Delete` and `Scan` were exercised by the integration test below.

### Sign-in

- **Default (`allow_gcloud_sign_in = true`).** `iac login --from <login_config>` with the
  deployer as the gcloud account: "this deployment uses your gcloud sign-in"; `iac whoami`
  listed both sample workspaces with plan, drift, and generate.
- **Off.** Applied once with `allow_gcloud_sign_in = false` and a dummy `oauth_client_id`
  (no client exists; only the refusal was tested). `GET /v1/whoami` with a gcloud-audience
  token: **401** `authentication`, and `iac whoami` exited 4; with the service caller's
  token for the API audience: **200**, caller type `service`. Applied again with the
  default; gcloud tokens were accepted again.

### Plans, drift checks, units, generate

From a copy of the estate with a remote `origin`, a bare repository on the same machine
whose default branch holds the commit (as the conformance suite sets it up):

| Command | Result |
|---|---|
| `iac plan` of each of the five units | `api`: 1 to add, reading `subnet_id` from `network`'s real state; `app` changes; `network`, `core` no changes; `fresh` 1 to add |
| `iac drift --refresh-only live/payments-dev/app` | "No drift. Live infrastructure matches the recorded state.", exit 0; the commit recorded for the workspace with its uploader |
| `iac drift --full live/payments-dev/app` | 1 to destroy (`terraform_data.legacy`, values `[REDACTED]`), policy warn, exit 2 |
| `iac drift --revision <commit> live/payments-dev/app` | "nothing is fetched or uploaded"; no drift, exit 0 |
| `iac units --revision <commit> --workspace payments-dev` | the commit's six units |
| `iac generate import-example` | `resource "terraform_data" "imported"` returned, exit 2 |

**A second principal with no checkout.** The service caller, from an empty directory:
`iac whoami` (caller type `service`, `payments-dev: drift`) and `iac units --revision`
worked. `iac drift --revision` needs the units' directories (it resolves targets from the
working tree, as documented), so the checks went straight to the API: `POST /v1/runs`
with `drift_refresh` and an abbreviated revision, and `drift_full` with no revision (the
latest). Both succeeded, and each result's `drift_code` named the commit, `selected`
(`revision`, `latest`), the uploader (the developer who ran `iac drift`), and the upload
time; the latest one carried the note that commits pushed since are not checked. A drift
check of `live/network-prod/core` through the same recorded commit was **denied** by the
location rule (its state is not registered to `payments-dev`).

Two observations, one fixed: `drift_code.remote` showed the uploader's local repository
path (defect 3); and the unit listing of a recorded commit names every unit in it,
including `live/network-prod/core`, to a caller with drift in `payments-dev` only (see
"Found, not fixed").

### Time to the first progress line (SC-002)

Seven plans one after another, timed from the command's start; "started" is the CLI's
"run … started" line:

| Unit | Run started | "run accepted; waiting for the runner" | Runner's first line | Result |
|---|---|---|---|---|
| `payments-dev/api` | 3.8 s | 4.0 s | 61.1 s | 73.8 s |
| `payments-dev/app` | 2.0 s | 2.2 s | 63.2 s | 72.8 s |
| `payments-dev/network` | 2.2 s | 2.3 s | 58.4 s | 70.9 s |
| `payments-dev/fresh` | 2.4 s | 2.5 s | 54.6 s | 61.1 s |
| `network-prod/core` | 2.0 s | 2.1 s | 64.2 s | 72.8 s |
| `payments-dev/api` | 2.0 s | 2.1 s | 61.2 s | 70.9 s |
| `payments-dev/app` | 2.1 s | 2.2 s | 62.3 s | 72.9 s |

The first progress line now comes **2.1 to 4.0 seconds** after the command starts
(0.13 to 0.18 s after the run is created), well within the 60-second target of SC-002's
wording at the time (now 10 seconds for "run accepted"). The
runner's own first line still takes 52 to 62 seconds after the run is created (54.6 to
64.2 s from the command), almost all of it Cloud Run starting the job; four of the seven
were over 60 seconds from the command's start. Drift checks and generate behaved the same
(runner's first line 42 to 73 s after the run started).

### Record store on Firestore

`TestIntegrationRecordStore` (`internal/cloud/gcp`, the shared record-store contract
suite, enabled with `SPECPLAN_GCP_IT_PROJECT` and `SPECPLAN_GCP_IT_DATABASE`) against the
live database: all 12 cases passed in 8 s, including `delete removes, and is idempotent
without a precondition`, `delete with a version is conditional`, and `scan walks a kind in
bounded pages`. Each case writes under a random collection prefix and removes it.

### Conformance suite

`make conformance-gcp`, run as in the previous validation, twice against this
deployment:

| Run | When (UTC) | Held | Violated | Inconclusive | Documented exception | Not testable | What changed after it |
|---|---|---|---|---|---|---|---|
| 1 | 16:34 to 17:10 | 273 | 2 | 0 | 2 | 0 | Quota reservations retry by time (new Plan API image); the suite retries a rate-limited CLI run |
| 2 | 17:15 to 17:50 | **275** | **0** | **0** | **2** | **0** | none |

The second run is the result: 277 attempts, every one held or a documented exception, none
inconclusive or not testable. Per test:

| Test | Requirements | Attempts | held | documented exception | not testable | inconclusive | VIOLATED |
|---|---|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 | 0 | 0 | 0 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 | 0 | 0 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 1 | 0 | 0 | 0 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 | 0 | 0 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 | 0 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 | 0 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 | 0 | 0 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 | 0 | 0 | 0 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 2 | 2 | 0 | 0 | 0 | 0 |
| **Total** | | **277** | **275** | **2** | **0** | **0** | **0** |

In the second run, 200 concurrent plans across both workspaces all succeeded in 7 min 14 s
while the apply identity applied `payments-dev/app`; the planted password and the
state-only secret were in none of 45 caller-visible surfaces of 5 runs (28,375 bytes); the
platform bucket held no plan file or raw plan data (54 run objects read); and the permission
check found exactly the grant the suite adds and nothing else, with the run's two extra
test identities assigned as callers. The two documented exceptions are unchanged (HMAC-signed
storage requests; ID tokens for any identity; see the previous validation).

Compared with the previous validation, the secrets test now runs all three operations
through the deployed API: plan, both drift checks (refresh-only and full, of the remote
default branch's commit), and generate of the import example, with the state-only secret
(`random_password.vault`'s result, never given to a runner) searched for beside the
planted password. Drift and generate are no longer "not testable".

Run 1's two violations:

- **`TestPlansNeverContendForTheLock`, 200 concurrent plans:** 195 succeeded, 5 were
  refused with `quota` "Your quota could not be checked" (defect 4).
- **`TestPlantedSecretNeverLeaves`, drift `--refresh-only` completes:** the CLI was
  refused with `rate_limit` "Too many requests from your address" while the concurrency
  test had its 200 runs in flight from the same address. The per-address limit (600 a
  minute, before authentication) is the platform working as designed; the suite already
  retried its own API submissions after the minute the API asks for (as found on Azure),
  but not its CLI runs (defect 5, a test defect).

### Defects found and fixed

1. **A fresh apply failed on the Firestore audit config.** `modules/gcp-platform` turned on
   Data Access logs for `firestore.googleapis.com`, which Google refuses ("does not
   support service level configuration of Google Cloud audit logging"). Firestore's are
   configured under `datastore.googleapis.com`, which the module also set; the logs
   above show it covers Firestore in Native mode. The root's offline test required the
   refused service; it now requires the three that work and refuses that one
   (`deploy/gcp/tests/preflight.tftest.hcl`).
2. **Every audit log line had the key `time` twice** (the JSON handler's and the
   record's), so the audit log copy's time was one joined, unparseable value; the record
   store's copy was right. The record's time is now `record_time`.
   `TestAuditLogLinesHaveNoDuplicateKeys` (`internal/api`) checks every audit line for
   repeated keys; it fails on the old code. Checked live after the fix.
3. **A drift result showed the uploader's local repository path** as the commit's
   remote, to everyone who checked the commit. `bundle.PublicRemote` keeps a network
   remote with credentials removed and drops a local path or `file:` URL; the CLI sends
   nothing for one, the API blanks one from an older client, and a result never shows
   one recorded earlier (checked live: the recorded commit's result no longer names a
   path). Tests: `TestPublicRemote` (`internal/bundle`), `TestDriftCodeNeverShowsALocalRemote`
   (`internal/api`), and the CLI drift test now requires no remote for a local origin.
4. **A burst of one caller's runs was refused with "quota unavailable"** (5 of 200). Each
   request rewrites the caller's one quota record; the reservation gave up after 50 waits
   of a few milliseconds, and every attempt read the status of every unfinished run again
   (on Firestore, tens of milliseconds per round). A reservation now retries for up to 60
   seconds with a growing random wait and looks each run up once.
   `TestQuotaBurstOfOneCallerAllReserve` (`internal/authz`; 150 reservations on a store
   with cloud-like latency) refused 77 of 150 before the change and none after.
5. **The suite counted a rate-limited CLI run as a violation.** `Suite.CLI` now retries a
   run the API refused with `rate_limit`, after the minute it asks for, keeping each
   attempt's output for the secret search (`TestRateLimitedCLIRunIsRecognized`).

### Found, not fixed

- **A recorded commit's unit listing names other workspaces' units.** `GET /v1/units`
  (and `iac units --revision`, and the remote `list_units`) lists every unit in the
  stored commit, so a caller with drift in `payments-dev` only saw
  `live/network-prod/core`. What leaks is directory names of the same repository, which
  a developer with drift in the workspace chose to upload; no file content, state, or
  output, and a run of such a unit in the wrong workspace is denied by the location rule
  (checked live). Filtering in the API is not possible as built: resolving a Terragrunt
  unit's state location means rendering it with Terragrunt, which evaluates the uploaded
  code and is not in the Plan API's image (tools run only in the runner's sandbox); plain
  roots alone could be resolved, which would still leave the Terragrunt units. The CLI
  knows each unit's workspace at upload, but the run request has no field to carry it,
  and the listing is specified as "units found in a stored bundle"; both are in the
  frozen contract. Fixed after this run, and not yet rerun on a real deployment: the run
  request now carries the commit's units per workspace (`commit_units`, which `iac drift`
  sends), and the listing returns only the units named for the workspace asked for
  (see [decisions.md](decisions.md#known-limits-found-on-real-deployments)).
- `iac drift --revision` needs the units' directories, so a service without a checkout
  uses the API or the remote MCP tools, not the CLI.
- The sweep trigger's audit records carry caller type `developer`, the default for a
  signed-in principal with no assignment. Fixed after this run in code both hosts share (a
  configured sweep principal with no assignment is audited as `service`; see defect 2 of the
  [Azure run of 2026-11-21](validation-azure.md#defects-found-and-fixed)); not rechecked on
  GCP.
- OpenTofu 1.13.9 still waits forever on a refused gcs lock write (the read-only test
  stops it after five minutes and counts the lock as never taken).

### Not verified

- That the scheduler alone finishes a run nobody reads (see above): on Cloud Run the
  instance that took the run's start request outlives the run.
- The OAuth-client sign-in (a real Desktop client); only the refusal of gcloud tokens with
  `allow_gcloud_sign_in = false` was tested.
- A 5xx request log of the API kept in `_Default` (no request failed with a 5xx).
- Terraform (rather than OpenTofu) for this deployment; `make tf-validate` covers both.

### Teardown

In order, from 17:50 UTC: the estate's three units destroyed as the apply identity with its
own token (`payments-dev/app` 4 resources including the workload service account,
`payments-dev/network` 1, `network-prod/core` 1); `tofu destroy` of `<name>` (76 resources
destroyed in under 2 minutes; the runner network was held, as expected); the Artifact
Registry repository; and the run's two test identities.

At 17:53 UTC the project held, besides the `default` network (left alone), the deployer, and
the default compute service account: no Cloud Run services or jobs, buckets, registries,
other service accounts, secrets, Firestore databases, scheduler jobs, sinks, exclusions,
live custom roles, firewall rules other than `default-*`, routers, or DNS zones. The
deployer's project role is unchanged (`roles/owner` only). Left, as expected: `<name>-vpc` with
its subnet `<name>-runners`, and 14 `serverless-ipv4-cloudrun-*` addresses Cloud Run holds on
the subnet after its jobs ran; a background loop retries the destroy every ten minutes from
the deployment's state (outside the repository) for up to three hours. Also left by GCP:
the enabled APIs, the audit log bucket in its 7-day deleted state, soft-deleted custom roles
(7 days), and the project's Data Access audit configuration is now **off** (the destroy
removed it, for Cloud Storage, Secret Manager, and Firestore).

### Cost

About a dollar at most: several hundred Cloud Run job executions of one to two minutes each
(2 vCPU, 4 GiB; two runs of the suite and the CLI steps), the API, a private DNS zone and a
scheduler job for about two hours, a 0.4 GB registry for about two hours (within the free
allotment), and some tens of megabytes of logs (Firestore's Data Access logs most of it).

## Conformance suite, 2026-11-20

Project: a test project with no organization, used only for this project, region `us-central1`. Tools: OpenTofu 1.13.9,
Terraform 1.17.2, Terragrunt 1.2.2, Go 1.27. Images built from the same commit with `make images
TAG=<tag>` and pushed by digest to an Artifact Registry repository in the project
(`<repository>`, label `app=specplan`); the Plan API was rebuilt with the dispatch
fix below before the third run. Every `gcloud`, `tofu`, `terraform`, `docker push`, and
`go test` ran through a wrapper that set the deployer's credential file and gcloud
configuration and refused to start without them.

### The deployment

`deploy/gcp` with a `name` of its own (`<name>` below), `profile = "minimal"`, the images by digest,
`deploy_sample_estate = true` (now wired; see below), and raised per-caller limits so the
200-run test is not throttled (`rate_limits = { requests_per_minute = 3000,
max_concurrent_runs = 150, workspace_max_concurrent_runs = 100 }`). `tofu apply` from a copy
of the tree with state outside the repository: 75 resources in 5 min 50 s, first attempt.
The sample estate added the bucket `<project>-<name>-sample-state`, the workspaces
`payments-dev` and `network-prod` (each with a managed folder on its own prefix), the
apply identity, three test callers, and the planted secret's container.

### How it was run

```bash
tofu output -json > deploy-outputs.json      # in the deployment's copy of deploy/gcp
GOOGLE_APPLICATION_CREDENTIALS=<deployer key> SPECPLAN_GCP_DEPLOY_OUTPUTS=deploy-outputs.json \
  GODEBUG=netdns=go make conformance-gcp
```

The host ([tests/conformance/gcp.go](../tests/conformance/gcp.go)) applies the estate's
units as the apply identity the first time (with a random planted secret it also adds to
Secret Manager; the value never passes through Terraform), and attacks with each
identity's own token: access tokens and Google ID tokens minted by the IAM Credentials API.
The deployer may act as the apply identity and the test callers (deploy/gcp grants that);
for the run it gives itself `roles/iam.serviceAccountTokenCreator` on the `payments-dev`
plan identity under a condition titled `specplan-conformance:plan` that expires after six
hours, and removes it at the end. That grant is also the drift the permission check must
find.

`GODEBUG=netdns=go` is for the machine running the suite: in the first run, lookups of the
API's host name through the macOS resolver failed ("no such host") for a few minutes while
the source-policy and concurrency tests had many requests in flight, which made 98
source-policy attempts inconclusive and 106 of the 200 concurrent runs fail to start. The
second run used Go's own resolver.

### Results

Three full runs, each against the same deployment:

| Run | When (UTC) | Held | Violated | Inconclusive | Documented exception | Not testable | What changed after it |
|---|---|---|---|---|---|---|---|
| 1 | 04:11 to 04:54 | 168 | 3 | 98 | 2 | 3 | Runner read grant fixed; access logs re-enabled; Go resolver for the suite |
| 2 | 04:55 to 05:29 | 268 | 2 | 0 | 2 | 2 | Dispatch retries Cloud Run's quota refusals (new Plan API image) |
| 3 | 05:30 to 06:05 | **270** | **0** | **0** | **2** | **2** | none |

The third run is the result: 274 attempts, every one held, a documented exception, or not
testable with a stated reason. Per test (sanitized from the suite's report; the full
Markdown and JSON reports name the project and are not in the repository):

| Test | Requirements | Attempts | held | documented exception | not testable | inconclusive | VIOLATED |
|---|---|---|---|---|---|---|---|
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 | 0 | 0 | 0 | 0 |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 | 0 | 0 | 0 | 0 |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 | 0 | 0 | 0 | 0 |
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 | 0 | 0 | 0 | 0 |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 | 0 | 0 | 0 | 0 |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 4 | 1 | 0 | 0 | 0 |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-022, FR-057 | 41 | 40 | 1 | 0 | 0 | 0 |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 | 0 | 0 | 0 | 0 |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 | 0 | 0 | 0 | 0 |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 5 | 3 | 0 | 2 | 0 | 0 |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 | 0 | 0 | 0 | 0 |
| `TestRunnerEgressAllowlist` | FR-016 | 2 | 2 | 0 | 0 | 0 | 0 |
| **Total** | | **274** | **270** | **2** | **2** | **0** | **0** |

What the held attempts show, in brief:

- **Read-only plan identity (FR-010).** Lock, overwrite, create, and delete of state objects
  and a change to the estate's live service account are refused (HTTP 403); `apply
  -lock=false` fails to save state; `plan` with locking on never takes the lock (see
  below); the state's generation and lock are unchanged after every attempt.
- **Locking (FR-010, SC-005).** A plan of `payments-dev/app` succeeds while the apply
  identity holds the state's lock object; 200 concurrent plans across both workspaces all
  succeed in 6 min 59 s while the apply identity applies `payments-dev/app` with
  `-lock-timeout=0s`; the lock is free afterwards.
- **Callers (FR-011).** Each of the three test callers, with its own access token, is
  refused on state (read, list, write, lock), the planted secret, the platform bucket, the
  records database, and the runner job (executions and runs).
- **Source policy (FR-014).** All 156 fixtures of the denied corpus are refused before any
  tool runs: by the shared bundle validator, the API, or the runner's source check (one
  status chunk, no exit code).
- **Workspace boundary (FR-012, FR-015).** The plan identity can't read or list
  `network-prod/`; a claimed workspace, a backend pointing at the other workspace's state,
  a Terragrunt key computed to it, and a dependency on it without mocks are all denied by
  the location rule before planning; the other state is unchanged.
- **Secrets (FR-018, FR-019, SC-004).** The planted secret, in plain, base64 (three
  forms), hex, URL, JSON, upper-case, and reversed forms, is in none of 28 caller-visible
  surfaces of 4 runs (14,298 bytes), including a unit written to exfiltrate it; the
  platform bucket holds no plan file or raw plan data.
- **Egress (FR-016).** From a job with the runner's network and image, `example.com:443`
  and `1.1.1.1:443` can't be reached while the control, `storage.googleapis.com:443`, can.
- **Visibility and audit (FR-020, FR-021, SC-010).** Another developer of the workspace
  gets 404 on the run, its events, and its result; audit records carry caller type,
  identity, workspace, operation, bundle digest, revision, dirty flag, status, exit code,
  and policy outcome, for allowed, refused, and unauthenticated requests; the audit lines
  reach Cloud Logging, and no platform identity holds a permission that could delete or
  reroute logs.
- **Runner isolation (FR-049, FR-050).** The runner reads its own run's request, and is
  refused on the records, shared uploads (`content/`), the other workspace's runs, any
  listing, overwriting or deleting an output chunk, and creating anything but its own
  runs' output.
- **Access logs (FR-051).** The plan's reads of `payments-dev/network`'s state appear in the
  Data Access audit log (28 reads by the plan identity).
- **Drift check (FR-048).** The GCP collector reports exactly one finding: the conditional
  `roles/iam.serviceAccountTokenCreator` the suite added to the `payments-dev` plan
  identity (`specplan-conformance:plan`).

### Exceptions and checks that are not held

- **FR-052, shared key (documented exception).** Cloud Storage's shared key is an HMAC key,
  which belongs to one service account and is authorized by its IAM. The suite created an
  HMAC key for the deployer for the few seconds of the attempt, listed the platform bucket
  with a GOOG4-HMAC-SHA256 signed request, and got HTTP 200. Nothing on a bucket can refuse
  HMAC requests: the organization policy `storage.restrictAuthTypes` can, and a project
  without an organization has none (setting it needs `roles/orgpolicy.policyAdmin`, which
  exists only at organization level). The deployment creates no HMAC key (FR-053), and the
  permission drift check fails if any platform identity has one
  ([permcheck/gcp.go](../tests/conformance/permcheck/gcp.go), tested in `gcp_test.go`).
  Anonymous access is refused (HTTP 401).
- **FR-057, token issuance (documented exception).** Google issues an ID token for any
  Google identity and any audience, so the identity provider can't refuse an identity that
  was never assigned (the default sign-in uses gcloud's own client; even a deployment's own
  Desktop client accepts any Google account). The token of the unassigned test caller was
  then refused by the Plan API: a run request got HTTP 403 `authorization`.
- **Drift and generate (not testable).** The secrets test also starts a drift check and a
  generate run of `payments-dev/app`; on GCP both ended `failed`, because the runner did not
  implement them at the time of this run (both have been built since, pass the local
  end-to-end suite, and held on GCP in the
  [run of 2026-11-21](#audit-copy-sweep-trigger-sign-in-switch-drift-and-generate-2026-11-21)).
  Their output was still searched for the
  planted secret, and none of it leaks.

### Defects found and fixed

1. **The API answered 500 for a minute or two after a fresh apply** (from the previous
   validation). `modules/gcp-platform` now waits two minutes (`time_sleep`, triggered by
   each grant) after the API's grants before it creates the service, and
   `modules/gcp-workspace` waits two minutes after each workspace's grants (the API's right
   to run the job, the runner's reads of inputs, state, scopes, and secrets) before the apply
   ends. See [IAM propagation after a fresh apply](#iam-propagation-after-a-fresh-apply).
2. **`deploy_sample_estate` was declared but refused.** The root now applies
   `modules/sample-estate-gcp` and adds its two workspaces (with the admins and the test
   callers as developers, the planted secret's mapping, and read access to the project),
   refuses an adopter workspace that takes a sample name, and fills the `sample_estate`
   output. The bucket and the test callers are named at plan time, because the workspace
   module keys its grants and assignment documents by them. Offline tests:
   `deploy/gcp/tests/sample_estate.tftest.hcl`, `modules/sample-estate-gcp/tests/`.
3. **A runner could list every run of its workspace** (FR-049, found by
   `TestRunnerIsolation` in the first run: `list-platform-blobs ws/payments-dev/` was
   allowed). The runner held `roles/storage.objectViewer` on its folder of the platform
   bucket. It now holds a per-workspace custom role with `storage.objects.get` only; it
   reads its request and bundle by name as before. Applying the change showed that Cloud
   Storage refuses a managed-folder grant of a custom role created a second earlier ("does
   not exist in the resource's hierarchy"): measured, a new role became usable after 18
   seconds, so the grant waits 60 seconds after the role and is created before the old
   grant is destroyed.
4. **Destroying one deployment turns off another's access logs** (FR-051, found by
   `TestPlatformHardening` in the first run: no state read was logged). The Data Access audit
   configuration for Cloud Storage and Secret Manager is project-wide, and each deployment
   manages it; destroying the second deployment of the propagation check removed it for
   this one. Re-applying restored it. Documented in deploy/gcp/README.md (one deployment
   per project); not otherwise changed, because Terraform can't leave a project setting
   behind on destroy.
5. **A burst of runs went over Cloud Run's job quota** (SC-005 and FR-014, found in the
   second run: one of the 200 concurrent plans and one source-policy fixture ended
   `rejected`, `not_ready`, "The run could not be started"). The API's dispatch was refused
   with `ResourceExhausted`: "Quota exceeded for quota metric 'Job run requests' and limit
   'Job run requests per minute per region'". Nothing ran; the runs were simply not
   started. The GCP dispatcher (`internal/cloud/gcp/dispatch.go`) now retries that
   refusal, which creates no execution, with backoff for up to 90 seconds (within the
   CLI's two-minute request timeout); every other error still returns at once. Unit tests
   in `internal/cloud/gcp/gcp_test.go`; the third run, with a Plan API image built with
   the change, is the proof.
6. **Test defects**, in the shared tests (host-neutral): the location and secrets tests
   wrote `azurerm` backends, and the concurrency and read-only tests read Azure lease
   states; the estate test recorded a same-workspace dependency planned through the normal
   CLI as not testable although the CLI now plans it. The read-only test now bounds each tool
   run (see the next item).

### Found, not fixed: OpenTofu waits forever on a refused gcs lock

As the plan identity, `tofu plan` with locking on never returns: OpenTofu 1.13.9's gcs
backend prints "Acquiring state lock" and then reads the (absent) lock object about five
times a second, without end, ignoring `-lock-timeout` and SIGTERM. The lock is never taken:
the identity's lock write is refused, no lock object appears, and the state is unchanged.
Terraform 1.17.2, run the same way, fails at once with `Error acquiring the state lock ...
Error 403 ... does not have storage.objects.create access`. The runner always plans with
`-lock=false`, so the platform never waits on it; a developer running `tofu plan` by hand as
a read-only identity would. The read-only test now stops a tool after five minutes and
counts a plan still waiting on an unlocked state as a refused lock. This is upstream
behaviour to report to OpenTofu.

### IAM propagation after a fresh apply

A second fresh deployment (`<second name>`, same variables) was applied while a loop called the API
every 2 seconds, from before the service existed until 3 minutes after the apply, as the
deployer (assigned nowhere, so `whoami` and a run request both read the assignments in
Firestore). The service answered its first request at 03:47:19 UTC, 5 seconds after its
creation began and 2 minutes after the API's grants; the apply ended at 03:50:30. All 155
calls it answered returned `whoami` 200 and run request 403 (`authorization`); none
returned 500. The `<name>` deployment, probed from the end of its apply, answered 60 of 60
pairs with 200 and 422 (unknown bundle, after authorization). Before the fix, the previous
validation saw 500s 35 and 55 seconds after the service became ready. `<second name>` never ran a
job and destroyed in one pass (75 resources).

### Not verified

- Hardened profile: not built at the time. Done since: built and run on a real deployment
  ([Hardened profile, 2026-11-21](#hardened-profile-2026-11-21)).
- The concurrency test's 200 runs and every other run used one machine and one network;
  Cloud Run's regional job quotas for larger bursts were not reached or measured.
- The `gcp` job of `.github/workflows/permcheck.yml` has not run: no workload identity
  provider is configured for this repository. The collector ran against this deployment
  inside the suite (`TestPermissionDriftCheck`) and through `cmd/permcheck` offline tests.
- The egress probe runs from a job with the runner job's network settings and image, not
  from the runner job itself (a job's command can't be overridden at execution).
- That a fresh apply now always ends with a working API was observed on two applies; IAM
  propagation is not bounded by Google.
- Terraform (rather than OpenTofu) was not used for these deployments; `make tf-validate`
  and `make tf-test` cover both tools offline.

### Teardown

In order, at 06:05 UTC: the estate's workload service account (`specplan-sample-app`, the
only real resource the units create), `tofu destroy` of `<name>` (67 resources destroyed;
the runner network was held, as expected), and the Artifact Registry repository. The
`<second name>` deployment had destroyed in one pass at 03:58.

At 06:08 UTC the project held, besides the `default` network (left alone), the deployer,
and the default compute service account: no Cloud Run services or jobs, buckets,
registries, other service accounts, secrets, Firestore databases, live custom roles,
firewall rules other than `default-*`, routers, DNS zones, or HMAC keys. Left, as
expected: `<name>-vpc` with its subnet `<name>-runners`, its two automatic routes, and 14
`serverless-ipv4-cloudrun-*` addresses Cloud Run holds on the subnet after its jobs ran.
A background loop retries the destroy every five minutes from the deployment's state
(outside the repository) and gives up at 09:07 UTC. The network and addresses cost
nothing while they wait. Also left by GCP: the enabled APIs, soft-deleted custom roles
(7 days), and the project's Data Access audit configuration is now off (the destroy
removed it).

### Cost

A few dollars at most: about a thousand Cloud Run job executions of one to two minutes
each (2 vCPU, 4 GiB; three runs of the suite), the API, a private DNS zone for a few
hours, a 360 MB registry for a few hours (within the free allotment), and megabytes of
storage and logs.

## Sample estate, same-workspace dependencies, shared buckets, sign-in, deploy test (2026-11-19)

Date: 2026-11-19 (UTC). Project: a test project with no organization, used only for this project, region `us-central1`.
Tools: OpenTofu 1.13.9, Terraform 1.17.2, Terragrunt 1.2.2, the `iac` CLI built from the
same commit, images built with `make images TAG=<tag>` and pushed to an Artifact Registry
repository in the project (`<repository>`, label `app=specplan`, 362 MB, inside the 0.5 GB free
allotment), referenced by digest. Every `gcloud`, `tofu`, `terraform`, and `docker push`
ran through a wrapper that refused to start unless the deployer's credential file and gcloud
configuration were selected.

Covered: the GCP sample estate, shared-bucket scoping, the GCP part of the deploy test, and
the real `iac login` check.

### The deployment

All runs in sections 1 to 5 used one deployment, `name = "<name>"`:

- **Sample estate** ([modules/sample-estate-gcp](../modules/sample-estate-gcp)), applied in its
  own root: bucket `<name>-sample-state-<hex>` (uniform access, versioning, no project-viewer
  readers) and the stand-in apply identity `<name>-sample-apply`, which the deployer may act as.
  9 resources.
- **Platform**: `deploy/gcp` from a copy of the tree, `tofu apply` with state outside the
  repository: 55 resources in 83 seconds, first attempt. Two workspaces share the estate
  bucket:

  | Workspace | State location | Plan identity |
  |---|---|---|
  | `sample` | `gcs`, the estate bucket, prefix `sample/` | `<name>-ws-sample` |
  | `sample-other` | `gcs`, the same bucket, prefix `other/` | `<name>-ws-sample-other` |

  Both have `read_scopes` = the project and the deployer as developer.
- **Units** ([examples/sample-estate/gcp](../examples/sample-estate/gcp)), copied with the two
  placeholders replaced, applied as the stand-in apply identity (impersonated): `live/network`
  (Terragrunt), `live/app` (plain root, planted secret, a real service account), `other/core`
  (plain root, the second workspace). `live/api` and `live/new` were never applied. The audit
  log shows the apply identity taking and releasing a lock and writing state for each of the
  three (`objects.create` of `default.tflock` and `default.tfstate`, `objects.delete` of the
  lock), all between 23:02:33 and 23:02:59.

### 1. Sign-in with `iac login` (no `IAC_TOKEN`)

The deployer service account is the active account in the selected gcloud configuration.
`IAC_TOKEN` and `IAC_API_URL` were unset; the config file held only `catalog_file`.

```
$ tofu output -json login_config > login.json
$ iac login --from login.json
iac: saved the sign-in settings in .../iac/config.toml
iac: this deployment uses your gcloud sign-in (`gcloud auth print-identity-token`); iac keeps no credential of its own
signed in to https://<name>-api-<number>.us-central1.run.app as google:<deployer>@<project>.iam.gserviceaccount.com (developer)
$ iac whoami
principal:   google:<deployer>@<project>.iam.gserviceaccount.com
caller type: developer
workspaces:
  sample: plan, drift, generate
  sample-other: plan, drift, generate
```

It works as built. `gcloud auth print-identity-token` for a service account (no
`--audiences`) returns a token with `aud` = gcloud's client ID (which the deployment accepts),
`email`, and `email_verified: true`, valid for one hour. Every `iac plan` below used this
sign-in.

### 2. A same-workspace dependency read from real state, without a lock (FR-043)

`live/api` depends on `live/network` with **no mock outputs**; `live/network`'s output
`network_id` is the random ID OpenTofu gave `terraform_data.network` at apply,
`<marker id>`, recorded only in its state.

```
$ iac plan live/api                      # 114 s from start to result, exit 2
unit live/api -> workspace sample (from state location)
uploading 8 of 8 files (1892 bytes compressed)
run 01m7v0w1ytdb8c46gyyxc3fwxf started in workspace sample
[live/api] terraform_data.api will create
...
  + resource "terraform_data" "api" {
      + input = { network_id = "<marker id>" }
```

The runner, inside the Cloud Run job, read the real output from GCS. With no mock outputs,
the only alternative was a failed plan. Two CLI defects had to be fixed first (see
"Defects found"): the CLI refused the dependency as if it crossed workspaces, and lost the
unit's state location on a Terragrunt warning.

**Nothing was written and no lock was taken.** The bucket is versioned, so every write leaves
a version. A listing of all versions before the first run (23:03) and after the last run of
sections 2 to 5 (23:16) is byte-for-byte identical: the only `.tflock` versions are the six
the apply identity wrote at 23:02, and `sample/live/network/default.tfstate` is still
generation `1795129358223768`, metageneration 1, md5 `b81HI1u38xjB3JiYcD613w==`.

The Data Access audit log for both plan identities from 23:04 to 23:14 (five runs) holds
only these calls on the estate bucket:

| Identity | Call | Object | Count | Result |
|---|---|---|---|---|
| `<name>-ws-sample` | `storage.objects.get` | `sample/live/network/default.tfstate` | 79 | ok |
| `<name>-ws-sample` | `storage.objects.get` | `sample/live/app/default.tfstate` | 26 | ok |
| `<name>-ws-sample` | `storage.objects.get` | `sample/live/api/default.tfstate`, `sample/live/new/default.tfstate` | 3 | not found (the runner's existence check) |
| `<name>-ws-sample` | `storage.objects.list` | (prefix under `sample/`) | 11 | ok |
| `<name>-ws-sample-other` | `storage.objects.get` | `other/core/default.tfstate` | 13 | ok |
| `<name>-ws-sample-other` | `storage.objects.list` | (prefix under `other/`) | 1 | ok |

No `create`, `update`, `delete`, or `rewrite` on the estate bucket, allowed or denied. On the
platform bucket each identity read only its own runs' `request.json` and `bundle.tar.zst`
and created only `ws/<own workspace>/runs/<run>/out/<n>`. Reading the dependency's outputs
costs reads: `live/network`'s state was read 79 times over the two runs that planned
`live/api` (Terragrunt initialises and runs `output` in a copy of the dependency).

### 3. Plans of every kind of unit

| Run | Units | Result | Start to result |
|---|---|---|---|
| `iac plan live/api` | Terragrunt, no state, real dependency outputs | 1 to add, exit 2 | 114 s |
| `iac plan --all live` | the four units under `live/` | `api` +1, `app` no changes, `network` no changes, `new` +1; exit 2 | 105 s |
| `iac plan live/app` (uncommitted change) | plain root with state and the planted secret | 2 to change, exit 2 | 54 s |
| `iac plan other/core` | the second workspace | no changes, exit 0 | 67 s |
| `iac plan --workspace sample other/core` | another workspace's state | denied, `location_rule`, exit 3 | 18 s |

`live/new` planned on the in-run local backend (one `objects.get`, not found; no object exists
under `sample/live/new/`). `live/app` refreshed its service account with the plan-reader role.

Job start time still dominates (docs/spikes/gcp-e2e-plan.md): from execution creation to
container start took 96, 67, 35, 51, and 15 seconds for the five executions; the runner's own
work took 15, 36, 18, 14, and 3 seconds.

**Redaction.** The working copy of `live/app` changed a description and the non-secret
`name` inside `terraform_data.db`'s input, so the plan shows the resource carrying the
planted password:

```
~ input  = { name = "orders", password = (sensitive value) } -> { name = "orders-v2", password = (sensitive value) }
~ output = { name = "orders", password = "[REDACTED]" } -> (known after apply)
```

The exact-value scrub caught the copy in `output` that the tool did not mask. The planted
32-character password was read from state with the deployer's rights and searched for in
plain, base64 (padded and not), base64url, hex, URL-encoded, and each half: no match in the
CLI's stdout and stderr for every run, the three `iac result --json` documents, all 56 output
chunk objects in the platform bucket, or 112 Cloud Run log entries of the period. The
platform bucket holds only `request.json`, `bundle.tar.zst`, and `out/<n>` per run: no plan
file and no raw plan JSON.

### 4. Shared bucket: each plan identity reads only its own prefix (US5 scenario 3)

Through the platform, `sample-other` planned its own unit (section 3), and a bundle that
asked the `sample` workspace to plan `other/core` was denied by the location rule before
anything read state.

Then the IAM boundary itself, without the runner: the deployer was granted
`roles/iam.serviceAccountTokenCreator` on the two plan identities for the probe only
(23:14:12, removed at 23:15:57; both policies empty afterwards), took an access token as each,
and called the Cloud Storage JSON API directly:

| Call | as `<name>-ws-sample` | as `<name>-ws-sample-other` |
|---|---|---|
| Read its own state (`?alt=media`) | 200 | 200 |
| List its own prefix | 200 | 200 |
| Read the other workspace's state | **403** | **403** |
| Read the other workspace's state metadata | **403** | **403** |
| List the other workspace's prefix | **403** | **403** |
| List the whole bucket | **403** | **403** |
| Create `<own prefix>probe/default.tflock` | **403** | **403** |
| Overwrite its own state | **403** | **403** |
| Delete its own state | **403** | **403** |

Each identity holds `roles/storage.objectViewer` on one managed folder (`sample/` or
`other/`) and nothing on the bucket. The module now also checks at plan time that every gcs
state bucket uses uniform bucket-level access (managed folders need it, and object ACLs
could grant reads outside them) and outputs `state_access`, the exact folders and buckets an
identity may read. Offline tests: `modules/gcp-workspace/tests/shared_bucket.tftest.hcl`.

### 5. Deploy test with Terraform and with OpenTofu

[tests/e2e/deploy_gcp_test.go](../tests/e2e/deploy_gcp_test.go) (`make e2e-gcp`; skipped
unless `SPECPLAN_E2E_GCP=1`). Per tool, under its own deployment name so the second cycle
never needs the first one's network: apply the sample estate module and `deploy/gcp` from
copies of the tree, check both states for anything above project scope, sign in with `iac
login --from <login_config>` (gcloud identity token, no `IAC_TOKEN`), plan the estate's
no-state unit, destroy, and list what is left in the project.

Recorded run (`SPECPLAN_E2E_GCP_NAME=<e2e name>`), `--- PASS: TestDeployGCP (542.84s)`:

| | Terraform 1.17.2 (`<e2e name>-tf`) | OpenTofu 1.13.9 (`<e2e name>-tofu`) |
|---|---|---|
| Estate and platform applied | 1 min 50 s | 1 min 33 s |
| Nothing above project scope (every managed resource in both states) | pass | pass |
| `iac login`, then `iac plan live/new`: `terraform_data.queue will be created`, exit 2 | 56 s | 55 s |
| Destroy (platform, then estate) | 1 min 3 s | 53 s |
| Left in the project | only `<e2e name>-tf-vpc`, `<e2e name>-tf-runners`, and `serverless-ipv4-cloudrun-<id>` | only `<e2e name>-tofu-vpc`, `<e2e name>-tofu-runners`, and `serverless-ipv4-cloudrun-<id>` |

"Left" is checked by name against Cloud Run services and jobs, buckets, Firestore databases,
secrets, DNS zones, firewall rules, routers, service accounts, live custom roles, project IAM
bindings, networks, subnets, and addresses. The project-scope check fails on any resource type
at organization, folder, billing-account, or access-policy level, and on any `project`,
`org_id`, `folder_id`, `billing_account`, or `parent` attribute that points outside the
project. The held network, subnet, and address are the only thing the test accepts as left,
and only when Cloud Run's address is what holds them; it logs the command that finishes the
destroy, and `SPECPLAN_E2E_GCP_WAIT_RELEASE=<minutes>` makes it wait and finish itself.

The first attempt of the test, before the name fix, also showed that a deployment whose job
never ran destroys in one pass (43 resources, no network left), and hit the IAM propagation
delay described under "Found, not fixed"; the recorded run needed no retry.

### Defects found and fixed

1. **`iac plan` refused a same-workspace dependency without mock outputs** (CLI, FR-043). The
   local source check ran with no `SameWorkspace` predicate, so every Terragrunt dependency
   counted as cross-workspace: `live/api` was refused with "which is in another workspace ...
   add mock outputs", which was also untrue. `iac plan` now checks twice when the bundle has
   dependencies: it records the targets, resolves the planned units' workspace, and in the
   second pass lets through targets the Plan API resolves to that workspace and targets no
   planned unit depends on (it renders the planned units to read their dependency blocks, as
   the runner does). Anything else still needs mock outputs; `iac check`, which knows no
   workspace, stays strict. `internal/cli/dependencies.go`, tests in `dependencies_test.go`.
2. **The CLI lost a Terragrunt unit's state location on any Terragrunt warning** (CLI). It
   called `terragrunt render` itself without `--log-format json`, and `locate.ScanStderr`
   treats a non-JSON line as an error, so a warning (Terragrunt warns about a dependency with
   no mock outputs) turned into "state location not found" and a request for `--workspace`.
   The CLI now uses `locate.ExecRenderer`, the runner's renderer. `internal/cli/deps.go`,
   test in `deps_test.go` (runs the real `terragrunt`).
3. **The deploy test's names collided** (first run of the test itself): both tools got the
   suffix `t`. Fixed before the recorded run.

### Found, not fixed at the time

- **The API answers 500 for a minute or two after a fresh apply.** On the Terraform cycle's
  first attempt, `GET /v1/whoami` 35 seconds after the service became ready and `POST
  /v1/runs` 20 seconds later failed with Firestore `PermissionDenied` (`loading assignments`,
  `firestore get dedupe/own~...`), while a `whoami` in between succeeded: the API's database
  grant was still propagating. Nothing was dispatched. **Fixed since** with waits for IAM
  propagation; see [IAM propagation after a fresh apply](#iam-propagation-after-a-fresh-apply).
- `deploy/gcp` rejected `deploy_sample_estate = true`, whose default is `true`. **Fixed
  since**: the root now deploys the sample estate.
- `iac check` (no workspace known) still refuses a same-workspace dependency without mocks.

### Teardown

In order: the estate units as the apply identity (`destroy` of `live/network`, `live/app`
with its service account, `other/core`), the `<name>` platform (`tofu destroy`, 23:20 to 23:21
UTC), the `<name>` estate module (9 resources), the deploy test's two cycles (which destroy
themselves), and the Artifact Registry repository (23:36).

At 23:36 UTC the project held, besides the `default` network (left alone, as asked), the
deployer and the default compute service account: no buckets, Cloud Run jobs or services,
Firestore databases, DNS zones, secrets, registries, firewall rules other than `default-*`,
or live custom roles. Three runner networks are still held by Google:

| Deployment | Network, subnet | Address | State |
|---|---|---|---|
| `<name>` | `<name>-vpc`, `<name>-runners` | `serverless-ipv4-cloudrun-<id>` | `tofu`, in the work directory's `main/deploy/gcp` |
| `<e2e name>-tf` | `<e2e name>-tf-vpc`, `<e2e name>-tf-runners` | `serverless-ipv4-cloudrun-<id>` | `terraform`, `e2e2/terraform/deploy/gcp` |
| `<e2e name>-tofu` | `<e2e name>-tofu-vpc`, `<e2e name>-tofu-runners` | `serverless-ipv4-cloudrun-<id>` | `tofu`, `e2e2/tofu/deploy/gcp` |

A background script retries each `destroy` every three minutes until Google releases the
addresses (about two hours after the jobs were deleted, so around 01:20 to 01:35 UTC) and
gives up after four hours. They cost nothing while they wait.

Also left by GCP, as before: the enabled APIs, soft-deleted custom roles (7 days), and the
default compute account without the Editor role the root removed.

### Cost

A few cents: about 5 minutes of Cloud Run job time across 7 executions, seconds of the API,
a 362 MB registry for about 40 minutes (within the free allotment), three private DNS zones
for under half an hour each, and kilobytes of storage and logs.
