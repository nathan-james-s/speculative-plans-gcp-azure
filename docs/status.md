# Status: what has run on a real cloud, and what has not

This page is for someone deciding how far to trust the platform. "Built" is not the same as
"run on a real cloud", so each feature is listed under the strongest evidence it has. The
evidence itself is in the dated records: [validation-azure.md](validation-azure.md),
[validation-gcp.md](validation-gcp.md), [validation.md](validation.md) (timings), and
[spikes/](spikes/). When this page and a record disagree, the record is right.

Words such as workspace, profile, conformance suite, and warm runner are defined in the
[glossary](glossary.md).

The first release, `v0.1.0`, is a pre-release ([releases.md](releases.md)). No real
deployment has run its images yet: every deployment recorded here ran images built from
source, and both deploy guides show how to build them.

## The conformance suite, latest run on each host and profile

The conformance suite (`tests/conformance/`) attacks every guarantee on a live deployment and
counts each attempt as held, a documented exception, not testable, or violated. It has run on
real deployments of both hosts and both profiles between 2026-11-20 and 2026-11-26.

| Host and profile | Date | Attempts | Result |
|---|---|---|---|
| Azure minimal, warm runner on, a policy archive, a workspace whose read scope is the platform's subscription | 2026-11-23 | 403 on the first run | 9 violated on the first run: one regression, Azure's create action also allowing appends, and faults of the suite itself. Each was fixed, and the final run had 401 attempts with none violated ([record](validation-azure.md#run-of-2026-11-23)). |
| Azure hardened, warm runner, policy archive, Agent ID, and GCP state all on | 2026-11-26 | 450 | One full run: 448 held, 1 documented exception, 1 skipped, 0 violated, 0 inconclusive. The full run before it had 9 inconclusive attempts, from two faults of the suite, both fixed ([record](validation-azure.md#run-of-2026-11-26-hardened-profile)). |
| GCP minimal, warm runner on, a policy archive | 2026-11-23 | 384 | 3 violated on the first run (one regression and one fault of the suite, both fixed). On the re-run 1 was violated: one of 200 concurrent plans was refused by Cloud Run's job run quota; that test held when run again after a quiet interval ([record](validation-gcp.md#live-checks-of-the-audit-fixes-2026-11-23)). |
| GCP hardened, warm runner on (default size), a policy archive | 2026-11-26 | 427 | One full run: 413 held, 6 documented exceptions, 4 not testable, 4 skipped, 0 violated, 0 inconclusive. The full run before it had 1 violated attempt (the permission drift check did not know the runner's tightened create condition; fixed in the check) and 8 inconclusive ones, from two faults of the suite, both fixed ([record](validation-gcp.md#run-of-2026-11-26)). |

The hardened runs of 2026-11-26 sent all 241 denied fixtures of the source check's corpus
through the API, 71 of them written to get past the check; every one was denied by its own
rule.

Documented exceptions are the accepted limits of each profile, such as unrestricted runner
egress on Azure minimal; they are explained in
[security-model.md](security-model.md#the-azure-minimal-egress-exception).

## Run on real deployments of both hosts

- Deploying with one apply, with Terraform and with OpenTofu, and destroying again; the
  opt-in sample estate wired through each root (`deploy_sample_estate = true`, applied with
  OpenTofu). The deploy test (`tests/e2e`), with its onboarding and offboarding of a
  workspace and its check that nothing is left after `destroy`, with both tools on the
  minimal profile (2026-11-26).
- `iac plan` of one unit or all units (`--all`), Terragrunt units and plain OpenTofu roots,
  with state in `azurerm` on the Azure host and `gcs` on the GCP host; units with no state;
  same-workspace Terragrunt dependencies read from real state.
- `iac drift` (refresh-only, full, and `--revision`) on the remote default branch's commit,
  recorded per workspace with its uploader; a service caller with no checkout checking drift
  on a recorded commit through the API; `iac units --revision`; and `iac generate`.
- Drift of a sensitive attribute changed out of band and of a resource deleted out of band,
  reported with neither the old nor the new value in any output; and `iac generate` of an
  import of a real provider's resource with a sensitive attribute (`azurerm_key_vault_secret`,
  `google_secret_manager_secret_version`): the value is replaced by a sensitive variable and
  appears nowhere (2026-11-26). The generated configuration of both types fails the plan that
  follows; see the limits below.
- The local MCP server's seven tools (`iac mcp`) and every remote tool on `/mcp`
  (`drift_check`, `generate_config`, `check_source`, and `get_status` ran locally on Azure
  for the first time on 2026-11-26, and the first two on GCP).
- The scheduled drift caller example (`examples/drift-scheduler`) as a service caller, with
  the `azure` token source from a VM's managed identity and the `gcp` token source from a
  Cloud Run job: two checks, then a third refused by the caller's hourly quota (exit 3),
  while an interactive plan straight after started as usual (2026-11-26).
- GitHub Actions callers (2026-11-26): a real job of this repository signed in with its own
  OIDC token and was recorded as `cloud_agent` with plan and drift in its workspace; plans of
  two units and `--all` (four units) ran (exit 2); a plan of another workspace's unit,
  `generate`, a drift check of a commit the token does not name, and a token for another
  audience were each refused (exit 4). It ran the example workflow's commands from a
  temporary workflow; see below for what did not run.
- The guarantees: read-only plan identities (no lock, no state write), callers with no access
  to state, secrets, or platform storage, the source check, the location rule, workspace and
  runner isolation, redaction of a planted secret and a state-only secret in every encoding
  across plan, both drift checks, and generate, 200 concurrent plans with an apply in the
  middle, audit records, and access logs.
- The runner's check of the backend OpenTofu actually initialised, and its check of the files
  Terragrunt generates for a dependency whose `remote_state` generates its backend, in their
  current form, on each host's hardened profile on 2026-11-24.
- The deployment's separate copy of the audit log lines; the audit record of each caller's
  first read of a run's result (seen in the Azure audit lines); and the cap on stored
  refusals of a signed-in caller with no assignment.
- The scheduled sweep trigger, whose identity can start a sweep and is refused runs, units,
  and `/mcp`; a retention pass, which ran without error (nothing was old enough to delete);
  and the record store's delete and scan, tested against the live record store. On Azure the
  trigger alone finished a run nobody read while the API had no instance running.
- Workspaces with per-workspace identities and prefix-scoped state in a shared container or
  bucket; the sample estates in `examples/sample-estate/azure` and
  `examples/sample-estate/gcp`.
- The permission check's rules (`tests/conformance/permcheck`), run inside the suite.
- The warm runner, with its conformance attacks, on both hosts; on GCP also at its default
  size (1 vCPU and 1 GiB, 2026-11-26). On Azure a warm instance was also replaced while it
  served a run; on GCP that has not been tried.
- A plan policy archive of your own (advisory and blocking on Azure, blocking on GCP), and
  the plan-time warning for a credential mapped to a `TF_VAR_` name.
- The hardened profile of each host, including one full conformance run with no violated
  and no inconclusive attempt (2026-11-26).
- State in the other cloud, with federated short-lived tokens only (`deploy/crosscloud`).
  Both directions have planned a repository with state in both clouds, both units in one
  result and no key or secret for the other cloud anywhere. A GCP host needs the hardened
  profile for this: its minimal profile's runners reach Google APIs only, so `deploy/gcp`
  refuses `azure_state` there at plan time. An Azure host has done it on both profiles. See
  [spikes/gcp-to-azure.md](spikes/gcp-to-azure.md) and
  [spikes/azure-to-gcp.md](spikes/azure-to-gcp.md).
- Interactive sign-in: Entra ID in the browser and with a device code, and Google sign-in
  through your own OAuth client, each once, by the project's owner on 2026-11-23, with a
  plan after each. The first Entra sign-in found that the API refused every interactive
  user's token; that is fixed
  ([record](validation-azure.md#interactive-sign-in-by-the-owner-2026-11-23)). One person on
  one tenant and one Google account is thin evidence.

On one host only:

- **GCP**: developer sign-in through gcloud, and `allow_gcloud_sign_in = false` refusing
  gcloud tokens; the request-log exclusion; the plan-time refusal of an image Cloud Run
  can't pull; the hardened profile's protection of audit data from `destroy` (2026-11-24; a
  destroy is now refused at plan time); the runner's create condition limited to its own
  run's output (2026-11-26); and the scheduled permission check
  (`.github/workflows/permcheck.yml`) run from GitHub through a workload identity pool, with
  no findings (2026-11-26).
- **Azure**: an Entra agent identity (`enable_agent_id`) getting a token and running a plan
  and a drift check, and being refused another workspace (2026-11-24); a full deployment
  with Agent ID applied with Terraform and destroyed in one pass, and the Agent ID objects
  created with Terraform (2026-11-26); the custom reader role for a read scope that contains
  the platform; on the hardened profile, the delete locks on audit data, the preflight check
  of the proxy VM size's quota, the tags on the proxy VM's disk, and the quickstart walked
  section by section (2026-11-26); a drift check of a unit whose state is in Google Cloud
  Storage (no out-of-band change could be made for it, so it found no drift).

## Built, tested locally or offline only

"Offline" means unit tests, the local harness, or `tofu test` / `terraform test` with mocked
providers.

- **The downloaded-code check**: every module `init` downloads, and every root Terragrunt
  downloads, is source-checked before the unit is planned. No record names this check
  running on a real deployment.
- **A dependency's sensitive output needs a sensitive variable** (rules `tg.sensitive_input`
  and `tg.dependency_outputs`): tested with the real tools in the local harness; the
  conformance attack (`TestDependencySensitiveOutputIsNotShown`) has not run on a deployment,
  where Terragrunt reads outputs from real backends and, with a `remote_state` that generates
  the dependency's backend, in temporary directories.
- **A provider's copy of a secret is refused** (rule `tf.unmarked_copy`: a `terraform_data`'s
  `output`, `null_data_source`, a `time_static` computed from a secret): tested with the real
  tools in the local harness; the conformance attack
  (`TestUnmarkedCopyIsDeniedBeforeAnyToolRuns`) has not run on a deployment.
- **A failed plan shows only its static errors** (`tofu validate` before any credential or
  state is in reach; one withheld line for a failure after it; the plan's progress held until
  it succeeds): tested with the real tools in the local harness; the conformance attack
  (`TestFailedPlanShowsNoSecret`) has not run on a deployment, so neither the extra `init`
  and `validate` per unit nor their time against real providers' schemas has been measured
  there.
- **A retention pass that actually deletes old records.** The deletion is covered by the
  record store's tests against the live stores and by the local harness, but no pass on a
  real deployment has had anything old enough to delete. On GCP, the scheduler alone
  finishing a run nobody read with no API instance alive has not been seen either.
- **The unit listing of a recorded commit naming only the workspace's own units.** No record
  shows it on a real deployment.
- **Drift checks of a unit whose state is in the other cloud**, from a GCP host of state in
  Azure, and from either host with drift to find. The Azure host has checked a unit with
  Google Cloud Storage state that had no drift.
- **GitHub Actions, in part.** The example workflow file
  (`examples/github-cloud-agent/speculative-plans.yml`) on its own `pull_request` and
  default-branch events has not run; its commands ran from a temporary workflow. A drift
  check that succeeds from GitHub has not run: it needs the workflow on the default branch.
  The scheduled permission check has not run from GitHub on Azure; it needs the Microsoft
  Graph application permission `Application.Read.All` with admin consent. The same check
  passes from the deployer's sign-in inside the conformance suite.
- `extra_read_actions`, `image_mirror` on both hosts, a service caller reaching its
  concurrency cap (its hourly quota has been reached on both hosts), the refusal of
  overlapping shared-container prefixes on Azure, run time limits, third-party credentials
  other than the sample estate's planted secret, the audit record of every internal error,
  and the first-read audit record being written before any output.
- **Terraform for the live applies of the hardened profiles, the warm runner, the policy
  archive, and cross-cloud state.** They were applied with OpenTofu; the deploy tests
  applied the minimal profile with both tools, on Azure also with Agent ID on.
- **A hardened variant of the deploy test.** None is built; the hardened deployments were
  applied by hand.
- **The release images on a real deployment.** The release workflow ran for `v0.1.0`, but no
  deployment has run the images it published. The CI workflow, the weekly base image check,
  and the weekly tool version check do run on this repository.
- **On the hardened profiles**: the Azure default proxy VM size (the test subscription had
  no quota for it; another size was used), the Azure proxy VM installing security updates on
  Azure's own schedule (an on-demand install succeeded), and GCP bucket IP filtering (it
  needs a role beyond Owner).

## What the accounts used to build the platform can't test

The platform was built with one Azure subscription in one tenant and one GCP project with no
organization and no billing-account rights. So these are untested:

- regions other than East US and us-central1;
- token issuers other than GitHub's, and OIDC sign-in for a deploy from CI;
- Azure state in a subscription other than the platform's;
- GCP controls above the project: VPC Service Controls, the organization policy
  `storage.restrictAuthTypes`, an internal-only OAuth consent screen, and a budget.

The specification keeps its own list of these gaps with the reason for each
([Accepted gaps](../specs/001-speculative-plan-platform/spec.md#accepted-gaps)). Parts of
that list are older than the records above.

## Limits to know before you start

- **On GCP, runners can reach every Google API, and no other host.** Only Google providers
  work on the minimal profile, and code that got past the source check could copy what its
  workspace's identity can read to a bucket in another project. See
  [security-model.md](security-model.md#the-gcp-minimal-exceptions).
- **The Azure minimal profile does not restrict runner egress.** See
  [security-model.md](security-model.md#the-azure-minimal-egress-exception).
- **Placeholder images.** A default deployment runs public placeholder images that deploy
  but do not plan, until you set `images` to your own build or a release
  ([releases.md](releases.md)).
- **One Container Apps environment per subscription** in the Azure subscriptions tested, and
  the platform needs it.
- **Runs start slowly without the warm runner.** The CLI reports the run accepted within
  seconds (0.7 to 1.1 s on Azure, 1.7 to 4.8 s on GCP), but the runner's first line came 27
  to 59 s after the command on Azure in 10 of 12 plans, and 66 to 86 s on GCP. A single-unit
  plan took 34 to 66 s on Azure and 79 to 97 s on GCP. Almost all of it is the runner job
  starting. Two of the twelve timed Azure plans took 20 and 30 minutes: the 30-minute one
  was a CLI fault, since fixed; the 20-minute one waited for an execution Container Apps had
  not marked finished, an [accepted limit](decisions.md#accepted-limits).
- **The warm runner shortens the start for a fixed monthly charge per workspace**
  (`workspaces.<name>.warm_runner`, off by default). On GCP (about 33 USD a month at its
  default size; timed at a larger one, and run at the default size with its conformance
  attacks on 2026-11-26) the runner's first line came 3 to 8 seconds after
  the command, also after 10 minutes idle ([deploy-gcp.md](deploy-gcp.md#the-warm-runner)).
  On Azure (about 24 USD a month) runs 5 minutes or more apart started 3 to 5 seconds after
  the command; runs closer together often find the instance in its restart back-off, which
  Container Apps lengthens up to 5 minutes, and the job serves them, every first line within
  60 seconds ([deploy-azure.md](deploy-azure.md#the-warm-runner)). All timings are in
  [validation.md](validation.md).
- **Generating configuration for a secret resource needs a hand edit.** For
  `azurerm_key_vault_secret` and `google_secret_manager_secret_version`, the generated block
  sets both the value and its write-only form (and, for the Key Vault secret, empty strings
  for two dates), so the plan that follows fails validation and `iac generate` exits 1; fix
  the block as the errors describe. The secret's value is not in the output.
- **On GCP, a drift check shows the hashes of an object's sensitive content.** The `google`
  provider does not read a `google_storage_bucket_object`'s `content` back, so a change shows
  only through its MD5 and CRC32C, in clear. A short or guessable secret could be recovered
  from them.
- **Known limits found on real deployments**, these two among them, and others such as `iac
  drift` being refused in a GitHub `pull_request` workflow and a recorded commit staying
  usable after its uploader loses access, are listed in
  [decisions.md](decisions.md#known-limits-found-on-real-deployments).

The defaults that trade security for cost or convenience, and why, are in
[decisions.md](decisions.md).
