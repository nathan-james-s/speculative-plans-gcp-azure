# Glossary

The words this repository uses, in one place. It is for anyone reading the documentation for
the first time; every other page links here instead of defining these terms again. Start with
the [README](../README.md) if you have not read it.

## The tools the platform runs

- **OpenTofu**: an open-source tool that creates and changes cloud infrastructure from
  configuration files (`.tf`). It is a fork of Terraform, and the two read the same files.
  The platform's runners plan with OpenTofu.
- **Terraform**: the tool OpenTofu was forked from. You can deploy the platform itself with
  either (`terraform apply` or `tofu apply`).
- **Terragrunt**: a wrapper around OpenTofu that many teams use to share settings between
  many small configurations (`terragrunt.hcl` files).
- **Plan**: the step where the tool compares your configuration with what exists and lists
  what it would create, change, or destroy. A plan changes nothing. **Apply** is the step
  that makes the changes; the platform never applies.
- **State**: the file in which OpenTofu records what it created, usually kept in a storage
  account or bucket (the **backend**). A plan has to read it. State holds every attribute of
  every resource, including passwords and keys, in cleartext.
- **State lock**: a marker an apply sets on state so that two applies cannot run at once. The
  platform never takes, waits for, or breaks a lock.
- **Speculative plan**: a plan run only to see what would happen, of code that may not be
  committed yet. Its result is shown and then thrown away; nothing can be applied from it.
- **Drift**: a difference between live infrastructure and what state or code says it should
  be, usually because someone changed a resource by hand.

## What you plan

- **Unit**: one directory planned as one root module: a Terragrunt unit (a directory with a
  `terragrunt.hcl`) or a plain OpenTofu root (a directory of `.tf` files with a backend).
- **Estate**: all the infrastructure code a team keeps, usually one repository with many
  units.
- **Sample estate**: the small example estates in `examples/sample-estate/`. `local` is
  planned by the local harness with no cloud; `azure` and `gcp` are planned on a real
  deployment; `mixed` has state in both clouds.
- **State location**: where a unit's state is: a storage account, container, and key on
  Azure, or a bucket and prefix on GCP.

## The platform's parts

- **Host**: the cloud the platform itself runs in, Azure or GCP. The state it reads can be
  in either cloud.
- **Profile**: how much network isolation a deployment has. `minimal` is the default and
  costs cents a month when idle. `hardened` adds an egress proxy and firewalls for a fixed
  monthly charge. The differences are in
  [security-model.md](security-model.md#profiles).
- **Plan API**: the HTTP service callers talk to. It checks who is asking, starts runs, and
  streams their output. It holds no access to state.
- **Runner**: the container job that actually runs Terragrunt and OpenTofu for one run and
  then exits. Each workspace has its own.
- **Warm runner**: an optional copy of a workspace's runner that is kept waiting so that a
  run starts in seconds instead of about a minute. It has a fixed monthly charge.
- **Workspace**: the isolation boundary. A set of state locations with exactly one plan
  identity and one runner job; typically one team and environment, such as `payments-dev`.
  It is not an OpenTofu workspace.
- **Plan identity**: the one cloud identity of a workspace, which its runner runs as: a
  user-assigned managed identity on Azure, a service account on GCP. It holds read-only
  roles and nothing else.
- **Record store**: the table (Azure Table Storage) or database (Firestore) where the Plan
  API keeps workspaces, assignments, runs, and audit records.
- **Platform storage**: the blob container or bucket that holds uploaded bundles and run
  output.
- **Sweep**: a scheduled call that finishes and audits runs nobody came back to read, and
  deletes records older than the retention period.
- **Catalog**: the deployment's allowlists for submitted code: which providers, module
  sources, data sources, environment variable names, and network destinations are approved
  (the `catalog` variable of each deployment root).
- **Deployer**: the person or pipeline identity that runs `tofu apply` to create the
  platform. It is not used after that.

## Who asks for plans

- **Caller**: whoever asks for a plan. There are four **caller types**: a `developer`; a
  `local_agent`, an AI agent on a developer's machine acting as that developer; a
  `cloud_agent`, an AI agent running somewhere else, for example in a GitHub Actions job;
  and a `service` caller, such as a scheduled job.
- **Principal**: a caller's name on the platform, written `<kind>:<value>`: for example
  `entra:<object id>` on Azure or `google:<email>` on GCP.
- **Operation**: what a caller may ask for: `plan`, `drift`, or `generate`.
- **Assignment**: the record that lets one principal, as one caller type, use some operations
  in one workspace. You write assignments in the deployment's `workspaces` variable.
- **Admin**: a principal listed in the `admins` variable, who may read every run's status
  and result.
- **`login_config`**: an output of the deployment root that holds the API's address, the
  sign-in settings, and the catalog. `iac login --from` reads it.

## What happens to submitted code

- **Bundle**: the snapshot of a repository's infrastructure files that the CLI uploads for a
  run.
- **Source check**: the platform's static check of a bundle, run by the CLI before upload
  and again by the runner before any tool starts. It works from allowlists: anything it does
  not recognise (a file type, a block, a function, a provider) is a denial.
- **Location rule**: a unit may be planned only in the workspace its real state location is
  registered to. The runner checks this itself; the workspace a caller names is only a
  claim.
- **Onboarded**: a state location is onboarded when it is registered to a workspace in the
  deployment's `workspaces` variable.
- **Gate**: one of the checks a runner makes, in a fixed order, before and after planning
  ([diagrams/runner-gates.md](diagrams/runner-gates.md)).
- **Redaction**: removing secret values from everything a caller receives. There are three
  layers ([security-model.md](security-model.md#redaction-layers)).
- **Plan policy**: rules, written in Rego and evaluated by conftest, that look at a finished
  plan and warn or deny, for example when a database would be destroyed. The starter policy
  is in `policies/plan/`.
- **Denied**, **rejected**, **failed**: a run is *rejected* when the API refuses the request
  before any runner starts, *denied* when a gate in the runner refuses it, and *failed* when
  a tool reported an error.

## Operations other than plan

- **Refresh-only drift check**: compares recorded state with live infrastructure and reports
  what changed outside OpenTofu since the last apply.
- **Full drift check**: compares the code of a commit with live infrastructure; it is a plan
  of committed code.
- **Recorded commit**: a commit of the repository's default branch that someone uploaded with
  `iac drift`. The platform keeps it per workspace, so later drift checks, including ones by
  a caller with no checkout, can run on it.
- **Generate**: asking OpenTofu to write configuration for an existing resource named in an
  `import` block. On the platform this is read-only: nothing is imported.

## Agents

- **MCP (Model Context Protocol)**: a protocol through which AI agents call tools. The
  platform has a local MCP server (`iac mcp`) and a remote endpoint (`/mcp` on the Plan API);
  see [mcp.md](mcp.md).

## How the platform is tested

- **Local harness** (also **dev harness**, **memory host**): the Plan API run on your machine
  with in-memory stores (`make dev-sample`). Runs execute in the same process with the tools
  on your `PATH`. It is what the [walkthrough](getting-started.md) uses.
- **Conformance suite**: tests in `tests/conformance/` that attack each guarantee on a real
  deployment (for example, try to write state as a plan identity) and report every attempt
  as held, a documented exception, or violated.
- **Permission check**: a check, meant to run daily, that no platform identity has gained a
  permission, key, or secret it should not have.
- **Spike**: a small experiment on a real cloud account that settled a design question. The
  records are in [spikes/](spikes/).
- **Cross-cloud state**: a deployment on one host reading state kept in the other cloud,
  using short-lived federated tokens and no stored key.
