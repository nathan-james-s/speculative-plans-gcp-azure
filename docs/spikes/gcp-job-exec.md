# Spike: per-job executor role and zero retries on Cloud Run jobs

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-17 (UTC 2026-11-18). Project: a fresh, organization-less GCP project, region
`us-central1`. Tools: OpenTofu 1.13.9, `hashicorp/google` provider 7.46.2, Run Admin API v2
over REST.

Research items tested: [compute and dispatch on GCP](../../specs/001-speculative-plan-platform/research.md#r21-compute-and-dispatch) (direct job execution with per-execution overrides, granted per
job; `maxRetries = 0`).

## What was run

All resources were created by one OpenTofu root (no console or `gcloud` writes):

- `run.googleapis.com` enabled.
- Two Cloud Run jobs, `<spike>-a` and `<spike>-b`, image
  `us-docker.pkg.dev/cloudrun/container/job:latest`, `task_count = 1`, `max_retries = 0`,
  `timeout = 300s`, a dedicated runner service account, and a default
  `SPECPLAN_RUN_ID=unset` environment variable.
- A dispatcher service account holding `roles/run.jobsExecutorWithOverrides` through a
  `google_cloud_run_v2_job_iam_member` on job `a` only. It has no project role.
- The deployer was given `roles/iam.serviceAccountTokenCreator` on the dispatcher so the
  calls below could be made as the dispatcher.

Then, with an access token for the dispatcher, each Run Admin API call below was made against
`projects/<p>/locations/us-central1/jobs/...`.

## Results (measured)

| Call as the dispatcher | Result |
|---|---|
| `POST jobs/a:run` with `containerOverrides[0].env = [SPECPLAN_RUN_ID=run-001]` | **200**, execution created; the execution's template shows `SPECPLAN_RUN_ID=run-001` |
| `POST jobs/b:run` (no grant on b) | **403** `run.jobs.run denied` |
| `run` with `containerOverrides[0].image` | **400** unknown field: image can't be overridden |
| `run` with `containerOverrides[0].command` | **400** unknown field: command can't be overridden |
| `run` with `overrides.maxRetries` | **400** unknown field: retries can't be overridden |
| `run` with `containerOverrides[0].args = ["--evil"]` | **200**: **args can be overridden** |
| `run` with `overrides.taskCount = 5` | **200**: 5 tasks ran in parallel |
| `run` with `overrides.timeout = 86400s` | **200**: execution timeout became 24 h |
| `run` with env `SPECPLAN_WORKSPACE=other` | **200**: **any env var can be added or replaced** |
| `GET jobs/a`, `GET jobs/a/executions`, `GET jobs` | **403** (no `run.jobs.get`, `run.executions.list`, `run.jobs.list`) |
| `PATCH jobs/a` (change image) | **403** `run.jobs.update denied` |
| `DELETE jobs/a` | **403** `run.jobs.delete denied` |

- The dispatcher did **not** need `iam.serviceAccounts.actAs` on the job's runner service
  account to run the job, with or without overrides.
- Zero retries: an execution with `FAIL_RATE=1` (the sample image exits 1) ended with
  `failedCount = 1`, `retriedCount` unset, and the task's `lastAttemptResult.exitCode = 1`.
  One attempt only.
- Start latency for the sample image: execution created to task started about 8–10 s;
  completion 14–17 s after start for a trivial task.
- The `run` call returns a long-running operation as soon as the execution resource exists,
  so a dispatcher can return after "the host accepted the request" without waiting for the
  run.
- Enabling `run.googleapis.com` on a fresh project also created the Compute Engine default
  service account `<number>-compute@developer.gserviceaccount.com` **with `roles/editor` on
  the project** (the automatic grant applies because there is no organization policy to stop
  it).
- IAM propagation: the first impersonation attempt, a few seconds after the grant, failed
  with `iam.serviceAccounts.getAccessToken` denied; it worked about a minute later.

## Decision

- The GCP compute and dispatch decision holds: a per-job `roles/run.jobsExecutorWithOverrides` grant works, is limited to that
  job, and can't read, change, or delete the job. `max_retries = 0` gives exactly one attempt.
  The GCP host dispatches with `RunJob` and an env override carrying `SPECPLAN_RUN_ID`.
- The overrides can't change the image, command, or retry count, but **can change args, any
  environment variable, the task count, and the timeout**. Only the Plan API's identity holds
  this role, so this is an insider/compromised-API risk, not a caller risk. Consequences:
  - The runner must take its workspace and store endpoints from configuration it can
    trust no more than the API, and must rely on IAM, not env, for isolation. It already
    does: a runner whose env names another workspace can still only read its own
    workspace's prefix and state, so a forged `SPECPLAN_WORKSPACE` fails closed.
  - The runner should ignore container args, and refuse to run when
    `CLOUD_RUN_TASK_COUNT` is not `1` (or exit 0 on any `CLOUD_RUN_TASK_INDEX` other than
    0), so a task-count override can't start parallel copies of one run.
  - The run time limit must be enforced by the runner and the API, not only by the job's
    timeout, because the API can raise it per execution.
  - The GCP dispatcher sends only the `SPECPLAN_RUN_ID` env override.
- The platform module deprivileges the default compute service account (removes its
  automatic `roles/editor`), and no platform resource runs as it. It does so with
  `google_project_iam_member_remove`; the first choice,
  `google_project_default_service_accounts` (`action = "DEPRIVILEGE"`), was replaced because
  it found no account to deprivilege in a real project (`modules/gcp-platform/main.tf`).

Spike resources were destroyed with `tofu destroy`.
