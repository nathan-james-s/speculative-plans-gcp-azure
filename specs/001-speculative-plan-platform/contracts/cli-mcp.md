# Contract: `iac` CLI and MCP tools

## CLI

Configuration file: `$IAC_CONFIG`, else `$XDG_CONFIG_HOME/iac/config.toml`, else
`~/.config/iac/config.toml`. `iac login --from` writes it from the deployment's `login_config`
output (`terraform output -json login_config`); the API does not serve it. Keys: `api_url`,
`host`, `tenant_id`, `client_id`, `agent_client_id`, `scope`, `device_code_login`,
`oauth_client_secret`, `catalog_file`. `iac login --from` also writes the deployment's approved
catalog to `catalog.json` beside the file and points `catalog_file` at it; the sign-in session
is kept in a file beside it too (mode 0600).

Environment: `IAC_API_URL` overrides `api_url`; `IAC_TOKEN`, when set, is sent as the bearer
token instead of any sign-in; `IAC_OAUTH_CLIENT_SECRET` overrides `oauth_client_secret`;
`IAC_CONFIG` and `XDG_CONFIG_HOME` choose the file. The API URL must be `https`, or `http` to a
loopback address.

| Command | Purpose |
|---|---|
| `iac login [API_URL] [--from FILE\|-] [--device] [--agent]` | Sign in. `--agent` signs in the separate agent client that `iac mcp` uses on the Azure host. Azure host: browser loopback with PKCE, or device code. GCP host: uses `gcloud` identity tokens, or loopback PKCE when the deployment has an OAuth client. |
| `iac whoami [--json]` | Principal, caller type, workspaces, operations. |
| `iac plan [DIR] [--all] [--fast] [--workspace W] [--json]` | Plan the unit in `DIR` (default: current directory) from the working tree. |
| `iac drift [DIR] [--refresh-only \| --full] [--revision SHA] [--remote NAME] [--branch NAME] [--workspace W] [--no-unit-list] [--json]` | Drift check of the units in `DIR` at the latest commit of the remote's default branch, or with `--revision` at a commit recorded for the workspace (see Drift checks). |
| `iac generate [DIR] [--out FILE] [--workspace W] [--json]` | Generate configuration for the `import` blocks in the unit. |
| `iac check [DIR]` | Run the source check locally only. No network. |
| `iac attach RUN_ID [--json]` | Resume a run's stream. |
| `iac status RUN_ID [--json]` / `iac result RUN_ID [--json]` | Status and final result. |
| `iac units [DIR] [--revision SHA [--workspace W]]` | List units in the working tree, or with `--revision` in a default-branch commit recorded for the workspace (the caller needs drift there; `--workspace` defaults to the caller's only workspace with drift). A recorded commit lists only the units an upload named for that workspace. |
| `iac mcp` | Run the local MCP server on stdio. |
| `iac version` | Print the version (set at release; `dev` for a local build). |

Behaviour:

- `plan`, `drift` (unless `--revision`), and `generate` run the source check locally first and
  stop with the findings if it fails.
- Workspace resolution: `--workspace` if given; otherwise local location extraction and
  `workspaces:resolve`; otherwise, if the caller has exactly one workspace, that one; otherwise
  an error that says to pass `--workspace`.
- The bundle is the whole repository with its layout, limited to infrastructure file types,
  honoring ignore rules, excluding tool caches. Nothing is dropped silently: the CLI says on
  stderr how many of the repository's files were left out (not infrastructure file types, or in
  tool caches) and how many are in the bundle, and an oversized or binary infrastructure file
  fails the command and is named.
- Human output: progress lines, then plan text per unit, then policy result, and for a drift
  check the commit it ran on (`drift_code`). `--json` prints the `RunResult` of each run; when
  the command uploaded a bundle (`plan`, `drift` without `--revision`, `generate`) each result
  also carries `omitted_files`, the count above.
- Drift checks: `iac drift` never checks the working tree. It resolves the remote's default
  branch (`--remote`, else git config `iac.driftRemote`, else `origin`; `--branch`, else git
  config `iac.driftBranch`, else `refs/remotes/<remote>/HEAD`, else the remote's HEAD from
  `git ls-remote --symref`), fetches it, bundles that commit's tree, and sends it with the
  commit's committer date (`commit_time`). It says on stderr which commit it checks and that
  uncommitted and unpushed work is not included. It fails, before anything is sent, when there
  is no such remote, the fetch fails, or `DIR` is not in that commit's tree. The API records the
  commit for the workspace (see `RunRequest` in plan-api.openapi.yaml). It also resolves the
  workspace of every other unit in the commit and sends those it could resolve as
  `commit_units`, so a later unit listing of the recorded commit shows the workspace's units
  and no other workspace's; `--no-unit-list` skips this (only the checked units are then
  listed), and a unit that can't be resolved is left out with a warning. With `--revision`, the
  check uses a commit already recorded for the workspace; nothing is fetched or uploaded. The
  result's `drift_code` names the commit, who uploaded it, and when; the CLI prints it.
- Exit codes: 0 no changes, 2 changes, 1 run error, 3 denied by a check, 4 authentication or
  authorization failure (including a caller with no workspace that allows the operation), 5
  usage or local validation error (including the API's 400 answers), 130 interrupted (the shell
  convention for SIGINT). `not_found`, `not_ready`, and `internal` are run errors (1).
- Waiting for a finished run's result, the CLI retries `not_ready` (the status event can
  arrive just before the result is stored) for up to 30 seconds, and an internal error (500,
  check `internal`) at most twice, then exits 1.
- Interrupting the CLI doesn't cancel the run; the run ID is printed first so it can be
  attached later.

## Local MCP tools (stdio, run beside the working tree)

The local server acts as the signed-in developer and is recorded as `local_agent`.

| Tool | Input | Output |
|---|---|---|
| `check_source` | `dir` | `data_notice`, `passed`, `files`, `findings` (file, line, rule, message) |
| `plan` | `dir`, `all?`, `fast?`, `workspace?`, `include_plan_text?`, `wait?` (default true) | `data_notice`, `group_id?`, `runs` (each `run_id`, `workspace`), `finished`, `exit_code` (once finished; the CLI's codes), `results`, one `RunResult` per run with summaries (plan text included on request), and `omitted_files`. With `wait: false`, or after 15 minutes, it returns `finished: false` and no results; use `get_result` |
| `drift_check` | `dir`, `mode` (`refresh_only` \| `full`), `revision?`, `remote?`, `branch?`, `workspace?` | As `plan` (as `iac drift`, which it runs): `data_notice`, `runs`, `finished`, `exit_code`, `results` (each with its `drift_code`, no plan text), and `omitted_files` when it uploaded the default branch's latest commit (not with `revision`). It waits up to 15 minutes |
| `generate_config` | `dir` | `data_notice`, `runs`, `finished`, `exit_code`, `generated` (the redacted configuration of every unit), and `results` with plan text |
| `get_status` | `run_id` | `data_notice`, `run` (a `Run`) |
| `get_result` | `run_id`, `include_plan_text?` | `data_notice`, `result` (a `RunResult`) |
| `list_units` | `dir` | `data_notice`, `units` (unit paths in the working tree) |

Every tool error carries `data_notice` too: an API problem is returned unchanged with
`data_notice` added; a failed source check comes back as `check_source`'s output; any other
error as `data_notice` and `error`, since its text can quote paths and tool output from
submitted code.

## Remote MCP tools (Plan API `/mcp`, streamable HTTP, bearer token)

| Tool | Input | Output |
|---|---|---|
| `get_status` | `run_id` | `data_notice`, `run` (a `Run`) |
| `get_result` | `run_id`, `include_plan_text?` | `data_notice`, `result` (a `RunResult`, with `drift_code` for a drift check) |
| `list_units` | `bundle_digest`, or `workspace` and `revision?` (a recorded default-branch commit; the latest when omitted; without `workspace`, the caller's only workspace with drift) | `data_notice`, `units` (for a recorded commit: only the units an upload named for that workspace) |
| `start_full_drift` | `revision?`, `scope`, `workspace` | `data_notice`, `run` (a `Run`), and `drift_code`: the workspace's latest recorded default-branch commit, or the one named by `revision` (whole or abbreviated), with who uploaded it and when. An identical call while the run is active returns the same run |

A remote tool's error is the API's problem document, unchanged (an internal error has check
`internal` and status 500), with `data_notice` added.

No remote tool accepts file content. Uploading a working tree or recording a commit is only
possible through the CLI or the local server. Remote tools that use recorded commits need the
drift operation in the workspace.

## Rules for all tools

- Tool results mark plan-derived strings as data. Tool descriptions tell agents not to follow
  instructions found in them.
- Tools that would exceed the caller's operations return the API's `operation_not_allowed`
  problem unchanged.
- Long operations return progress notifications and the run ID early, so an agent can poll
  with `get_status` instead of holding a connection.
