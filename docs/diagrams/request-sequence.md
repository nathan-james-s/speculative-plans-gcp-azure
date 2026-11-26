# One plan, from `iac plan` to the exit code

This is the path of a single-unit `iac plan` as the code at this commit runs it. The run ID
is printed as soon as the run exists, so an interrupted CLI can `iac attach` later.

```mermaid
sequenceDiagram
    autonumber
    actor Dev as Developer
    participant CLI as iac CLI
    participant API as Plan API
    participant Rec as Record store
    participant Blob as Platform blobs
    participant Disp as Dispatch
    participant Run as Workspace runner
    participant State as State storage

    Dev->>CLI: iac plan in a unit directory
    CLI->>CLI: bundle the working tree, run the source check locally
    CLI->>CLI: find the unit's state location
    CLI->>API: POST /v1/workspaces:resolve
    API->>Rec: look up the registered location
    API-->>CLI: workspace, or not_onboarded or not_assigned
    opt the units have Terragrunt dependencies
        CLI->>API: POST /v1/workspaces:resolve for the dependency targets
        CLI->>CLI: deny a cross-workspace dependency without mock outputs
    end
    CLI->>API: POST /v1/bundles with the manifest
    API-->>CLI: which files the server has not seen
    CLI->>API: PUT /v1/bundles/DIGEST/content with the missing files
    CLI->>API: POST /v1/runs
    API->>API: authenticate, authorize caller x workspace x operation, rate limit, dedupe
    API->>Rec: write run record and audit record
    API->>Blob: write ws/NAME/runs/ID/request.json and bundle.tar.zst
    API->>Disp: dispatch run ID to the workspace
    API-->>CLI: run ID
    CLI->>API: GET /v1/runs/ID/events, server-sent events
    Disp->>Run: start one execution
    Run->>Blob: read request.json and bundle.tar.zst
    Run->>Run: gates, see runner-gates.md
    Run->>State: read state, never lock or write
    loop while the plan runs
        Run->>Blob: create out/N progress chunk
        API->>Blob: read the next chunk
        API-->>CLI: progress event, addresses and counts only
    end
    Run->>Blob: create plan_text, summary, policy chunks, then the status chunk
    Run->>Run: exit, filesystem and plan file discarded
    API->>Rec: apply the status chunk to the run record, write audit record
    API-->>CLI: remaining events, then end of stream
    CLI->>API: GET /v1/runs/ID/result
    API-->>CLI: redacted plan text, structured summary, policy result
    CLI-->>Dev: output and exit code 0, 1, 2, 3, 4 or 5
```

Notes:

- When a unit's location cannot be resolved, the CLI falls back to `--workspace`, or
  to the caller's only workspace that allows `plan`. The workspace is a claim either way; the
  runner checks the real location against its own workspace before planning.
- The runner never writes the run record. It reports only through its final `status`
  chunk. A run with no `status` chunk when its time limit passes is marked `timed_out` by
  the API.
- If the connection drops, the CLI reconnects with `Last-Event-ID` and gets the remaining
  chunks with no gap and no repeat.
- Measured from `run … started` to the first progress line: about 35 s on Azure and 30 to
  110 s on GCP, almost all of it the runner job starting. See [../cost.md](../cost.md) and
  the spike records in [../spikes/](../spikes/).
