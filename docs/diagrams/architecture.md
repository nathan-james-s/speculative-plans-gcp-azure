# Architecture

This page is for a newcomer who wants the whole platform in one picture; the terms are in the
[glossary](../glossary.md). It shows what runs where, and which identity can reach what. Solid arrows are calls; the labels say
what each identity may do. The same Go code runs on both hosts; only the cloud services
behind it change.

```mermaid
flowchart LR
    subgraph callers["Callers: hold only an API token"]
        dev["Developer<br/>iac CLI"]
        agent["Local AI agent<br/>iac mcp"]
        cloud["Cloud agent or<br/>service caller"]
    end

    subgraph platform["Platform: one subscription or project"]
        api["Plan API<br/>REST and /mcp<br/>scale to zero"]
        records[("Record store<br/>workspaces, assignments,<br/>runs, audit")]
        blobs[("Platform blob storage<br/>content/ = API only<br/>ws/NAME/runs/ID/")]
        dispatch["Dispatch<br/>Azure: one queue per workspace<br/>GCP: job execution"]
        secrets[("Secret store<br/>third-party credentials")]
        logs[("Host logging<br/>audit lines, access logs")]
        subgraph wsA["Workspace A"]
            runnerA["Runner job A<br/>read-only identity A"]
        end
        subgraph wsB["Workspace B"]
            runnerB["Runner job B<br/>read-only identity B"]
        end
    end

    subgraph adopter["Adopter-owned"]
        stateA[("State for A")]
        stateB[("State for B")]
        infra["Live cloud resources"]
    end

    dev -->|"bearer token"| api
    agent -->|"bearer token"| api
    cloud -->|"bearer token"| api
    api -->|"read and write"| records
    api -->|"read and write"| blobs
    api -->|"start a run"| dispatch
    api -->|"audit lines"| logs
    dispatch --> runnerA
    dispatch --> runnerB
    runnerA -->|"read ws/A only,<br/>create out/ chunks only"| blobs
    runnerB -->|"read ws/B only,<br/>create out/ chunks only"| blobs
    runnerA -->|"read own secrets"| secrets
    runnerA -->|"read only, no lock"| stateA
    runnerB -->|"read only, no lock"| stateB
    runnerA -->|"control-plane reads"| infra
    runnerB -->|"control-plane reads"| infra
```

Not shown, because there is no such path:

- No caller identity holds any role on the record store, blob storage, queues, secrets, or
  state.
- No runner identity holds any role on the record store, on `content/`, or on another
  workspace's prefix, state, or secrets.
- The API has no role on state or on the secret store.

| Piece | Azure host | GCP host |
|---|---|---|
| Plan API | Container App, 0 to `api_max_instances` replicas | Cloud Run service, 0 to `api_max_instances` instances |
| Runner | Event-driven Container Apps job per workspace | Cloud Run job per workspace |
| Dispatch | Storage Queue per workspace; the job's scaler starts one execution per message | The API runs the job with one environment override, the run ID |
| Records | Table Storage | Firestore (Native mode) |
| Blobs | Blob Storage container `platform` | Cloud Storage bucket `<name>-platform-<hex>` |
| Secrets | Key Vault, role-based | Secret Manager |
| Workspace identity | User-assigned managed identity | Service account |
| Runner egress, minimal profile | Not restricted | Google APIs only, through a VPC firewall |
| Optional `image_mirror` | Container registry with artifact cache rules | Artifact Registry remote repositories |

Callers reach the Plan API over REST, which the CLI uses, or over MCP at `/mcp`, with the same
token checks. The remote tools follow runs (status, results, unit lists) and one,
`start_full_drift`, starts a full drift check of a commit already recorded for the workspace;
none accepts code. See [../mcp.md](../mcp.md). Only the CLI and the local MCP server (`iac mcp`)
upload code.

See [request-sequence.md](request-sequence.md) for one plan from start to finish and
[runner-gates.md](runner-gates.md) for the order of checks inside a runner.
