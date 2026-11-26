# Speculative plans for OpenTofu and Terragrunt

A self-hosted platform that runs real, read-only OpenTofu and Terragrunt plans of code that
is not committed yet. A developer, or an AI agent working for one, runs `iac plan` in a unit
directory; the working tree is uploaded, planned against real state and live infrastructure
in your cloud, and the redacted plan streams back. Nobody who asks for a plan holds a
credential that can read state, and the credential that does read state cannot apply,
write state, or take a state lock.

It deploys into one Azure subscription or one GCP project with one `terraform apply` (or
`tofu apply`). Apache-2.0.

Terms used below:

- **Unit**: one directory planned as one root module, a Terragrunt unit or a plain OpenTofu
  root.
- **Workspace**: the isolation boundary. A set of state locations with exactly one read-only
  cloud identity (the **plan identity**) and one runner job. Typically one team and
  environment.
- **Host**: the cloud the platform runs in, Azure or GCP.
- **Caller**: whoever asks for a plan: a developer, a local AI agent, a cloud AI agent, or a
  service caller.

## Status

No release has been published yet: you build the two images yourself (both deploy guides show
how). "Built" is not the same as "run on a real cloud", so this section says which is which.

**Built and proven on real Azure and GCP deployments.** The conformance suite has attacked
every guarantee on real deployments of both hosts and both profiles, from 2026-11-21 to
2026-11-23. The latest on the minimal profile: Azure with the warm runner, a policy archive,
and a workspace whose read scope is the platform's subscription, 403 attempts, of which 9
were violated on the first run (one regression, Azure's create action also allowing appends,
and three faults of the suite), each fixed and held on the re-runs; GCP with the warm runner
and a policy archive, 384 attempts, of which 3 were violated on the first run (one regression
and one fault of the suite, both fixed) and 1 on the re-run (one of 200 concurrent plans
refused by Cloud Run's job run quota, which held when that test ran again after a quiet
interval). Every run, its inconclusive attempts, and what
earlier runs found and fixed: [docs/security-model.md](docs/security-model.md#guarantees-and-how-they-hold),
[docs/validation-azure.md](docs/validation-azure.md),
[docs/validation-gcp.md](docs/validation-gcp.md).

- Deploying with one apply, with Terraform and with OpenTofu, and destroying again; the
  opt-in sample estate wired through each root (`deploy_sample_estate = true`, applied with
  OpenTofu).
- `iac plan` of one unit or all units (`--all`), Terragrunt units and plain OpenTofu roots,
  with state in `azurerm` on the Azure host and `gcs` on the GCP host; units with no state;
  same-workspace Terragrunt dependencies read from real state.
- `iac drift` (refresh-only, full, and `--revision`) on the remote default branch's commit,
  recorded per workspace with its uploader; a service caller with no checkout checking drift
  on a recorded commit through the API; `iac units --revision`; and `iac generate`.
- The guarantees: read-only plan identities (no lock, no state write), callers with no access
  to state, secrets, or platform storage, the source check, the location rule, workspace and
  runner isolation, redaction of a planted secret and a state-only secret in every encoding
  across plan, both drift checks, and generate, 200 concurrent plans with an apply in the
  middle, audit records, and access logs.
- The deployment's separate copy of the audit log lines, and the audit record of each
  caller's first read of a run's result (seen in the Azure audit lines).
- The scheduled sweep trigger, whose identity can start a sweep and is refused runs, units,
  and `/mcp`; a retention pass, which ran without error (nothing was old enough to delete);
  and the record store's delete and scan, tested against the live record store. On Azure the
  trigger alone finished a run nobody read while the API had no instance running.
- Workspaces with per-workspace identities and prefix-scoped state in a shared container or
  bucket; the sample estates in `examples/sample-estate/azure` and `examples/sample-estate/gcp`.
- The permission check's rules (`tests/conformance/permcheck`), run inside the suite on both
  hosts.
- On GCP only: developer sign-in through gcloud, and `allow_gcloud_sign_in = false` refusing
  gcloud tokens; the request-log exclusion; the plan-time refusal of an image Cloud Run can't
  pull.
- State in the other cloud, with federated short-lived tokens only (`deploy/crosscloud`).
  Both directions have planned a repository with state in both clouds end to end on real
  deployments, both units in one result and no key or secret for the other cloud anywhere.
  A GCP host needs the hardened profile for this: its minimal profile's runners reach Google
  APIs only, so `deploy/gcp` refuses `azure_state` there at plan time. The Entra token
  exchange went through the hardened profile's name allowlist
  ([docs/validation-gcp.md](docs/validation-gcp.md#azure-state-through-the-hardened-profile-2026-11-22)).
  An Azure host did it on the minimal profile; the Azure hardened profile with GCP state has
  not run. See [docs/spikes/gcp-to-azure.md](docs/spikes/gcp-to-azure.md) and
  [docs/spikes/azure-to-gcp.md](docs/spikes/azure-to-gcp.md).
  Drift checks of a unit whose state is in the other cloud have not run on a real deployment.

**Built, tested locally or offline only.** The full list, with the reason for each, is in the
specification's
[accepted gaps](specs/001-speculative-plan-platform/spec.md#accepted-gaps).

- MCP for AI agents: the local server `iac mcp` and the remote endpoint `/mcp`, including the
  `drift_check` and `start_full_drift` tools, tested with the official Go MCP SDK client and
  the MCP Inspector against the local harness ([docs/mcp.md](docs/mcp.md)). On a real GCP
  deployment every remote tool and the local `check_source`, `plan`, and `get_status` have
  run as well; on a real Azure deployment, the remote tools and the local `plan` tool
  (recorded as `local_agent`).
- The downloaded-code check: every module `init` downloads, and every root Terragrunt
  downloads, is source-checked before the unit is planned. The check of the files Terragrunt
  generates, before `init`, has run on both hosts, but not yet in its current form for a
  dependency whose `remote_state` generates its backend
  ([docs/validation.md](docs/validation.md)).
- A retention pass that actually deletes old records: the deletion is covered by the record
  store's integration tests against the live stores and by the local harness, but no pass on a
  real deployment has had anything old enough to delete. On GCP, the scheduler alone
  finishing a run nobody read with no API instance alive (on Cloud Run the instance that
  started the run outlived it).
- `extra_read_actions` as an allowlist shared with the permission check: covered by offline
  Terraform tests.
- Entra ID browser and device-code sign-in, and sign-in through your own OAuth client on GCP,
  have each run once on a real deployment, by the project's owner on 2026-11-23, and a plan
  followed each. The first Entra sign-in found that the API refused every interactive user's
  token; that is fixed ([docs/validation-azure.md](docs/validation-azure.md#interactive-sign-in-by-the-owner-2026-11-23)).
- `image_mirror` on both hosts, GitHub Actions callers, Entra agent identities as service
  callers, a service caller's run caps being reached, and the refusal of overlapping
  shared-container prefixes on Azure: covered by `tofu test` / `terraform test` with mocked
  providers and by unit tests.
- Third-party credentials (only the sample estate's planted secret has been loaded on a real
  deployment) and run time limits: tested on the local harness and in unit tests. The
  plan-time warning for a credential mapped to a `TF_VAR_` name has run on Azure, and a plan
  policy archive on both hosts (advisory and blocking on Azure, blocking on GCP).
- The fixes of 2026-11-22 not yet run on a real deployment: on Azure the delete locks on the
  hardened profile's audit data, the proxy size quota preflight, and the proxy VM's OS disk
  tags; on both, the unit listing of a recorded commit that names only the workspace's own
  units. (On Azure the custom reader for a read scope that contains the platform ran on
  2026-11-23, and on both hosts the trusted proxy hop count and the cap on stored refusals of
  a caller with no assignment; on GCP the hardened profile's protection of audit data from
  `destroy` ran on 2026-11-24, and is now refused at plan time.)
- Terraform for the live applies of the hardened profiles, the warm runner, and cross-cloud
  state (they were applied with OpenTofu; the deploy tests applied the minimal profile with
  both tools).
- The release workflow (no version has been tagged), the daily permission-check workflow
  (not connected to a deployment), and the weekly base image check.
- Entra Agent ID (`enable_agent_id`, off by default): the blueprints, their principals, and
  the agent identities were created on a real tenant on 2026-11-23, but no agent identity has
  called a deployment: adding a credential to a blueprint needs a Graph permission the test
  deployer does not hold.
- What the accounts used to build the platform can't test: regions other than East US and
  us-central1, token issuers other than GitHub's, OIDC sign-in for a deploy from CI, Azure
  state in another subscription, and GCP controls that need an organization or a billing
  account. The example cloud-agent workflow (`examples/github-cloud-agent`) and scheduled drift
  caller (`examples/drift-scheduler`) are tested on the local harness only.

**The hardened profile** is built on both hosts and has run the conformance suite on a real
deployment of each ([validation-azure.md](docs/validation-azure.md),
[validation-gcp.md](docs/validation-gcp.md#hardened-profile-2026-11-21)). Not run: the Azure
default proxy VM size (the test subscription had no quota for it), the end-to-end checks
beyond two CLI plans on Azure hardened, and GCP bucket IP filtering (it needs a role beyond
Owner).

Other limits to know before you start:

- **On GCP, runners can reach every Google API, and no other host.** Only Google providers
  work, and code that got past the source check could copy what its workspace's identity can
  read to a bucket in another project. See
  [docs/security-model.md](docs/security-model.md#the-gcp-minimal-exceptions).
- **The Azure minimal profile does not restrict runner egress.** See
  [docs/security-model.md](docs/security-model.md#the-azure-minimal-egress-exception).
- **Placeholder images.** A default deployment runs public placeholder images that deploy but
  do not plan, until you set `images` to your own build or a release
  ([docs/releases.md](docs/releases.md)).
- **One Container Apps environment per subscription** in the Azure subscriptions tested, and
  the platform needs it. On Azure, state storage accounts must also be in the platform's
  subscription today.
- **Runs start slowly.** The CLI reports the run accepted within seconds of the command (0.7
  to 1.1 s on Azure, 1.7 to 4.8 s on GCP), but the runner's own first line comes much later,
  measured from the command: 27 to 59 s on Azure in 10 of 12 plans, 66 to 86 s on GCP. A
  single-unit plan took 34 to 66 s on Azure and 79 to 97 s on GCP. Almost all of it is the
  runner job starting. Two of the twelve timed Azure plans took 20 and 30 minutes: the
  30-minute one was a CLI fault, since fixed; the 20-minute one waited for an execution
  Container Apps had not marked finished, an [accepted limit](docs/decisions.md#accepted-limits). An optional warm runner,
  which keeps a workspace's runner ready, is built on both hosts
  (`workspaces.<name>.warm_runner`, off by default, a fixed monthly charge per workspace). On GCP
  (about 33 USD a month at its default size; measured at a larger one) the runner's first
  line came 3 to 8 seconds after the command, also after 10 minutes idle ([docs/deploy-gcp.md](docs/deploy-gcp.md#the-warm-runner)). On Azure
  (about 24 USD a month) runs 5 minutes or more apart started 3 to 5 seconds after the
  command; runs closer together often find the instance in its restart back-off, which
  Container Apps lengthens up to 5 minutes, and the job serves them, every first line within
  60 seconds ([docs/deploy-azure.md](docs/deploy-azure.md#the-warm-runner)). See
  [docs/validation.md](docs/validation.md).
- **Known limits found on real deployments**, such as `iac drift` being refused in a GitHub
  `pull_request` workflow and a recorded commit staying usable after its uploader loses access,
  are listed in [docs/decisions.md](docs/decisions.md#known-limits-found-on-real-deployments).

The defaults that trade security for cost or convenience, and why, are in
[docs/decisions.md](docs/decisions.md).

## How it works

```text
caller ──token──▶ Plan API ──dispatch──▶ workspace runner job ──read only──▶ state + cloud APIs
  │                  │  ▲                         │
  │ bundle upload    │  └── output chunks ◀───────┘ (redacted)
  ▼                  ▼
 iac CLI / MCP     records: workspaces, assignments, runs, audit
```

1. The CLI bundles the repository, runs the source check locally, finds each unit's state
   location, and asks the API which workspace owns it. It uploads only files the server has
   not seen from this caller.
2. The API checks the token, the caller's assignment to that workspace and operation, rate
   limits and quotas; writes the run and an audit record; and starts that workspace's runner.
3. The runner checks the bundle again, renders it, and denies the run unless every unit's
   real state location is registered to its own workspace. It plans with `-lock=false
   -input=false`, builds the plan text and a structured summary from plan data, redacts them,
   and writes them as output chunks. Its filesystem, plan file, and plan data are discarded.
4. The API streams the chunks to the CLI as server-sent events; the CLI can reattach by run
   ID with nothing missing or repeated.

Diagrams: [architecture](docs/diagrams/architecture.md),
[one request](docs/diagrams/request-sequence.md), [runner gates](docs/diagrams/runner-gates.md).

## Guarantees

- **Read-only by construction.** Plan identities hold reader roles only: no blob lease or
  write on Azure, no object create on GCP. Every command also passes `-lock=false
  -input=false`, so a plan never waits for, takes, or breaks the lock your apply uses.
- **Callers never see state or secrets.** Callers hold only an API token, with no role on
  state, secret stores, queues, or platform storage. Raw tool output is never streamed, and
  every returned byte passes three redaction layers.
- **Submitted code is untrusted.** A fail-closed allowlist check runs before any Terragrunt or
  OpenTofu command. Providers come only from a mirror inside the runner image. A workspace
  named by a caller is only a claim; the runner checks the real state location.
- **One workspace, one identity.** Each workspace has its own plan identity and runner job.
  A runner can read only its own workspace's state, run inputs, and secrets, and cannot reach
  the platform's records at all.
- **Every request is authorized**, by caller type, workspace, and operation, and every request
  that starts or changes something, or is refused for a signed-in caller, is audited.

What each guarantee rests on, how it was tested, and what is left over:
[docs/security-model.md](docs/security-model.md).

## Try it locally in five minutes

No cloud account needed. This runs the real Plan API with in-memory stores, the real CLI,
and the real runner pipeline with the tools on your machine, against the local sample estate.
That estate has a planted secret in its state and in its credential store.

You need Go 1.27, OpenTofu, Terragrunt, conftest, and gitleaks on your `PATH`, and git.

```bash
# terminal 1, in the repository root: the Plan API on 127.0.0.1:8080
make dev-sample
```

```bash
# terminal 2, in the repository root
make build                                   # builds bin/iac, bin/planapi, bin/runner
REPO=$PWD
cp -R examples/sample-estate/local /tmp/sample-estate
git init -q --bare -b main /tmp/sample-estate.git   # stands in for the repository's remote
cd /tmp/sample-estate && git init -q -b main && git add -A && git commit -qm sample
git remote add origin /tmp/sample-estate.git && git push -q -u origin main

export IAC_API_URL=http://127.0.0.1:8080
export IAC_TOKEN=entra:dev-alice             # the dev harness accepts any <kind>:<value> token
$REPO/bin/iac whoami
cd live/app && $REPO/bin/iac plan; echo "exit code $?"
```

The estate is copied into its own git repository because the CLI uploads the whole
repository that contains the directory you plan. The bare repository stands in for its remote:
a drift check never uses your working tree, only the latest commit of the remote's default
branch (`origin` here).

You should see the unit mapped to workspace `payments-dev`, a run ID, progress lines, then
the plan. The database password from state appears only as `(sensitive value)` or
`[REDACTED]`, the starter policy warns about a resource that would be destroyed, and the exit
code is 2 (changes). Also try:

- `$REPO/bin/iac plan --all ..` from `live/app` to plan every unit under `live/`, Terragrunt
  units and a plain root in one result;
- `IAC_TOKEN=entra:dev-bob $REPO/bin/iac plan --workspace payments-dev`: refused, because
  that caller has no assignment there (exit 4);
- `IAC_TOKEN=entra:dev-mallory $REPO/bin/iac plan`: refused before anything is uploaded,
  because that caller has no workspace at all (exit 4);
- `$REPO/bin/iac drift`: a refresh-only drift check of the unit at the latest commit of
  `origin/main`, which it fetches, uploads, and records for the workspace: no drift in the
  sample (exit 0);
- `$REPO/bin/iac drift --full`, then `$REPO/bin/iac drift --full --revision $(git rev-parse
  HEAD)`: the first compares that commit's code with live infrastructure (the sample's
  changes, exit 2), the second checks the same recorded commit again with nothing fetched or
  uploaded;
- `$REPO/bin/iac units --revision $(git rev-parse HEAD)`: the units of the recorded commit;
- `$REPO/bin/iac generate ../../import-example`: the configuration for the resource its
  `import` block names, with comments removed, and exit code 2. Nothing is imported: run it
  again and the same import is planned. `--out FILE` writes the configuration to a new file.

To try the MCP servers against the same harness, see
[docs/mcp.md](docs/mcp.md#inspect-it-yourself).

`make e2e-local` runs the same scenarios as an automated suite.

## Deploy on Azure: the short path

Full guide: [docs/deploy-azure.md](docs/deploy-azure.md). You need Owner on a subscription
and the right to register applications. Measured applies took 5 to 20 minutes, most of it
creating the Container Apps environment.

1. Build the images and push them to a container registry in the subscription
   ([Images](docs/deploy-azure.md#images)), or, once a release exists, use its digests
   ([docs/releases.md](docs/releases.md)).
2. `cd deploy/azure && cp example.tfvars terraform.tfvars`, then set `subscription_id`,
   `tenant_id`, `location`, `images`, `image_registry` (for your own registry), `admins`, and
   one workspace with your state location and your `entra:<object id>` as a developer.
3. `tofu init && tofu apply` (or `terraform`).
4. `(cd deploy/azure && tofu output -json login_config) > login.json`, then
   `bin/iac login --from login.json`. That also saves the deployment's approved catalog for
   the CLI's local check.
5. Run `iac plan` in a unit.

## Deploy on GCP: the short path

Full guide: [docs/deploy-gcp.md](docs/deploy-gcp.md). You need `roles/owner` on a project with
billing linked. The measured applies took 6 to 7 minutes, most of it waiting for IAM grants to
propagate, and a first plan came about 12 minutes after creating the image registry
([docs/validation.md](docs/validation.md#gcp-host)).

1. Build the images and push them to Artifact Registry in the project
   ([Images](docs/deploy-gcp.md#images)), or, once a release exists, use its digests with
   `image_mirror = true`: Cloud Run cannot pull from `ghcr.io` ([docs/releases.md](docs/releases.md)).
2. `cd deploy/gcp && cp example.tfvars terraform.tfvars`, then set `project_id`, `region`,
   `images`, `admins`, and one workspace with your state bucket and prefix and your
   `google:<email>` as a developer.
3. `tofu init && tofu apply` (or `terraform`).
4. `gcloud auth login`, `(cd deploy/gcp && tofu output -json login_config) > login.json`
   (`login_config` is a sensitive output on GCP, so `-json` is needed to see it), then
   `bin/iac login --from login.json`.
5. Run `iac plan` in a unit.

## The CLI

Build it with `make build` (or `go build -o bin/ ./cmd/iac`).

| Command | What it does |
|---|---|
| `iac login [API_URL] [--from FILE\|-] [--device] [--agent]` | Save the deployment's sign-in settings from its `login_config` output and sign in. `--device` uses a device code (Azure, when enabled); `--agent` signs in the client `iac mcp` uses (Azure). |
| `iac whoami [--json]` | Your principal, caller type, workspaces, and operations. |
| `iac plan [DIR] [--all] [--fast] [--workspace W] [--json]` | Plan the unit in `DIR` (default: the current directory) from the working tree. `--all` plans every unit under `DIR`; `--fast` skips live refresh. |
| `iac generate [DIR] [--out FILE] [--workspace W] [--json]` | Generate configuration for the `import` blocks in the unit in `DIR`, read-only: nothing is imported and no state is written. Comments are removed, and sensitive and write-only attributes become variable references declared at the end. `--out` writes it to a new file instead of standard output. Developers and their local agents only. |
| `iac drift [DIR] [--refresh-only \| --full] [--revision SHA] [--remote R] [--branch B] [--workspace W] [--no-unit-list] [--json]` | Check the units in `DIR` for drift. It never uses the working tree: it fetches the latest commit of the remote's default branch (`origin` and its `HEAD` unless `--remote`, `--branch`, or git config `iac.driftRemote` / `iac.driftBranch` say otherwise), uploads that commit, and records it for the workspace; uncommitted and unpushed work is not included. `--refresh-only` (the default) reports what changed outside OpenTofu since the last apply; `--full` compares that commit's code with live infrastructure. `--revision` checks a commit already recorded for the workspace, fetching and uploading nothing. Exit 0 no drift, 2 drift. |
| `iac check [DIR]` | Run the source check locally. Sends nothing. |
| `iac attach RUN_ID [--json]` | Resume a run's stream. |
| `iac status RUN_ID [--json]`, `iac result RUN_ID [--json]` | A run's status, and its final result with the structured summary. |
| `iac units [DIR \| --revision SHA [--workspace W]]` | List the units the CLI finds in the working tree, or, with `--revision`, a workspace's units in a commit recorded by a drift check. |
| `iac mcp` | Run the local MCP server on stdio. |
| `iac version` | Print the version. |

Exit codes: 0 no changes, 2 changes, 1 run error, 3 denied by a check, 4 authentication or
authorization failure (including a caller with no workspace that allows the operation), 5 usage or
local validation error, 130 interrupted (the run keeps going; `iac attach` resumes it).

How the CLI picks a unit's workspace without `--workspace`: it asks the API which workspace
owns the unit's state location.

- A unit whose state belongs to a workspace you are not assigned to exits 4, with nothing
  uploaded and no run started. It never falls back to a workspace of yours: the runner would
  only deny it.
- A unit whose state location is not onboarded to any workspace (`not_onboarded`), or whose
  location the CLI can't determine, falls back to your only workspace that allows the
  operation, with a warning; with several, pass `--workspace`.

A caller who is signed in but assigned to no workspace gets 403 from every Plan API route
(`/v1/...` and `/mcp`) except `GET /v1/whoami`, before any body is read; admins can still use
the routes that read runs (listing, status, events, result).

Configuration is read from `~/.config/iac/config.toml` (or `$XDG_CONFIG_HOME/iac/config.toml`,
or the file named by `IAC_CONFIG`), which `iac login --from` writes. Keys: `api_url`, `host`,
`tenant_id`, `client_id`, `agent_client_id`, `scope`, `device_code_login`,
`oauth_client_secret`, and `catalog_file`. Environment: `IAC_API_URL` overrides `api_url`;
`IAC_TOKEN`, when set, is sent instead of any sign-in; `IAC_OAUTH_CLIENT_SECRET` overrides
`oauth_client_secret`.

The CLI runs the same source check as the runner before it uploads anything, with the
catalog in `catalog_file`. `iac login --from` writes the deployment's approved catalog (from
`login_config`) to `catalog.json` beside the config file and points `catalog_file` at it.
With no `catalog_file` (for example a pipeline that only sets `IAC_TOKEN`), the local check
approves no provider; point `catalog_file` at a JSON copy of `login_config.catalog`. The
runner checks again with the deployment's own catalog either way.

The local check leaves same-workspace Terragrunt `dependency` blocks to the runner, which
reads their real outputs from state; a dependency on another workspace still needs mock
outputs.

## AI agents

`iac mcp` serves MCP tools over stdio so a coding agent can check and plan its own changes as
the signed-in developer; its runs are recorded as `local_agent`. The Plan API also serves
MCP at `/mcp` for agents that can't run `iac`, such as cloud agents: they can follow runs,
list units, and start a full drift check of a commit they uploaded, but no remote tool accepts
code. Plan output is marked as data the agent must
not take instructions from. Tools, setup, and how to inspect them:
[docs/mcp.md](docs/mcp.md).

## Documentation

| Document | For |
|---|---|
| [docs/deploy-azure.md](docs/deploy-azure.md) | Deploying on Azure: rights, variables, images, sign-in, the Agent ID switch, destroy |
| [docs/deploy-gcp.md](docs/deploy-gcp.md) | Deploying on GCP: rights, variables, images, the sign-in options, destroy |
| [docs/deploy-production.md](docs/deploy-production.md) | A dedicated account, a remote backend, keyless CI deploys, a narrower deployer role, granting read access, logging state access |
| [docs/operations.md](docs/operations.md) | Workspaces, third-party credentials, extra read actions, custom images, tool versions |
| [docs/security-model.md](docs/security-model.md) | Threats, controls, redaction, residual risks, accepted exceptions, profile and host differences |
| [docs/decisions.md](docs/decisions.md) | Each security, cost, and convenience default: why, what it costs, how to change it |
| [docs/releases.md](docs/releases.md) | Release images: what a release contains, how to verify it, how to use it on each host |
| [docs/cost.md](docs/cost.md) | Idle cost computed from list prices, and estimated per-plan cost, on each host |
| [docs/mcp.md](docs/mcp.md) | The MCP servers and their tools |
| [docs/diagrams/](docs/diagrams/) | Architecture, request sequence, runner gates |
| [docs/validation.md](docs/validation.md) | The time and concurrency success criteria measured on each host |
| [docs/validation-azure.md](docs/validation-azure.md), [docs/validation-gcp.md](docs/validation-gcp.md) | The conformance suite and deploy tests on real deployments, with what was found and fixed |
| [docs/spikes/](docs/spikes/) | Records of the experiments and real-cloud checks the design rests on |
| [specs/001-speculative-plan-platform/](specs/001-speculative-plan-platform/) | Specification, plan, research, data model, contracts |

## Repository layout

```text
cmd/            iac (CLI and local MCP server), planapi (Plan API), runner
internal/       shared Go packages: cli, api, auth, authz, bundle, sourcecheck, locate, runner,
                redact, summary, mcp, cloud/{azure,gcp,memory}
deploy/         one Terraform/OpenTofu root per host: azure, gcp; crosscloud, the optional
                roots that let one host read state in the other cloud
modules/        azure-platform, azure-workspace, gcp-platform, gcp-workspace; azure-hardened,
                gcp-hardened (the hardened profile); azure-agent-id (Entra Agent ID callers);
                read-actions (the extra read actions allowlist); sample-estate-azure,
                sample-estate-gcp
images/         Dockerfiles for planapi and runner; the runner's provider mirror list
policies/plan/  the starter plan policy (Rego) and its tests
examples/       sample-estate/{local,azure,gcp,mixed}: the local harness's estate, the units
                planned on each host, and units with state in both clouds; mcp, the MCP
                Inspector configuration; github-cloud-agent, a GitHub Actions workflow for a
                cloud agent; drift-scheduler, a scheduled drift caller
tests/          source-check corpus, conformance suite and permission check, local
                end-to-end suite and deploy tests, consistency checks
.github/        CI, the release workflow, the daily permission check, the weekly base image
                check
versions.env    every tool version, in one place
```

CI installs OpenTofu, Terragrunt, conftest, and gitleaks at the versions in `versions.env`
(each download checked against the SHA-256 recorded there), then runs `go build`, `go test
-race` with `SPECPLAN_REQUIRE_TOOLS=1` (so a test that needs a missing tool fails instead of
skipping), `make lint`, `make vulncheck`, a check that the generated
API code is current, `tofu fmt` and `terraform fmt`, `make tf-validate` and `make tf-test`
(both tools on every root, with the versions in `versions.env`), the policy tests (`make
policy-test` locally), and `actionlint` on the workflows. Both Terraform targets work on a
throwaway copy of `deploy/` and `modules/`, so they never touch a checkout's `.terraform`
directory, lock files, or state. The release workflow and the daily permission check are
described in [docs/releases.md](docs/releases.md) and
[docs/deploy-production.md](docs/deploy-production.md#check-permissions-every-day).

## Contributing and security

To report a vulnerability, follow [SECURITY.md](SECURITY.md): privately, never in a public
issue. To contribute, see [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
