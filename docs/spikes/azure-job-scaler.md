# Spike: event-driven Container Apps job with a managed-identity queue scaler

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Research: [compute and dispatch on Azure](../../specs/001-speculative-plan-platform/research.md#r16-compute-and-dispatch). Run on 2026-11-18 in a fresh subscription, region
`eastus2`, with OpenTofu 1.13.9 and `azurerm` 5.14.0. Everything below was created by
Terraform; nothing was set in the portal.

## What ran

One root with: a storage account (account keys off), a queue, a user-assigned managed
identity, a Consumption-only Container Apps environment, and an `azurerm_container_app_job`
with:

- `event_trigger_config`: `parallelism = 1`, `replica_completion_count = 1`, scale rule
  `azure-queue` with `queueLength = "1"`, `min_executions = 0`, `max_executions = 10`,
  polling every 10 s, and `identity_id` set to the managed identity;
- `replica_retry_limit = 0`;
- a container (the public `azure-cli` image) that signs in with the managed identity,
  receives one message, deletes it, prints it, and then **exits 3 on purpose**, so that a
  retry would show up.

## Results

1. **`azurerm_container_app_job` exposes the scale rule's identity.** `rules.identity_id`
   exists in `azurerm` 5.14.0 and is applied: an ARM read of the job (API version
   `2025-01-01`; `2024-03-01` doesn't return the field) shows the rule's `identity` as the
   managed identity's resource ID, with no `auth` secret. **`azapi` is not needed.**

2. **The scaler needs Storage Queue Data Reader, not just Message Processor.** With only
   Storage Queue Data Message Processor on the queue, three messages sat in the queue for
   3.5 minutes with no execution. The environment's system log showed `KEDAScalerFailed`
   every poll:

   ```text
   GET https://<account>.queue.core.windows.net/dispatch-ws1
   RESPONSE 403: AuthorizationPermissionMismatch
   ```

   That is the scaler reading the queue's properties (approximate message count). About
   40 s after Storage Queue Data Reader was added on the same queue, three executions
   started. The fix is in Terraform (spike root re-applied with both roles).

3. **One execution per message, no retry.** Three messages started three executions, each
   with one container start; each container received a different message (`run-1`,
   `run-2`, and the third's console lines never reached Log Analytics, though its message
   was consumed). Each exited 3, and the system log recorded `BackoffLimitExceeded` once
   per execution: the job was marked failed without another attempt. The queue was empty
   afterwards, and no further executions started.

   One execution logged `ContainerTerminated … reason 'StartupInterruption'` *before* its
   container had started, then pulled the image and started once. This is the platform
   restarting a container that never ran, not a retry of user code. Because the runner
   deletes its message before doing anything (`internal/cloud/azure.ClaimRun`), even a
   restart after start could not run the same dispatch twice: the second start finds no
   message and exits.

4. **Latency.** With a 10 s polling interval, a fourth message enqueued at 03:47:45 had an
   execution created by 03:47:47 (about 2 s) and its container started at 03:48:39, about
   54 s after the message. The platform scheduling a replica and pulling the image (a
   154 MB image pulled in 4.5 s in another execution) account for that gap, so the runner
   image should be kept small. The 60 s first-progress goal is tight on Azure. (SC-002 has
   since been reworded: the 60 s now applies to the runner's first line only with the optional
   warm runner on.)

## Decision

- Use `azurerm_container_app_job` directly; no `azapi`.
- Each workspace identity gets **Storage Queue Data Message Processor and Storage Queue
  Data Reader** on its own queue only (`modules/azure-workspace`): Reader for the scaler,
  Message Processor for the runner to receive and delete its message.
- `replica_retry_limit = 0`, `queueLength = 1`, and the runner deletes the message before
  starting work. Together these give at most one run per dispatch.
- Default polling interval 15 s (a balance between start time and queue transactions).

No contradiction with research.md's Azure compute and dispatch decision; the Reader role is an addition to it.

## Also found

- **One Container Apps environment per subscription**, in total, on this subscription
  (`MaxNumberOfGlobalEnvironmentsInSubExceeded`). Spikes had to share one environment.
- Creating the environment took 17 min 31 s; destroying one took 24 min 10 s.

## Cleanup

The root was destroyed after the spike was recorded.
