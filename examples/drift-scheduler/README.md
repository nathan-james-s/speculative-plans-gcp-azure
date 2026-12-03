# A scheduled drift check as a service caller

`drift-scheduler` is a small program for a scheduled job (a Container Apps job, a Cloud Run
job, a cron job on a VM) that checks a workspace for drift **without a checkout** of the
repository. It starts a full drift check of the workspace's latest recorded default-branch
commit through the Plan API, waits for it, and prints the result: the commit, who uploaded it
and when, and each resource that drifted.

It stores no secret. It gets a short-lived token from the workload identity of the cloud it
runs in, and a new one every few minutes.

This example is for someone who already has a deployment
([docs/deploy-azure.md](../../docs/deploy-azure.md) or
[docs/deploy-gcp.md](../../docs/deploy-gcp.md)) with a workspace. A **service caller** is a
non-human identity that the deployment's `service_callers` variable lets call the Plan API,
under a quota; **drift** is a difference between live infrastructure and the code. The
caller types and the recorded commit are explained in
[docs/operations.md](../../docs/operations.md#callers).

## How it fits

A drift check runs on code, and on a commit of the default branch. Someone with a checkout
records that commit for the workspace: `iac drift` does it, from a developer's machine or a
workflow on the default branch ([`../github-cloud-agent`](../github-cloud-agent)). This
program then checks the latest recorded commit, or one named with `-revision`, with nothing to
upload. If nothing is recorded yet, the API says so and asks for an upload first.

The equivalent request, for any other client:

```bash
curl -fsS -X POST "$SPECPLAN_API_URL/v1/runs" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"operation":"drift_full","scope":"live/network","targets":[{"unit":"live/network","workspace":"payments-dev"}]}'
```

or the remote MCP tool `start_full_drift` on `$SPECPLAN_API_URL/mcp` with the arguments
`{"scope": "live/network", "workspace": "payments-dev"}`, then `get_status` and `get_result`.

## Declare the caller

Give the job's identity an assignment with `drift` in the workspace and a quota, in
`service_callers`, and apply:

```hcl
# Azure host: the object ID of the job's managed identity.
service_callers = [
  { principal = "entra:<object id>", workspace = "payments-dev", operations = ["drift"], runs_per_hour = 12, max_concurrent = 2 },
]

# GCP host: the job's service account.
service_callers = [
  { principal = "google:<service account email>", workspace = "payments-dev", operations = ["drift"], runs_per_hour = 12, max_concurrent = 2 },
]
```

A service caller is limited by its own `runs_per_hour` and `max_concurrent`, and all service
callers of a workspace share `rate_limits.service_max_concurrent_per_workspace` run slots, so
scheduled work can't take the runner from interactive plans. Past either limit a request is
refused with check `quota` (exit code 3); try again on the next schedule. Service callers can
plan and check drift, never `generate`.

## Run it

```bash
# in the root of this repository
go build -o drift-scheduler ./examples/drift-scheduler

# Azure: a managed identity of a Container Apps job, App Service, or VM.
SPECPLAN_API_URL=https://<api host> SPECPLAN_TOKEN_SOURCE=azure \
SPECPLAN_AUDIENCE=api://<API client id> \
  ./drift-scheduler -workspace payments-dev -scope live/network

# GCP: the service account of a Cloud Run job, a VM, or a GKE workload.
SPECPLAN_API_URL=https://<api host> SPECPLAN_TOKEN_SOURCE=gcp \
  ./drift-scheduler -workspace payments-dev -scope live/network
```

| Flag | Environment | Meaning |
|---|---|---|
| `-api` | `SPECPLAN_API_URL` | The Plan API's URL (`api_url` output). Must be `https`; `http` is accepted only for a loopback address, for local tests. |
| `-workspace` | `SPECPLAN_WORKSPACE` | The workspace to check. |
| `-scope` | `SPECPLAN_SCOPE` | Repository-relative directory of the unit to check. |
| `-revision` | | A recorded commit, whole or abbreviated. Default: the latest recorded. |
| `-token-source` | `SPECPLAN_TOKEN_SOURCE` | `azure` (managed identity), `gcp` (metadata server), or `env` (`SPECPLAN_TOKEN`, for local tests only). |
| `-audience` | `SPECPLAN_AUDIENCE` | Azure: `api://<API client id>`. GCP: the API URL, which is the default. |
| `-client-id` | `SPECPLAN_IDENTITY_CLIENT_ID` | Azure: the client ID of a user-assigned managed identity, when the job has more than one. |
| `-poll`, `-timeout` | | How often to check the run (10s) and how long to wait (45m). |
| `-json` | | Print the run's whole result as JSON. |

Exit codes are `iac`'s: 0 no drift, 2 drift, 1 error, 3 refused (a check or a quota), 4 not
authorized, 5 usage. Run one job per unit to check several.

Everything in a result comes from plan data, and the program prints it as data: control
characters are removed, and nothing in it is acted on. Treat it the same way in anything that
reads this program's output.

## Tested how

`tests/e2e/nonhuman_test.go` builds this program and runs it as a service caller against the
local development API, with a token from a stand-in Entra issuer (`-token-source env`): it is
told to upload first while nothing is recorded, then reports the recorded commit and its
uploader, finds a drift, and is refused past its hourly quota.

On 2026-11-26 both cloud token sources ran against real deployments: `azure` on a VM with a
user-assigned managed identity, and `gcp` in a Cloud Run job with its own service account,
each declared in `service_callers` with `drift` and an hourly quota of 2 for the test. On each
host the first two checks of the workspace's latest recorded commit, with no checkout,
exited 0 and named the commit and its uploader; the third within the hour was refused with
check `quota` (exit 3), and an interactive plan started straight after ran as usual. The
audit recorded the caller as `service`. The `max_concurrent` cap was not reached in that
test.

## Locally

Against the development API (`make dev-sample`, which accepts development tokens), after
recording a commit with `iac drift` from a clone of the sample (the
[README's local walk-through](../../README.md#try-it-locally-in-five-minutes) sets both up;
run `iac drift` there in `live/network`):

```bash
SPECPLAN_TOKEN=entra:dev-alice ./drift-scheduler -api http://127.0.0.1:8080 \
  -token-source env -workspace payments-dev -scope live/network
```

`entra:dev-alice` is a development token for the sample's developer, who has `drift` in
`payments-dev` (`examples/sample-estate/local/seed.json`); add a service caller with a quota
there to try the quota.
