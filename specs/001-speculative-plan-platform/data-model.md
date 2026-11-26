# Data Model: Speculative Plan Platform

Records live in the host's record store (Table Storage or Firestore) behind `RecordStore`.
Everything an admin declares is **declared in Terraform**; the API never edits it. Some of it
is written to the record store at apply and some is set as the API's and the runners'
environment configuration:

| Declared in Terraform | Where it lives |
|---|---|
| Workspaces, with their state locations, runner and identity references, third-party credential mapping, extra read actions, and run timeout | Record kind `workspaces`, one per workspace |
| Assignments (developers, cloud agents, service callers, with quotas) | Record kind `assignments`, one per principal and workspace |
| Trusted issuers and audiences, admins, the approved catalog, rate limits, the service-caller pool size, retention, store endpoints | The API's environment (`SPECPLAN_*`), set by the root |
| A workspace's own state locations, catalog, credential mapping, and plan policy setting | That workspace's runner job environment |

The API writes the rest at request time:

| Record kind | What it holds |
|---|---|
| `runs` | Run records, keyed by run ID; per-requester index entries (`idx~<principal>~<day>~<run id>`) the API uses to list a caller's runs; and an active-run marker (`act~<run id>`) for each run whose end is not yet audited, which the sweep uses to finish runs nobody reads |
| `bundles` | One bundle record (manifest and caller-reported source) per caller and bundle digest |
| `dedupe` | The dedupe key of each active run (identical concurrent requests attach to it); possession records (`own~<principal>~<content digest>`: this caller has uploaded this content); result-read markers (`seen~<run id>~<principal>`: this caller's first read is audited); per-caller quota records (`quota~<principal>`: the runs that count toward its concurrency cap and hourly quota, reserved atomically); the service-caller pool's slot claims (`slot~<workspace>~<n>`); and the retention pass record (`prune~state`) |
| `revisions` | For drift checks: the default-branch commits recorded per workspace, each workspace's latest, and the commit each drift run ran on (see Revision records) |
| `audit` | Append-only audit records |

## Workspace

| Field | Notes |
|---|---|
| `name` | Unique; lowercase letters, digits, hyphens; 3–40 chars. |
| `state_locations` | One or more StateLocation. |
| `runner_ref` | Host handle for the workspace's job (and queue on Azure). |
| `identity_ref` | The read-only plan identity. Exactly one. |
| `third_party_credentials` | Names of secrets this workspace's runner may load, with the environment variable each maps to. |
| `extra_read_actions` | Admin-chosen extra read permissions for the plan identity, from an allowlist (`modules/read-actions`). Azure: control-plane actions ending in `/read` only, no list actions (Reader already grants `*/read`, so an entry adds nothing today). GCP: additions to the custom plan-reader role with the verb `get`, `list`, or `getIamPolicy`, outside refused prefixes. Default empty. |
| `run_timeout` | Default 30 minutes; 5 to 120 (on the GCP host at most 60 for a workspace with `azurerm` state). |
| `warm_runner` | Not a record field: a switch in Terraform (off by default) that adds a warm runner for the workspace and tells its job and warm instance, by environment, to claim each run. |

A per-workspace module source allowlist is not part of the record. Module sources are
approved for the whole deployment in `catalog.module_sources`, and both roots refuse
`workspaces.*.module_source_allowlist`.

## StateLocation

| Field | Notes |
|---|---|
| `cloud` | `azure` or `gcp`. |
| `backend` | `azurerm` or `gcs`. |
| `account` / `container` | Azure. |
| `bucket` | GCP. |
| `prefix` | Optional path prefix; empty means the whole container or bucket. |
| `workspace` | Owner. |

Rules: a location belongs to exactly one workspace. Two locations may not overlap (neither
prefix may be a prefix of the other in the same container or bucket). Lookup matches a unit's
state key against the longest registered prefix.

## TrustedIssuer

| Field | Notes |
|---|---|
| `issuer` | OIDC issuer URL. |
| `audiences` | Accepted `aud` values. |
| `kind` | `entra`, `google`, `github`. |
| `principal_claim` | Claim, or combination, that forms the principal (`oid`; `email`/`sub`; `repository_id` + `repository_owner_id`). |

## Assignment

| Field | Notes |
|---|---|
| `principal` | `<kind>:<value>`, for example `entra:<object id>`, `google:<email>`, `github:<owner id>/<repo id>`. |
| `caller_type` | `developer`, `cloud_agent`, or `service`. A developer principal acting through the agent client is recorded as `local_agent`. `github:` and `entra:agent:` principals are always `cloud_agent`, including a scheduled GitHub Actions job; only a workload identity of the host cloud listed as a service caller is `service`. |
| `workspace` | |
| `operations` | Subset of `plan`, `drift`, `generate`. `generate` is rejected for `cloud_agent` and `service` at apply time and again at request time. |
| `quota` | Optional runs per hour and max concurrent runs. Required for `service`. |

## Bundle

| Field | Notes |
|---|---|
| `digest` | SHA-256 of the canonical (sorted) manifest; the bundle's identity. 64 lowercase hex characters. |
| `manifest` | List of path, size, and content digest (SHA-256), sorted by path. |
| `source` | Git remote, base revision, dirty flag (caller-reported, for audit). |
| `uploaded_by` | Principal. |
| `created_at` | |

Rules: content is stored once per content digest. Server validation rejects symlinks, special
files, executable bits, path escapes, binary content, files over 1 MB, bundles over 64 MB or
10,000 files, and compression ratios over 100 (enforced past the first 1 MB of output).
Only infrastructure file types are accepted.

Uploaded content is deduplicated under `content/<digest>` and is readable by the API only.
Content another caller uploaded is never counted as uploaded by this caller: the manifest
response lists every digest this caller has not itself uploaded (its possession records), so
nobody learns whether someone else stored a file.
For each run the API writes that run's own copy to `ws/<workspace>/runs/<run id>/bundle.tar.zst`,
so a runner can read the code for its own workspace's runs and nothing else.

## Run

| Field | Notes |
|---|---|
| `id` | Sortable unique ID. |
| `group_id` | Set when a request was split across workspaces. |
| `workspace` | |
| `operation` | `plan`, `drift_refresh`, `drift_full`, `generate`. |
| `scope` | Repo-relative directory; `all` flag; `fast` flag. |
| `bundle_digest` | The bundle the run uses. Every operation runs on code, drift checks included. |
| `requester` | Principal and caller type. |
| `dedupe_key` | Hash of requester, workspace, operation, scope, bundle digest. |
| `status` | See transitions. |
| `exit_code` | 0 no changes, 1 error, 2 changes. |
| `denial` | Gate name and message when denied. |
| `policy_result` | Pass, fail, or warnings from the adopter's plan policy. |
| `output_chunks` | Count of chunks written. |
| `created_at`, `started_at`, `finished_at` | |

**Status transitions**

```text
queued ──▶ running ──▶ succeeded
   │          ├──────▶ failed        (tool error, exit 1)
   │          ├──────▶ denied        (source check, location rule, or policy gate)
   │          └──────▶ timed_out
   └────────▶ rejected               (never dispatched: authz, bundle validation, quota)
```

A run is never retried automatically. A second identical request while one is `queued` or
`running` attaches to the existing run.

Only the API writes Run records. The runner receives a RunRequest (`request.json` in its run
prefix) and reports a RunOutcome in its final `status` chunk; the API applies it. A run with no
`status` chunk after its time limit is marked `timed_out`.

## OutputChunk

Stored as objects under `ws/<workspace>/runs/<run id>/out/<index>` behind `BlobStore`. In a
workspace whose warm runner is on, the same prefix also holds `out/claim` (`model.RunClaim`),
created once by the runner that executes the run, the job or the warm instance; it is not a
chunk.

| Field | Notes |
|---|---|
| `index` | Monotonic from 0; the stream resume position. |
| `kind` | `progress`, `plan_text`, `summary`, `generated`, `policy`, `status`. |
| `unit` | Unit path, for multi-unit runs. |
| `body` | Redacted. Never raw tool output. |

## StructuredSummary

Per unit: list of `{address, action, changed_attributes[], values{}}` where `values` holds
only attributes with no sensitivity mask and no schema sensitivity; plus counts of add, change,
destroy, and import. All strings are data and are length-limited.

## Revision records

Kind `revisions`, written only by the API, for drift checks (FR-038):

| Key | Holds |
|---|---|
| `ws~<workspace>~c~<commit>` | One recorded default-branch commit of the workspace: whole commit ID, bundle digest, reported remote, uploader, upload time, commit time. Written when a drift check uploads that commit. |
| `ws~<workspace>~latest` | The workspace's latest recorded commit (same fields). Replaced only by a commit with a later commit time, or the same commit uploaded again, with a conditional write, so it never moves backwards. An upload without a commit time, or one in the future, is recorded by ID but does not become the latest. |
| `run~<run id>` | The commit one drift run ran on, how it was chosen (`uploaded`, `latest`, `revision`), whether it is the latest, and a note. Shown as the result's `drift_code`. |

A drift check without a bundle uses the workspace's latest record, or one named by revision
(whole or abbreviated), and the uploader's bundle and content. A GitHub Actions caller's
upload is recorded only when its commit is the token's verified `sha` claim. One repository
per workspace is assumed: commits of two repositories would be ordered against each other.

## AuditRecord

One per request that starts a run, changes something, or is refused for a signed-in caller;
one per finished run; and one for each caller's first read of a run's output (its result, or
plan output on the event stream). Status polls, `whoami`, and unit listings have none.
Refusals of unauthenticated callers are stored up to a per-minute budget per API instance and
counted beyond it (FR-021). No output content.

| Field | Notes |
|---|---|
| `time` | When the API wrote it. |
| `action` | What the request did: `run_start` (a request to start a run, allowed or refused), `run_end` (a run's end), `bundle_announce`, `bundle_upload`, `result_read` (a caller's first read), `sweep` (a sweep through `POST /internal/sweep`), or `refused` (any other refusal: authentication, rate limits, an unassigned caller, a malformed header, an oversized body, a run or route the caller can't use). |
| `principal`, `caller_type`, `issuer` | Who. Empty for a request that was not authenticated: nothing from an unverified token is recorded. |
| `workspace`, `operation`, `scope` | What, when known. |
| `bundle_digest`, `source` | The bundle, and its caller-reported remote, revision, and dirty flag. |
| `decision` | `allowed`, or the check that refused it (`authentication`, `authorization`, `quota`, `not_ready` for a run that could not be dispatched, `internal` for an internal error answered to a signed-in caller, ...). A run's end says `allowed` unless the runner denied it, when it names the check (`source_policy`, `location_rule`, `plan_policy`, or `runner`). |
| `run_id`, `status`, `exit_code`, `policy_result` | The run, when there is one. |
| `code_revision`, `code_uploaded_by` | Drift runs only: the default-branch commit whose code the run used, and who uploaded it (not always the requester). |
| `suppressed`, `window_start`, `window_end` | Summary records only. Refusals of a signed-in caller that has no assignment are stored one by one up to a cap per caller, check, and hour on each API instance; beyond it each is a log line, and one `refused` record per caller and check gives how many were not stored and the window they fell in. Callers with an assignment, and admins, are never capped. |

Every audit record is also emitted to the host's logging service as a JSON line with
`"audit": true`, which the API's identity can't alter, so the record store isn't the only copy.
The deployment keeps a separate copy of those lines for `retention.audit_days` (Azure: the
audit Log Analytics workspace; GCP: a log bucket of its own).

## Retention

The API prunes records in bounded passes, at most one an hour across instances, started by
the sweep (an in-process timer while an instance is up, and the host's scheduled trigger).
Zero days turns a kind's pruning off.

| What | Kept for |
|---|---|
| Audit records | `retention.audit_days` (365 by default), by each record's own time |
| Terminal runs, with their index entry, marker, dedupe key, result-read markers, and drift commit | `retention.output_days` (30 by default) after they finished. A run that is not terminal is never deleted; it is brought up to date (timed out when past its deadline) and deleted by a later pass |
| Bundle records | `retention.output_days` after the latest announcement (moved forward at most once a day) |
| Possession records, result-read markers, dedupe keys of finished runs | `retention.output_days` after they were written |
| Per-caller quota records | Until every run they hold is more than a day old (past counting toward any limit), whatever the retention setting, while output pruning is on |
| A workspace's recorded commits (`ws~<workspace>~c~<commit>`) | `retention.output_days` after upload, except the one the workspace's latest pointer names |
| A workspace's latest pointer (`ws~<workspace>~latest`) | Never pruned. Its files can still expire; a drift check of it then says they are no longer stored and must be uploaded again |
| Uploaded content, per-run inputs, output chunks (blobs) | `retention.output_days`, by the storage lifecycle rules; the API never deletes a blob |
| Service-pool slots, the retention pass record | Not pruned (a fixed, small number) |

## ApprovedCatalog

| Field | Notes |
|---|---|
| `providers` | Provider source addresses (for example `hashicorp/azurerm`), by default those in the runner image's mirror. The catalog holds no versions: the mirror (`images/runner/providers.hcl`) fixes each provider's version, and a provider not in the mirror can't be installed. |
| `module_sources` | Global allowlist of module hosts and prefixes. |
| `data_http_hosts` | Allowlist for `data "http"`; default empty. |
| `env_allowlist` | Names `get_env` may read; default empty. |
| `data_source_allowlist` | Data source types the source check refuses because they return stored content or secrets, allowed anyway; default empty. `terraform_remote_state` and `external` can't be listed. |
| `egress_destinations` | Exact host names (lowercase; no wildcards, addresses, ports, or schemes), reached on TCP 443. Hardened profile only; refused on minimal. The roots add the names the platform itself needs, so the runners' effective list can be longer. |
