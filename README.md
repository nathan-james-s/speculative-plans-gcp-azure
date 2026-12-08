# Speculative plans for OpenTofu and Terragrunt

A self-hosted platform that runs real, read-only OpenTofu and Terragrunt plans of code that
is not committed yet. It deploys into one Azure subscription or one GCP project. Apache-2.0.

## What it is

[OpenTofu](https://opentofu.org) (an open-source fork of Terraform) and
[Terragrunt](https://terragrunt.gruntwork.io) describe cloud infrastructure in code. Before a
change is made, a **plan** shows what it would create, change, or destroy. A **speculative
plan** is a plan run only to look at the answer: nothing can be applied from it.

To be useful, a plan has to read the real **state** (the tool's record of what exists, which
holds passwords and keys in cleartext) and ask the live cloud what is there. That is the
problem this project works on. Developers, and the AI agents that now write infrastructure
code for them, want a real plan of the change in front of them, before it is committed. But
giving each of them a credential that can read state means handing out every secret in it,
and the credentials that usually run plans can also apply.

With this platform, a developer or an agent runs `iac plan` in a directory. The working tree
is uploaded, checked, and planned inside your cloud account by a job whose identity can only
read, and the plan comes back with secrets removed. Specifically:

- **The person or agent who asks for a plan holds no cloud credential.** They hold a sign-in
  token for the platform's API and nothing else.
- **The identity that reads state cannot apply, write state, or take a state lock.** This is
  set by the cloud roles it holds, not by a flag, so no submitted code can change it.
- **Submitted code is treated as hostile.** It is checked against allowlists before any tool
  runs, so it cannot run commands or download unapproved code, and everything sent back
  passes through three layers of redaction.

## What you can do with it

- **Learn from it.** It is a complete, working example of running untrusted infrastructure
  code safely on Azure Container Apps and on Cloud Run: per-team read-only identities,
  static checks of HCL, redaction of plan output, token-based sign-in with no stored keys,
  and an MCP server for agents. The design reasoning is written down
  ([docs/security-model.md](docs/security-model.md), [docs/decisions.md](docs/decisions.md)),
  and so is what broke when it met real clouds
  ([docs/validation-azure.md](docs/validation-azure.md),
  [docs/validation-gcp.md](docs/validation-gcp.md)).
- **Try it on your laptop** in a few minutes, with no cloud account:
  [the quick start below](#try-it-locally-in-five-minutes).
- **Stand up a demo in your own cloud** with one `tofu apply` (or `terraform apply`),
  including an optional sample estate to plan. Idle cost on the default profile is cents a
  month. See [Deploy on Azure](#deploy-on-azure-the-short-path) and
  [Deploy on GCP](#deploy-on-gcp-the-short-path).

## Terms used on this page

- **Unit**: one directory planned as one root module, a Terragrunt unit or a plain OpenTofu
  root.
- **Workspace**: the isolation boundary. A set of state locations with exactly one read-only
  cloud identity (the **plan identity**) and one runner job. Typically one team and
  environment. It is not an OpenTofu workspace.
- **Runner**: the container job that runs Terragrunt and OpenTofu for one request, then exits.
- **Host**: the cloud the platform runs in, Azure or GCP.
- **Profile**: `minimal` (the default, near-zero idle cost) or `hardened` (adds network
  isolation for a fixed monthly charge).
- **Caller**: whoever asks for a plan: a developer, a local AI agent, a cloud AI agent, or a
  service caller such as a scheduled job.

Every other term is in the [glossary](docs/glossary.md).

## Status

This is a working project built by one owner, not a supported product. No release has been
published yet, so you build the two container images yourself (both deploy guides show how).

- **Run on real clouds.** Deploying and destroying, planning, drift checks, configuration
  generation, the warm runner, the hardened profile, and state in the other cloud have all
  run on real Azure and GCP deployments, and so have the MCP tools, a service caller, and a
  real GitHub Actions job calling a deployment. The conformance suite, which attacks each
  guarantee on a live deployment, ran on both hosts and both profiles between 2026-11-20 and
  2026-11-26. Its latest runs, on the hardened profile of each host on 2026-11-26, had 450
  attempts on Azure and 427 on GCP, with none violated and none inconclusive. The violations
  it found on earlier first runs were fixed, or traced to the test setup, and are recorded.
- **Tested locally or offline only.** Among others: the check of downloaded modules, the
  image mirror, the example GitHub workflow on its own events, and drift checks of state in
  Azure from a GCP host.
- **Released, not yet deployed from the release.** `v0.1.0` is published as a pre-release:
  both images, scanned, attested, and signed, and the `iac` command for five platforms
  ([docs/releases.md](docs/releases.md)). Every real deployment so far ran images built from
  source; none has run the release images.
- **Not testable with the accounts used to build it.** Regions other than East US and
  us-central1, and GCP controls that need an organization or a billing account.

Two limits to know before anything else: on the default profile, **Azure does not restrict
what runners can connect to**, and **GCP runners can reach every Google API** (and nothing
else, so only Google providers work there). Both are explained in
[docs/security-model.md](docs/security-model.md#the-azure-minimal-egress-exception). Also,
a run takes about a minute to start unless you pay for the optional warm runner.

The full list, item by item with links to the evidence, is in
[docs/status.md](docs/status.md).

## How it works

```text
caller ──token──▶ Plan API ──dispatch──▶ workspace runner job ──read only──▶ state + cloud APIs
  │                  │  ▲                         │
  │ bundle upload    │  └── output chunks ◀───────┘ (redacted)
  ▼                  ▼
 iac CLI / MCP     records: workspaces, assignments, runs, audit
```

1. The CLI bundles the repository's infrastructure files, runs the source check (a static
   check against allowlists) locally, finds each unit's state location, and asks the API
   which workspace owns it. It uploads only files the server has
   not seen from this caller.
2. The API checks the token, the caller's assignment (the record that lets this caller use
   this operation in this workspace), rate limits and quotas; writes the run and an audit record; and starts that workspace's runner.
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
  every returned byte passes three redaction layers. Code that would show a secret through
  what redaction cannot hide, such as a `count` computed from one, is refused before it runs,
  and so is a unit that would receive a dependency's sensitive output in a variable not
  declared `sensitive = true`. A plan's errors are shown in full only from `tofu validate`,
  which runs before any credential or state is in reach; a unit that fails after that shows
  one line saying its details are withheld, since error text can quote a secret.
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

You need git, Go, OpenTofu, Terragrunt, conftest, and gitleaks on your `PATH`, at the
versions in [`versions.env`](versions.env) or close to them. With Homebrew:
`brew install go opentofu terragrunt conftest gitleaks`.

[docs/getting-started.md](docs/getting-started.md) is the same demo as a walkthrough: it
explains each line of output, shows the checks refusing things, and says how to clean up.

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

`make e2e-local` runs the same scenarios as an automated suite. Stop the API with Ctrl-C;
it kept everything in memory.

## Deploy on Azure: the short path

Full guide: [docs/deploy-azure.md](docs/deploy-azure.md); follow it for a first deployment,
because the steps below leave out the detail. You need Owner on a subscription and the right
to register applications in its Entra ID tenant, plus the Azure CLI, Docker (to build the
images), and OpenTofu or Terraform. Measured applies took 5 to 20 minutes, most of it creating
the Container Apps environment.

1. Build the images and push them to a container registry in the subscription
   ([Images](docs/deploy-azure.md#images)), or, once a release exists, use its digests
   ([docs/releases.md](docs/releases.md)).
2. `cd deploy/azure && cp example.tfvars terraform.tfvars`, then set `subscription_id`,
   `tenant_id`, `location`, `images`, `image_registry` (for your own registry), `admins`, and
   one workspace with your state location and your `entra:<object id>` as a developer. With
   no infrastructure of your own to plan, set `deploy_sample_estate = true` instead of a
   workspace ([The sample estate](docs/deploy-azure.md#the-sample-estate)).
3. `tofu init && tofu apply` (or `terraform`).
4. `(cd deploy/azure && tofu output -json login_config) > login.json`, then
   `bin/iac login --from login.json`. That also saves the deployment's approved catalog for
   the CLI's local check.
5. Run `iac plan` in a unit.
6. When you are done with a demo, `tofu destroy` ([Destroy](docs/deploy-azure.md#destroy)).

## Deploy on GCP: the short path

Full guide: [docs/deploy-gcp.md](docs/deploy-gcp.md); follow it for a first deployment. You
need `roles/owner` on a project with billing linked, plus the gcloud CLI, Docker (to build
the images), and OpenTofu or Terraform. The measured applies took 6 to 7 minutes, most of it waiting for IAM grants to
propagate, and a first plan came about 12 minutes after creating the image registry
([docs/validation.md](docs/validation.md#gcp-host)).

1. Build the images and push them to Artifact Registry in the project
   ([Images](docs/deploy-gcp.md#images)), or, once a release exists, use its digests with
   `image_mirror = true`: Cloud Run cannot pull from `ghcr.io` ([docs/releases.md](docs/releases.md)).
2. `cd deploy/gcp && cp example.tfvars terraform.tfvars`, then set `project_id`, `region`,
   `images`, `admins`, and one workspace with your state bucket and prefix and your
   `google:<email>` as a developer. With no infrastructure of your own to plan, set
   `deploy_sample_estate = true` instead of a workspace
   ([The sample estate](docs/deploy-gcp.md#the-sample-estate)).
3. `tofu init && tofu apply` (or `terraform`).
4. `gcloud auth login`, `(cd deploy/gcp && tofu output -json login_config) > login.json`
   (`login_config` is a sensitive output on GCP, so `-json` is needed to see it), then
   `bin/iac login --from login.json`.
5. Run `iac plan` in a unit.
6. When you are done with a demo, `tofu destroy` ([Destroy](docs/deploy-gcp.md#destroy)).

## The CLI

`iac` is the command-line tool callers use. Build it with `make build` (or
`go build -o bin/ ./cmd/iac`). `iac help` prints the commands.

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

MCP (the Model Context Protocol) is how AI agents call tools. `iac mcp` serves MCP tools
over stdio so a coding agent can check and plan its own changes as the signed-in developer;
its runs are recorded as `local_agent`. The Plan API also serves MCP at `/mcp` for agents
that can't run `iac`, such as cloud agents: they can follow runs, list units, and start a
full drift check of a commit already recorded for the workspace, but no remote tool accepts
code. Plan output is marked as data the agent must not take instructions from. Tools, setup, and how to inspect them:
[docs/mcp.md](docs/mcp.md).

## Documentation

Read in this order if you are new: the [walkthrough](docs/getting-started.md), the
[architecture diagram](docs/diagrams/architecture.md), the
[security model](docs/security-model.md), then one deploy guide.

| Document | For |
|---|---|
| [docs/getting-started.md](docs/getting-started.md) | A first speculative plan on your own machine, explained line by line, and how to repeat it on a cloud |
| [docs/glossary.md](docs/glossary.md) | Every term the documentation uses |
| [docs/status.md](docs/status.md) | What has run on a real cloud, what is tested offline only, and the limits to know |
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
                roots that let one host read state in the other cloud; crosssub, the optional
                root that grants an Azure host read access to state in another subscription
modules/        azure-platform, azure-workspace, gcp-platform, gcp-workspace; azure-hardened,
                gcp-hardened (the hardened profile); azure-agent-id (Entra Agent ID callers);
                read-actions (the extra read actions allowlist); azure-state-read (read
                access to Azure state in another subscription); sample-estate-azure,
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
                and tool version checks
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
