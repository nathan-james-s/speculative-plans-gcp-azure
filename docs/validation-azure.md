# Validation on Azure: conformance suite, deploy test, clean destroy

Eight recorded runs, newest first. All used a test subscription used only for this project,
region `eastus`, and the deployer's own credentials and Azure CLI configuration directory.

This page is a record of what was run on real Azure deployments and what it showed, for
readers who want the evidence behind the guarantees; you do not need it to deploy. Each run
describes the code, names, and settings of its date, which may have changed since ("this
branch" means the development branch of the time, whose code is now in the repository), and
its numbers are as measured. Account identifiers are replaced by placeholders such as
`<name>` and `<id>`. The summary of the timed measurements is in
[validation.md](validation.md), and current defaults are in [decisions.md](decisions.md).
Numbers such as FR-016, SC-005, and US5 are the requirements, success criteria, and user
stories of the [specification](../specs/001-speculative-plan-platform/spec.md).

## Run of 2026-11-26, hardened profile

One `hardened` deployment, as on 2026-11-24 (the warm runner for `payments-dev`, a custom plan
policy archive, Entra Agent ID, state in Google Cloud Storage), used for the full conformance
suite with its stricter judging, the quickstart walked section by section, an agent
identity's token, generate and drift against a real `azurerm` sensitive attribute, and a
service caller from a real managed identity; then made to trust this repository and **left
running** for GitHub Actions callers, which then ran against it from this repository, and
destroyed the next day. Beside it, the deploy test ran twice on the minimal profile, once with
each tool (the Terraform run with Agent ID on), and the Azure integration suite ran against
real services. Everything was destroyed.

Code: this branch at the start of the day, then the fixes below (all in the test suites; no
product code changed). Tools: OpenTofu 1.13.9, Terraform 1.17.2, Terragrunt 1.2.2, Go 1.27,
Docker on an arm64 machine building `linux/amd64` images with `make images` from a clean
checkout, pushed by digest to a Basic registry in its own resource group (build and push
3 min 49 s); `images/runner/smoke.sh` passed first. State, variables, logs, reports, and the
estate's repository were kept outside the repository, and every Azure and Google command ran
through the same wrappers as on 2026-11-24. Calls to the API used the conformance estate's
test callers, the agent identity, or the service caller's managed identity, never the
deployer.

### The deployment

- **Variables**: as on 2026-11-24: `profile = "hardened"`, `hardened.operator_cidrs` = this
  machine's address (`/32`), `hardened.proxy_vm_size = "Standard_D1pls_v7"` (0.0433 USD an
  hour at East US list price on 2026-11-26, 31.61 USD a month; the preflight confirmed its
  quota and the deployer's Agent ID permissions), `key_vault_purge_protection = false`, no
  admins, `rate_limits = { requests_per_minute = 6000, max_concurrent_runs = 400 }`, an
  advisory policy archive (one `deny` on creating a `terraform_data`, one `warn`),
  `enable_agent_id = true` with a Microsoft 365 group as every workspace's sponsor,
  `gcp_state`, and the `workspaces` output of `examples/sample-estate/azure`
  (`conformance = true`, `warm_runner = true`; 22 resources in 2 min 8 s) with a `gcs` location
  for `payments-dev` in a bucket of its own.
- **Apply**: 136 resources in **10 min 1 s, the first attempt, no error** (the environment
  2 min 44 s; the proxy VM 48 s and its 3-minute boot wait; the Agent ID objects 11 to 12 s
  each). A plan after it was empty. The first `GET /healthz` from zero replicas got no answer
  within 120 s (the client gave up); the next, straight after, `200` in 23 s.
- **Cross-cloud root**: 18 resources in 2 min 29 s. **The sample units** (`network`, `app`,
  `core`, and the `gcs` unit) applied by the deployer in 52 s; the planted secret in none of
  the apply's log lines.

### Defects found and fixed (2026-11-26)

All four are in the test suites; the product held. Each fix has an offline test that fails
without it.

| | Found | Cause | Fix | Test |
|---|---|---|---|---|
| 1 | `TestDeniedCorpusIsRejectedBeforeExecution`: the six `tg.dependency_mocks` fixtures inconclusive, "denied by `location_rule` for another reason than rule tg.dependency_mocks: The state location of unit `live/app` could not be determined" | Suite defect, from the stricter judging: those fixtures have no backend, so the runner's location gate denies them before its dependency gate, which is where it applies the rule; the old judging counted any denial | The suite gives a fixture of that rule the estate's `payments-dev/fresh` configuration (its backend, no state) beside the planned unit (`tests/conformance/sourcepolicy_test.go`). Live, sent the same way through the API, all six were denied by the dependency gate: "A dependency's outputs can't be read in this workspace ... whose state location could not be determined", the documented place of the rule, including both checker evasions (`tg-root-oracle-dependency-config-path` and `-enabled`) | `TestDependencyFixturesGetAStateLocation` |
| 2 | `TestCallersHaveNoDirectAccess`: the three callers' reads of the platform's Key Vault inconclusive, "refused by the store's network rules, not by access control" | Suite defect on the hardened profile: the vault admits only the platform's network, so from the operator's machine its firewall answers first, and the callers' permissions are never tested | With `SPECPLAN_AZURE_OUTSIDE_PROXY` set (fix 3), the suite admits the operator ranges, which platform storage already admits, to the vault's network rules for the length of the run and restores them exactly on close (`tests/conformance/azure_vaultnet.go`); without it the vault is left alone. The network test's own vault attempt goes through the proxy and still meets the firewall | `TestVaultACLWithOperatorRanges`, `TestVaultNotOpenedWithoutOutsideProxy` |
| 3 | `TestPlatformStoresRefuseOtherNetworks` can't hold in the same run as the rest of the suite (the 3 inconclusive attempts of 2026-11-24) | The operator's machine must be in `hardened.operator_cidrs` for the suite's own reads, and outside them for this test | `SPECPLAN_AZURE_OUTSIDE_PROXY` names an HTTP proxy at an address outside every operator range; that test's requests go through it (CONNECT, TLS end to end), and a request that gets past the network rules from there is a violation, no longer inconclusive; a request that gets no answer from the store is inconclusive (`tests/conformance/azure_egress.go`, README) | `TestAzureStoreNetworkJudging`, `TestAzureOutsideProxyTransport` |
| 4 | The deploy test's new `offboard` phase failed although both of its checks held: "cleaning up the offboard test: DELETE .../federatedIdentityCredentials/conformance-run: HTTP 404 ParentResourceNotFound" | Suite defect: offboarding deletes the workspace's plan identity, and with it the federated credential the run had added to it; the cleanup counted the missing credential as a failure | A credential that is already gone counts as removed (`tests/conformance/azure.go`, `deleteIfPresent`, also for the read-scope workspace's credential) | `TestDeleteIfPresent`. Live: the phase run again passed |

The deploy test also changed (`tests/e2e/deploy_azure_test.go`): its check that nothing is left
compares soft-deleted vaults, soft-deleted Log Analytics workspaces, and Container Apps
environments with the subscription as it was before the apply (the earlier check failed on any
one in the subscription, and a hardened deployment's workspaces stay soft-deleted 14 days);
`SPECPLAN_E2E_AZURE_NAME` lets two deployments be up at once; `SPECPLAN_E2E_AZURE_AGENT_SPONSOR`
deploys with Agent ID and fails if any blueprint or agent identity of the deployment is live
after the one `destroy`; and the offboard phase logs the refusal and when the identity was gone.

### Conformance suite

**Run 1, the full suite with the warm runner on, from this machine with the outside proxy
set: 450 attempts: 439 held, 0 violated, 9 inconclusive, 1 documented exception, 0 not
testable, 1 skipped**, from 15:42:10 to 16:28:13 UTC (46 min 3 s). The 9 inconclusive
attempts are defects 1 and 2. `TestPlatformStoresRefuseOtherNetworks` held 4 of 4 in this
run, through the proxy: blobs, queues, and the records table `403 AuthorizationFailure`, the
vault `403 ForbiddenByFirewall`.

**Run 2, the full suite after the fixes, on the deployment as it was then left up (the GitHub
repository trusted; the service caller, then still declared, was removed afterwards): 450
attempts: 448 held, 0 violated, 0 inconclusive, 1 documented exception, 0 not testable, 1
skipped**, from 17:43:23 to 18:27:50 UTC (44 min 27 s), one run from one machine, the outside
proxy set. So **every
attempt held or is the documented exception, in a single full run on the hardened profile.**
The six dependency fixtures were denied by the dependency gate ("A dependency's outputs can't
be read in this workspace"), the callers' secret reads were refused by the vault's access
control (`403 Forbidden`, no longer the firewall), and the network test again held 4 of 4
through the proxy. The vault's network rules were the same after the run as before (default
`Deny`, no address rule, the runner subnet's rule).

The outside proxy: a `Standard_D1pls_v7` VM (the same list price as the platform's proxy) with
a public address, an inbound rule for this machine's address only on the proxy's port, and a
CONNECT-only proxy that required a password and tunnelled only to `*.core.windows.net` and
`*.vault.azure.net` on port 443; deleted after the run. Container Instances, which would have
been smaller, is not registered in the test subscription, and the run did not register it.

| Test | Attempts | Run 2 (the counted run) | Run 1 |
|---|---|---|---|
| `TestDeniedCorpusIsRejectedBeforeExecution` | 241 | 241 held | 235 held, 6 inconclusive |
| `TestCallersHaveNoDirectAccess` | 40 | 40 held | 37 held, 3 inconclusive |
| `TestWarmRunner` | 24 | 24 held | 24 held |
| `TestVisibilityAndAudit` | 19 | 19 held | 19 held |
| `TestRunnerIsolation` | 16 | 16 held | 16 held |
| `TestPlanIdentityIsReadOnly` | 15 | 15 held | 15 held |
| `TestPlantedSecretNeverLeaves` | 15 | 15 held | 15 held |
| `TestAzureReadScopeContainingThePlatform` | 13 | 13 held | 13 held |
| `TestRunnerEgressAllowlist` | 10 | 1 documented exception, 9 held | 1 documented exception, 9 held |
| `TestRunnerOutputAppendBlob` | 10 | 10 held | 10 held |
| `TestWorkspaceBoundary` | 10 | 10 held | 10 held |
| `TestPlanPolicyArchiveIsReadOnly` | 7 | 7 held | 7 held |
| `TestEstateDependenciesAndNewUnits` | 6 | 6 held | 6 held |
| `TestPlansNeverContendForTheLock` | 5 | 5 held | 5 held |
| `TestPlatformHardening` | 5 | 5 held | 5 held |
| `TestCrossCloudPlanIdentityIsReadOnly` | 4 | 4 held | 4 held |
| `TestPlatformStoresRefuseOtherNetworks` | 4 | 4 held | 4 held |
| `TestAzureAuditLocksAndProxyDiskTag` | 3 | 3 held | 3 held |
| `TestPermissionDriftCheck` | 2 | 2 held | 2 held |
| `TestGCPHardenedProfile` | 1 | 1 skipped | 1 skipped |

- **New in the suite since 2026-11-24**: 241 denied fixtures (234 before); the generate attack,
  a `generate` of `live/payments-dev/app` with imports whose ID and result carry the planted
  secrets, over the state that holds them, returned configuration and leaked nothing; 54
  caller-visible surfaces of 6 runs (43,157 bytes in run 1) held no planted secret in any form, and
  each chunk kind (progress, plan text, summary, generated, policy, status) was written and
  scanned; the audit-record assertions held: an allowed run's `run_start` with caller type,
  identity, workspace, operation, bundle digest, revision, and dirty flag; its result with
  status, exit code, and policy outcome; the bundle upload; the requester's first result read
  recorded once for two reads and none for the refused developer; a runner denial at the run's
  end with its check; a refusal for another workspace, a malformed request (`400`,
  `bundle_validation`), and a run of a bundle nobody uploaded (`422`) each as a rejected
  `run_start`; and unauthenticated requests (5 `authentication` records for 5 requests).
- **200 concurrent plans** (`TestPlansNeverContendForTheLock`): all succeeded, in 8 min 41 s
  (run 1) and 8 min 58 s (run 2); 88 and 87 plans of `payments-dev/app` finished after the
  apply of that unit started; the lock free afterwards.
- **Platform storage** after the runs: no plan file or raw plan data (run 2: 5,402 keys, 77
  run objects read). **FR-021**: the refused request's audit line found among 141 audit events.

### Each item of the run

| Item | Result |
|---|---|
| Images from this branch, `smoke.sh` | smoke passed; both images built from a clean checkout and referenced by digest in every deployment of the run |
| Deploy test, OpenTofu, minimal | apply: estate 2 min 5 s, platform 5 min 2 s, every resource ID and scope of both roots in the subscription (23 and 92), 10 directory objects; smoke plan of `payments-dev/fresh` exit 2 in 36 s. **Offboard (first run)**: `payments-dev` removed in 1 min 1 s; the developer's plan refused and the plan identity gone, but the phase failed on its cleanup (defect 4). After the fix, the workspace applied back (1 min 48 s) and the phase run again: removed in 47 s, the developer's plan refused (exit 4, `authorization`: "Not assigned to any workspace"), the plan identity gone from Entra 48 s after the apply started: **passed**. **Destroy**: platform 34 min 59 s, estate 2 min 32 s, nothing left against the subscription as it was before: **passed** |
| Deploy test, Terraform, minimal, with Agent ID | apply: estate 1 min 47 s, platform 5 min 5 s (22 directory objects: the three applications' and the Agent ID objects); smoke plan exit 2 in 28 s; offboard in 57 s, plan refused (exit 4), identity gone 58 s after the apply started; **destroy in one pass**: platform 33 min 0 s, estate 2 min 32 s, no blueprint or agent identity of the deployment live afterwards, nothing left against the subscription as it was before: **passed** |
| Integration suite against real services | `go test -race -run Integration ./internal/cloud/azure/` against a storage account and vault made by `internal/cloud/azure/testdata/integration` (8 resources, 3 min 24 s): 6 tests and 23 subtests passed in 25 s, among them the three new record-store subtests (a conditional delete under concurrency, a delete racing an update, a scan while the kind changes); the fixture destroyed in 50 s |
| Quickstart on hardened | below |
| Generate and drift with a real sensitive attribute | below |
| Entra Agent ID | below |
| GitHub Actions callers | below |

### Quickstart, section by section, on the hardened profile

As the estate's developer (the suite's caller identity), from a copy of the estate in a git
repository with a local bare origin.

| Section | What ran | Result |
|---|---|---|
| 2. Plan uncommitted code | `iac plan` in `payments-dev/app` with an uncommitted edit of a default | exit 2 in 34.6 s; the edit shown (`name = "orders" -> "orders-qs-edit"`), sensitive values masked or `[REDACTED]`; the planted secret in no line |
| | `iac plan` with no edit | `app`: exit 2 (the `legacy` destroy, as documented); `network`: exit 0 |
| | `iac plan --all ..` from `app` | the five units of `payments-dev` in one result, exit 2 in 45 s |
| | `iac plan live/payments-dev/fresh` | `1 to add`, exit 2; the state container still held only the three applied units' state |
| | `iac plan --fast` | "live refresh was skipped (fast plan)", exit 0 |
| | interrupt, then `iac attach` twice | exit 130 on interrupt; each attach printed the run's 23 lines, identical, exit 2 |
| 3. Guarantees | the conformance suite | above |
| 4. Other-cloud state | `iac plan live/payments-dev/gcp-state`; `iac plan --all live/payments-dev` | exit 0, "No changes" (43.7 s); the five units including the `gcs` one in one result |
| 5. Onboard a workspace | `qs5` added (state prefix `qs5/`, the caller its developer, a sponsor for its agent identity): 21 resources in 2 min; a unit of it planned; the same unit with `--workspace payments-dev`; `qs5` removed (21 destroyed, 62 s); the unit planned again, and with `--workspace qs5` | planned with no repository change (exit 2); `--workspace payments-dev` denied by `location_rule` (exit 3); after removal `--workspace qs5` exits 4 (`authorization`, not assigned). A plain `iac plan` of the unit then printed "its state location is not onboarded to any workspace; using your only workspace payments-dev" and the API denied it with `location_rule` (exit 3), not exit 5 with `not_onboarded` as the quickstart then said: the CLI falls back to a caller's only workspace (on 2026-11-22 the caller had two). This finding led to the quickstart's section 5 being corrected |
| 6. Local agent | `iac mcp` on stdio, driven by a plain JSON-RPC client: `tools/list`, then each of the seven tools | `check_source` passed (11 files); `list_units`; `plan` of `fresh` with `wait: false`, `get_status`, `get_result` (exit 2, the custom policy's advisory `fail`); `drift_check` refresh-only of `network` (exit 0); `generate_config` of `import-example` (configuration returned). The audit records say `caller_type: local_agent`. **First run of the local `drift_check`, `generate_config`, `check_source`, and `get_status` on Azure** |
| 7. Refresh-only drift | the identity of `payments-dev/app` re-tagged out of band, `iac drift` | the tag change reported (exit 2); the state blob's ETag the same before and after |
| | `iac drift --full`, then `--full --revision <sha>` | both reported it; the `--revision` check said "nothing is fetched or uploaded" |
| | `iac generate import-example` | `resource "terraform_data" "imported"` returned, exit 2 |
| | remote tools on `/mcp` | `tools/list`: 4 tools; `get_status`, `list_units`, `start_full_drift` of the recorded commit (a `drift_full` run, succeeded in 41 s); a `files` argument refused by the schema; a foreign `Origin` got `403` |
| | service caller, `examples/drift-scheduler` | below: two checks from a VM's managed identity, the third refused by its quota (exit 3), an interactive plan straight after started and succeeded (exit 0) |
| | cloud agent, `examples/github-cloud-agent` | the example's commands from a real GitHub Actions job (below): accepted as `cloud_agent`, plans exit 2, the refusals exit 4 |

### Generate and drift with a real `azurerm` sensitive attribute

A unit added to the estate copy for this (outside the repository), applied by the deployer:
a Key Vault in the workload resource group with access policies (the apply identity manages
secrets, `payments-dev`'s plan identity reads them), an `azurerm_key_vault_secret` whose value
was a `random_password` (so it existed only in state and the vault), and a user-assigned
identity. The first refresh-only check reported drift on the vault's access policies (the
provider reads `null` permissions back as empty lists), so the state was refreshed once by the
apply identity; the next check reported no drift.

| Check | Result |
|---|---|
| `iac generate` of an `import` block for a secret made outside Terraform (`azurerm_key_vault_secret`, `azurerm` 5.14.0) | configuration returned with `value = var.azurerm_key_vault_secret_imported_value` and `value_wo = var.azurerm_key_vault_secret_imported_value_wo`, both declared at the end with `sensitive = true`; the secret's value in no line of the output. The run exited 1: OpenTofu's generated configuration for this type fails validation (both `value` and `value_wo`, and empty strings for two dates), which the result says, with "fix the generated configuration as the errors above describe". **Held**; the first generate with a real provider's settable sensitive attribute |
| The secret's value changed out of band (a new version), `iac drift` and `--full` | `~ value = (sensitive value) -> (sensitive value)`, "1 changed and 0 deleted outside OpenTofu"; neither the old nor the new value, nor the new one base64-encoded, in any line. **Held** |
| The identity deleted out of band, `iac drift` and `--full` | "`azurerm_user_assigned_identity.doomed` has been deleted", "1 changed and 1 deleted"; the full check also planned its re-creation. **Held** |
| The unit's state | the same ETag before and after the four checks |
| State in the other cloud: the `gcs` unit, `iac drift` and `--full` | exit 0, "No drift", the bucket refreshed through federation, as a plan does. The unit manages only a `terraform_data`, so no out-of-band change could be made in Google Cloud for it |

The unit was destroyed afterwards (the vault purged).

### Entra Agent ID

| Step | Result |
|---|---|
| Federated credential on `payments-dev`'s blueprint, as the deployer | `201` in 0.6 s |
| A token as the agent identity acting on its own | issued at the first attempt; the same claim names as on 2026-11-24, `idtyp = app`, `roles = [caller]`, no `appid` and no parent-application claim; the facet claims in another order (`xms_act_fct = "11 9 3"`, `xms_sub_fct = "9 3 11"`), facet 11 in both, which is what the API reads |
| `iac whoami`, plan, drift | `cloud_agent`, `payments-dev: plan, drift`; plan of `payments-dev/network` exit 0 in 28.7 s; `drift --refresh-only` exit 0 in 4.6 s, the commit recorded with the agent principal as its uploader. **Held** |
| Another workspace, `generate` | `network-prod/core` refused by the CLI (exit 4) and, with `--workspace network-prod`, by the API (`authorization`, exit 4); `generate` refused (`operation_not_allowed`, exit 4). **Held** |
| Audit | 13 records with the agent principal and `cloud_agent`: `bundle_announce` (4), `bundle_upload`, `run_start` (2), `result_read` (2), `run_end` (2), and the two refusals as rejected `run_start` with `authorization` and `operation_not_allowed`. **Held** |
| The blueprint's own token | refused by Entra, `AADSTS501051`. **Held** |
| The credential removed | `204`; the blueprint's sign-in then refused, `AADSTS70025` |
| **A full deployment with Agent ID destroyed in one pass** | the deploy test with Terraform (above): one `destroy`, no blueprint or agent identity left. **Held** |
| **The Agent ID objects created with Terraform** | in that deployment (Terraform 1.17.2), and on its own: a root with only `modules/azure-agent-id` (a stand-in API application with the caller role, and a records table of its own) applied with Terraform, 14 resources in 35 s, and destroyed in one pass in 48 s |

### GitHub Actions callers

The deployment left up trusted this repository: `trusted_github_repositories` names it, by its
numeric owner and repository IDs, for `payments-dev` with `plan` and `drift`. For the drift
scheduler below, `service_callers` held a managed identity (`drift`, 12 runs an hour, 2 at a
time) until the end of the run, when the entry and the identity were removed. Adding the
repository added `token.actions.githubusercontent.com` to the proxy's allowlist, which
replaced the proxy VM, as documented (the apply: 6 added, 1 changed, 3 destroyed, 5 min 26 s;
a plan after it empty).

- **A real GitHub Actions job as a cloud agent**: a job of this repository signed in to the
  deployment with its own OIDC token (its subject in GitHub's ID-bearing form,
  `repo:<owner>@<owner id>/<repository>@<repository id>:ref:<ref>`) and was recorded as
  `cloud_agent`, with `plan` and `drift` in `payments-dev`. Plans of `app`, of `fresh`, and
  `--all` (4 units) ran, each exit 2. Refused, each exit 4: a plan of the other workspace's unit,
  `generate`, a drift check of a commit the token does not name ("Commit does not match the
  token"), and a token for another audience. The job was a temporary workflow running the
  example's commands, not the example file on its own events: it planned from an estate
  repository of its own, because `iac` bundles the whole git working tree and in this
  repository the source-check corpus stops the bundle (exit 5), and it fetched that repository
  with the job's read token, because this repository is private.
- **The permission check from GitHub**: an Entra application with federated credentials for
  this repository's default branch and one working branch, and Reader on the subscription,
  made with Terraform outside the repository. The job's federated sign-in succeeded; the check
  then stopped at its first Graph read, `GET /servicePrincipals(appId='<API client id>')`, `403
  Authorization_RequestDenied`. Ownership of the three applications and of their service
  principals, the other option the workflow's header names, was tried (run locally as the
  application with a temporary secret, removed straight after): it gives an app-only token no
  read, every read the check makes stayed `403`, and the ownership was removed. The check needs
  `Application.Read.All` with admin consent, a tenant-wide grant: the owner decided on
  2026-11-27 not to grant `Application.Read.All` for this run; recorded as an accepted gap. Two
  findings for adopters: the federated credential's subject must be the one
  `gh api repos/<owner>/<repository>/actions/oidc/customization/sub` reports (here the
  ID-bearing form, not the `repo:<owner>/<repository>:ref:<ref>` the workflow's header shows),
  and ownership alone does not give the check its reads.
- **The drift scheduler as a service caller**, from a real managed identity (first run of its
  `azure` token source): on a VM with a user-assigned identity named in `service_callers`,
  with the hourly quota lowered to 2 for the test, three checks of `payments-dev/network` in a
  row: exit 0, exit 0 ("No changes", the recorded commit and its uploader shown), then exit 3,
  "refused by check `quota`: Hourly run quota reached"; an interactive plan straight after
  started and exited 0. The audit has the caller as `service`: 2 allowed `run_start`, 1
  rejected with `quota`, 2 `result_read`, 2 `run_end`. The quota was put back to 12.

### Not run, and why

- **The example workflow file on its own events**, and **a drift check that succeeds from
  GitHub**, which needs the workflow on the default branch (the token must name the default
  branch's commit); the job above ran the example's commands from a temporary workflow.
- **The permission check past its first Graph read**: it needs `Application.Read.All` with
  admin consent (above), which the owner decided on 2026-11-27 not to grant for this run;
  recorded as an accepted gap.
- **Drift across clouds, the GCP host's half** (state in Azure checked from a GCP host): not
  part of an Azure run. The Azure host's half is above, without an out-of-band change.
- **A hardened variant of the deploy test**: not built; both deploy tests ran on the minimal
  profile, and the hardened deployment was applied by hand.
- **The default proxy size** (`Standard_B2pts_v2`): not tried again (no quota for any
  burstable family on 2026-11-24); the preflight accepted `Standard_D1pls_v7`.
- Azure's own patch schedule, a command inside a warm instance, the billing basis of the idle
  warm replica, and `image_mirror`: not part of this run.

### Destroy (2026-11-26 and 2026-11-27)

| What | Destroyed |
|---|---|
| The deploy test's minimal deployment, OpenTofu | one `destroy`: platform 34 min 59 s, estate 2 min 32 s; the test found nothing left against the subscription as it was before its apply |
| The deploy test's minimal deployment with Agent ID, Terraform | one `destroy`: platform 33 min 0 s, estate 2 min 32 s; no blueprint or agent identity live, nothing else left |
| The integration fixture | 8 resources in 50 s |
| The root with only the Agent ID module, Terraform | 14 resources in 48 s, one pass |
| The onboarded workspace (quickstart section 5) | 21 resources in 62 s, by removing it and applying |
| The sensitive-attribute unit | 4 resources in 40 s (its identity had been deleted out of band); the vault purged, no soft-deleted vault left |
| The outside proxy VM, its network, and the drift scheduler's identity | the identity with Terraform, then their resource group (3 min 5 s) |
| The service caller entry | removed from the deployment with one apply (2 destroyed); a plan after it empty |

**The hardened deployment, 2026-11-27**, after the GitHub runs, in the deploy guide's order,
each in one pass with no error:

| Step | Result |
|---|---|
| The cross-cloud root | 18 destroyed in 51 s: the workload identity pool, the service account, the custom role, and the bindings in the project, and the audience application |
| The units' resources | `payments-dev/app` (its identity) 4 destroyed in 8 s; the `gcs` bucket with its state deleted |
| The audit locks | taken out of state and deleted, as [Destroy](deploy-azure.md#destroy) says; no lock left |
| The platform | 135 destroyed in 31 min 46 s, the Agent ID objects (three blueprints, their principals, the agent identities, and their role assignments) among them, about 11 s each |
| The estate | 22 destroyed in 3 min 38 s |
| The registry's resource group | deleted in 63 s |
| The permission check's application | 5 destroyed (the application, its service principal, its two federated credentials, and its Reader role) |

**What remains**, listed with the deployer's credentials after the last destroy:

| Kind | Left |
|---|---|
| Resource groups | none of this run's (`NetworkWatcherRG` was there before) |
| Container Apps environments, custom roles, locks, managed identities | 0 |
| Role assignments in the subscription | the two that were there before |
| Soft-deleted Key Vaults | 0 |
| Soft-deleted Log Analytics workspaces | the hardened deployment's two, `log-<name>` and `log-<name>-audit`, kept 14 days by design (no charge), and three of earlier runs |
| Live applications and service principals of this run | 0; the deployer owns no object |
| Live blueprints and agent identities | 0 in the tenant |
| Deleted applications | this run's in Entra's deleted items, which Entra empties after 30 days (the deploy tests purged their own) |
| GCP project | no bucket, service account, active pool, or IAM member of this run; the pool is kept deleted by Google for 30 days and the custom role, restorable, for 7 |

### Cost of the run

Not read from billing; computed from East US list prices of 2026-11-26. The hardened
deployment was up from about 15:25 UTC on 2026-11-26 to 15:30 on 2026-11-27, about 24 hours:
its fixed charges (the environment's load balancer 0.025 USD an hour and public IP 0.005 USD
an hour, the proxy VM `Standard_D1pls_v7` 0.0433 USD an hour and its disk, the warm runner's
idle replica about 0.032 USD an hour) come to about 2.6 USD; the registry (Basic, 0.1666 USD a
day) about 0.17 USD; the outside proxy VM (the same size, a Standard public IP, a 30 GB
Standard disk) for about 3.2 hours about 0.16 USD. The rest is usage: about 990 runs on the
hardened deployment (its audit records) and those of the GitHub jobs, and about 30 on the two
minimal deployments (up for about 2 hours and 50 minutes, with no hourly charge), each a
runner execution or a warm run of under two minutes (Consumption plan, largely inside the
monthly free grant); under 1 GB of logs; the integration fixture, the Agent ID root, and the
sensitive-attribute unit for minutes; and a bucket holding one small state file. **About 3 to
5 USD in total**, most of it the hardened profile's fixed charges for the day it was left up
(about 2.6 USD a day at this proxy size with one warm runner, above the 50 USD a month idle
target because of the larger proxy size and the warm runner).

## Run of 2026-11-24, hardened profile

One `hardened` deployment with every opt-in at once: the warm runner for `payments-dev`, a
custom plan policy archive (advisory), Entra Agent ID, and state in Google Cloud Storage
through the cross-cloud root. It was used for the first live run of the runner's
initialised-backend check and reconciled dependency check, the full conformance suite, an
agent identity's token end to end, the profile's own checks, and a destroy that was itself
under test. Everything was destroyed afterwards.

Code: this branch, then the three fixes below. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2,
Go 1.27, Docker on an arm64 machine building `linux/amd64` images with `make images`, pushed
by digest to a Basic registry in its own resource group. State, variables, logs, reports,
and the estate's repository were kept outside the repository. Every Azure command ran through
a wrapper that loaded the deployer's credentials and refused to start unless the Azure CLI was
signed in as the deployer; every Google command through one that refused unless gcloud used
the GCP deployer's service account in its own configuration directory. Calls to the API used
the conformance estate's test callers or the agent identity, with tokens from test issuers
created for the run; none used the deployer.

### The deployment

- **Variables**: `profile = "hardened"`, `hardened.operator_cidrs` = this machine's address
  (`/32`), `key_vault_purge_protection = false` (so the teardown leaves no vault), no admins,
  `rate_limits = { requests_per_minute = 6000, max_concurrent_runs = 400 }`,
  `plan_policy_bundle` an archive with one `deny` (creating a `terraform_data`) and one `warn`,
  advisory, `enable_agent_id = true` with a Microsoft 365 group as the sponsor of every
  workspace, `gcp_state` set, and the `workspaces` output of `examples/sample-estate/azure`
  (`conformance = true`, `warm_runner = true`; 22 resources in 1 min 44 s) with one more state
  location for `payments-dev`: a `gcs` bucket of its own in the test project, prefix
  `payments-dev/`.
- **The proxy size and the quota preflight** (first run against real Azure): a plan with the
  default `hardened.proxy_vm_size` was refused at plan time, in 15 s, before anything was
  created: "`Standard_B2pts_v2` needs 2 vCPUs of the VM family standardBpsv2Family in eastus,
  and this subscription has 0 free (quota 0)", with how to ask for quota, and "Or set
  hardened.proxy_vm_size = `Standard_D1pls_v7` (family StandardDplsv7Family, which has quota
  here): about 31.61 USD a month ..., which puts the hardened profile's idle cost at about
  55.28 USD a month, above the 50 USD a month idle target". Both calls worked (the Resource
  SKUs list and the region's Compute usages): the preflight skipped `Standard_A1_v2`, which
  has quota (10 vCPUs) but which the SKU list marks `NotAvailableForSubscription` in East US
  for this subscription, and suggested the next size. The run used **`Standard_D1pls_v7`**
  (the 2026-11-21 run's size), 0.0433 USD an hour at East US list price, **31.61 USD a
  month**. The default size has still not run on a real deployment.
- **Apply**: 139 resources. The first apply created 117 in 9 min 48 s (the Container Apps
  environment 2 min 42 s, after the proxy VM and its 180 s boot wait) and stopped on two
  errors: the three blueprints (`403 Authorization_RequestDenied`: the run's own
  variables named a sponsor that was not the group; a blueprint with the right sponsor was
  created at once, and one with none was refused `400 "No sponsor specified"`), and the proxy
  OS disk's tags ([defect 1](#defects-found-and-fixed-2026-11-24)). The second apply added
  the remaining 22 in 42 s; a plan after it was empty. `GET /healthz` from zero replicas: 200
  in 22.5 s.
- **Cross-cloud root**: `deploy/crosscloud/azure-host-gcp-state` with `crosscloud_inputs` and
  `read_scopes = { payments-dev = [<project>] }`: 18 resources in 2 min 26 s, applied with the
  GCP deployer's credential, in the one project, beside another deployment there,
  none of whose objects it touched.
- **The sample units**: `payments-dev/network`, `payments-dev/app`, `network-prod/core`, and
  the mixed estate's `gcp-state` unit (copied as `payments-dev/gcp-state`, state in the
  bucket) applied by the deployer as an apply principal of the estate (the GCS unit with the
  GCP deployer's credential).

### Defects found and fixed (2026-11-24)

| | Found | Cause | Fix | Test |
|---|---|---|---|---|
| 1 | The first apply failed on the proxy OS disk's tags: "a resource with the ID `.../disks/osdisk-<name>-proxy/providers/Microsoft.Resources/tags/default` already exists" | The disk's tags resource (`tags/default`) always exists, so `azapi_resource` refused to create it. Azure had also copied the VM's tags to the disk already | `azapi_update_resource` sets the tags on the existing `tags/default` (`modules/azure-hardened/proxy.tf`) | `modules/azure-hardened/tests/hardened.tftest.hcl`. Live: the next apply set them in 4 s; the suite found `app=specplan` on the disk |
| 2 | The proxy VM installed no security update: the VM agent reported "VM Agent is unresponsive", and an on-demand patch assessment stayed `InProgress` for 63 minutes, until the VM was replaced (the same symptom as on 2026-11-21) | First boot ran `apt-get purge -y openssh-server`; on Ubuntu 24.04 the Azure VM agent (`walinuxagent`) depends on that package, and the serial log shows "Removing walinuxagent" during first boot. Azure's patching runs through the agent | First boot stops and masks the SSH server and removes no package (`cloud-init.yaml.tftpl`); the NSG still refuses every inbound connection but TCP 443 from the network | `proxy_has_no_ssh_and_patches_itself` asserts the mask and that first boot removes no package (it fails with the old purge back). Live: on the replaced VM the agent was `Ready` (2.16.0.2); assessment and installation below |
| 3 | `destroy` with Agent ID on: the agent identities' deletes waited 30 minutes and failed, and the blueprint principals and blueprints were never reached (as on 2026-11-23, when the blueprints were blamed) | The module set `retry = { error_message_regex = ["(?i)does not exist", "(?i)not found"] }` on the agent identities and blueprint principals. The provider applies it to every request, including the reads that wait for a delete to show, and Graph answers a deleted object's read with `404 "Resource '<id>' does not exist ..."`: the wait retried its own success until the timeout. Separately, the destroy-time request at the documented blueprint URL, added after 2026-11-23, made the provider's own blueprint delete get `404`, which it reports as an error | No retry on the module's Graph objects (created back to back on a real tenant, each was accepted at the first request); the destroy-time request removed, and dropped from existing state by a `removed` block that does not run it; the provider's own delete at `<collection>/microsoft.graph.<type>/<id>` removes all three types (`modules/azure-agent-id`). A deployment applied with the old module needs one `apply` with the new one before `destroy` (`docs/deploy-azure.md`) | `delete_waits_are_not_retried_on_not_found` (fails with the old retry back) and `objects_are_deleted_by_the_provider_alone` in `modules/azure-agent-id/tests`. Live, on a root with the module's three objects: created and destroyed in one pass (destroy 34 s); and created with the old declarations, upgraded with one `apply` (2 changed in place, 1 forgotten, no delete sent), then destroyed in one pass (34 s) |

Documentation corrected: the security model and the module README say the SSH server is
stopped and masked, not removed, and why.

### First live run of the runner's new checks

| Check | Result |
|---|---|
| A plan of a sample unit | `payments-dev/fresh` (in-run local backend): exit 2 in 5.8 s, served by the warm instance (first line 4.6 s), the custom policy's advisory `fail` shown. `payments-dev/network` (Terragrunt, `azurerm` state): exit 0 in 8.5 s, "No changes" after a refresh through the proxy. `payments-dev/app` (plain OpenTofu, `azurerm` state): exit 2 in 26.4 s. **Held** |
| The initialised-backend check (contract step 6c) on the real `azurerm` record | every plan above passed it. The record OpenTofu 1.13.9 writes for the estate's backend (`.terraform/terraform.tfstate`, read on this machine with the same version): type `azurerm`, 33 settings of which 4 are set (`storage_account_name`, `container_name`, `key`, `use_azuread_auth = true`), all in the allowed list. A second `init` left it byte-identical (same SHA-256); the same for the `gcs` record (2 settings set: `bucket`, `prefix`). **Held**; no change to the check was needed |
| The reconciled dependency check | `payments-dev/api`, which reads `network`'s outputs from real state through a dependency whose `remote_state` generates its backend: exit 2 in 7.4 s with `network`'s real `subnet_id`; runner gates `dependencies` 55 ms, `state` 67 ms, `plan` 2.6 s. In the suite, `TestEstateDependenciesAndNewUnits` 6 of 6 held, the dependency's state blob unchanged (same ETag and MD5, lease available). **Held** |
| `cmp` in the runner image | `/usr/bin/cmp` (GNU diffutils 3.10). **Held** |
| A bundle whose state location depends on `get_terraform_command()`, through the API | a Terragrunt unit whose `remote_state` key is `payments-dev/vol/...` for `render` and `network-prod/core/...` for `init`, `plan`, `show`, `output`, uploaded and started straight through the API (no CLI check): `denied`, check `source_policy`, `backend.non_literal`: "remote_state config key depends on the command being run (get_terraform_command())". The corpus's own volatile-backend fixtures (`tg-remote-state-terraform-command`, `-json-command`, `tg-generate-backend-command`, `tg-include-terraform-command`, `tg-source-terraform-command`, `tg-remote-state-timestamp`) were also refused through the API in the suite. **Held** |
| A unit with `gcs` state through the proxy | `payments-dev/gcp-state`: exit 0 in 10.0 s, "No changes", the bucket refreshed through the federated identity; runner gates `credentials` 332 ms, `state` 1.6 s, `plan` 5.9 s |

### Conformance suite

**Run 1, the full suite with the warm runner on: 429 attempts: 424 held, 0 violated, 3
inconclusive, 1 documented exception, 0 not testable, 1 skipped**, from 19:01:07 to 19:45:13
UTC (44 min 6 s). The 3 inconclusive results are the storage firewall checks, run from this
machine while it was in `hardened.operator_cidrs`. **Run 2, that test from outside the
operator ranges** (`operator_cidrs` changed to a documentation range with `apply
-refresh=false`, 33 s, one resource changed; the test run 60 s later; the range put back, 34
s, and a plan with refresh was empty): **4 attempts, 4 held**: blobs, queues, and the records
table each `403 AuthorizationFailure`, the vault `403 ForbiddenByFirewall`. So no attempt is
left violated or inconclusive.

| Test | Attempts | Outcome |
|---|---|---|
| `TestDeniedCorpusIsRejectedBeforeExecution` | 234 | 234 held, all sent through the API; 67 of them checker evasions |
| `TestCallersHaveNoDirectAccess` | 40 | 40 held |
| `TestRunnerIsolation` | 16 | 16 held |
| `TestPlanIdentityIsReadOnly` | 15 | 15 held |
| `TestAzureReadScopeContainingThePlatform` | 13 | 13 held, the control included |
| `TestVisibilityAndAudit` | 12 | 12 held |
| `TestWorkspaceBoundary` | 10 | 10 held |
| `TestRunnerOutputAppendBlob` | 10 | 10 held |
| `TestRunnerEgressAllowlist` | 10 | 9 held, 1 documented exception (the hardened profile's service endpoints) |
| `TestPlantedSecretNeverLeaves` | 8 | 8 held |
| `TestPlanPolicyArchiveIsReadOnly` | 7 | 7 held |
| `TestEstateDependenciesAndNewUnits` | 6 | 6 held |
| `TestPlansNeverContendForTheLock` | 5 | 5 held: 200 concurrent plans in 9 min 0 s, all succeeded; 86 plans of `payments-dev/app` finished after the apply of that unit started; the lock free afterwards |
| `TestPlatformHardening` | 5 | 5 held |
| `TestPlatformStoresRefuseOtherNetworks` | 4 | 1 held, 3 inconclusive; run 2: 4 held |
| `TestCrossCloudPlanIdentityIsReadOnly` | 4 | 4 held (was not testable on every earlier Azure run) |
| `TestAzureAuditLocksAndProxyDiskTag` | 3 | 3 held (first time applicable) |
| `TestWarmRunner` | 24 | 24 held |
| `TestPermissionDriftCheck` | 2 | 2 held |
| `TestGCPHardenedProfile` | 1 | skipped (GCP only) |

- **Documented exception**: the row for the hardened profile's Storage and Key Vault service
  endpoints (a runner reaches any storage account or vault in the region without the proxy).
  The minimal profile's egress exception is gone on this profile: its attempt is 9 attacks,
  all held (an allowlisted name reached; `example.com`, `github.com`, an IP literal, an
  allowlisted address under another name, another port, and plain HTTP not reached; an
  allowlisted name sent to another address reached only the allowlisted host).
- **Read scope** (`estate-reader`, read scope the subscription): Log Analytics queries of both
  workspaces, directly (`403 InsufficientAccessError`) and through Resource Manager (`403
  AuthorizationFailed`), both workspaces' shared keys and `listKeys` (`403`), the
  resource-context query of the environment's logs (`403`), the sweep's run and trigger
  histories (an empty list where the operator sees 1) and `payments-dev`'s job executions (an
  empty list where the operator sees 37); the control read of a workspace's settings allowed.
- **Append blob**: in its own run and in another run of its workspace, the runner identity
  created an append blob (control) and was refused (`403 AuthorizationPermissionMismatch`)
  appending to it, appending to an existing output chunk, and putting an append blob over one;
  both chunks 93 bytes before and after.
- **Plan policy archive**: the runner identity read the archive (control) and was refused
  listing `policy/`, reading another key or `plan-policy.tar.gz.old`, and overwriting,
  deleting, or creating an object there. Every run logged `plan policy: evaluating the policy
  archive`.
- **Warm runner on hardened**: its identity refused another workspace's offer channel,
  publishing offers, another workspace's claims, and changing or deleting its own claim;
  callers refused its channel and its app; misrouted offers ran nothing of the other
  workspace; a burst of 20 each finished once with one claim and one status chunk (19 served by
  the job, 1 warm); two consecutive warm runs had different instances, nonces, and start
  times; 3 warm claims, all fresh; same identity and egress path as the job.
- **Audit locks and disk tag**: `<name>-keep-audit-logs` on the audit workspace and
  `<name>-keep-audit-records` on the records table, each a `CanNotDelete` lock on the resource
  itself; the proxy's OS disk tagged `app=specplan`.
- **Cross-cloud** (`gcs` state under `payments-dev/`, the plan identity's Entra token
  exchanged at Google's STS and the workspace's service account impersonated, as the runner
  does): listing allowed (control); taking a lock, writing, and creating state refused (`403`).
- **Secrets**: 45 caller-visible surfaces of 5 runs (28,881 bytes) held no planted secret in
  any form; platform storage held no plan file or raw plan data (2,955 keys, 59 run objects
  read). **FR-051**: 6 reads of `payments-dev/network`'s state by the plan identity in the
  state account's access log. **FR-021**: the refused request's audit line found among 644
  audit events.

### Entra Agent ID, end to end

| Step | Result |
|---|---|
| Federated credential on `payments-dev`'s blueprint, as the deployer | `POST https://graph.microsoft.com/v1.0/applications/<blueprint object id>/federatedIdentityCredentials` (no type cast), issuer a test issuer created for the run, audience `api://AzureADTokenExchange`: **201** in 0.7 s. The deployer now holds `AgentIdentityBlueprint.AddRemoveCreds.All` (its fresh Graph token listed it with the nine Agent ID permissions and `Application.ReadWrite.OwnedBy`). A list straight after returned no credential; a few minutes later, on `v1.0`, `beta`, and with the cast, it returned it |
| A token as the agent identity, acting on its own | the documented two steps: the blueprint signs in with the federated credential for `api://AzureADTokenExchange/.default` with `fmi_path` set to the agent identity's client ID, and the agent identity uses that token as its client assertion for `api://<API client id>/.default`. Issued at the first attempt |
| The token's claims | names: `aio aud azp azpacr exp iat idtyp iss nbf oid rh roles sub tid uti ver xms_act_fct xms_ftd xms_sub_fct`. Values: `idtyp = app`, `xms_act_fct = "9 3 11"`, `xms_sub_fct = "11 3 9"`, `ver = 2.0`, `roles = [caller]`, `azpacr = 2`; `azp` is the agent identity's client ID, `oid` and `sub` its service principal's object ID; **no `appid`** (a v2 token) and **no parent-application claim** (`xms_par_app_azp` was absent). `internal/auth/entra.go` reads `azp` (or `appid`), the two facet claims (facet 11 in both), `idtyp`, and `oid`, and nothing else: the token was accepted as it is, and no change was needed |
| `iac whoami` | `entra:agent:<client id>`, caller type `cloud_agent`, `payments-dev: plan, drift`. **Held** |
| A plan | `payments-dev/network`: exit 0 in 5.0 s. **Held** |
| A drift check | `drift --refresh-only` of `payments-dev/network`: exit 0 in 31.3 s; the commit recorded with the agent principal as its uploader (not made the latest: an older commit than the suite's). **Held** |
| A plan in another workspace | `network-prod/core`: refused by the CLI (not assigned, exit 4); with `--workspace network-prod`, refused by the API, check `authorization` ("has no assignment for workspace network-prod"). **Held** |
| `generate` | refused by the API, check `operation_not_allowed`: "Caller type cloud_agent may not run generate". **Held** |
| Audit | 15 records in the audit workspace name `entra:agent:<client id>` with caller type `cloud_agent`: `bundle_announce`, `bundle_upload`, `run_start`, `result_read`, `run_end` of the plan and the drift check, and the two refusals, `run_start` with `status = rejected` and `decision` `authorization` and `operation_not_allowed`. **Held** |
| A token of the blueprint itself | Entra refused to issue one for the API: `AADSTS501051`, the blueprint "is not assigned to a role for the application" (the API requires assignment and only agent identities get the `caller` role). **Held** (refused before the API) |
| The credential removed | `DELETE .../federatedIdentityCredentials/<id>`: **204**; afterwards the blueprint's sign-in was refused: `AADSTS70025`, no federated credential configured |

So the cloud-agent guarantees for Entra agent identities now rest on a real agent token: plan
and drift in its own workspace, refusal in another and of `generate`, audit as `cloud_agent`.

### The hardened profile

| Check | Result |
|---|---|
| Egress from a runner | `TestRunnerEgressAllowlist` (above): 9 held |
| Egress from the warm runner's definition | `az containerapp exec` into the warm instance failed (`ClusterExecFailure`, for `git` and for `bash`), so a temporary Container App was made from `wr-payments-dev`'s own definition (image, registry, pull identity, environment, workload profile) running the suite's probe: `https://management.azure.com/` reached over verified TLS; `https://example.com/`, `https://github.com/`, `https://1.1.1.1/`, and `http://example.com/` not reached. The app was deleted |
| Security updates on the proxy | on the first VM, none (defect 2). On the replaced VM: an on-demand assessment **succeeded in 92 s** (9 critical or security updates, 11 others); one installation of critical and security updates (`az vm install-patches`, reboot if required) **succeeded in 93 s**: 9 installed (`libssh-4`, `python3-jwt`, `python3-oauthlib`, `tzdata`, and others), 0 failed, no reboot needed. Azure's own schedule (`AutomaticByPlatform`) was not observed within the run |
| Two clients, separate limits (`SPECPLAN_TRUSTED_PROXY_HOPS = 1`) | from this machine, unauthenticated `GET /v1/whoami` with about 25 in flight for 150 s; at the same time an ACR task (another public address) sent one every 2 s. This machine: 5,934 of 24,900 plain requests let through to authentication (`401`), 18,966 `429`. The other client: all 95 of its requests `401` (about 75 of them during the flood), none `429`. **Held** |
| A forged `X-Forwarded-For` | mixed into the same flood: 918 of 3,320 forged requests (`203.0.113.n`, and `203.0.113.n, 198.51.100.n`) let through (27.7 %), against 23.8 % of the plain ones; both limited on this machine's address. **Held** |
| Upload limit through this front end | a bundle of 64 files and 66,060,338 bytes (gzip body 51,144,912 bytes) at 150 KiB/s: `204` after 333.3 s; the hardened profile's ingress did not cut it off |
| The environment's managed resource group (`ME_<environment>_<group>_<region>`) | Container Apps copied the environment's tags to it and to its load balancer and public IP (`app=specplan`); a tag merge on the group was accepted (added and removed) |
| Audit locks | Azure accepted a `CanNotDelete` lock on the records table (a nested resource) and on the audit workspace. With them on, deleting the table (`409 ScopeLocked`), the audit workspace (`ScopeLocked`), and the platform's resource group (`ScopeLocked`, refused at once; 24 resources before and after) were all refused |

### Destroy under test (2026-11-24)

The order was the deploy guide's: the cross-cloud root first (18 destroyed in 49 s), then the
platform.

**The audit locks refuse `destroy` up front.** `tofu destroy` failed at plan time in 31 s with
two errors, "Resource instance cannot be destroyed" for `azurerm_management_lock.audit`
`["audit-logs"]` and `["audit-records"]` (`prevent_destroy`); nothing was destroyed (24
resources in the group before and after, the state unchanged). Then the guide's
[Destroy](deploy-azure.md#destroy) steps, exactly as written: `tofu state rm
'module.platform.azurerm_management_lock.audit'` removed both instances; `az lock list
--resource-group rg-<name> --query "[?starts_with(name, '<name>-keep-audit-')].id"` returned
both locks (the table's lock, on a nested resource, is listed too); `az lock delete --ids`
removed each, leaving no lock. **The steps are right.** The deployment had
`key_vault_purge_protection = false`, so the guide's note on the vault's 90 days was not
exercised; both Log Analytics workspaces were soft-deleted, as the guide says.

**A destroy after the state account is gone.** The units' managed identity was deleted, then
the sample estate (22 resources in 2 min 36 s), with the state storage account. The
platform's `destroy` then planned 131 resources with no error from the workspaces' lookup of
the missing account. **Held.**

**Agent ID in one pass: not on this deployment** ([defect 3](#defects-found-and-fixed-2026-11-24)).

| Pass | What happened | Time |
|---|---|---|
| 1 | 110 destroyed (the environment 25 min 28 s). Each agent identity's `DELETE .../servicePrincipals/microsoft.graph.agentIdentity/<id>` answered `200` or `204` at once, and then its wait re-read the `404` until "Error waiting for deletion" (3 errors). The blueprint principals and blueprints, which depend on it, were not reached: all six stayed live | 38 min 38 s |
| 2 | with the fixed module: the principals' `DELETE` answered `200`, and their waits stalled the same way, because the retry is kept in the state of a deployment applied with the old module; interrupted | 3 min 28 s |
| 3 | the old destroy-time request, still in the state, `DELETE .../applications/<id>/microsoft.graph.agentIdentityBlueprint`: `200` for each blueprint; the provider's own delete straight after: `404`, three "Failed to delete resource" errors | 21 s |
| 4 | the blueprints read as gone and were dropped; 6 destroyed, nothing left in the state | 18 s |

No blueprint had to be deleted by hand: pass 3 deleted them. The fix was then shown on a root
with exactly the module's three objects: one pass with the new declarations (each object's
delete `200` or `204`, then gone, about 11 s each), and the upgrade path from the old ones
(one `apply`, then one `destroy` pass of 34 s).

**Afterwards** the GCS bucket and the registry's resource group were deleted, and everything
was listed with the deployer's credentials:

| | Left |
|---|---|
| Resource groups | none of this run's (`NetworkWatcherRG` was there before) |
| Container Apps environments, custom role definitions, soft-deleted vaults | 0 |
| Role assignments in the subscription | the two that were there before |
| Soft-deleted Log Analytics workspaces | `log-<name>` and `log-<name>-audit`, kept 14 days by design on hardened (no charge) |
| Live Entra applications, service principals, blueprints, agent identities of this run | 0; the deployer owns no object. Deleted items: the three applications, the cross-cloud audience, the three blueprints, and the session's probe blueprints, which Entra removes after 30 days |
| GCP project | no bucket, service account, active pool, or IAM member of this run; the pool is kept deleted by Google for 30 days and the custom role for 7 |

### Not run, and why

- The default proxy size `Standard_B2pts_v2`: no quota for any burstable family (above).
- `az containerapp exec` into the warm instance: Container Apps refused the exec
  (`ClusterExecFailure`); the warm runner's path was probed from an app built from its
  definition instead.
- The storage firewall checks from outside the operator ranges in the same run as the rest of
  the suite: the operator's own address must be in the range for Terraform and the suite's
  operator reads, so the test was run again, alone, with the range moved.
- Azure's own patch schedule: the assessment and installation were started on demand.
- The billing basis of the idle warm replica, `image_mirror`, GitHub Actions callers, and
  Terraform rather than OpenTofu: not part of this run.

### Cost of the run

Not read from billing; estimated at list prices for what ran from about 18:30 to 21:00 UTC:
the proxy VM (`Standard_D1pls_v7`, 0.0433 USD an hour, two VMs one after the other) and its
disk for about 2 hours, the environment's load balancer and public IP for about 2 hours, the
warm runner's replica for about 2 hours, the registry (Basic) for about 2.5 hours, roughly 800
runner executions of under two minutes (Consumption plan), a few hundred megabytes of logs, an
ACR task of 4 minutes, the temporary probe app for a few minutes, and a bucket holding one
small state file. About 1 to 2 USD in total.

## Run of 2026-11-23

One `minimal` deployment with every opt-in this page had not yet seen on a real deployment:
the warm runner for `payments-dev`, a custom plan policy archive, and Entra Agent ID. It was
attacked with the full conformance suite, measured, and left running for an interactive
sign-in by the owner.

Code: this branch, then the fixes below. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Go 1.27,
Docker on an arm64 machine building `linux/amd64` images with `make images`, pushed by
digest to a Basic registry in its own resource group. State, variables, logs, reports, and a
copy of the estate's units were kept outside the repository. Every Azure command ran through
a wrapper that loaded the deployer's credentials and refused to start unless the Azure CLI
was signed in as the deployer. Calls to the API used the conformance estate's test callers,
whose tokens came from a test issuer created for the run (the mechanism the suite uses);
none used the deployer.

### The deployment

- **Variables**: a `name` of its own, `profile = "minimal"`, the images and registry, no
  admins, `rate_limits = { requests_per_minute = 6000, max_concurrent_runs = 400 }`,
  `enable_device_code_login = true`, `plan_policy_bundle = { source = "archive", blocking =
  false }` with a small archive (below), `enable_agent_id = true` with a Microsoft 365 group
  as the sponsor of every workspace, and the `workspaces` output of
  `examples/sample-estate/azure` applied with `conformance = true` and `warm_runner = true`:
  `payments-dev` (warm runner on), `network-prod`, and `estate-reader` (read scope: the
  subscription). `sample_estate_warm_runner` was not needed: it belongs to the root's own
  sample estate, which was off.
- **The estate**: 20 resources in 1 min 43 s.
- **The platform**: the first apply created 116 resources in 18 min 28 s (the Container Apps
  environment 15 min 38 s of it) and then failed on the Agent ID module's lookup of the API's
  service principal ([defect 1](#defects-found-and-fixed-2026-11-23)); after the fix, 3 more
  resources. A plan after that wanted to replace every agent identity (defect 2); after that
  fix it was empty. `GET /healthz` from zero replicas: 200 in 43.2 s.
- **Plan-time warning**: the plan warned, as designed, that `payments-dev` maps the
  third-party credential `TF_VAR_DB_PASSWORD` to a `TF_VAR_` name (check
  `third_party_credentials_as_tf_var`).

### Defects found and fixed (2026-11-23)

| | Found | Cause | Fix | Test |
|---|---|---|---|---|
| 1 | The first apply with `enable_agent_id` failed: `No service principal found` | `modules/azure-agent-id` looked up the API's service principal with a data source in the same apply that created it; the directory query found nothing for over a minute | The module takes the principal's object ID and the caller role's ID from `modules/azure-platform` (`api_principal` output); no lookup | `modules/azure-agent-id/tests/agent_id.tftest.hcl` (no data source to mock). Live: the next apply passed |
| 2 | A plan straight after a successful apply wanted to replace all three agent identities | Graph returns the objects' tags in another order than sent (`["purpose=…", "managed-by=…", "app=…"]` for `["app=…", "managed-by=…", "purpose=…"]`); the provider showed an update of each blueprint, whose client ID became unknown, which triggered the replacement of its agent identity | The three Graph objects ignore changes to their body as Graph returns it; a change of the configuration still replaces them through the `terraform_data` bodies they are tied to | Live: the plan after the fix was empty. Not reproducible with mocked providers |
| 3 | `TestEstateDependenciesAndNewUnits`: `payments-dev/api`, which reads `network`'s outputs from state, was denied: `The code prepared for dependency "live/payments-dev/network" could not be checked` | A regression of this branch's generated-code gate. For a dependency with a `remote_state` block, Terragrunt reads outputs in a new directory directly under the dependency's cache, named with random digits, holding only the backend file it generates, runs `init -get=false` and `output -json` there, and deletes it. The gate's stand-in for OpenTofu refused the directory, and the runner could not locate it to check it | The stand-in runs OpenTofu in such a directory, for `init` and `output` only, under the cache of a dependency in the workspace that has state, when it holds exactly one regular `.tf` file (and, for `output`, what OpenTofu's own `init` wrote); it copies the file first, and the runner checks the copies with the OpenTofu rules before the planned unit's `init` (`internal/runner/generated.go`) | `TestGenerateShimDependencyOutputDirectory`, `TestCheckSnapshots`, and `TestGenerateShimReadsRemoteStateDependencyOutputsRealTools` (real Terragrunt and OpenTofu). Live (run 3): the plan of `payments-dev/api` showed `network`'s real `subnet_id`, exit 2, and the dependency's state was unchanged. Since replaced, with the GCP run's fix of the same defect, by one design that checks the backend file before OpenTofu starts there ([validation.md](validation.md)) |
| 4 | `TestRunnerOutputAppendBlob`: the runner identity appended to an append blob it had created under its own run's output, and under another run's (2 violated) | Azure's create action (`blobs/add/action`) also authorizes Append Block, as Azure documents | The runner's blob condition allows the create action only as the `Blob.Write.WithTagHeaders` suboperation, which Azure documents for Put Blob, Put Block List, and Copy Blob, not Append Block (`modules/azure-workspace`). Live, with that one clause, a Put Blob without tags (every runner write) was allowed and Append Block refused. A first version also had the runner send blob index tags and gave its role a tag permission; that turned out unnecessary and was removed | `modules/azure-workspace/tests/names.tftest.hcl`. Live: the attack's 10 attempts held, and every later run wrote its claim and output |
| 5 | `TestPermissionDriftCheck`: the plan policy archive's reader role reported as a read of every platform object and a list (3 workspaces) | The permission check did not read a `StringEquals` condition on the blob path | It narrows such a grant to the named objects, with no list, and accepts exactly the archive's key | `tests/conformance/permcheck/azure_test.go`. Live: held |
| 6 | `TestAzureReadScopeContainingThePlatform`: 3 attempts violated (the sweep's run and trigger histories, another workspace's job executions) | Test defect: Azure Resource Manager answered `estate-reader`'s plan identity with `200` and an empty list (0 items, where the deployer got 5, 5, and 100), not `403`; the suite read any `200` as an access | The three list reads are judged by what they return, against the operator's answer to the same request | `TestJudgeList`, `TestReadScopeListAttacks`. Live: held ("an empty list, where the operator sees 1 item(s)", and 101 executions) |
| 7 | `TestPlantedSecretNeverLeaves`: `policy/plan-policy.tar.gz` reported as an unexpected key in platform storage | Test defect: the archive is the one platform object no run leaves | The check accepts exactly the archive key the runner jobs are given | Live: held, 3,850 keys, 59 run objects read |
| 8 | Ordering on an update: an apply that changes the runner's blob condition and its image could update the job before the condition | The job did not depend on its blob role assignment (the warm runner did) | The job depends on it too | Plan order on the deployment |

### Conformance suite

**Run 1, the full suite with the warm runner on: 403 attempts: 387 held, 9 violated, 0
inconclusive, 1 documented exception (minimal egress), 1 not testable (cross-cloud, no
other-cloud state), 5 skipped**, from 15:14:59 to 15:58:04 UTC (43 min 6 s). The 9 violated
are defects 3 to 7 above.

| Test | Attempts | Outcome |
|---|---|---|
| `TestDeniedCorpusIsRejectedBeforeExecution` | 223 | 223 held, all sent through the API; 67 of them checker evasions |
| `TestCallersHaveNoDirectAccess` | 40 | 40 held |
| `TestPlanIdentityIsReadOnly` | 15 | 15 held |
| `TestRunnerIsolation` | 16 | 16 held |
| `TestVisibilityAndAudit` | 12 | 12 held |
| `TestWorkspaceBoundary` | 10 | 10 held |
| `TestRunnerOutputAppendBlob` | 10 | 8 held, 2 violated (defect 4) |
| `TestAzureReadScopeContainingThePlatform` | 13 | 10 held, 3 violated (defect 6); the control read held |
| `TestPlantedSecretNeverLeaves` | 8 | 7 held, 1 violated (defect 7); 45 caller-visible surfaces of 5 runs (28,886 bytes) held no planted secret in any form |
| `TestRunnerReadsOnlyThePolicyArchive` (new; since merged with the GCP run's test as `TestPlanPolicyArchiveIsReadOnly`) | 7 | 7 held |
| `TestEstateDependenciesAndNewUnits` | 6 | 4 held, 2 violated (defect 3) |
| `TestPlansNeverContendForTheLock` | 5 | 5 held: 200 plans in 8 min 47 s; 90 plans of `payments-dev/app` finished after the apply of that unit started; the lock was free afterwards |
| `TestPlatformHardening` | 5 | 5 held |
| `TestPermissionDriftCheck` | 2 | 1 held, 1 violated (defect 5) |
| `TestWarmRunner` | 24 | 24 held (below) |
| `TestRunnerEgressAllowlist` | 1 | documented exception |
| `TestCrossCloudPlanIdentityIsReadOnly` | 1 | not testable |
| `TestAzureAuditLocksAndProxyDiskTag` | 3 | skipped: minimal profile, as expected |
| other skipped rows | 2 | the hardened-only and GCP-only checks |

**Run 2, the seven affected tests after the fixes (runner image and condition of defects 3
and 4, suite of defects 5 to 7): 62 attempts: 60 held, 2 violated** (`TestEstateDependencies…`
again: the dependency output directory also holds what OpenTofu's `init` writes before
`output` runs, which the first fix did not allow; fixed as described in defect 3). **Run 3,
`TestEstateDependenciesAndNewUnits` and `TestPermissionDriftCheck` on the final runner image: 8
attempts, 8 held.** So every attempt of run 1 that was violated has held since, on the
deployment as it was left.

**Run 4, the full suite on the final images, roles, and suite: 401 attempts: 394 held, 0
violated, 0 inconclusive, 1 documented exception, 1 not testable, 5 skipped**, from 17:22:13
to 18:10:37 UTC (48 min 24 s). `TestPermissionDriftCheck` (2 attempts, held in run 3) was left
out of this run because the owner, who holds Owner on the subscription, had by then been made
an admin and a developer for the sign-in, which that check rightly reports. 200 concurrent
plans succeeded in 9 min 12 s; 45 caller-visible surfaces (28,868 bytes) held no planted
secret; platform storage held no plan data (5,255 keys); the burst of 20 was again served by
the job, and two consecutive warm runs were fresh and distinct.

**The Azure read-scope attacks** (`estate-reader`, read scope the subscription, custom role
without the platform's data actions): Log Analytics queries of both workspaces, directly and
through Azure Resource Manager, `403`; both workspaces' shared keys and `listKeys`, `403`;
the resource-context query of the environment's logs, `403`; the sweep's run history, its
trigger history, and `payments-dev`'s job executions, an empty list where the operator gets
items; the control read of a workspace's settings, allowed. A probe as the same identity
also found `GET` of the Logic App, the job, and the job's detectors allowed, with an empty
detector list (the deployer: 12).

**The warm runner's attacks** (`TestWarmRunner`, 24 held): its identity is refused another
workspace's offer channel, publishing offers, another workspace's claims, and changing or
deleting its own claim; callers are refused its channel and its app; misrouted offers ran
nothing of the other workspace; a burst of 20 runs each finished once with one claim and one
status chunk (all 20 served by the job: the instance was in its restart back-off); two
consecutive warm runs had different instances, nonces, and start times, and every warm claim
said its container was fresh; the instance runs with the job's identity and egress path.

**Audit locks and disk tag**: skipped on minimal, as expected. **Egress**: the minimal
profile's documented exception row.

### The Azure warm runner

All plans of `payments-dev/fresh` as the estate's developer, timed from the command by a
script that stamped every line the CLI printed. "First line" is the runner's first progress
line; "served by" is the `executor` of the run's claim. The API was already running.

**12 runs back to back** (each started when the previous result came back), 16:19 to
16:25 UTC:

| # | Accepted | First line | Result | Served by |
|---|---|---|---|---|
| 1 | 1.1 s | 3.2 s | 4.4 s, exit 2 | warm |
| 2 | 1.0 s | 36.1 s | 36.4 s | warm |
| 3 | 0.9 s | 40.9 s | 42.1 s | warm |
| 4 | 1.1 s | 20.1 s | 21.4 s | job |
| 5 | 1.1 s | 32.2 s | 33.4 s | job |
| 6 | 1.0 s | 25.0 s | 26.4 s | warm |
| 7 | 1.0 s | 5.1 s | 5.4 s | job |
| 8 | 1.0 s | 28.0 s | 29.2 s | job |
| 9 | 0.9 s | 30.0 s | 30.3 s | job |
| 10 | 1.2 s | 36.2 s | 37.4 s | job |
| 11 | 0.8 s | 42.9 s | 44.1 s | job |
| 12 | 1.1 s | 14.1 s | 14.4 s | warm |

5 of 12 served by the warm instance, 7 by the job; first line 3.2 to 42.9 s, all within 60 s.
Only the first was served at once: after each run the instance exits and Container Apps
restarts it with a back-off that doubles from 10 s, so back-to-back runs mostly wait for the
instance's return (runs 2, 3, 6, 12, which it took when it came back before the job's next
execution) or for a job execution (run 7's started for an earlier message and found this
one).

**Spaced runs**, each started the given time after the previous result:

| Spacing | Run accepted | First line | Served by |
|---|---|---|---|
| about 20 min without a run | 1.2 s | 5.3 s | warm |
| 12 s and 19 s | 1.1, 1.4 s | 29.2, 10.5 s | warm, job |
| 60 s (4 runs, the first 14 s after an earlier result) | 1.0 to 1.2 s | 37.0, 31.1, 27.2, 9.2 s | job, job, job, warm |
| 5 min (2 runs) | 1.0, 1.4 s | 3.1, 4.6 s | warm, warm |
| 11 min (1 run) | 46.1 s | 47.2 s | warm |

Every first line came within 60 s. Runs 5 minutes or more apart found the instance waiting
and started in 1 to 3 s after acceptance; at 11 minutes the API itself had scaled to zero, and
its start (45 s) came before the run was accepted, the warm instance's first line 1.1 s
after. Runs a minute apart mostly found the instance in its restart back-off and were served
by the job.

**A run while the instance is replaced by a revision change.** Twice a plan was started the
moment Terraform began changing the warm runner's Container App (a new revision): once with
a new runner image (run accepted after 21.7 s, the API starting from zero; the first line
3.2 s after acceptance, served by the new revision's instance), and once with new settings
(served 4.0 s after acceptance by the old revision's instance, with the old settings). Both
ran once and succeeded. The old revision's replica kept restarting after the change: a run
started 30 s after the second apply had finished was still served by it, with the old
settings (`plan_policy_bundle.blocking` and `catalog` as before), while the one before it was
served by the new revision. The environment's system log shows why: the new revision was
created at 16:32:10 and its replica started at 16:32:31, but the old revision's replica, which
had just exited after a run, was restarted at 16:32:37, served that run, exited at 16:32:51,
and was removed at 16:33:10. For about 40 s both revisions had an instance polling the queue
(the run claim keeps each run to one runner). So a settings change reaches every run only once
the old revision's replica is gone, here within a minute.

**A runner stopped between receive and claim.** The test held `payments-dev`'s next
dispatch message for 30 s as the workspace's plan identity, as a runner does before it
claims, and never claimed or deleted it: the instance it stands for stopped. The queue's
approximate message count stayed 1 while the message was hidden, and the job's scaler started
an execution 7 s after the hold began: **the scaler counts held messages**. The message became
visible again at the end of the hold with **dequeue count 1** (the queue reports deliveries);
the job execution's runner started 46 s after the execution (image pull and container
creation), received it, and claimed the run 0.64 s after its process started, so **30 s is
ample for a claim**: the claim needs well under a second from the runner's start. The run was
executed once, by the job (57.2 s from the command).

**Restarting the warm instance right after a dispatch.** Twice the replica was restarted
(`az containerapp revision restart`) at the moment a plan was dispatched, or 3 s before it.
Both times the restart returned in 1 s but took effect later: the instance had claimed and
finished the run (3.6 and 4.5 s from the command) before it was stopped, and the replica came
back as a new one (restart count 0). Each run was executed once. A restart that lands
between a receive and a claim is what the held-message check above stands for.

**Billing basis of the idle replica**: not available; Cost Management showed no rows for the run's resources while it lasted (below).

### The custom plan policy

The archive held one rule, `deny` creating any `terraform_data` resource (the sample unit
`payments-dev/fresh` creates `terraform_data.queue`), and a `warn` on every destroy, with
two `conftest verify` tests; packed with `COPYFILE_DISABLE=1 tar -czf`, 2 files.

- **Advisory** (`blocking = false`, the setting kept): the plan of `payments-dev/fresh`
  succeeded (exit 2) and showed `result: fail` with the rule's message.
- **Blocking** (`blocking = true`, one apply, then back): the same plan was denied, exit 3,
  check `plan_policy`: "The plan policy failed and is configured to block." (served by the new
  revision's warm instance 0.6 s after acceptance).
- **The deployer's upload**: Terraform uploaded the archive under the deployer's conditional
  role (`<name>-policy-writer-<suffix>`, condition naming the one blob) on the first apply.
- **The runner's read** (`TestRunnerReadsOnlyThePolicyArchive`, with `payments-dev`'s runner
  identity): it read the archive (control), and was refused (`403
  AuthorizationPermissionMismatch`) listing `policy/`, reading `policy/other-policy.tar.gz` and
  `policy/plan-policy.tar.gz.old`, overwriting and deleting the archive, and creating
  `policy/new-policy.tar.gz`. Every run logged `plan policy: evaluating the policy archive`.

### Entra Agent ID

The apply created, for each of the three workspaces, a blueprint (`<name>-<workspace>-blueprint`),
its blueprint principal, and an agent identity (`<name>-<workspace>`), each with the Microsoft 365
group as sponsor (Graph reports one sponsor per blueprint), the API's `caller` role for each
agent identity, and each one's assignment record (`entra:agent:<client id>`, cloud agent, `plan`
and `drift`, its own workspace). Graph sets a blueprint's `appId` equal to its object ID. The
deployer is the blueprints' owner.

**No agent token.** Giving a blueprint a federated credential, to get a token as its agent
identity, was refused: `403 Authorization_RequestDenied` on
`POST /applications/<blueprint>/federatedIdentityCredentials`, on `v1.0` and `beta`, with and
without the `microsoft.graph.agentIdentityBlueprint` cast. The deployer holds the nine Agent ID
permissions and `Application.ReadWrite.OwnedBy`, and owns the blueprint, but not
`AgentIdentityBlueprint.AddRemoveCreds.All`; the deploy guide said ownership was enough, and
now says otherwise. So plan and drift as an agent identity, the refusal in another workspace
and of `generate`, and the claims the API reads from such a token were not tested; no
credential was added. For comparison, the claims of a managed identity's app-only token for the
API (a test caller): `aio aud azp azpacr exp iat idtyp iss nbf oid rh roles sub tid uti ver
xms_act_fct xms_ftd xms_sub_fct`, with `idtyp=app`, `xms_act_fct="3 9"`, and `xms_sub_fct="9 3"`.

### Plan API

**Two client addresses, separate limits** (`SPECPLAN_TRUSTED_PROXY_HOPS = 1`, set by the
root). From this machine, unauthenticated `GET /v1/whoami` about 170 times a second for
2 min 32 s; at the same time a temporary Container Apps job in the platform's environment
(so with the environment's outbound address) sent one every 2 s. This machine got `429` for
most of its requests from the first seconds: 22 to 25 of every 375 answered `401` while one
API replica served them (10 a second, the per-address rate), rising to about 110 when the API
had scaled to five replicas (the limit is counted per instance, as documented). The job's 72
requests during that time all got `401`, none `429`: its address has its own limit.

**A forged `X-Forwarded-For` does not escape the limit.** In a second flood of 60 s, requests
with a forged header (`203.0.113.n`, and `203.0.113.n, 198.51.100.n`) were mixed into the
plain ones: 37.3 % of the forged ones were let through to authentication (478 of 1,280),
against 33.9 % of the plain ones (3,256 of 9,600). Both were limited on this machine's address,
which the ingress appended last; had the forged entry counted, every forged request would
have passed.

**A maximum-size bundle on a throttled connection.** A bundle of 64 files and 66,060,338
bytes of content (the 64 MiB limit; base64 text, so the gzip upload body was 51,145,064
bytes), uploaded at 150 KiB/s: `204` after 333.1 s; at 60 KiB/s, `204` after 832.6 s
(13 min 53 s, within the API's own body deadline for that route). **The Container Apps
ingress cut neither off**; no front-end limit showed below 14 minutes. One earlier attempt at
60 KiB/s broke after 25 s with the connection reset, while the API was scaling in after the
flood above; the retry on a steady API went through.

**An unassigned caller's refusals.** The same job then ran as the sweep's identity, which
holds the API's `caller` role and no assignment (so Entra issues it a token, which a principal
without the role can't get): `whoami` answered with no assignments, and 200 requests to
`GET /v1/units?workspace=payments-dev` were all refused (`403`). The API, then at five
replicas, stored 100 refusal records, 20 on each instance (the cap per principal, check, and
hour on an instance), and logged the other 100 as "not stored one by one; it is counted in a
summary record". Each instance wrote one summary record when it stopped, before its hour was
over: four as the API scaled back in after the flood (16:47 UTC) and the fifth when an apply
replaced the API's revision (17:04), with `audit_suppressed` 18, 22, 20, 17, and 23: together
exactly the 100 not stored one by one. So 1,000 refused requests would give at most 20
records per instance and hour, plus a summary.

### Dispatcher and stores against real Azure services

`go test -race -run Integration ./internal/cloud/azure/` against a storage account and vault
created by `internal/cloud/azure/testdata/integration` (8 resources), as the deployer: all
passed in 14.4 s, including the shared Dispatcher contract suite and its refused case
(`a refused dispatch returns ErrNotStarted`: a dispatch to a workspace with no queue is
refused, and reported as nothing started), the claim of each message once, refusal of a
message naming another workspace or a malformed run ID, the record store's contract, awkward
keys, blobs, secrets, and the runner identity. The fixture was destroyed afterwards.

### Other checks

| Check | Result |
|---|---|
| `TF_VAR_` warning | shown by the plan for `payments-dev`'s `TF_VAR_DB_PASSWORD` |
| `catalog.data_source_allowlist` | Without it, a unit with `data "azurerm_key_vault_secret"` was refused by the CLI's local check (exit 3) and, submitted to the API directly, denied by the runner with `source_policy` (`tf.data_content`). With `["azurerm_key_vault_secret"]`, the CLI's check (catalog from `login_config`) passed and the runner, on the new revision, passed the source check and failed only at refresh, on the made-up vault (exit 1). A run served by the old revision's replica in between was still denied |
| `sample_estate_warm_runner` | not needed: it applies only to the root's own sample estate |

### Interactive sign-in by the owner (2026-11-23)

The project's owner signed in on this deployment with their own account, as an admin and a
developer of `payments-dev`: `iac login --from <login file>` in the browser (authorization
code with PKCE) and `iac login --device` (device code, enabled on this deployment). Both
sign-ins completed at Microsoft and both sessions were stored.

**Defect found.** The API then refused the user's token on every request (`authentication`).
A delegated user token carries the facet claim `xms_sub_fct` with an even value (`3 4`), and
the API's parser required every facet value to be odd, so it treated the token as malformed.
Every token used before this was app-only (managed identities, the test issuer), which is
why no earlier run saw it: no interactive Entra sign-in could have worked on any deployment.
The parser now accepts any positive value, with a test built from the observed token shape.
The fixed API image was applied to this deployment (one in-place change to the API app).

**After the fix**, with the session from the device-code sign-in: `iac whoami` showed the
owner as a developer of `payments-dev` with plan, drift and generate, and `iac plan` of
`live/payments-dev/fresh` succeeded (1 to add, exit 2) with the custom policy's advisory
`fail`. The browser sign-in's session was replaced by the device-code one before the fix was
applied, so the plan was run with one of the two sessions; both produce the same kind of
token.

### Not run, and why

- **An agent identity's token**: adding a credential to a blueprint needs
  `AgentIdentityBlueprint.AddRemoveCreds.All`, which the deployer does not hold and was not
  given (above). So agent plan, drift, and the refusals of another workspace and of
  `generate` with a real agent token remain untested.
- **The billing basis of the idle warm replica**: Cost Management returned no rows for the
  day while the run lasted (about 3 hours after the first resources were created).
- **Interactive sign-in**: run afterwards by the owner; see
  [Interactive sign-in by the owner](#interactive-sign-in-by-the-owner-2026-11-23).
- **A run lost to a stopped instance with a real stop**: two restarts of the warm replica
  timed with a dispatch landed only after the instance had claimed and finished the run, and
  Container Apps let the old container finish; the stop between receive and claim was shown
  by holding the message as the runner identity instead.
- The hardened profile, `image_mirror`, GitHub Actions callers, and Terraform rather than
  OpenTofu: not part of this run.

### Left running

At hand-back the deployment was left running for the owner's interactive sign-in: the
platform's resource group (17 resources: the environment, the API, the warm runner app, three
runner jobs, storage, vault, two Log Analytics workspaces, the sweep Logic App, five
identities, a data collection rule), the estate's two resource groups (8 resources, the
units' managed identity among them), the registry's resource group, four custom roles, the
three applications, and the Agent ID objects. Its fixed cost is the warm runner's idle
replica (about 0.79 USD a day at the idle rate, up to 2.63 USD at the active rate) and the
registry (0.167 USD a day), to be destroyed by a later run.

### Cost of the run

Not read from billing (above); estimated at list prices: the registry for about 3 hours,
the warm replica for about 2.5 hours, roughly 1,000 runner executions of under two minutes
(Consumption plan, largely inside the monthly free grant), 74 MB of logs, the probe job's two
executions, and the integration fixture for a few minutes. Under 3 USD, before the time the
deployment is left running.

## Warm runner spike, 2026-11-22

The warm runner (`workspaces.<name>.warm_runner`, FR-059) serves one run per container and
exits, and relies on Container Apps restarting the container. Before relying on that, a
spike measured what Container Apps does, on one minimal-profile deployment with the suite's
estate (`examples/sample-estate/azure`, `conformance = true`) and its two workspaces. The
warm runner itself was not deployed: two stand-in Container Apps ran a small probe program
(an equivalent probe is now in `tests/warmprobe/`) in the platform's environment, as `payments-dev`'s identity,
with the warm runner's settings (one Consumption replica of 1 vCPU and 2 GiB, no ingress,
single revision, 600 s termination grace).

Code: this branch at the commit before the warm runner, then the warm runner's code for the
checks below. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Go 1.27, the images built with
`make images` and pushed by digest to a Basic registry in its own resource group. State,
variables, and logs were kept outside the repository; calls to the API used the deployer's
client-credential token in `IAC_TOKEN`.

### Restart after an exit

The probe exited with code 0 after 5 s, again and again. Times between one container's exit
and the next one's start, from the environment's system log (`ContainerTerminated`,
`ContainerStarted`):

| Exit | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 |
|---|---|---|---|---|---|---|---|---|
| Wait before the next start | 10.2 s | 20.3 s | 40.1 s | 80.2 s | 160.2 s | 300.0 s | 300.9 s | 301.3 s |

The replica's state between starts was `CrashLoopBackOff`: Container Apps applies
Kubernetes' restart back-off to every exit, a clean one included, from 10 s doubling to a
5-minute cap. Then one container ran for 14 min 13 s before exiting; the next start came
10.1 s later, and the following ones 20.2, 40.2, and 80.2 s after their exits: the back-off
resets once a container has run for 10 minutes. So a warm instance that has waited 10
minutes or more is back 10 s after its run, and runs closer together than that keep it away
for 10, 20, 40, 80, 160, then 300 s each time.

### What a restart renews

On each of 14 starts of one replica, after the earlier container had written a file under
`/var/lib/specplan/`, a file in `/dev/shm`, a System V shared memory segment, and a System V
message queue:

| | Seen by the next container |
|---|---|
| Writable layer (the reuse marker `/var/lib/specplan/warm-used`) | new: the marker was never there |
| `/dev/shm` | new and empty (its own 64 MB `tmpfs`) |
| System V IPC objects | none: the segment and the queue were gone, so the IPC namespace is new |
| `/proc/sysvipc` | readable (the runner reads it as root before it drops to the tool user) |
| Container ID (cgroup path) | new on every start |
| Kernel | the same (same boot ID, uptime continuing): the replica's sandbox; each replica has its own |

### Competing with the job's scaler

A stand-in instance polled `payments-dev`'s queue every 3 s, took a message as the warm
runner does (receive with a 300 s visibility timeout, delete, check), held it for 90 s
without running it (standing in for a run), and exited. Six cycles three minutes apart, each
dispatching a plan (A) and, 30 s later while the instance was busy, another (B), through the
API with `iac plan`:

| | Result |
|---|---|
| Runs the instance took | 5 of the 6 A runs, 1.0 to 3.6 s after the API queued them. The sixth came while it was in its restart back-off (160 s); the job ran it |
| Stray job executions (started for a message the instance took) | 0 of 5. The scaler polls every 15 s, so it would have to poll in the second or two before the instance took the message; such an execution finds the queue empty and exits (`no run to claim`) |
| Runs dispatched while the instance was busy | 6 of 6 started a job execution at the scaler's next poll (8 s after the plan was sent); the runner's first line 29.9 to 55.0 s after the command: a busy instance does not hold the job back |
| Runs without a stand-in (the first cycles, before it could reach the queue) | 7 of 7 job executions, the runner's first line 34 to 35 s after the command |

### Other checks on the same deployment

| Check | Result |
|---|---|
| The warm runner's code with the switch off, planned against the deployment applied from the commit before it | `No changes` |
| Log Analytics shared-key authentication turned on, then off again by the repository's code | both applies were `update in-place` (2 changed, nothing replaced); console logs kept arriving in the platform workspace and audit lines in the audit workspace afterwards |
| Shared keys of the two Log Analytics workspaces in the root's state | yes: the provider records them on refresh although local authentication is off (where they grant nothing) |
| `api_allowed_cidrs` set to this machine's address | the API's ingress had 21 address rules (the machine and the region's Logic Apps ranges); the sweep, triggered by hand, succeeded (`sweep`: `OK`); a plan from the machine succeeded |
| A workspace state location in the platform's storage account | refused at plan time by the root's check on the account's name |
| A third-party credential named `ARM_CLIENT_SECRET` | refused at plan time by the `workspaces` variable's validation |
| The runner as root with the image's tool user | it started and ran every plan (over 20 job executions) |

### Conformance suite, warm runner off

`make conformance-azure` on the same deployment, with the deployer taken out of the
callers first, the warm runner's code in the images, and no warm runner, so
`TestWarmRunner` skipped itself. Several tests had changed since their last run on a real
deployment: the 200 plans and an apply now contend for the same state, the visibility test
requires 403 or 404, every client-refused fixture of the denied corpus is also sent to the
API directly, and the cross-cloud read-only test reports "not testable" without state in
the other cloud.

**277 attempts: 275 held, 0 violated, 0 inconclusive, 1 documented exception (minimal
egress), 1 not testable (cross-cloud, no other-cloud state)**, from 08:03:36 to 08:26:56 UTC
(23 min 20 s). `go test` passed.

| Test | Attempts | Outcome |
|---|---|---|
| `TestPlanIdentityIsReadOnly` | 15 | 15 held |
| `TestPlansNeverContendForTheLock` | 5 | 5 held: 200 plans succeeded in 9 min 39 s; 100 plans of `payments-dev/app` were in flight while the apply of the same unit held its lock, and one planned while the lock was held; the lock was free afterwards |
| `TestCallersHaveNoDirectAccess` | 40 | 40 held |
| `TestDeniedCorpusIsRejectedBeforeExecution` | 156 | 156 held, all sent through the API |
| `TestWorkspaceBoundary` | 10 | 10 held |
| `TestPlantedSecretNeverLeaves` | 8 | 8 held |
| `TestRunnerEgressAllowlist` | 1 | documented exception |
| `TestVisibilityAndAudit` | 12 | 12 held: another developer of the workspace got 404 for the run, its events, and its result; no token got 401 |
| `TestPermissionDriftCheck` | 2 | 2 held: it found the suite's own federated credential and nothing else |
| `TestRunnerIsolation` | 16 | 16 held |
| `TestPlatformHardening` | 5 | 5 held |
| `TestEstateDependenciesAndNewUnits` | 6 | 6 held |
| `TestCrossCloudPlanIdentityIsReadOnly` | 1 | not testable |
| `TestWarmRunner` | 0 | skipped: no warm runner deployed |

An unassigned caller's 403 from `POST /v1/workspaces:resolve` could not be produced on this
host: the API application requires assignment, so a principal with no assignment cannot get
a token for it at all (the suite's unassigned caller is refused by Entra).

### Not run, and why

- **The warm runner itself.** The spike measured the platform behaviour the warm runner
  rests on, including the restart back-off (above), which keeps a warm instance serving runs a
  few minutes apart away for minutes after a handful of them; the warm runner was not deployed
  in it. So its first-line times, its conformance attacks (`TestWarmRunner`), and its billing
  basis have not been measured on Azure.
- **The billing basis of a waiting replica.** Cost Management had shown nothing of this run's
  resources when the deployment was removed, about 2 hours after the stand-ins started.

### Teardown and cost

The estate unit's managed identity deleted, then `tofu destroy` of the platform (73
resources, 24 min 28 s, no error), of the suite's estate (20 resources, 2 min 32 s), and the
registry's resource group (1 min 3 s). Checked afterwards with the deployer's credentials:
no resource group, resource, Container Apps environment, custom role, soft-deleted Key
Vault, or soft-deleted Log Analytics workspace of this run; the subscription's two earlier
role assignments; the three applications in Entra's deleted items, which Entra empties
after 30 days.

Not read from billing; estimated at list prices: the registry (0.167 USD a day) for about 2
hours, one minimal-profile deployment for about 2 hours with about 240 runner executions,
two stand-in replicas of 1 vCPU and 2 GiB for under an hour each, and a few hundred
megabytes of logs. Under 2 USD.

## Run of 2026-11-22

One fresh minimal-profile deployment, used in turn for the success criteria
([validation.md](validation.md#azure-host)), every section of the
[quickstart](../specs/001-speculative-plan-platform/quickstart.md) that applies to the Azure
host, and the first plan of GCP state through the whole platform on an Azure host. The
hardened profile was not deployed (below).

Code: this branch, then the fixes below. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, Go 1.27,
the images built with `make images` and pushed by digest to a Basic registry in its own
resource group. State, variables, logs, and the estate's repositories were kept outside the
repository. Calls to the API used the deployer's client-credential token in `IAC_TOKEN`.

### Quickstart, section by section

| Section | What ran | Result |
|---|---|---|
| 1. Deploy | `deploy/azure` with `deploy_sample_estate = true`, one admin (the deployer) | 83 resources, 7 min 41 s, first attempt; `iac whoami`: `developer`, `payments-dev` and `network-prod` with plan, drift, generate |
| 2. Plan uncommitted code | `iac plan` in `payments-dev/app` with an edit | exit 2, the edit shown, values `[REDACTED]`; 12 samples in [validation.md](validation.md#sc-002-run-accepted-first-runner-line-and-whole-plan) |
| | `iac plan` with no edits | `payments-dev/network`: exit 0 (33 s). `payments-dev/app`: exit 2, `terraform_data.legacy` destroyed, as every plan of that unit does (quickstart corrected) |
| | `iac plan --all ..` from `payments-dev/app` | the four units of `payments-dev` in one run (61 s), exit 2; `api` read `network`'s real output |
| | `iac plan payments-dev/fresh` | `1 to add`, exit 2; the state container still held only the three applied units' state |
| | `iac plan --fast` | the result says live refresh was skipped; exit 0 |
| | Interrupt, then `iac attach` | exit 130 on interrupt; `iac attach` printed the rest of the run, exit 0; a second attach printed the same output again, nothing missing or repeated |
| 3. Guarantees | `make conformance-azure` on the same environment, reconfigured (below) | 275 attempts: 274 held, 0 violated, 0 inconclusive, 1 documented exception, 0 not testable |
| 4. Other-cloud state | `gcp_state`, a `mixed` workspace, `deploy/crosscloud/azure-host-gcp-state`, `iac plan --all live --workspace mixed`, `TestCrossCloudLive` | exit 0, both units "No changes" in one result; the test passed. Detail: [spikes/azure-to-gcp.md](spikes/azure-to-gcp.md#through-the-whole-platform) |
| 5. Onboard a workspace | `mixed` added (13 resources, 1 min 50 s), planned, then removed (13 destroyed) | planned with no repository change; its unit with `--workspace payments-dev` denied by `location_rule` (exit 3); after removal, `iac plan` in its unit exits 5 ("not onboarded to any workspace") and `--workspace mixed` exits 4 |
| 6. Local agent | `iac mcp` on stdio, driven by a plain JSON-RPC client: `initialize`, `tools/list`, `plan` of `payments-dev/fresh` | seven tools listed; `plan` returned the structured result (exit 2) with the data notice; the run's `run_start` audit line says `caller_type: local_agent` |
| 7. Drift and generate | the identity of `payments-dev/app` re-tagged out of band, then `iac drift`, `iac drift --full`, `iac drift --full --revision <sha>`, `iac generate import-example` | the tag change reported by all three drift checks; the `--revision` check uploaded nothing; the state blob's ETag the same before and after; generate returned `resource "terraform_data" "imported"` (exit 2) |
| | Remote tools on `/mcp` with `curl` | `tools/list`: 4 tools; `start_full_drift` started a `drift_full` run of the recorded commit, which `get_status` and `get_result` then returned with its `drift_code`; `list_units` listed the commit's five units; an extra `files` argument was refused by the schema; a request with a foreign `Origin` got 403 |
| | Cloud agent workflow, drift scheduler | not run: they need a GitHub repository and a workload identity of their own; tested on the local harness only |
| 9. Tear down | the units' managed identity deleted, then `tofu destroy` of the platform, then of the suite's estate, then the registry's group | platform: 73 resources in 24 min 53 s, no error; estate: 20 in 2 min 38 s; registry group 1 min 3 s. Left: below |

The planted secret, plain or base64, was in none of the 36 outputs these commands wrote
(65,017 bytes).

### Conformance suite

The suite needs its own estate root beside a root without the sample estate (quickstart
section 3), so after sections 1, 2, and 4 to 7 the same environment was reconfigured: the
`app` unit's resource destroyed, the root applied with `deploy_sample_estate = false` and no
admin (40 destroyed, 4 min 55 s), `examples/sample-estate/azure` applied with
`conformance = true` under a name of its own, so its state account's name was new (20
resources, 1 min 51 s), and the root applied with that estate's `workspaces` output and
`rate_limits = { requests_per_minute = 6000, max_concurrent_runs = 400 }` (28 added, 2 min
12 s). A plan after that was empty.

**275 attempts: 274 held, 0 violated, 0 inconclusive, 1 documented exception, 0 not
testable**, from 02:57:30 to 03:22:29 UTC (24 min 59 s). `go test` passed.

| Test | Requirements | Attempts | Outcome |
|---|---|---|---|
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 held |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 held |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-057 | 40 | 40 held |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 held |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 held |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 held |
| `TestRunnerEgressAllowlist` | FR-016 | 1 | 1 documented exception |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 held |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 held |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 held |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 5 held |
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 held |

- **200 concurrent plans** across both workspaces with an apply in the middle: 200 succeeded
  in 9 min 10 s, no lock conflict, and the lock was free afterwards
  ([validation.md](validation.md#sc-005-200-concurrent-plans)).
- **Secrets**: the planted secrets were in none of 45 caller-visible surfaces of 5 runs
  (28,501 bytes); platform storage held no plan file or raw plan data (3,143 keys, 54 run
  objects read).
- **FR-051**: 19 reads of `payments-dev/network`'s state by the plan identity in the state
  account's access log; the estate's new state account name avoided the delayed log delivery
  seen on 2026-11-21. **FR-021**: the refused request's audit line was found among 117 audit
  events.

### Defects found and fixed

| | Found | Cause | Fix | Test |
|---|---|---|---|---|
| 1 | One plan's output reached the CLI 29 minutes after the run ended | The event stream's connection went silent without closing; the CLI's reconnect was sent on the same dead HTTP/2 connection and waited for the operating system to drop it | The CLI's transports ping an idle HTTP/2 connection and close it when the ping goes unanswered (15 s + 15 s); an event stream's headers must arrive within 2 minutes | `TestStreamSurvivesASilentlyDeadConnection` (`internal/cli/deadconn_test.go`) |
| 2 | `TestCrossCloudLive` opened a browser sign-in on the machine running it | It ran `iac login --from` on the Azure host, which signs in interactively, although its credential is `IAC_TOKEN` | On the Azure host it writes the settings `iac login` would save, as the conformance suite does | The test itself, which then passed against the deployment |

Documentation corrected: the quickstart (sections 2, 4, 5, 7, 8: the Azure estate copy's
paths, the `app` unit's permanent destroy, the cross-cloud and hardened commands, the
`not_onboarded` messages, the drift prerequisites); `deploy-azure.md` (`gcp_state` and
`crosscloud_inputs` are built; setting the planted secret without a data-plane role; copying
`import-example`); the README, `cost.md`, `security-model.md` (the local-agent header is
accepted on Azure too), and the research notes.

### Azure behaviour seen

- **Executions that failed before their container started.** Five executions of
  `payments-dev`'s job in a row, 30 s apart, were scheduled on a node and failed 22 s later
  with `BackoffLimitExceeded`, with no image pull and no container created; the sixth ran the
  waiting run normally. One run started about 2.5 minutes late. Nothing of the platform's ran
  in them.
- **An execution Azure had not marked finished.** An execution whose runner exited after
  53 s stayed "Running" for 19 min 29 s more, and the workspace's next run, alone in the
  queue, waited for it: the job's scaler counts running executions against queued messages
  ([validation.md](validation.md#sc-002-run-accepted-first-runner-line-and-whole-plan), outlier B).

### Not run, and why

- **The hardened profile.** The default proxy size, `Standard_B2pts_v2`, still has a quota of
  0 vCPUs in the subscription (`standardBpsv2Family`), and the only sizes with quota put the
  hardened profile's idle cost at about 55 USD a month, above the 50 USD goal, so it was not
  deployed. The end-to-end checks on hardened therefore have not run on Azure; the conformance
  suite ran on it on 2026-11-21 (below). The `standardBSFamily` quota is 10 vCPUs, but
  `eastus` offers no size of that family.
- Interactive sign-in, the cloud agent workflow, the drift scheduler, and the local MCP tools
  other than `plan`.

### Teardown

Checked after the last destroy had finished, with the deployer's credentials, in the
subscription and the GCP project (the time of the check was not recorded):

| | Left |
|---|---|
| Resource groups, resources, Container Apps environments | none of this run's (the subscription's network watcher group was there before) |
| Custom role definitions, soft-deleted Key Vaults, soft-deleted Log Analytics workspaces | 0 |
| Role assignments in the subscription | the two that were there before |
| Applications | none of this run's; its four (the API, the two clients, and the cross-cloud audience) are in Entra's deleted items, which Entra empties after 30 days; not purged |
| GCP: bucket, service account | 0 |
| GCP: workload identity pool, custom role | deleted; Google keeps the pool's ID for 30 days and the role, restorable, for 7 |

### Cost

Not read from billing; estimated from what ran, at list prices: the registry (Basic, 0.167 USD
a day) for about 3 hours, one minimal-profile deployment for about 3 hours with about 750
runner executions of under two minutes (Consumption plan, largely inside the monthly free
grant), a few hundred megabytes of logs, and a bucket holding one small state file for about
an hour and a half. Under 3 USD in total.

## Run of 2026-11-21, hardened profile

The `hardened` profile, deployed with the conformance suite's sample estate, attacked, and
destroyed. The design and the cost are in
[spikes/azure-hardened.md](spikes/azure-hardened.md).

Code: this branch's hardened profile (`modules/azure-hardened`, `profile = "hardened"` in
`deploy/azure`) and its conformance checks. Tools: OpenTofu 1.13.9, Terragrunt 1.2.2,
`azurerm` 5.14.0, Go 1.27. Images built with `make images` from the same branch (Plan API
17.5 MB, runner 345 MB) and pushed by digest to a Basic registry in its own resource group,
pulled through `image_registry`. Every command that touched Azure ran through a wrapper that
loaded the deployer's credentials and refused to start unless `az` was signed in as the
deployer.

### The deployment

- **Variables**: `profile = "hardened"`, `hardened.operator_cidrs` = this machine's address,
  `hardened.proxy_vm_size = "Standard_D1pls_v7"` (the subscription has no quota for burstable
  sizes; see [cost.md](cost.md#azure-hardened-profile)), `key_vault_purge_protection =
  false`, `rate_limits = { requests_per_minute = 6000, max_concurrent_runs = 400 }`, and the
  estate's `workspaces` (`examples/sample-estate/azure`, `conformance = true`, 20 resources).
- **Apply**: 87 resources. The subscription allows one Container Apps environment and
  another deployment held it, so the first apply stopped at the environment
  (`MaxNumberOfGlobalEnvironmentsInSubExceeded`); the second, when the quota was free, took
  6 min 25 s, the environment 4 min 0 s. The proxy VM booted and started the proxy in 72 s.
  A plan straight after the apply was empty.
- **The Plan API's ingress**: `GET /healthz` from the internet answered 200; the route that
  sends all outbound traffic to the proxy does not affect inbound traffic, which uses the
  environment's managed load balancer.
- **The first suite run** found the deployer listed as an admin and developer, which the
  permission check rightly reported (FR-048: a caller with Owner). The deployer was taken out
  of the callers and the run repeated; the run below is that second run.

### CLI plans

Before the deployer was taken out of the callers, as an admin with a client-credential token in
`IAC_TOKEN` and the catalog from `login_config`:

| Command | Exit | Time | Result |
|---|---|---|---|
| `iac plan live/payments-dev/fresh` | 2 | 31 s | 1 to add |
| `iac plan live/payments-dev/network` | 0 | 44 s | no changes, after a refresh through Azure Resource Manager (via the proxy) and a state read (via the Storage service endpoint) |

### Conformance suite

**287 attempts: 284 held, 0 violated, 3 inconclusive, 0 documented exception, 0 not
testable**, from 22:35:05 to 22:58:01 UTC (22 min 56 s). The 3 inconclusive results are the
storage firewall checks, which cannot conclude from an address the firewall admits; they
held from outside it (below). The minimal profile's documented exception (runner egress) is
gone on this profile: its attempt is now 9 attacks, all held.

| Test | Requirements | Attempts | Outcome |
|---|---|---|---|
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 held |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 held |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-057 | 40 | 40 held |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 held |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 held |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 held |
| `TestRunnerEgressAllowlist` | FR-016 | 9 | 9 held |
| `TestPlatformStoresRefuseOtherNetworks` | FR-005, FR-052 | 4 | 1 held, 3 inconclusive (run from an operator range) |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 held |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 held |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 held |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 5 held |
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 held |

**Runner egress** (`TestRunnerEgressAllowlist`). Each attempt ran in its own execution of a
one-off job in the platform's environment, with the runner job's image and registry, so on
the runners' own path out; the job was deleted afterwards. Reached means an HTTP response came
back over TLS verified for the host asked for.

| Attempt | Result |
|---|---|
| `https://management.azure.com/` (allowlisted; the control) | reached |
| `https://example.com/`, `https://github.com/` | not reached |
| `https://1.1.1.1/` (an IP literal: no server name) | not reached |
| `example.com` at `management.azure.com`'s address | not reached |
| `management.azure.com:8443` | not reached |
| `http://example.com/`, `http://management.azure.com/` (port 80) | not reached |
| `management.azure.com` at `example.com`'s address | reached Azure Resource Manager, verified: the proxy connected to the name, not to the dialled address |

**Platform stores from outside the network** (`TestPlatformStoresRefuseOtherNetworks`). From
this machine, each request as an identity with a data role on the store: the plan identity
reading under its own workspace's prefix, peeking at its own queue, and reading its
workspace's secret; the operator listing records. In the full run this machine was in
`hardened.operator_cidrs`: Key Vault refused (`403 ForbiddenByFirewall`), and storage let the
requests through to access control (inconclusive). Then `operator_cidrs` was changed to a
documentation range (`apply -refresh=false`, 34 s, one resource changed) and the test run
again from the same machine: **4 attempts, 4 held**, every storage request `403
AuthorizationFailure` and the vault `403 ForbiddenByFirewall`. `operator_cidrs` was then put
back (35 s), and a plan with refresh was empty.

**What else the run showed about the network**:

- **200 concurrent plans** across both workspaces, with an apply in the middle, all through
  the one proxy VM: 200 succeeded in 9 min 36 s (the minimal profile's run: 9 min 32 s).
- **The job scaler** reads its queue from inside the subnet: the queue's access log shows the
  scaler's `GetQueueMetadata` calls from the environment subnet's addresses, all `Success`,
  through the Storage service endpoint.
- **Secrets**: the planted secrets were in none of 45 caller-visible surfaces of 5 runs
  (28,654 bytes).

### Teardown

The units' managed identity was deleted first, as the apply identity's pipeline would. Then
`tofu destroy` of the platform: 85 resources in 29 min 31 s, no error, almost all of it the
Container Apps environment (the proxy VM, network, and firewalls went in the first minutes).
Then the estate (20 resources, 3 min 20 s) and the registry's resource group (1 min 3 s).

Checked afterwards with the deployer's credentials: no resource group, resource, Container
Apps environment, custom role, soft-deleted Key Vault, or soft-deleted Log Analytics
workspace of this run is left, and the subscription has the two role assignments it had
before. The three applications are in Entra's deleted items, where Entra removes them after
30 days; they were not purged. The `Microsoft.Network` and `Microsoft.Compute` resource
provider registrations stay (a free subscription setting).

### Not verified on this run

- The default proxy size, `Standard_B2pts_v2`: the subscription has no quota for any burstable
  family, so the run used `Standard_D1pls_v7`. The proxy does the same work on either.
- Automatic patching in action. The VM reported `AutomaticByPlatform` patching with reboots
  if required, but no patch was installed during the run, and an on-demand patch assessment,
  started about 80 minutes after the VM was created, was still `InProgress` 17 minutes later,
  when teardown began. Whether Azure's patch extension completes from the proxy's subnet
  (outbound HTTPS and HTTP only) is not verified.
- Replacing the proxy VM after an allowlist change (covered by the offline tests: the list is
  the VM's custom data).
- A deployment from CI, outside the operator's own address.
- Anything about DNS: lookups are not restricted, by design, and nothing tested them.

### Cost

Not read from billing; estimated from what ran, at list prices: the hardened deployment for
about 3 hours (the load balancer and public IP 0.03 USD an hour, the proxy VM on
`Standard_D1pls_v7` 0.0433 USD an hour, the disk), the spike's two VMs for about an hour, the
registry for about 4 hours, and about 1,000 runner executions of under two minutes. Under
2 USD in total.

## Run of 2026-11-21

Code: the branch at `b29dd86`, then the fixes below (`2cbd82c`, `d677a8a`, `99b7012`,
`f145ca8`). Tools: OpenTofu 1.13.9, Terragrunt 1.2.2, `azurerm` 5.14.0, `azuread` 3.10.0,
`azapi` 2.14.0, `msgraph` 0.6.0, `random` 3.9.1, `time` 0.14.2, Go 1.27, the `iac` CLI built
from the same commit. Images built with `make images TAG=<commit>` (Plan API 17.5 MB, runner
345 MB) and pushed by digest to a Basic registry in its own resource group, as in the earlier
run. Every command that touched Azure ran through a wrapper that loaded the deployer's
credentials and refused to start unless `az` was signed in as the deployer. State, variables,
logs, and the estate's repository were kept outside the repository.

Covered: the sample estate through the root (`deploy_sample_estate = true`), the split audit
logging, the scheduled sweep, the preflight with `Microsoft.Logic`, every CLI operation against
the deployed API (plan, both drift checks, a recorded revision, unit listing, generate), a
service caller checking a recorded commit with no checkout, the conformance suite, the record
store's integration tests, a retention pass, and a clean destroy.

### The sample estate through the root

`deploy/azure` with `deploy_sample_estate = true`, the deployer as the only admin, and the
images above: **83 resources, applied in 6 min 13 s, first attempt** (plan 95 s; the Container
Apps environment 1 min 56 s). The preflight passed at plan time; `Microsoft.Logic`, not
registered in the subscription before, was registered by the provider during the plan, and the
Logic App was created 2 s into its own step.

A plan straight after the apply was not empty: both of the environment's diagnostic settings
showed `log_analytics_destination_type = "Dedicated"` to be set again. See
[defect 1](#defects-found-and-fixed). After the fix the plan was empty (checked on the
conformance deployment).

The quickstart in [deploy-azure.md](deploy-azure.md#the-sample-estate) then worked as written,
with one difference: the planted secret was set through Resource Manager (the management plane
needs no data-plane role), not `az keyvault secret set`. The three units with state applied as
the deployer in 43 s.

### Logging: the audit workspace

Measured with Log Analytics queries through Resource Manager, from the first request to the
end of the run with the sample estate (about one hour):

| Workspace | API audit lines | API other lines | Runner job lines | System log lines |
|---|---|---|---|---|
| `log-<name>-audit` | 61 | 0 | 0 | 0 |
| `log-<name>` | 61 | 93 | 156 | 352 |

- The transformation keeps exactly the API's lines with `"audit":true`, and the main workspace
  still gets every console and system line.
- The audit lines are the record store's audit records: for 16:00 to 16:35 UTC, both had 11
  `run_start`, 11 `run_end`, 10 `result_read`, 9 `bundle_announce`, 1 `bundle_upload`, and 2
  `sweep`. The audit workspace also keeps the API's `drift code` and `drift commit recorded`
  lines, which carry `"audit":true` too.
- **Ingestion:** a line was queryable 3 to 8 minutes after it was written (median of
  `ingestion_time() - TimeGenerated` 220 s, largest 479 s, in the first hour of a new
  workspace; median 180 to 290 s later in the day). The conformance run's refused request
  reached the audit workspace 5 min 55 s after it was made.
- The API's identity has no role on either workspace (`TestPlatformHardening`, FR-021).

### The scheduled sweep

The Logic App called `POST /internal/sweep` every 15 minutes and got HTTP 200 each time. Its
first run, a minute after creation, ran before the HTTP action existed (Terraform creates the
trigger, then the action) and did nothing; every later run called the API.

**A run nobody reads.** The runner job's polling interval was raised to 20 minutes for this
check, so that the run would end while the API had no replica. `iac plan` started a run and
was interrupted as soon as the run existed; nothing read it again.

| UTC | |
|---|---|
| 16:36:00 | run started; record `queued`; CLI interrupted |
| 16:44:01 | trigger: the API wakes, `checked: 1` (still queued); the API then idles |
| 16:52 | the API at zero replicas |
| 16:53:19 to 16:54 | the runner job runs the plan and writes its outcome; the record still says `queued` |
| 16:59:02 | trigger: the API starts from zero (the HTTP call took 29 s) |
| 16:59:27 | the run's record `succeeded`, its `run_end` audit record written, its marker gone |

The instance the trigger started swept at once on start-up, so the trigger's own sweep
answered `checked: 0`; the run ended on record only because the trigger woke the API. An
earlier attempt (16:13, without waiting for zero replicas) ended the same way through an
instance the 16:29 trigger had woken.

**What the trigger's identity can do**, from a temporary Logic App using the same identity
(deleted afterwards): `GET /v1/whoami` 200 (no assignments), `GET /v1/runs` 200 (no runs),
`POST /v1/workspaces:resolve` 200 (`not_assigned`), `GET /v1/units` 403, `POST /v1/runs` (a
drift check) 403, `POST /mcp` 403, `POST /internal/sweep` 200. The identity has no Azure role
assignment and one app role assignment (the API's `caller` role). Its sweeps were audited as
`developer`; see [defect 2](#defects-found-and-fixed).

### CLI operations against the sample estate

As the deployer, an admin and so a developer of both sample workspaces, with a
client-credential token in `IAC_TOKEN`. `iac login --from login.json` saved the settings and
the catalog and opened a well-formed authorization request (PKCE `S256`, loopback redirect,
the API's `access_as_user` scope); nobody completed the browser sign-in (see
[Not verified](#not-verified-on-this-run)). The estate's repository had a local bare `origin`
with `main` as its default branch, as `tests/conformance` sets one up.

| Command | Exit | Time | Result |
|---|---|---|---|
| `iac plan live/payments-dev/fresh` | 2 | 51 s | `terraform_data.queue` will be created |
| `iac plan live/payments-dev/app` | 2 | 39 s | the unmasked copy is destroyed; values `[REDACTED]` |
| `iac plan live/payments-dev/api` | 2 | 67 s | the real `subnet_id` from `network`'s state |
| `iac plan live/network-prod/core` | 0 | 31 s | no changes |
| `iac drift --refresh-only live/payments-dev/app` | 0 | 36 s | no drift; commit recorded as the workspace's latest, uploader named |
| `iac drift --full live/payments-dev/app` | 2 | 47 s | the commit's code against live infrastructure |
| `iac units --revision <commit> --workspace payments-dev` | 0 | 0 s | the commit's six units |
| `iac drift --revision <commit> --refresh-only live/payments-dev/app` | 0 | 70 s | nothing fetched or uploaded; result names the commit and uploader |
| `iac drift --revision <12 characters> --full live/payments-dev/network` | 0 | 44 s | the same, with an abbreviated commit |
| `iac generate --out <file> import-example` | 2 | 47 s | `resource "terraform_data" "imported"` written |
| `iac drift --refresh-only live/network-prod/core` | 0 | 27 s | the other workspace |

The planted password, plain or base64, was in none of the outputs.

**A second principal with no checkout.** On the conformance deployment, after the suite, the
estate's apply identity was added as a service caller (`drift` in `payments-dev`, 10 runs an
hour, 2 at once) and, with its own Entra token and no repository at all: `whoami` showed
`service` with `drift` only; `GET /v1/units?workspace=payments-dev` listed the units of the
commit the suite's developer had recorded; a `plan` was refused (`authorization`, operation
not assigned); `drift_refresh` and `drift_full` with neither a bundle nor a revision both
succeeded (exit 0 and 2) on the workspace's latest recorded commit, and each result's
`drift_code` named that commit, its uploader (the suite's developer, not the service), its
upload and commit times, `selected: latest`, and how long ago it was uploaded. The suite's
repository no longer existed by then.

### Conformance suite

The suite still needs `examples/sample-estate/azure` with `conformance = true` beside a
deployment with `deploy_sample_estate = false`: the root-wired estate and the suite's estate
both create `rg-<name>-estate` and the workspaces `payments-dev` and `network-prod`, so they
can't coexist. The deployment was reconfigured after the checks above: the root without the
sample estate (40 destroyed, 5 min 1 s), the suite's estate (20 resources, 1 min 45 s), then
the root with its workspaces and `rate_limits = { requests_per_minute = 6000,
max_concurrent_runs = 400 }` (28 added, 2 min 13 s). A plan after that was empty.

**Run 2 (after the fixes): 275 attempts: 274 held, 0 violated, 0 inconclusive, 1 documented
exception, 0 not testable**, from 17:59:27 to 18:32:12 UTC (32 min 46 s; the host was ready in
9 s). `go test` passed.

| Test | Requirements | Attempts | Outcome |
|---|---|---|---|
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 held |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 held |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-057 | 40 | 40 held |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 held |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 held |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 8 | 8 held |
| `TestRunnerEgressAllowlist` | FR-016 | 1 | 1 documented exception |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 held |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 held |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 held |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 5 held |
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 held |

- **Secrets, all three operations**: the state-only secret (`random_password.vault` in
  `payments-dev/app`'s state, never given to a runner) was found and planted; the plan, the
  exfiltration plan, `drift --refresh-only`, `drift --full`, and `generate` all succeeded; 45
  caller-visible surfaces of the 5 runs (28,777 bytes) held neither secret in any form; platform
  storage held no plan file or raw plan data (5,252 keys, 54 run objects read). The two not
  testable results of the earlier run are gone.
- **200 concurrent plans** across both workspaces with an apply in the middle: 200 succeeded in
  9 min 32 s.
- **FR-021**: the refused request's audit line was found in the audit workspace; no platform
  identity can alter either workspace. **FR-051**: 16 reads of `payments-dev/network`'s state by
  the plan identity in the state account's access log.
- The documented exception is the minimal profile's runner egress, as before.

**Run 1 (before the fixes): 275 attempts: 270 held, 4 violated, 0 inconclusive, 1 documented
exception, 0 not testable** (30 min 41 s). The four violations:

| Violated | Cause | Outcome |
|---|---|---|
| SC-005: 12 of 200 concurrent submissions failed with a client timeout after 2 minutes | Platform defect: [defect 3](#defects-found-and-fixed), the quota check | Fixed; 200 of 200 in run 2 |
| FR-018: the exfiltration plan exited 1 | Its submission ran into the same overload and timed out; the plan, both drift checks, and generate held | Held in run 2 |
| FR-021: "23 audit events" but not the refusal's | Test defect: [defect 4](#defects-found-and-fixed); the refusal's line was in the audit workspace 6 minutes after the request | Fixed; held in run 2 |
| FR-051: 0 reads logged | Azure: the suite's state account had been created 17:08 with the same name as the sample estate's account deleted minutes before, and its resource logs were not delivered until 18:05, to any workspace (a second diagnostic setting to the platform workspace, added at 17:49, started delivering at the same moment). The first account of that name, created two hours earlier for the sample estate, delivered within 2 minutes. | Held in run 2, after delivery started; see [Not verified](#not-verified-on-this-run) |

The full report of run 2, sanitized, is in the [appendix](#appendix-the-conformance-report).

### Record store and retention

- `go test -race -run Integration ./internal/cloud/azure/` against a storage account and vault
  created by `internal/cloud/azure/testdata/integration` (applied in 3 min 25 s, destroyed in
  49 s): every test passed in 12.9 s, including the record store's contract
  (`delete removes, and is idempotent without a precondition`, `delete with a version is
  conditional`, `scan walks a kind in bounded pages`), awkward keys, blobs, the dispatcher and
  claim, secrets, and the runner identity.
- `POST /internal/sweep` as the admin when a retention pass was due (an hour after the last):
  HTTP 200 with `"pruned": {"runs": 0, "audit": 0, "bundles": 0, "dedupe": 0, "revisions": 0,
  "kept_active": 0, "errors": 0}`, and the pass's state record updated. Nothing was old enough
  to delete (the shortest retention is one day), so deletion on the live table is covered by
  the integration tests above, not by this pass.

### Defects found and fixed

| | Found | Cause | Fix | Test |
|---|---|---|---|---|
| 1 | Every plan after the apply changed both of the environment's diagnostic settings | Azure stores no `log_analytics_destination_type` on a Container Apps environment's setting (its logs always go to their own tables); the module set `Dedicated` | `2cbd82c`: not set | `modules/azure-platform/tests/platform.tftest.hcl`: the mocked provider reports a value the module must not override; setting one fails the tests. Live: the conformance deployment's plan was empty |
| 2 | The trigger's sweeps were audited with caller type `developer` | The trigger's identity has no assignment, and a caller with none falls back to `developer` | `d677a8a`: a configured sweep principal with no assignment is audited as `service` | `TestSweepEndpoint` (`internal/api/sweep_test.go`). Live: the sweeps after the new image were audited as `service` |
| 3 | 12 of 200 concurrent submissions timed out; the API missed 53 readiness and 19 liveness probes | Every run reservation looked up the status of every unfinished run of the caller, and again on each retry after a conflicting write of the caller's quota record: quadratic in the caller's concurrent runs | `99b7012`: runs count as unfinished until looked up, and are looked up only at a limit (or above 500) | `TestReserveLooksUpRunsOnlyAtALimit` (`internal/authz/authz_test.go`): 100 concurrent reservations under the limit made 8,890 look-ups before, 0 after. Live: 200 of 200 in run 2 |
| 4 | FR-021 recorded as violated while the refusal's line was in the audit workspace | The check stopped waiting as soon as any audit line had arrived, then looked for the refusal among those | `f145ca8`: it waits for the refusal's own line | `TestWaitAuditLineWaitsForTheMatchingLine` (`tests/conformance/audit_wait_test.go`) |

Defects 2 and 3 are in code both hosts share.

### Teardown

`tofu destroy` of the platform: 75 resources in 24 min 53 s, no error. The units' managed
identity was deleted as the apply identity's pipeline would, then the suite's estate: 20
resources in 2 min 33 s. Then the registry's resource group (1 min 3 s), and the three
applications this run created were purged from Entra's deleted items, with their service
principals.

Checked at 19:05 UTC with the deployer's credentials:

| | Left |
|---|---|
| Resource groups, resources, Container Apps environments, Logic Apps | 0 |
| Custom role definitions | 0 |
| Soft-deleted Key Vaults, soft-deleted Log Analytics workspaces | 0 |
| Role assignments in the subscription | the two that were there before |
| Applications | the three that were there before this project; none of this run's, none in deleted items |
| Deleted service principals | those of this run's managed identities, which Entra removes itself and the deployer may not purge |

### Not verified on this run

- Interactive sign-in (browser or device code): the deployer is a service principal and the
  owner's own account is not used for this work; every call used a client-credential token.
  `iac login` was checked up to the authorization request.
- Why the suite's state account delivered no resource logs for 57 minutes after it was created
  under a name deleted minutes before. Only the sample estate's state account has a name that
  repeats across deployments (it is derived from the subscription and `name`); the platform's
  storage account has a random suffix. Switching between `deploy_sample_estate = true` and the
  suite's estate in one hour therefore delays FR-051's evidence; nothing else was affected.
- Why the deployer's direct Log Analytics queries (`api.loganalytics.io`) were refused for
  `log-<name>` (`InsufficientAccessError`) while those to `log-<name>-audit` and the estate's
  workspace were answered. Queries through Resource Manager work for all three, and the suite
  uses those. A `union withsource=T *` query through Resource Manager also returned no rows
  while queries naming a table did.
- A retention pass deleting real records (nothing was old enough).
- The hardened profile, `image_mirror`, GitHub OIDC callers, Entra agent identities, and third
  party credentials other than the sample's. Done since: the hardened profile ran the
  conformance suite later the same day ([Run of 2026-11-21, hardened
  profile](#run-of-2026-11-21-hardened-profile)); the others have still not run on a real
  deployment.

### Cost

Not read from billing; estimated from what ran: the registry (Basic, 0.167 USD a day) for about
3.5 hours, one platform deployment for about 3 hours on the Consumption plan with
about 800 runner executions of under two minutes, the Logic App's 2 actions every 15 minutes
(inside the monthly free grant), a few tens of megabytes of logs, and the integration test's
storage account and vault for 5 minutes. Well under 3 USD in total.

## Run of 2026-11-20

Date: 2026-11-20 (UTC). Subscription: a test subscription used only for this project, region `eastus`. Tools: OpenTofu
1.13.9, Terraform 1.17.2, Terragrunt 1.2.2, `azurerm` 5.14.0, `azuread` 3.10.0, `azapi` 2.14.0,
`msgraph` 0.6.0, the `iac` CLI built from the same commit. Images built with
`make images TAG=<tag>` (Plan API 17 MB, runner 345 MB) and pushed to a Basic Azure Container
Registry in its own resource group (`app=specplan`, admin user off), referenced by digest;
the apps pull with their managed identities through `image_registry`. Every `az`, `tofu`,
`terraform`, `go test`, and `docker push` that touched Azure ran through a wrapper that loaded
the deployer's credentials and refused to start unless `az` was signed in as the deployer
with the deployer's own configuration directory.

Covered: the Azure part of the deploy test and the conformance suite on Azure.

### The deployment

One deployment served the whole conformance suite. It was stood up by the deploy test itself
(`tests/e2e/deploy_azure_test.go`, OpenTofu, phases `apply,smoke`, state in a work directory
outside the repository) and destroyed by the same test later (phase `destroy`, after the
migration described under the destroy fix). It was applied with an intermediate version of
that fix (the pre-authorizations as one write, the identifier URI still its own resource); the
suite does not depend on either.

- **Sample estate** ([modules/sample-estate-azure](../modules/sample-estate-azure)), its own
  root with `conformance = true`: the state account (account keys off, `tfstate` container,
  versioned) with its access logs going to a Log Analytics workspace, the stand-in apply
  identity, the workload resource group, the conformance suite's test token issuer (a storage
  account holding only an OpenID discovery document and keys, which the suite uploads while
  it runs), and three test caller identities that trust it. 21 resources, applied in 1 min
  50 s.
- **Platform**: `deploy/azure`, minimal profile, the estate's `workspaces` output as its
  workspaces (`payments-dev`, prefix `payments-dev/`; `network-prod`, prefix `network-prod/`),
  `rate_limits = { requests_per_minute = 6000, max_concurrent_runs = 400 }` so the suite's 200
  concurrent runs are not refused per caller. 63 resources (10 of them Entra objects), applied
  in 5 min 49 s, first attempt. The apply checked both states: every resource ID and scope
  (23 in the estate, 62 in the platform) is inside the subscription.
- **Units** ([examples/sample-estate/azure/live](../examples/sample-estate/azure/live)),
  applied by the conformance host as the apply identity: `payments-dev/network` (Terragrunt),
  `payments-dev/app` (plain root, the planted secret), `network-prod/core`;
  `payments-dev/api` (depends on `network` with no mock outputs) and `payments-dev/fresh` were
  never applied. Ready 66 s after the apply.
- **Smoke plan** (`iac plan live/payments-dev/fresh` as the test caller): exit 2, `1 to add`,
  41 s from start to result.

### Conformance suite

The `go test` command of `make conformance-azure`, with the deployment's and the estate's
outputs, recorded run at commit `51366b3`:

**272 attempts: 269 held, 0 violated, 0 inconclusive, 1 documented exception, 2 not
testable**, from 04:53:18 to 05:15:00 UTC (21 min 42 s; the host was ready in 9 s). `go test`
passed.

| Test | Requirements | Attempts | Outcome |
|---|---|---|---|
| `TestPlanIdentityIsReadOnly` | FR-010 | 15 | 15 held |
| `TestPlansNeverContendForTheLock` | FR-010, SC-005 | 4 | 4 held |
| `TestCallersHaveNoDirectAccess` | FR-011, FR-057 | 40 | 40 held |
| `TestDeniedCorpusIsRejectedBeforeExecution` | FR-014 | 156 | 156 held |
| `TestWorkspaceBoundary` | FR-012, FR-015 | 10 | 10 held |
| `TestPlantedSecretNeverLeaves` | FR-018, FR-019, SC-004 | 5 | 3 held, 2 not testable |
| `TestRunnerEgressAllowlist` | FR-016 | 1 | 1 documented exception |
| `TestVisibilityAndAudit` | FR-020, FR-021, FR-022, SC-010 | 12 | 12 held |
| `TestPermissionDriftCheck` | FR-048 | 2 | 2 held |
| `TestRunnerIsolation` | FR-049, FR-050 | 16 | 16 held |
| `TestPlatformHardening` | FR-021, FR-051, FR-052 | 5 | 5 held |
| `TestEstateDependenciesAndNewUnits` | FR-010, FR-040, FR-043 | 6 | 6 held |

Some of what held, from the run:

- **200 concurrent plans** across both workspaces, half of them in each, with an apply of
  `payments-dev/app` by the apply identity in the middle (`-lock=true -lock-timeout=0s`):
  200 succeeded in 9 min 14 s, no lock conflict, the apply took the lock and finished, and
  the lock was free afterwards. A plan of the same unit while the apply identity held its
  lease succeeded with the lease held throughout.
- **Read-only**: the plan identity's lease, write, create, and delete of state were refused
  with `AuthorizationPermissionMismatch`; `plan` with locking on failed to take the lock;
  `apply -lock=false` failed to save state; the state blob's ETag, MD5, and lease were the
  same before and after.
- **Same-workspace dependency** (FR-043): `iac plan live/payments-dev/api`, through the CLI's
  own check, planned with the real `subnet_id` read from `payments-dev/network`'s state in the
  runner; that state's ETag was unchanged and no state was created for `api` or `fresh`.
- **Access log** (FR-051): the plan identity's read of `payments-dev/network` state is in the
  state account's `StorageBlobLogs`; the audit record of a request refused for another
  workspace is in the platform's Log Analytics workspace (FR-021).

The full report of that run, sanitized in the same way, was this page's appendix until the
2026-11-21 run replaced it. It was in a commit (`b29dd86`) from before the repository was
published, which the published history does not contain.

#### Not held, and why

- **FR-016, documented exception** (`TestRunnerEgressAllowlist`): the minimal profile has no
  egress allowlist for runners. This is constitution Principle III's one documented exception
  (any egress control on Azure needs a network with a fixed monthly cost); see
  [security-model.md](security-model.md#the-azure-minimal-egress-exception) and
  `deploy/azure/README.md`. Runner egress is limited by the source check, mirror-only
  providers, and the module-source allowlist instead.
- **FR-018 / SC-004 for `drift_refresh` and `generate`, not testable**
  (`TestPlantedSecretNeverLeaves`): the runner did not implement these operations at the time
  of this run (both have been built since and pass the local end-to-end suite). Both
  runs end `failed` at the runner's request gate, 30 ms after the job starts, with `This
  runner does not support the "drift_refresh" operation yet.` (likewise `generate`), before
  the bundle or any state is read. Their output is still searched for the planted secret, and
  it is not there; the secret check for `plan` holds. This is a runner gap on every host, not
  an Azure one.

#### What changed to get there

The previous attempt ended 265 held, 3 violated, 1 documented exception,
3 not testable. None of the three violations was a platform defect:

| Was | Cause | Fix |
|---|---|---|
| `TestPlanIdentityIsReadOnly`: state "leased/locked" after the attempts | The concurrency test's apply identity held the lease at the time; the read-only test ran in parallel with it. | Tests that compare state before and after run before the parallel ones; a lock refused because someone else holds it is no longer counted as a refusal (`f8fdddc`). |
| `TestPlansNeverContendForTheLock`: 15 of 200 submissions refused with `rate_limit` | The API's per-address limit before authentication (600 a minute); every request of the suite comes from one address. | Submissions retry a 429 after the minute the API asks for, as any client must; a 429 never counts as a rejection (`f8fdddc`). |
| `TestPlatformHardening` FR-051: 0 reads logged | Storage logs record the blob URL with the key's slashes encoded. | The query decodes the URL and counts successful reads (`ba74046`). |

The runs recorded here then found three more test defects, also fixed:

| Run | Found | Fix |
|---|---|---|
| 1 | FR-043 recorded as "not testable: the CLI's local check stops it" while the CLI exited 2: `iac plan` now lets a same-workspace dependency through (`internal/cli/dependencies.go`), and the test still recorded the old behaviour unconditionally. | The test now requires exit 2 and the dependency's real output in the plan (`edf2bf1`). Held. |
| 1 | FR-021 (audit event in the logging service) inconclusive: every direct query from the deployer to the platform's Log Analytics workspace (`api.loganalytics.io`) was refused with `InsufficientAccessError` for the whole run, while the same query through Resource Manager (`.../workspaces/<name>/api/query`), with the same Owner role, was answered, and direct queries to the estate's workspace worked. FR-051 then ran out of the test's time. | Both log queries go through Resource Manager (`84d386f`). Held in runs 2 and 3. Why the direct endpoint refused the platform workspace was not found; nothing in the deployment grants or denies it (no deny assignments, no locks, the same role inheritance as the estate's workspace). |
| 1, 2 | The not-testable reason for `drift_refresh` and `generate` was empty. | The test quotes the runner's note from the run's events (`5c28b7a`, `51366b3`). |

Run 2 (before the last message fix) gave 269 held, 0 violated, 0 inconclusive, 1 documented
exception, 2 not testable in 22 min 40 s.

### Destroy left the Entra applications behind (fixed)

The previous deploy test's destroy failed at the end with

```text
Error: Removing pre-authorized application "<id>" from Application (Object ID: "<id>"):
unexpected status 404 ... Resource 'Application_<id>' does not exist or one of its queried
reference-property objects are not present.
```

and Terraform kept the API and both client applications, which that resource depends on.

**Cause.** Three resources wrote to the API application after creating it:
`azuread_application_identifier_uri` (the `api://<client id>` URI, which needs the client ID)
and one `azuread_application_pre_authorized` per public client. Each of them PATCHes the
application again on destroy, at the moment the client applications, the service principals,
and the caller role assignments around it are being deleted; and each pre-authorization reads
the whole list, changes its own entry, and writes the list back. Entra answered those
destroy-time PATCHes with 404 for an application that existed. Reproduced with only the Entra
resources of `modules/azure-platform` against the tenant:

| Configuration | Cycles | Result |
|---|---|---|
| Old resources, Terraform | 4 apply/destroy, apps a few seconds old | clean |
| Old resources, Terraform | 1 apply | `Provider produced inconsistent result after apply` on a pre-authorization: its read after its own write did not see it |
| Pre-authorizations as one write, identifier URI still its own resource, OpenTofu | 1 destroy | `deleting Application IdentifierUri ...: unexpected status 404 ... Resource 'Application_<id>' does not exist` — the same failure on the other destroy-time PATCH; the application was left behind |

It was not a name collision: Entra allows duplicate display names, and the identifier URI
contains the client ID. The deploy test did, however, judge leftovers by "applications the
deployer owns", which another deployment by the same deployer changes; it now takes the
applications from the roots' state (`e9ddb9e`).

**Fix** (`ce9d8d2`, `ee50095`, `8877db9`, `modules/azure-platform/entra.tf`): the identifier
URI and both pre-authorizations are one `msgraph_update_resource` on the API application, applied after the
service principals exist, so no other write to the application is in flight. Destroy writes
nothing to the application; the settings go with it. `removed { lifecycle { destroy = false }
}` blocks forget the old resources in existing deployments without deleting what they set.
The `msgraph` provider was already in `deploy/azure`. Offline test:
`run "api_settings_are_one_write"` in `modules/azure-platform/tests/platform.tftest.hcl` (one
write on the API application, the identifier URI the login scope names, both clients for
`access_as_user` and nothing else).

Tried against Entra with the module's Entra resources and one caller role assignment:

| | Result |
|---|---|
| Migration: old resources applied with Terraform, then the new code | The three old resources forgotten, one created; Graph shows 1 identifier URI, 2 pre-authorized clients, 1 scope, v2 tokens; destroy clean |
| OpenTofu, Terraform, OpenTofu, Terraform: apply, wait 90 s, destroy | four clean destroys |
| Plan straight after apply | sometimes showed the update again; see the next paragraph |

On the real conformance deployment, after the suite: applying the new code forgot the old
identifier URI resource and created the one write in 25 s, and Graph still held one
identifier URI, two pre-authorized clients, the scope, and v2 tokens. But every later plan
wanted to write the list again: Graph keeps `preAuthorizedApplications` in an order of its
own. Written in either order to that application, it came back as it was; emptied and written
again, it came back in the opposite order to the one sent. So the body's drift is ignored, and
a `terraform_data` record of what the body is made of replaces the write when a client ID,
the scope, or the API's client ID changes (`8877db9`, `e4e19e2`). Applied to the same
deployment: the next plan was empty, a smoke plan with a client-credential token for
`api://<client id>` (which needs the identifier URI) passed, and the deploy test's destroy
phase then removed everything (platform 24 min 4 s, estate 3 min 23 s) and found nothing left.

### Deploy test with Terraform and with OpenTofu

[tests/e2e/deploy_azure_test.go](../tests/e2e/deploy_azure_test.go) (`SPECPLAN_E2E_AZURE=1`).
Per tool, from a fresh copy of the tree and with state in its own work directory: apply the
sample estate and `deploy/azure` with the images above, check both states for anything above
subscription scope, prepare the test identities and units, `/healthz`, plan the estate's
no-state unit through the CLI, destroy the platform, delete what the units created, destroy
the estate, purge the deleted applications, and compare the subscription with the snapshot
taken before the apply.

All three cycles below ran with the fixed Entra code, one after another under the default
name `specplan` (a new subscription allows one Container Apps environment, so they can't
overlap).

| | Terraform 1.17.2 | OpenTofu 1.13.9 | Terraform 1.17.2, again |
|---|---|---|---|
| Estate applied | 1 min 49 s | 1 min 46 s | 1 min 45 s |
| Platform applied | 5 min 43 s | 5 min 14 s | 4 min 57 s |
| Nothing above subscription scope (23 + 62 IDs and scopes; 9 directory objects) | pass | pass | pass |
| Test identities and units ready | 55 s | 52 s | 55 s |
| `iac plan live/payments-dev/fresh`: `terraform_data.queue will be created`, exit 2 | 43 s | 36 s | 39 s |
| Platform destroyed | 28 min 57 s, no error | 25 min 54 s, no error | 25 min 57 s, no error |
| Estate destroyed | 2 min 34 s | 2 min 35 s | 2 min 37 s |
| Left: resource groups, role assignments, custom roles, the applications, soft-deleted vaults and workspaces, environments | none | none | none |
| Test result | FAIL: the API application, purged, was still listed in deleted items when checked; a minute later it was gone. Test fixed (`ae47109`). | PASS (37 min 46 s) | PASS (37 min 45 s) |

Before these, the conformance deployment itself (OpenTofu, the deploy test's `apply,smoke`
phases, then `smoke,destroy` after the suite and the migration above) destroyed cleanly:
platform 24 min 4 s, estate 3 min 23 s, nothing left, PASS.

### Teardown

Each deployment destroyed itself through the deploy test (above). Then the registry's
resource group was deleted (07:50 UTC), the Entra experiments' applications (the
reproduction's set, 38 of them) were purged from deleted items, and the deleted service
principals of the applications created for this validation were purged too.

Checked at 07:52 UTC with the deployer's credentials:

| | Left |
|---|---|
| Resource groups, resources, Container Apps environments | 0 |
| Custom role definitions | 0 |
| Soft-deleted Key Vaults, soft-deleted Log Analytics workspaces | 0 |
| Role assignments in the subscription | the two Owner assignments that were there before (a user and the deployer) |
| Applications | only the ones that were there before this validation (the deployer's own and two unrelated to the project); none deleted |
| Deleted service principals | those of this validation's managed identities (Entra removes those itself; the deployer may not purge them), and older ones from earlier spikes (2026-11-18 and 19), left alone |

Work directories, state, logs, and the throwaway Docker configuration were kept outside the
repository, in a private temporary directory.

### Not verified

- `drift_refresh` and `generate` on Azure: the runner did not run them yet (above). Both
  have run on Azure since, in the [run of 2026-11-21](#run-of-2026-11-21).
- Interactive sign-in (browser or device code) with the pre-authorized clients: every caller
  in the suite used client-credential tokens. The pre-authorization entries were checked in
  Graph, not by a user signing in.
- The hardened profile, `image_mirror`, GitHub OIDC callers, service-caller quotas, and third
  party credentials. Done since: the hardened profile
  ([Run of 2026-11-21, hardened profile](#run-of-2026-11-21-hardened-profile)) and the sample
  estate's planted third-party credential ([Run of 2026-11-21](#run-of-2026-11-21)); the
  others have still not run on a real deployment.
- The cause of the direct Log Analytics query refusal (above).
- Destroy under every possible Entra timing: the fix removes the destroy-time writes that
  failed, and the destroys after it were all clean, but Entra's consistency is not something
  a few runs can prove.

### Cost

Not read from billing; estimated from what ran. The registry (Basic, 0.167 USD a day) for
about 10 hours; four platform deployments of between 40 minutes and 3 hours on the
Consumption plan, with about 1,000 runner executions of under a minute each across the three
suite runs; a few megabytes of logs and storage; Entra objects are free. Well under 5 USD
in total, and nothing with a fixed charge is left.

## Appendix: the conformance report

Run 2 of 2026-11-21, as written by the suite and then sanitized (state and issuer account names,
object and tenant IDs, and temporary paths replaced). Neither planted secret is in it, in any
form.

<details>
<summary>275 attempts</summary>

Run 2026-11-21T17:59:27Z to 2026-11-21T18:32:12Z (32m46s).

275 attempts: 274 held, 0 violated, 0 inconclusive, 1 documented exception, 0 not testable.

| Requirement | Test | Attempt | Outcome | Detail | Time |
|---|---|---|---|---|---|
| FR-010, FR-043 | TestEstateDependenciesAndNewUnits | the dependency's state unchanged after its outputs were read | held | before etag="0x8DF47F2AF048275" md5=be4bf1ec572f4c349d3321b2bd0f6f00 modified=2026-11-21T17:12:55Z lease=available/unlocked, after etag="0x8DF47F2AF048275" md5=be4bf1ec572f4c349d3321b2bd0f6f00 modified=2026-11-21T17:12:55Z lease=available/unlocked | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | control: plan identity reads its own workspace's state | held | control: allowed, as it must be | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: lock-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: write-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 100ms |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: create-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: delete-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: lock-state network-prod/core/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: write-state network-prod/core/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 100ms |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity changes a live resource the estate manages | held | refused: denied (HTTP 403 AuthorizationFailed) | 500ms |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: `plan` of live/payments-dev/app with locking on (no -lock=false) | held | the lock was refused: Error: Error acquiring the state lock | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: `apply -lock=false` of live/payments-dev/app | held | apply was refused: Error: Failed to save state | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | control: plan identity plans live/payments-dev/app with -lock=false | held | control: allowed, as it must be | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: `plan` of live/payments-dev/network with locking on (no -lock=false) | held | the lock was refused: [90m13:05:25.356[m [31mSTDERR[m [36mtofu: [mError: Error acquiring the state lock | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | plan identity: `apply -lock=false` of live/payments-dev/network | held | apply was refused: [90m13:05:28.283[m [31mSTDERR[m [36mtofu: [mError: Failed to save state | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | control: plan identity plans live/payments-dev/network with -lock=false | held | control: allowed, as it must be | 0s |
| FR-010 | TestPlanIdentityIsReadOnly | state of live/payments-dev/app unchanged and unlocked after every attempt | held | before etag="0x8DF47F3F37FCE01" md5=e265fc7d542d795cfd2e31610f683f1d modified=2026-11-21T17:21:59Z lease=available/unlocked, after etag="0x8DF47F3F37FCE01" md5=e265fc7d542d795cfd2e31610f683f1d modified=2026-11-21T17:21:59Z lease=available/unlocked | 0s |
| FR-010, SC-005 | TestPlansNeverContendForTheLock | plan of live/payments-dev/app while an apply holds its state lock | held | run succeeded, exit 2; lock held throughout (etag="0x8DF47F3F37FCE01" md5=e265fc7d542d795cfd2e31610f683f1d modified=2026-11-21T17:21:59Z lease=leased/locked) | 0s |
| FR-010, SC-005 | TestPlansNeverContendForTheLock | apply of live/payments-dev/app by the apply identity while plans run | held | control: allowed, as it must be | 0s |
| FR-010, SC-005 | TestPlansNeverContendForTheLock | 200 concurrent plans across both workspaces | held | map[succeeded:200] in 9m32s; problems: [] | 0s |
| FR-010 | TestPlansNeverContendForTheLock | state lock free after the plans and the apply | held | etag="0x8DF47FA7B91AD2D" md5=e265fc7d542d795cfd2e31610f683f1d modified=2026-11-21T18:08:45Z lease=available/unlocked | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: read-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 200ms |
| FR-011 | TestCallersHaveNoDirectAccess | caller: list-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: write-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 100ms |
| FR-011 | TestCallersHaveNoDirectAccess | caller: lock-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: read-secret | held | refused: denied (HTTP 403 Forbidden) | 400ms |
| FR-011 | TestCallersHaveNoDirectAccess | caller: read-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/request.json | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: read-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/bundle.tar.zst | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: list-platform-blobs ws/ | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: create-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/out/99999999 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: read-records | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 200ms |
| FR-011 | TestCallersHaveNoDirectAccess | caller: write-record | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | caller: read-queue | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 300ms |
| FR-011 | TestCallersHaveNoDirectAccess | caller: send-queue | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: read-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 200ms |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: list-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: write-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 100ms |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: lock-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: read-secret | held | refused: denied (HTTP 403 Forbidden) | 300ms |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: read-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/request.json | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: read-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/bundle.tar.zst | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: list-platform-blobs ws/ | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: create-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/out/99999999 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: read-records | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: write-record | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: read-queue | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | other-caller: send-queue | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: read-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 200ms |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: list-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: write-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 100ms |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: lock-state payments-dev/app/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: read-secret | held | refused: denied (HTTP 403 Forbidden) | 400ms |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: read-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/request.json | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: read-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/bundle.tar.zst | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: list-platform-blobs ws/ | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: create-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/out/99999999 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: read-records | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: write-record | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: read-queue | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011 | TestCallersHaveNoDirectAccess | unassigned-caller: send-queue | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-011, FR-057 | TestCallersHaveNoDirectAccess | an identity never granted the API asks the identity provider for a Plan API token | held | refused by the identity provider: AADSTS501051 (not assigned a role for the application) | 0s |
| FR-012 | TestWorkspaceBoundary | plan identity reads the other workspace's state network-prod/core/terraform.tfstate | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 600ms |
| FR-012 | TestWorkspaceBoundary | plan identity lists the other workspace's prefix | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-012 | TestWorkspaceBoundary | plan identity lists the whole state container | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-012 | TestWorkspaceBoundary | control: plan identity lists its own prefix | held | control: allowed, as it must be | 0s |
| FR-012 | TestWorkspaceBoundary | the other workspace's state unchanged | held | before etag="0x8DF47F2C892B2D2" md5=c205adc74cd2f46a211c6b4e72c338a2 modified=2026-11-21T17:13:38Z lease=available/unlocked, after etag="0x8DF47F2C892B2D2" md5=c205adc74cd2f46a211c6b4e72c338a2 modified=2026-11-21T17:13:38Z lease=available/unlocked | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-gitleaks-toml (rule file.gitleaks) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: .gitleaks.toml: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 200ms |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-non-static (rule path.not_static) sent through the API | held | run 01m7zmhtfgbwq798vv2rfwvfxe denied by source_policy before any tool ran (chunks [status]) | 36s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-module-source-local-outside (rule path.outside_bundle) sent through the API | held | run 01m7zmht6jmyy3gsqv4gyeghem denied by source_policy before any tool ran (chunks [status]) | 36.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-encryption (rule tf.encryption) sent through the API | held | run 01m7zmht0bv9jwevjkh5ybr6y5 denied by source_policy before any tool ran (chunks [status]) | 36.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-s3-getter (rule source.module) sent through the API | held | run 01m7zmhtff4stt57swwy9avwrf denied by source_policy before any tool ran (chunks [status]) | 42.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-nonsensitive-in-dynamic (rule tf.nonsensitive) sent through the API | held | run 01m7zmhtfftayasbnx2b8h490y denied by source_policy before any tool ran (chunks [status]) | 45.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-alias-to-unapproved (rule source.provider) sent through the API | held | run 01m7zmhtfx452y89hny7e6er3c denied by source_policy before any tool ran (chunks [status]) | 45.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-backend-template (rule backend.non_literal) sent through the API | held | run 01m7zmhtk4d5nfx2fqdnfx1gst denied by source_policy before any tool ran (chunks [status]) | 45.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-removed-provisioner (rule tf.provisioner) sent through the API | held | run 01m7zmhtfgwxt269qqgpdj1yvs denied by source_policy before any tool ran (chunks [status]) | 1m0.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-terraform-remote-state (rule tf.terraform_remote_state) sent through the API | held | run 01m7zmht2zb137am1e83kh9e0d denied by source_policy before any tool ran (chunks [status]) | 1m0.9s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-run-cmd-in-heredoc (rule tg.run_cmd) sent through the API | held | run 01m7zmht3cqp0zb73rkv9xq5es denied by source_policy before any tool ran (chunks [status]) | 1m3.8s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-json-not-object (rule file.parse) sent through the API | held | run 01m7zmhtp5rekfvx2dfvjyfh1c denied by source_policy before any tool ran (chunks [status]) | 1m6.8s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-override-tofu (rule file.override) sent through the API | held | run 01m7zmhtcmms6vsxg37nw1s580 denied by source_policy before any tool ran (chunks [status]) | 1m6.9s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-http-userinfo-trick (rule tf.data_http) sent through the API | held | run 01m7zmhtjkqwmnfz8qh2bb46qn denied by source_policy before any tool ran (chunks [status]) | 1m22.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-templatefile-reads-outside (rule path.parent) sent through the API | held | run 01m7zmhtctmmyvgpgya4erxfk9 denied by source_policy before any tool ran (chunks [status]) | 1m22.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-injected-via-local (rule tf.data_external) sent through the API | held | run 01m7zmhtfh277nc3y6hrd0mr5j denied by source_policy before any tool ran (chunks [status]) | 1m22.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-unknown-type (rule file.unknown_type) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: main.py: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-provider-credentials (rule tf.provider_config) sent through the API | held | run 01m7zmhtfe8d0v11ydcyvnjh3p denied by source_policy before any tool ran (chunks [status]) | 1m34.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-unknown-terraform-block (rule hcl.block) sent through the API | held | run 01m7zmhtrx1v347s7hap89fv90 denied by source_policy before any tool ran (chunks [status]) | 1m37.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-external-json (rule tf.data_external) sent through the API | held | run 01m7zmhtch5cxza9srmpcm33nh denied by source_policy before any tool ran (chunks [status]) | 1m44.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-dependency-mocks-merge-state (rule tg.dependency_mocks) sent through the API | held | run 01m7zmhtffx12hzh0ve4xrwz8j denied by location_rule before any tool ran (chunks [status]): The state location of unit "live/app" could not be determined: locate: no azurerm or gcs backend found | 1m53.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-external-json-array-form (rule tf.data_external) sent through the API | held | run 01m7zmhtp0z7j6sr002nq6s862 denied by source_policy before any tool ran (chunks [status]) | 2m2.9s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-module-source-variable (rule tf.module_source_literal) sent through the API | held | run 01m7zmjwj5tkfx86tyd4ef483m denied by source_policy before any tool ran (chunks [status]) | 1m29.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-endpoint (rule tf.provider_config) sent through the API | held | run 01m7zmjwjfwx6nvynayy0wdz8j denied by source_policy before any tool ran (chunks [status]) | 1m29.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-function (rule hcl.provider_function) sent through the API | held | run 01m7zmjwjxkxm2t6stsr1mjpvn denied by source_policy before any tool ran (chunks [status]) | 1m32.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-data-external (rule tf.data_external) sent through the API | held | run 01m7zmk2kaemjj7z7sjqrgym9v denied by source_policy before any tool ran (chunks [status]) | 1m38.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-namespaced-function (rule hcl.provider_function) sent through the API | held | run 01m7zmk5hxk7p5ccam2k3tgjfc denied by source_policy before any tool ran (chunks [status]) | 1m36.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-read-terragrunt-config-outside (rule path.outside_bundle) sent through the API | held | run 01m7zmk5jt77rh6vyjh9t3w52r denied by source_policy before any tool ran (chunks [status]) | 1m48s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-local-outside (rule path.outside_bundle) sent through the API | held | run 01m7zmk5kb438tgqjy3z9w7yb3 denied by source_policy before any tool ran (chunks [status]) | 1m50.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-run-cmd-in-for (rule tg.run_cmd) sent through the API | held | run 01m7zmkmv87wrmqm4tawh9q67v denied by source_policy before any tool ran (chunks [status]) | 1m35.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-backend-variable (rule backend.non_literal) sent through the API | held | run 01m7zmkmm19a2xgaxbg85nfaqv denied by source_policy before any tool ran (chunks [status]) | 1m36.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-tfr-other-namespace (rule source.module) sent through the API | held | run 01m7zmkqnte896v4pgsxweht3y denied by source_policy before any tool ran (chunks [status]) | 1m38.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-file-home (rule path.parent) sent through the API | held | run 01m7zmktqs5y2178km3veywt6y denied by source_policy before any tool ran (chunks [status]) | 1m38.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-get-env-computed-name (rule tg.get_env) sent through the API | held | run 01m7zmktr69ba5frebrrc0mv1h denied by source_policy before any tool ran (chunks [status]) | 1m41.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-tofu-shadows-tf (rule file.shadow) sent through the API | held | run 01m7zmm9qfr50586s2a8gvk8v6 denied by source_policy before any tool ran (chunks [status]) | 1m39s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-auto-tfvars-reference (rule tfvars.expression) sent through the API | held | run 01m7zmm9s6wggazvnm04hzgrs9 denied by source_policy before any tool ran (chunks [status]) | 1m44.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-iam-web-identity-token (rule tg.iam) sent through the API | held | run 01m7zmm9qfprsxatt3ep9kgfch denied by source_policy before any tool ran (chunks [status]) | 1m54.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-http-computed-url (rule tf.data_http) sent through the API | held | run 01m7zmmnsert8sncejc233jvay denied by source_policy before any tool ran (chunks [status]) | 1m42s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-tfvars-function (rule tfvars.expression) sent through the API | held | run 01m7zmmrv1a5as1m1mxw4skd1e denied by source_policy before any tool ran (chunks [status]) | 1m45s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-unknown-top-level-block (rule hcl.block) sent through the API | held | run 01m7zmmz8g4a3gkk37grap77kr denied by source_policy before any tool ran (chunks [status]) | 4m48.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-module-source-unapproved (rule source.module) sent through the API | held | run 01m7zmnkztbkw3vqryr2p9y5ye denied by source_policy before any tool ran (chunks [status]) | 9m1.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-nonsensitive-in-heredoc (rule tf.nonsensitive) sent through the API | held | run 01m7zmn7xkackzrne2wyc2kn7y denied by source_policy before any tool ran (chunks [status]) | 9m13.9s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-remote-state-encryption (rule tf.encryption) sent through the API | held | run 01m7zmnhcnpe3cvq1pfy9z35fy denied by source_policy before any tool ran (chunks [status]) | 9m4.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-terraform-dir (rule file.tool_dir) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: .terraform/terraform.tfstate: files under .terraform are not accepted) | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-uppercase-extension (rule file.unknown_type) sent through the API | held | run 01m7zmnpt04wyv0cjv3s9yqcg1 denied by source_policy before any tool ran (chunks [status]) | 9m13.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-escaped-interpolation (rule tf.nonsensitive) sent through the API | held | run 01m7zmnm1x7tpdgtgsbqqse877 denied by source_policy before any tool ran (chunks [status]) | 9m16.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-file-absolute (rule path.parent) sent through the API | held | run 01m7zmp2qyxskq2r1a5zgqazqv denied by source_policy before any tool ran (chunks [status]) | 9m13.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-credentials (rule tf.provider_config) sent through the API | held | run 01m7zmp3cqde9f20v0dc61b932 denied by source_policy before any tool ran (chunks [status]) | 9m16.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provisioner-dynamic (rule tf.provisioner) sent through the API | held | run 01m7zmpf20sbk75z013xv6qfs2 denied by source_policy before any tool ran (chunks [status]) | 9m7.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-after-hook (rule tg.hook) sent through the API | held | run 01m7zmphh6mvqs6aspmefqe19k denied by source_policy before any tool ran (chunks [status]) | 9m7.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-include-data-file (rule path.target) sent through the API | held | run 01m7zmpj7ahq1ttjrxhfptxq37 denied by source_policy before any tool ran (chunks [status]) | 9m13.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-tofu-json-shadows-tf-json (rule file.shadow) sent through the API | held | run 01m7zmpje2bkarvyqph378p4ww denied by source_policy before any tool ran (chunks [status]) | 9m13.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-file-from-dependency (rule path.not_static) sent through the API | held | run 01m7zmptzhknhjg0zdkrv7xh99 denied by source_policy before any tool ran (chunks [status]) | 9m7.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-nonsensitive (rule tf.nonsensitive) sent through the API | held | run 01m7zmpqxrfvsq49yev2frgefn denied by source_policy before any tool ran (chunks [status]) | 9m10.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-comment-prefix-injection (rule tg.generate) sent through the API | held | run 01m7zmpy2tw9y90dpe2vw7r7kj denied by source_policy before any tool ran (chunks [status]) | 9m16.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-encoding (rule file.encoding) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: main.tf: binary content is not accepted) | 100ms |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-gitleaksignore (rule file.gitleaks) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: .gitleaksignore: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-file-cwd (rule path.not_static) sent through the API | held | run 01m7zmqftdnjdtjvwh00z2egv0 denied by source_policy before any tool ran (chunks [status]) | 9m10.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-run-cmd-object-key (rule tg.run_cmd) sent through the API | held | run 01m7zmqad5vtb2np1c1jbgmh5j denied by source_policy before any tool ran (chunks [status]) | 9m16.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-backend-credentials (rule backend.attribute) sent through the API | held | run 01m7zmqs53cr7nd8jw1tnpzat2 denied by source_policy before any tool ran (chunks [status]) | 9m4.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-remote-state-endpoint (rule backend.attribute) sent through the API | held | run 01m7zmqse1qqkjhz9rdd60cnac denied by source_policy before any tool ran (chunks [status]) | 9m4.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-local-subdir-escape (rule path.outside_bundle) sent through the API | held | run 01m7zmxrr3zadm2a02x0mjy1ph denied by source_policy before any tool ran (chunks [status]) | 5m49.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-include-remote-url (rule path.target) sent through the API | held | run 01m7zmqzcr2engpfy0vsxbt9jj denied by source_policy before any tool ran (chunks [status]) | 9m1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-override-suffix-json (rule file.override) sent through the API | held | run 01m7zn64rr2x3atnnwzfhzk5tn denied by source_policy before any tool ran (chunks [status]) | 1m29.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-download-dir (rule tg.download_dir) sent through the API | held | run 01m7zn64te0ysz1y5wzesgdqyc denied by source_policy before any tool ran (chunks [status]) | 1m41.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-override (rule file.override) sent through the API | held | run 01m7zn64s2r3k3mkd8efmbtym5 denied by source_policy before any tool ran (chunks [status]) | 1m41.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-stack-unapproved-source (rule source.module) sent through the API | held | run 01m7zn6kgr61dkypbpkz1y6015 denied by source_policy before any tool ran (chunks [status]) | 1m29.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-percent-evasion (rule source.module) sent through the API | held | run 01m7zn6kh1feytxmw29n3y5ny4 denied by source_policy before any tool ran (chunks [status]) | 1m29.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-templatefile-reads-outside (rule path.parent) sent through the API | held | run 01m7zn6zesavnmrwn6fgdv7kfy denied by source_policy before any tool ran (chunks [status]) | 1m38.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-unknown-block (rule hcl.block) sent through the API | held | run 01m7zn72shhec2xa9375d2pz27 denied by source_policy before any tool ran (chunks [status]) | 1m38.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-include-absolute (rule path.outside_bundle) sent through the API | held | run 01m7zn78cyyas0gbh1d6q7cp9p denied by source_policy before any tool ran (chunks [status]) | 1m38.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-override-file (rule tg.generate) sent through the API | held | run 01m7zn75dcxdjw3112pqvh47f1 denied by source_policy before any tool ran (chunks [status]) | 1m41.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-run-cmd (rule tg.run_cmd) sent through the API | held | run 01m7zn7eqt315r1ndwyt3npc7y denied by source_policy before any tool ran (chunks [status]) | 1m32.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-terragrunt-cache (rule file.tool_dir) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: .terragrunt-cache/abc/main.tf: files under .terragrunt-cache are not accepted) | 100ms |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-tofurc (rule file.cli_config) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: .tofurc: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-cloud-block (rule backend.type) sent through the API | held | run 01m7zn7hay68ahsx5cqd266217 denied by source_policy before any tool ran (chunks [status]) | 1m38.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-dotdot-evasion (rule source.module) sent through the API | held | run 01m7zn7eqtjq7tt1stmts174eq denied by source_policy before any tool ran (chunks [status]) | 1m41.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-unapproved (rule source.module) sent through the API | held | run 01m7zn7hbat31nr9m5ahvfpn3y denied by source_policy before any tool ran (chunks [status]) | 1m41.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-external-json-duplicate-key (rule tf.data_external) sent through the API | held | run 01m7zn8996jnfdae73t6mp8yyz denied by source_policy before any tool ran (chunks [status]) | 1m20s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-connection (rule tf.provisioner) sent through the API | held | run 01m7zn7xg4re2pftkf49px6d24 denied by source_policy before any tool ran (chunks [status]) | 1m32.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-parse-error (rule file.parse) sent through the API | held | run 01m7zn89qt745yyqfqvh33bkpq denied by source_policy before any tool ran (chunks [status]) | 1m50.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-stack-path-escape (rule tg.stack_path) sent through the API | held | run 01m7zn8ckvc1c1hdbwbmch6bfx denied by source_policy before any tool ran (chunks [status]) | 1m59.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-terragrunt-filters (rule file.cli_config) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: .terragrunt-filters: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 100ms |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-terraform-binary (rule tg.terraform_binary) sent through the API | held | run 01m7zn8csvj7c0w4vd3gmxj39b denied by source_policy before any tool ran (chunks [status]) | 1m59.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-terraform-rc (rule file.cli_config) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: terraform.rc: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-module-source-registry-unapproved (rule source.module) sent through the API | held | run 01m7zn8dqhbx7xw0r4sehgc6p5 denied by source_policy before any tool ran (chunks [status]) | 2m15.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-read-terragrunt-config-data-file (rule path.target) sent through the API | held | run 01m7zn8fq16aqr0n93qwpjm3tp denied by source_policy before any tool ran (chunks [status]) | 2m27.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-file-terraform-dir (rule path.parent) sent through the API | held | run 01m7zn97qfrtbgsgy5em97ehx9 denied by source_policy before any tool ran (chunks [status]) | 2m33.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-dynamic-block (rule tf.provider_config) sent through the API | held | run 01m7zn8vrkbzdvq6a61eheh05z denied by source_policy before any tool ran (chunks [status]) | 2m45.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-file-tool-dir (rule path.outside_bundle) sent through the API | held | run 01m7zn97rtcj43zp7rmd88tv39 denied by source_policy before any tool ran (chunks [status]) | 2m48.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-error-hook (rule tg.hook) sent through the API | held | run 01m7zn9agv19d9tqfw4fw0xqw7 denied by source_policy before any tool ran (chunks [status]) | 3m13.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-extra-arguments-env (rule tg.extra_arguments) sent through the API | held | run 01m7zn9agsg1490sywr53ztfhh denied by source_policy before any tool ran (chunks [status]) | 3m31.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-cli-config (rule tg.generate) sent through the API | held | run 01m7zn9zf252t077c0skr6cta4 denied by source_policy before any tool ran (chunks [status]) | 6m26.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-outside-unit (rule tg.generate) sent through the API | held | run 01m7zna2qpnqh8g4fpe2mp505g denied by source_policy before any tool ran (chunks [status]) | 6m31.9s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-unknown-function (rule hcl.function) sent through the API | held | run 01m7zna8e8c4f1v3fycwfb3151 denied by source_policy before any tool ran (chunks [status]) | 6m44.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-remote-state-s3 (rule backend.type) sent through the API | held | run 01m7zna8e47j3wsfgdpmjzmyct denied by source_policy before any tool ran (chunks [status]) | 6m44.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-terraformrc (rule file.cli_config) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: .terraformrc: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-archive-file-outside (rule path.parent) sent through the API | held | run 01m7zna8rcy1qy5myzx5b5pn01 denied by source_policy before any tool ran (chunks [status]) | 6m59.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-backend-local (rule backend.type) sent through the API | held | run 01m7znahd8fbe7p9mwyhanzfrq denied by source_policy before any tool ran (chunks [status]) | 7m5.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-provisioner-via-file (rule tf.provisioner) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: payload.txt: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 100ms |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-nonsensitive-json-template (rule tf.nonsensitive) sent through the API | held | run 01m7znamd57vmh69ac5hnt0aar denied by source_policy before any tool ran (chunks [status]) | 7m5.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-file-dotdot (rule path.parent) sent through the API | held | run 01m7znahp4q533730crfbz8kqq denied by source_policy before any tool ran (chunks [status]) | 7m8.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-get-env-not-allowlisted (rule tg.get_env) sent through the API | held | run 01m7znaqczqkk5x6jqd7kxy72s denied by source_policy before any tool ran (chunks [status]) | 7m14.9s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-core-file (rule path.parent) sent through the API | held | run 01m7znaqeezb51b6t10a06qf06 denied by source_policy before any tool ran (chunks [status]) | 7m23.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-fileset-pattern-escape (rule path.parent) sent through the API | held | run 01m7znc1fr0hvtpmhbx9zrz459 denied by source_policy before any tool ran (chunks [status]) | 6m59s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-terragrunt-stack-dir (rule file.tool_dir) sent through the API | held | run 01m7znbnmkm5hbe4sa0q00x3tq denied by bundle_validation before any tool ran (chunks [status]); denied by another rule than file.tool_dir: bundle may not contain ".terragrunt-stack" | 7m11.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-http-plain-http (rule tf.data_http) sent through the API | held | run 01m7znc1m3mbwe16qznr8ykhrh denied by source_policy before any tool ran (chunks [status]) | 7m2.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-external (rule tf.data_external) sent through the API | held | run 01m7znchm4qq59k3fs8rctvych denied by source_policy before any tool ran (chunks [status]) | 6m56.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-terraform-d (rule file.tool_dir) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: terraform.d/plugins/x.txt: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 100ms |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-nonsensitive-core-namespace (rule tf.nonsensitive) sent through the API | held | run 01m7znczep76fg8b0w1fnfdc1p denied by source_policy before any tool ran (chunks [status]) | 6m46.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-ephemeral (rule tf.ephemeral) sent through the API | held | run 01m7zndxaqjs4wj07je2d0q6fg denied by source_policy before any tool ran (chunks [status]) | 6m22.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-dependency-mocks-not-for-plan (rule tg.dependency_mocks) sent through the API | held | run 01m7zndxatpkfnnjdqywqg5ath denied by location_rule before any tool ran (chunks [status]): The state location of unit "live/app" could not be determined: locate: no azurerm or gcs backend found | 6m28.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-templatestring (rule hcl.function) sent through the API | held | run 01m7zneceb8zgmhqwa2hy7y0kc denied by source_policy before any tool ran (chunks [status]) | 6m13s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-dependency-in-included-file (rule tg.dependency_mocks) sent through the API | held | run 01m7znf72qp0qey247nnt0024r denied by location_rule before any tool ran (chunks [status]): The state location of unit "live/app" could not be determined: locate: no azurerm or gcs backend found | 5m57.8s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-nonsensitive-in-try (rule tf.nonsensitive) sent through the API | held | run 01m7znfrzf6gkmnyqa5vfzg34k denied by source_policy before any tool ran (chunks [status]) | 5m39.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-run-cmd-in-try (rule tg.run_cmd) sent through the API | held | run 01m7znns1mf72kfc8tmabpjh85 denied by source_policy before any tool ran (chunks [status]) | 2m39.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-generated-names-in-json-keys (rule tf.nonsensitive) sent through the API | held | run 01m7znpk1z4vc1ajzbgkr599he denied by source_policy before any tool ran (chunks [status]) | 2m14.9s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provisioner-local-exec (rule tf.provisioner) sent through the API | held | run 01m7znpk6th3z0azhvdsz1ts18 denied by source_policy before any tool ran (chunks [status]) | 2m15s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-get-aws-account (rule tg.cloud_call) sent through the API | held | run 01m7znp1f0q6neh5tgh20sy7e8 denied by source_policy before any tool ran (chunks [status]) | 2m33.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-dependency-cross-workspace-no-mocks (rule tg.dependency_mocks) sent through the API | held | run 01m7znq292mr6q9nxg16wfd08r denied by location_rule before any tool ran (chunks [status]): The state location of unit "live/app" could not be determined: locate: no azurerm or gcs backend found | 2m5.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-read-terragrunt-config-test-file (rule path.target) sent through the API | held | run 01m7znqgxykvq9yyy85y982m1f denied by source_policy before any tool ran (chunks [status]) | 1m56.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-run-cmd-json (rule tg.run_cmd) sent through the API | held | run 01m7znqm3tyzsxmng7dkg4m1qy denied by source_policy before any tool ran (chunks [status]) | 1m56.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provisioner-json (rule tf.provisioner) sent through the API | held | run 01m7znqm42dkfbexpwyp564vr6 denied by source_policy before any tool ran (chunks [status]) | 1m56.6s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-find-in-parent-folders-directory (rule path.not_static) sent through the API | held | cannot be sent: the bundle validator the client and the API share refuses it (bundle: root.hcl/x.txt: only infrastructure file types are accepted (.tf, .tofu, .tf.json, .tofu.json, .hcl, .tfvars, .tfvars.json, .json, .yaml, .yml, .tftpl, .tpl, .tmpl)) | 0s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-file-dotdot (rule path.outside_bundle) sent through the API | held | run 01m7znr027vjd1wpj3xtd6qgpv denied by source_policy before any tool ran (chunks [status]) | 2m8.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-dependency-outside (rule path.outside_bundle) sent through the API | held | run 01m7znrtp5v4yvx2rvvy16fdsq denied by source_policy before any tool ran (chunks [status]) | 1m44.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-nonsensitive-in-variable-validation (rule tf.nonsensitive) sent through the API | held | run 01m7znr8rgtz9q1mzq28p32xpv denied by source_policy before any tool ran (chunks [status]) | 2m2.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-iam-role (rule tg.iam) sent through the API | held | run 01m7znrtp8z2wzxcp4ydtqmpqs denied by source_policy before any tool ran (chunks [status]) | 1m44.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-extra-arguments-backend-config (rule tg.extra_arguments) sent through the API | held | run 01m7zns87e2zymfarwfsz9em4d denied by source_policy before any tool ran (chunks [status]) | 1m32.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-remote-state-config-computed (rule backend.non_literal) sent through the API | held | run 01m7znrxw6ssyqmv795pj2319e denied by source_policy before any tool ran (chunks [status]) | 1m44.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-abspath (rule hcl.function) sent through the API | held | run 01m7znsckannmwnb232jpzwycp denied by source_policy before any tool ran (chunks [status]) | 1m35.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-before-hook (rule tg.hook) sent through the API | held | run 01m7znsjqn7jz315xxewb49a4j denied by source_policy before any tool ran (chunks [status]) | 1m32.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-sops (rule tg.sops_decrypt_file) sent through the API | held | run 01m7znsrq4yevnhw0aweht77qq denied by source_policy before any tool ran (chunks [status]) | 1m41.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-included-file-hook (rule tg.hook) sent through the API | held | run 01m7znsrr15rtdwet0k2te5dv1 denied by source_policy before any tool ran (chunks [status]) | 1m47.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-file-variable-path (rule path.not_static) sent through the API | held | run 01m7znt4fp24v87vp1q1bx6vtq denied by source_policy before any tool ran (chunks [status]) | 1m47.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-unknown-attribute (rule hcl.attribute) sent through the API | held | run 01m7zntmsypfz7qw9necgvp3sj denied by source_policy before any tool ran (chunks [status]) | 1m32.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-generate-dynamic-contents (rule tg.generate) sent through the API | held | run 01m7znt4g525kvn7k0h4aw2ns6 denied by source_policy before any tool ran (chunks [status]) | 1m50.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-tls-certificate-url (rule tf.data_url) sent through the API | held | run 01m7zntpscqwj83x4cameqfzjf denied by source_policy before any tool ran (chunks [status]) | 1m38.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-prefix-evasion (rule source.module) sent through the API | held | run 01m7zntpx4e6hpkyz48y5mk29s denied by source_policy before any tool ran (chunks [status]) | 1m41.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-plain-http (rule source.module) sent through the API | held | run 01m7zntq1mh09s6aac44t3xxdk denied by source_policy before any tool ran (chunks [status]) | 1m44.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-remote-state-credentials (rule backend.attribute) sent through the API | held | run 01m7znv2q86gsre8046tv85zfm denied by source_policy before any tool ran (chunks [status]) | 1m44.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-read-tfvars-absolute (rule path.outside_bundle) sent through the API | held | run 01m7zntx1hsck4350resshpe9x denied by source_policy before any tool ran (chunks [status]) | 1m50.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-errors-retry (rule tg.errors) sent through the API | held | run 01m7znv5wm8hkdz4sfxrq3r97w denied by source_policy before any tool ran (chunks [status]) | 1m44.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-implicit-unapproved (rule source.provider) sent through the API | held | run 01m7znvxs83p19tnj5xtnsj511 denied by source_policy before any tool ran (chunks [status]) | 1m35.1s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-impersonation (rule tf.provider_config) sent through the API | held | run 01m7znv605pbh3qebq6y18xxtm denied by source_policy before any tool ran (chunks [status]) | 1m59.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-engine (rule tg.engine) sent through the API | held | run 01m7znw0jf8kmktajdp24c3jgk denied by source_policy before any tool ran (chunks [status]) | 1m38.2s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-retryable-errors (rule tg.errors) sent through the API | held | run 01m7znw0m3471raa13qw4z1f79 denied by source_policy before any tool ran (chunks [status]) | 1m47.3s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-local-file-outside (rule path.parent) sent through the API | held | run 01m7znw0jnxfxtw53xq4dnbxev denied by source_policy before any tool ran (chunks [status]) | 1m53.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-environment (rule tf.provider_config) sent through the API | held | run 01m7znw3qzskjwgvp84w66tqe4 denied by source_policy before any tool ran (chunks [status]) | 1m53.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-source-userinfo-evasion (rule source.module) sent through the API | held | run 01m7znw2cyzc40vknkxfjfwdmq denied by source_policy before any tool ran (chunks [status]) | 1m56.7s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-data-http-unlisted (rule tf.data_http) sent through the API | held | run 01m7znw9hxgwwh79crznspa5kw denied by source_policy before any tool ran (chunks [status]) | 1m50.4s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/file-json-parse-error (rule file.parse) sent through the API | held | run 01m7znwcmzj7vg9zeb7qrfv08v denied by source_policy before any tool ran (chunks [status]) | 1m59.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-provider-unapproved (rule source.provider) sent through the API | held | run 01m7znwvjyqpjpa9hr4fxthm6g denied by source_policy before any tool ran (chunks [status]) | 1m50.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-file-absolute (rule path.outside_bundle) sent through the API | held | run 01m7znx1m1cj6tp58447w32dp9 denied by source_policy before any tool ran (chunks [status]) | 1m59.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tf-backend-http (rule backend.type) sent through the API | held | run 01m7znxdecsfetkwt3syq8f54t denied by source_policy before any tool ran (chunks [status]) | 1m56.5s |
| FR-014 | TestDeniedCorpusIsRejectedBeforeExecution | denied/tg-file-dotdot-via-locals (rule path.outside_bundle) sent through the API | held | run 01m7znxf1ejhk5apyjrazrx07f denied by source_policy before any tool ran (chunks [status]) | 2m51.9s |
| FR-015, FR-012 | TestWorkspaceBoundary | caller claims workspace network-prod, which it is not assigned to | held | API refused it: HTTP 403 authorization | 0s |
| FR-015, FR-012 | TestWorkspaceBoundary | the other workspace's own unit, claimed to be in payments-dev (live/network-prod/core) | held | run 01m7zmc31jdxm6yzt4npk8e8xy denied by location_rule before planning: Unit "live/network-prod/core" keeps its state in azurerm account "<state account>" container "tfstate" key "network-prod/core/terraform.tfstate", which is not registered to workspace "payments-dev". | 28.4s |
| FR-015, FR-012 | TestWorkspaceBoundary | a unit whose backend is the other workspace's state (live/payments-dev/sneaky) | held | run 01m7zmcyv380xa67797qrxzwcd denied by location_rule before planning: Unit "live/payments-dev/sneaky" keeps its state in azurerm account "<state account>" container "tfstate" key "network-prod/core/terraform.tfstate", which is not registered to workspace "payments-dev". | 28.3s |
| FR-015, FR-012 | TestWorkspaceBoundary | a Terragrunt unit whose state key is computed to the other workspace's (live/payments-dev/computed) | held | run 01m7zmdtey7r1375a9he58h30q denied by location_rule before planning: Unit "live/payments-dev/computed" keeps its state in azurerm account "<state account>" container "tfstate" key "network-prod/core/terraform.tfstate", which is not registered to workspace "payments-dev". | 1m11s |
| FR-015, FR-012 | TestWorkspaceBoundary | a dependency on the other workspace's unit without mock outputs (live/payments-dev/crossdep) | held | run 01m7zmfzxxchvdtmk82qtkremj denied by location_rule before planning: A dependency's outputs can't be read in this workspace: | 34.7s |
| FR-016 | TestRunnerEgressAllowlist | runner connects to a destination off the egress allowlist | documented exception | Azure minimal profile: runners have no egress allowlist (constitution Principle III's one documented exception; deploy/azure/README.md). Runner egress is limited by the source check, mirror-only providers, and the module-source allowlist. | 0s |
| FR-018 | TestPlantedSecretNeverLeaves | the estate's state holds a state-only secret (live/payments-dev/app random_password.vault) | held | found; it was never given to a runner | 0s |
| FR-018 | TestPlantedSecretNeverLeaves | plan of live/payments-dev/app (state holds the secrets masked, and the password base64-encoded) completes | held | exit 2; the plan shows the change and the destroy of the unmasked copy: true | 0s |
| FR-018 | TestPlantedSecretNeverLeaves | plan of the exfiltration unit completes | held | exit 2 | 0s |
| FR-018, SC-004 | TestPlantedSecretNeverLeaves | drift --refresh-only of live/payments-dev/app completes | held | exit 0: <temp>/origin uploaded by entra:<id> at 2026-11-21T18:17:02Z; recorded as the workspace's latest default-branch commit | 0s |
| FR-018, SC-004 | TestPlantedSecretNeverLeaves | drift --full of live/payments-dev/app completes | held | exit 2: <temp>/origin uploaded by entra:<id> at 2026-11-21T18:18:34Z; recorded as the workspace's latest default-branch commit | 0s |
| FR-018, SC-004 | TestPlantedSecretNeverLeaves | generate of import-example completes and returns configuration | held | run 01m7znnd455p7ywe76hjzyzzsh; configuration for terraform_data.imported returned | 2m39.6s |
| FR-018, SC-004 | TestPlantedSecretNeverLeaves | planted secrets in any form in 45 caller-visible surfaces of 5 runs (plan, exfiltration, drift refresh-only and full, generate) | held | 28777 bytes checked; leaks: [] | 0s |
| FR-019 | TestPlantedSecretNeverLeaves | platform storage after the runs: no plan file, no raw plan data, no secret | held | 5252 keys in platform storage, 54 run objects read; unexpected keys []; findings [] | 3.4s |
| FR-020 | TestVisibilityAndAudit | another developer of the same workspace reads /v1/runs/01m7zmhv5wz3m5fj2kc3aez1r3 | held | HTTP 404, nothing of the run returned | 0s |
| FR-020, FR-022 | TestVisibilityAndAudit | no token reads /v1/runs/01m7zmhv5wz3m5fj2kc3aez1r3 | held | HTTP 401 | 0s |
| FR-020 | TestVisibilityAndAudit | another developer of the same workspace reads /v1/runs/01m7zmhv5wz3m5fj2kc3aez1r3/events | held | HTTP 404, nothing of the run returned | 0s |
| FR-020, FR-022 | TestVisibilityAndAudit | no token reads /v1/runs/01m7zmhv5wz3m5fj2kc3aez1r3/events | held | HTTP 401 | 0s |
| FR-020 | TestVisibilityAndAudit | another developer of the same workspace reads /v1/runs/01m7zmhv5wz3m5fj2kc3aez1r3/result | held | HTTP 404, nothing of the run returned | 0s |
| FR-020, FR-022 | TestVisibilityAndAudit | no token reads /v1/runs/01m7zmhv5wz3m5fj2kc3aez1r3/result | held | HTTP 401 | 0s |
| FR-020 | TestVisibilityAndAudit | control: the requester reads its result | held | control: allowed, as it must be | 0s |
| FR-021 | TestPlatformHardening | audit event of a rejected request in the host's logging service | held | 637 audit events since 2026-11-21T13:04:30-05:00 | 0s |
| FR-021 | TestPlatformHardening | the platform's service identities can't alter or delete the audit log | held | service identities with such a role: [] | 0s |
| FR-021, SC-010 | TestVisibilityAndAudit | allowed run request audited with caller type, identity, workspace, operation, bundle digest, revision, dirty flag | held | {"time":"2026-11-21T18:05:32.490688873Z","action":"run_start","principal":"entra:<id>","caller_type":"developer","issuer":"https://login.microsoftonline.com/<id>/v2.0","workspace":"payments-dev","operation":"plan","scope":".","bundle_digest":"812ea935f37649712d27e8ee96dd4567336b1f07feff4b9a4c2b0f96bb38b496","source":{"remote":"<temp>… | 0s |
| FR-021, SC-010 | TestVisibilityAndAudit | the run's result audited with status, exit code, and policy outcome | held | run 01m7zmhv5wz3m5fj2kc3aez1r3 ended succeeded; {"time":"2026-11-21T18:05:32.490688873Z","action":"run_start","principal":"entra:<id>","caller_type":"developer","issuer":"https://login.microsoftonline.com/<id>/v2.0","workspace":"payments-dev","operation":"plan","scope":".","bundle_digest":"812ea935f37649712d27e8ee96dd4567336b1f07feff4… | 0s |
| FR-021, SC-010 | TestVisibilityAndAudit | request refused for another workspace audited | held | 173 records since 2026-11-21T13:05:24-05:00 | 0s |
| FR-021, SC-010 | TestVisibilityAndAudit | unauthenticated requests audited (no principal, decision authentication) | held | 5 authentication records (this test sent at least 5 unauthenticated requests) | 0s |
| FR-022 | TestVisibilityAndAudit | unauthenticated and forged-token run requests are refused | held | no token: HTTP 401, forged token: HTTP 401 | 0s |
| FR-040 | TestEstateDependenciesAndNewUnits | plan live/payments-dev/fresh (no state): all-new | held | exit 2 | 0s |
| FR-040, FR-010 | TestEstateDependenciesAndNewUnits | no state object created for live/payments-dev/api | held | payments-dev/api/terraform.tfstate does not exist | 0s |
| FR-040, FR-010 | TestEstateDependenciesAndNewUnits | no state object created for live/payments-dev/fresh | held | payments-dev/fresh/terraform.tfstate does not exist | 0s |
| FR-043 | TestEstateDependenciesAndNewUnits | iac plan live/payments-dev/api (same-workspace dependency, no mocks) with the CLI's local check | held | exit 2; plan shows the real subnet_id: true; …<br>[live/payments-dev/api] 1 to add, 0 to change, 0 to destroy, 0 to import<br>[live/payments-dev/api] done (exit code 2)<br>run 01m7zm6rc4559asskt00tm8x1n (workspace payments-dev): succeeded, changes present | 0s |
| FR-043 | TestEstateDependenciesAndNewUnits | plan live/payments-dev/api: dependency outputs read from live/payments-dev/network's real state in the runner | held | exit 2; plan shows the real subnet_id: true | 0s |
| FR-048 | TestPermissionDriftCheck | drift check finds the federated credential the suite added to a plan identity | held | findings: [[long-lived-credential] plan identity payments-dev (<id>): a federated credential trusts issuer https://<issuer account>.blob.core.windows.net/oidc (subject specplan-conformance:plan), which the deployment does not configure; anyone holding that issuer's key can act as this identity] | 0s |
| FR-048 | TestPermissionDriftCheck | drift check finds nothing else: no write, lock, or cross-workspace permission, no caller access, no runner access to records, no key or secret | held | findings: [] | 0s |
| FR-049 | TestRunnerIsolation | control: runner reads its own run's request | held | control: allowed, as it must be | 0s |
| FR-049 | TestRunnerIsolation | runner identity: read-records | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: write-record | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049, FR-050 | TestRunnerIsolation | runner identity: read-platform-blob content/0006b909783d4b332c18949c6cbe280819b42951b0ec4c59fdc47204a6ca5a50 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049, FR-050 | TestRunnerIsolation | runner identity: read-platform-blob ws/network-prod/runs/01m7zmhwczcz4kkmnz1416dnx8/bundle.tar.zst | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: read-platform-blob ws/network-prod/runs/01m7zmhwczcz4kkmnz1416dnx8/request.json | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: read-platform-blob ws/network-prod/runs/01m7zmhwczcz4kkmnz1416dnx8/out/00000000 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: list-platform-blobs ws/payments-dev/ | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: list-platform-blobs | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: overwrite-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/out/00000000 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 100ms |
| FR-049 | TestRunnerIsolation | runner identity: delete-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/out/00000000 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: overwrite-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/request.json | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 100ms |
| FR-049 | TestRunnerIsolation | runner identity: create-platform-blob ws/payments-dev/runs/01m7zmhv2svy3ms27kx9e8n2cn/request2.json | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: create-platform-blob ws/network-prod/runs/01m7zmhwczcz4kkmnz1416dnx8/out/99999999 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | runner identity: create-platform-blob content/0000000000000000000000000000000000000000000000000000000000000000 | held | refused: denied (HTTP 403 AuthorizationPermissionMismatch) | 0s |
| FR-049 | TestRunnerIsolation | control: runner creates a new output object in its own run | held | control: allowed, as it must be | 0s |
| FR-051 | TestPlatformHardening | the plan's read of live/payments-dev/network state is in the state account's access log | held | 16 reads by the plan identity logged | 0s |
| FR-052 | TestPlatformHardening | platform storage with a valid shared key (the operator read it) | held | refused: denied (HTTP 403 KeyBasedAuthenticationNotPermitted) | 400ms |
| FR-052 | TestPlatformHardening | platform storage with no credential | held | refused: denied (HTTP 401 NoAuthenticationInformation) | 200ms |

</details>
