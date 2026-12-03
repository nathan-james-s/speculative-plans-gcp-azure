# GitHub Actions as a cloud agent

[`speculative-plans.yml`](speculative-plans.yml) is a workflow for the repository that holds
your OpenTofu/Terragrunt code. It calls the Plan API with the job's own GitHub OIDC token (a
short-lived signed token GitHub issues to a workflow job). A **cloud agent** is the
platform's caller type for such a job: it may plan and check drift in the workspaces the
deployment assigns to its repository. You need a deployment
([docs/deploy-azure.md](../../docs/deploy-azure.md) or
[docs/deploy-gcp.md](../../docs/deploy-gcp.md)) with a workspace, and the right to change its
variables and apply.

| Event | What it runs |
|---|---|
| `pull_request` | `iac plan --all` on the pull request's code |
| `push` to the default branch | `iac drift --full` for each unit, which records the commit for its workspace |
| `schedule` (nightly), `workflow_dispatch` | the same drift check, on the default branch only |

Nothing is stored: not in the repository, not in GitHub's secrets, and not on the platform.
The job asks GitHub for a short-lived token for the Plan API's audience before each `iac`
command, and the Plan API checks its signature, issuer, audience, and repository.

## Set it up

1. **Trust the repository on the platform.** Find its numeric IDs:

   ```bash
   gh api repos/<owner>/<repository> --jq '.owner.id, .id'
   ```

   and add an entry to `trusted_github_repositories` in the deployment's variables, then
   apply:

   ```hcl
   trusted_github_repositories = [
     { owner_id = "<owner id>", repository_id = "<repository id>", workspace = "payments-dev", operations = ["plan", "drift"] },
   ]
   ```

   One entry per workspace. A repository is matched on these IDs, never on its name, so a
   repository deleted and re-created under the same name is not trusted.

2. **Set repository variables** (Settings, Secrets and variables, Actions, Variables). They
   are configuration, not secrets:

   | Variable | Value |
   |---|---|
   | `SPECPLAN_API_URL` | The deployment's `api_url` output. |
   | `SPECPLAN_AUDIENCE` | Azure host: `api://<API client id>` (the `scope` in `login_config` without `/access_as_user`). GCP host: the API URL. |
   | `SPECPLAN_VERSION` | The platform release (tag) or commit your deployment runs; until a release is published, the full commit hash your images were built from. `iac` is installed from it, and the OpenTofu and Terragrunt versions are read from its `versions.env`. |
   | `SPECPLAN_UNITS_DIR` | Optional: the directory whose units to plan and check, relative to the repository root. Default: the whole repository. |
   | `SPECPLAN_CATALOG` | Optional: the `catalog` from `login_config`, as JSON, so the local source check accepts what the platform accepts. Without it the local check is the strictest. |

3. **Copy the workflow** to `.github/workflows/speculative-plans.yml`. Change `branches:
   [main]` if your default branch has another name, and the `cron` time if you like.

## What to expect

- Exit codes are `iac`'s: 0 no changes, 2 changes or drift, 3 denied by a check, 4 not
  authorized. A plan with changes passes; a drift check that finds drift fails the job, so
  someone notices.
- Runs are recorded as `cloud_agent` with the principal `github:<owner id>/<repository id>`.
  A cloud agent may plan and check drift. It can never run `generate`, whatever its
  assignment says.
- Every workflow of the repository, on any branch, signs in as the same principal. The
  platform does not distinguish branches, environments, or events. Limit who can push
  workflows to the repository accordingly.
- Pull requests from forks get no OIDC token from GitHub, so they are not planned.
- `iac` bundles the infrastructure files (`.tf`, `.hcl`, and the like) of the whole git
  working tree, not only those under `SPECPLAN_UNITS_DIR`, and the source check refuses the
  bundle if any of them is refused. Run the workflow in a repository that holds only code you
  mean to plan, not one that also holds, say, test fixtures the check rejects.
- **Installing from a private repository.** The install step fetches the platform's module
  through the public Go proxy, which cannot read a private repository. If your copy of the
  platform is private, set `GOPRIVATE` to its module path and give `go` a read-only token for
  it through git's configuration. The job's own `GITHUB_TOKEN` reads only the repository the
  workflow runs in, so a platform repository elsewhere needs a token stored as a secret. A
  module named in `GOPRIVATE` is not checked against the Go checksum database, so set
  `SPECPLAN_VERSION` to a full commit hash.

## Limits

- **Drift checks don't run on pull requests.** A GitHub Actions caller can record only the
  commit its token was issued for (the `sha` claim). For a `pull_request` event that is the
  pull request's merge commit, not the default branch's latest commit, which `iac drift`
  uploads, so the platform refuses it. The workflow runs drift checks on `push` to the default
  branch and on the schedule instead.
- **A push that lands during a drift check.** `iac drift` fetches the default branch's latest
  commit. If another push has landed since the workflow started, that commit is not the
  token's and the upload is refused; the workflow run of the newer push checks it.
- **Short-lived tokens.** The token is read once per `iac` command. A plan that outlives it
  can no longer be followed by that command; the run itself continues on the platform, and
  `iac attach <run id>` with a new token shows the result.
- **Scheduled jobs are cloud agents, not service callers.** A nightly workflow gets the
  per-caller rate limit and concurrency cap, not a service caller's quota or the
  per-workspace service pool. To put scheduled work under a quota, run it as a service
  caller with a cloud workload identity: see [`../drift-scheduler`](../drift-scheduler).

## Tested how

The workflow passes `actionlint`, and `tests/e2e/nonhuman_test.go` checks that it reads no
secret, pins every action to a commit, asks for no permission beyond `contents: read` and
`id-token: write`, and never runs a drift check on a pull request. The same test runs the
commands the workflow runs (`iac plan`, `iac drift --full`) against the local development API
with tokens shaped like GitHub's from a stand-in issuer, including a pull request's token being
refused for a drift check.

On 2026-11-26 a real GitHub Actions job ran against a deployment of each host. It used a
temporary workflow with this workflow's commands (the same install of `iac`, the same token
request), not this file's own events. It signed in with its own OIDC token and was recorded
as `cloud_agent` with plan and drift in the workspace that trusts the repository. Plans of two
units and of `--all` (four units) ran and exited 2. A plan of another workspace's unit,
`generate`, a drift check of a commit the token does not name, and a token for another
audience were each refused (exit 4). Not run yet: this file on its own `pull_request` and
default-branch events, and a drift check that succeeds from GitHub, which needs the workflow
on the default branch.

See also [docs/decisions.md](../../docs/decisions.md) and
[docs/operations.md](../../docs/operations.md#callers).
