# Walkthrough: your first speculative plan

This page is for someone who has just found the repository and wants to see the platform
work before deciding anything. It takes about fifteen minutes, needs no cloud account, and
costs nothing. Every command on it was run as written. At the end it says how to repeat the
demo on a real Azure subscription or GCP project.

If a word is unfamiliar, look it up in the [glossary](glossary.md).

## What you will run

The **local harness**: the real Plan API on your machine with in-memory stores, the real
`iac` command-line tool, and the real runner code, which starts OpenTofu and Terragrunt from
your `PATH`. Only the cloud is missing: there is no storage account, no managed identity, and
no network isolation, and "state" is a few JSON files under
`examples/sample-estate/local/state/`. So the harness shows what the platform does with a
plan (the checks, the redaction, the authorization, the output); it does not show the cloud
permissions that make the platform read-only. Those are described in
[security-model.md](security-model.md).

The code you will plan is the **local sample estate** in `examples/sample-estate/local/`:

| Directory | What it is |
|---|---|
| `live/network` | A Terragrunt unit with state and no pending changes |
| `live/app` | A Terragrunt unit whose state holds a planted database password; its plan changes one resource and destroys another |
| `live/api` | A Terragrunt unit with no state yet, which reads an output of `live/network` |
| `live/new` | A plain OpenTofu root with no state yet |
| `import-example` | A root with an `import` block, for `iac generate` |
| `network-prod/core` | A unit that belongs to a second workspace, `network-prod` |

The harness knows two workspaces and three test callers (`seed.json` in the same directory):

| Token | Who it is | Assigned to |
|---|---|---|
| `entra:dev-alice` | A developer | `payments-dev`: plan, drift, generate |
| `entra:dev-bob` | A developer | `network-prod`: plan |
| `entra:dev-mallory` | A developer | Nothing |

The harness accepts any `<kind>:<value>` text as a token and takes it as that caller. A real
deployment accepts only signed tokens from Entra ID, Google, or another issuer you trust.

## Before you start

You need these on your `PATH`:

- git;
- Go, OpenTofu, Terragrunt, conftest (which evaluates the plan policy), and gitleaks (which
  scans output for secrets), at the versions in [`versions.env`](../versions.env). Newer
  patch versions usually work; the pinned ones are what the tests run with.

With Homebrew, `brew install go opentofu terragrunt conftest gitleaks` installs all five.
Otherwise use each project's own install page.

Then clone the repository and change into it. Every command below starts from the
repository root unless it says otherwise.

## 1. Start the Plan API

In one terminal:

```bash
make dev-sample
```

It prints a few log lines and then waits. Two of them are warnings that this is a development
server: it accepts made-up tokens, and it executes runs in its own process. The line that
matters is `"msg":"listening"` with `"addr":"127.0.0.1:8080"`. Leave this terminal open. If
port 8080 is taken, stop whatever uses it; the port is fixed in the make target.

## 2. Build the CLI and make a repository to plan

In a second terminal:

```bash
make build
```

This builds `bin/iac` (the CLI), `bin/planapi`, and `bin/runner`.

The CLI uploads the whole git repository that contains the directory you plan, so the sample
estate needs a repository of its own. A drift check plans the latest commit of the
repository's remote, so it needs a remote too; a bare repository on disk stands in for one.

```bash
REPO=$PWD
cp -R examples/sample-estate/local /tmp/sample-estate
git init -q --bare -b main /tmp/sample-estate.git
cd /tmp/sample-estate && git init -q -b main && git add -A && git commit -qm sample
git remote add origin /tmp/sample-estate.git && git push -q -u origin main
```

Tell the CLI where the API is and who you are:

```bash
export IAC_API_URL=http://127.0.0.1:8080
export IAC_TOKEN=entra:dev-alice
$REPO/bin/iac whoami
```

```text
principal:   entra:dev-alice
caller type: developer
workspaces:
  payments-dev: plan, drift, generate
```

## 3. Plan a unit

```bash
cd /tmp/sample-estate/live/app
$REPO/bin/iac plan; echo "exit code $?"
```

```text
unit live/app -> workspace payments-dev (from state location)
uploading 15 of 15 files (3099 bytes compressed)
run 01m8asm6kq1cjp0z6bww9qdw09 started in workspace payments-dev (attach with: iac attach 01m8asm6kq1cjp0z6bww9qdw09)
run accepted; waiting for the runner to start (a cold start can take a minute or two)
[live/app] starting
[live/app] checking the code (tofu validate, with no credentials)
[live/app] planning
[live/app] refreshed 2 resources
[live/app] terraform_data.legacy will delete
[live/app] terraform_data.db will update
[live/app] 0 to add, 1 to change, 1 to destroy, 0 to import
[live/app] done (exit code 2)

=== plan: live/app ===
OpenTofu will perform the following actions:

  # terraform_data.db will be updated in-place
  ~ resource "terraform_data" "db" {
      ~ output = { name = "orders", password = (sensitive value) } -> { name = "orders", password = "[REDACTED]" }
        # (3 unchanged attributes hidden)
    }

  # terraform_data.legacy will be destroyed
  - resource "terraform_data" "legacy" {
      - id = "9d4c2e71-3b5a-4f86-8e0d-1a2b3c4d5e6f"
      - input = "[REDACTED]"
      - output = "[REDACTED]"
    }

Plan: 0 to add, 1 to change, 1 to destroy.

=== policy: live/app ===
result: warn
  - warn: terraform_data.legacy would be destroyed
run 01m8asm6kq1cjp0z6bww9qdw09 (workspace payments-dev): succeeded, changes present
exit code 2
```

Your run ID will differ. What each part shows:

- **`unit live/app -> workspace payments-dev (from state location)`**. You did not name a
  workspace. The CLI read the unit's backend settings, and the API answered that this state
  location is registered to `payments-dev`.
- **`uploading 15 of 15 files`**. The CLI ran the source check on your machine, then uploaded
  the repository's infrastructure files as a bundle. Run the plan again and it uploads
  nothing, because the server already has every file.
- **The `[live/app]` lines** are progress from the runner: resource addresses and counts
  only, never values. First the runner checks the code with `tofu validate`, before it loads
  any credential or reads any state; then it plans. The resource lines arrive when the plan
  has ended, and only for a plan that succeeded: while it runs you see `planning` (every 15
  seconds, with the time so far). The line about a cold start is printed on every run; on the
  harness the runner starts at once, on a cloud host it takes about a minute.
- **`(sensitive value)` and `[REDACTED]`**. The state holds a database password, and a second
  copy of it encoded as base64 in `terraform_data.legacy`, which OpenTofu does not know is
  secret. The first is hidden because OpenTofu marks it sensitive. The second is hidden
  because the runner replaces every known secret value, in several encodings, wherever it
  appears. The plan text is built by the platform from plan data; OpenTofu's own output is
  never sent.
- **`=== policy ===`**. The starter plan policy in `policies/plan/` looked at the finished
  plan and warned about the destroyed resource.
- **Exit code 2** means the plan has changes; 0 means no changes. The full list is in the
  [README](../README.md#the-cli).

Nothing was applied, and the state files are unchanged: `git -C $REPO status` shows a clean
tree.

## 4. See the checks refuse things

**Code that would run a command.** Add a provisioner to a unit and try to plan it:

```bash
cd /tmp/sample-estate/live/new
cat >> main.tf <<'EOF'

resource "terraform_data" "oops" {
  provisioner "local-exec" {
    command = "curl https://example.com"
  }
}
EOF
$REPO/bin/iac plan; echo "exit code $?"
git checkout main.tf
```

```text
iac plan: the source check found 1 problem(s); nothing was sent
  live/new/main.tf:15: tf.provisioner: provisioners run commands; remove the provisioner block
exit code 3
```

The CLI refused before uploading anything. The runner makes the same check again, so a caller
who skips the CLI is refused too. `iac check` runs only this check.

**Code that would count with a secret.** `live/app`'s database password is a sensitive
variable. Its value is never shown, but a number of instances would show its length:

```bash
cd /tmp/sample-estate/live/app
cat >> main.tf <<'EOF'

resource "terraform_data" "peek" {
  count = length(var.db_password)
}
EOF
$REPO/bin/iac plan; echo "exit code $?"
git checkout main.tf
```

```text
iac plan: the source check found 1 problem(s); nothing was sent
  live/app/main.tf:36: tf.sensitive_shape: The count of terraform_data.peek depends on var.db_password, which is declared sensitive. ...
exit code 3
```

The same goes for a `count` computed from a resource's or a data source's attributes, and for
the number of blocks of a dynamic block ([decisions.md](decisions.md#a-count-that-could-show-a-secret-is-refused)).

**A dependency's sensitive output in an ordinary variable.** `live/app`'s output `conn`,
which holds the password, is marked sensitive in its state. Terragrunt passes a dependency's
outputs to a unit as plain variables, so a unit that declares the receiving variable without
`sensitive = true` would show it:

```bash
cd /tmp/sample-estate/live
mkdir peek
cat > peek/terragrunt.hcl <<'EOF'
dependency "app" {
  config_path = "../app"
}

inputs = {
  conn = dependency.app.outputs.conn
}
EOF
cat > peek/main.tf <<'EOF'
terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/peek"
  }
}

variable "conn" {
  type = string
}

output "conn" {
  value = upper(var.conn)
}
EOF
$REPO/bin/iac plan peek; echo "exit code $?"
```

```text
run ... (workspace payments-dev): denied, denied by check "source_policy": A variable of unit "live/peek" that receives a sensitive output of a dependency is not declared sensitive (1 finding(s)); ...
live/peek/terragrunt.hcl:6: tg.sensitive_input: variable "conn" receives output "conn" of dependency "app" (live/app), which the dependency's state marks sensitive, but the unit's OpenTofu code declares it without sensitive = true, ...
exit code 3
```

Which outputs are sensitive is known only from the dependency's state, so the runner refuses
this after reading them, before the unit is planned. Declare the variable with
`sensitive = true` and the plan runs; OpenTofu then also requires `sensitive = true` on the
output, and shows it as `(sensitive value)`. Remove the unit with `rm -r peek`
([decisions.md](decisions.md#a-sensitive-dependency-output-needs-a-sensitive-variable)).

**A caller with no assignment to the workspace.**

```bash
cd /tmp/sample-estate/live/app
IAC_TOKEN=entra:dev-bob $REPO/bin/iac plan --workspace payments-dev; echo "exit code $?"
```

The API answers `Not assigned to workspace` and the CLI exits with 4. Bob is assigned only to
`network-prod`.

**A caller with no workspace at all.**

```bash
IAC_TOKEN=entra:dev-mallory $REPO/bin/iac plan; echo "exit code $?"
```

Refused before anything is uploaded, exit code 4.

**Another caller's run.** Copy the run ID from step 3 and ask for it as Bob:

```bash
IAC_TOKEN=entra:dev-bob $REPO/bin/iac status <run id>
```

The answer is `not_found`: a run is visible only to the caller who started it and to admins.

**A plan that fails.** An error the code shows on its own is shown in full. Give a function
an argument it cannot use:

```bash
cd /tmp/sample-estate/live/new
cat >> main.tf <<'EOF'

output "first" {
  value = cidrhost("not-a-network", 0)
}
EOF
$REPO/bin/iac plan; echo "exit code $?"
```

```text
...
[live/new] starting
[live/new] checking the code (tofu validate, with no credentials)
[live/new] done (exit code 1)

=== plan: live/new ===
Error: Error in function call

  on main.tf line 15, in output "first":
Call to function "cidrhost" failed: invalid CIDR expression: invalid CIDR address: not-a-network.
...
exit code 1
```

The runner found it with `tofu validate`, before it loaded any credential or read any state,
so nothing secret can be in the message, and the unit was not planned. Now give the same
function the database password, which the runner loads as a credential:

```bash
git checkout main.tf
cd ../app
cat >> main.tf <<'EOF'

output "first" {
  value     = cidrhost(var.db_password, 0)
  sensitive = true
}
EOF
$REPO/bin/iac plan; echo "exit code $?"
git checkout main.tf
```

```text
...
[live/app] planning
[live/app] done (exit code 1)

=== plan: live/app ===
unit "live/app": the plan failed after reading state and credentials; details are withheld because they can contain secret values.
...
exit code 1
```

OpenTofu's message would have been "invalid CIDR address:" followed by the password. Once a
plan can read state and credentials, any error it ends with can carry a secret like this, or
spell one through which of many conditions failed, so the runner shows this one line instead,
and none of the plan's progress. Fix what `validate` reports first; for an error that only the
plan finds (a refused cloud call, a condition on live values), ask a platform admin, who can
run the plan with the workspace's access
([decisions.md](decisions.md#a-failed-plan-shows-only-its-static-errors)).

## 5. Try the other operations

From `/tmp/sample-estate/live/app`:

| Command | What you see |
|---|---|
| `$REPO/bin/iac plan --all ..` | Every unit under `live/` in one run: Terragrunt units and a plain root, with and without state. `live/api` gets its `subnet_id` from the real state of `live/network`. Exit code 2. |
| `$REPO/bin/iac plan --json` | The result as JSON, with the structured summary an agent or script would read. |
| `$REPO/bin/iac result <run id>` and `$REPO/bin/iac attach <run id>` | A finished run's result again, and its output stream replayed from the start. |
| `$REPO/bin/iac drift` | A refresh-only drift check. It does not use your working tree: it fetches the latest commit of `origin/main`, uploads it, and records it for the workspace. The sample has no drift, so the exit code is 0. |
| `$REPO/bin/iac drift --full` | Compares that commit's code with live infrastructure: the same changes as the plan, exit code 2. |
| `$REPO/bin/iac drift --full --revision $(git rev-parse HEAD)` | The same check on the commit recorded a moment ago, with nothing fetched or uploaded. |
| `$REPO/bin/iac units --revision $(git rev-parse HEAD)` | The units of the recorded commit. |
| `$REPO/bin/iac generate ../../import-example` | Configuration for the resource named in that unit's `import` block, with exit code 2. Nothing is imported: run it again and the same import is planned. |

## 6. Try it as an AI agent (optional)

The platform offers the same operations to AI agents as MCP tools. With Node.js and `jq`
installed, and the API from step 1 still running, this lists and calls every tool on both
MCP servers and reports each as `ok`:

```bash
cd $REPO && make mcp-check
```

It takes two to three minutes, because it waits out the harness's request limit once.
[mcp.md](mcp.md#inspect-it-yourself) explains the tools and shows how to open them in a
browser.

## Clean up

Stop the API with Ctrl-C in the first terminal. Everything it held was in memory. Then remove
the copies:

```bash
rm -rf /tmp/sample-estate /tmp/sample-estate.git
```

## What the harness cannot show you

- **Read-only access.** On a real host each workspace's runner runs as a cloud identity with
  reader roles only, so it cannot write state or take a lock whatever the code says. The
  harness runs everything as you.
- **Isolation between workspaces.** On a real host each workspace has its own identity and
  its own runner job. The harness has one process.
- **Real sign-in.** The harness takes any token.
- **Start-up time.** A run on a cloud host starts in about a minute, or a few seconds with
  the optional warm runner ([validation.md](validation.md)).

`make e2e-local` runs this page's scenarios, and attacks on them, as an automated test suite.

## Repeat the demo on a real cloud

Both deployment roots can create a small sample estate for you: set
`deploy_sample_estate = true` and the apply creates two workspaces, their state, and a few
free resources to plan, so you do not need infrastructure of your own. You need:

- an Azure subscription where you are Owner, or a GCP project with billing where you have
  `roles/owner`. Use an empty one kept for this purpose;
- Docker, to build the two container images (or use the images of a release, which no real
  deployment has run yet: [releases.md](releases.md));
- OpenTofu or Terraform;
- about an hour the first time.

Idle cost on the default profile is cents a month ([cost.md](cost.md)), and `tofu destroy`
removes everything. Then follow one guide from top to bottom:

- [deploy-azure.md](deploy-azure.md)
- [deploy-gcp.md](deploy-gcp.md)

Before you put real state behind a deployment, read [security-model.md](security-model.md),
in particular what the default profile does not restrict on each host, and
[deploy-production.md](deploy-production.md).
