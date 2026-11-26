# Contract: Cloud Interfaces

The core depends only on these five interfaces. Each has an Azure, a GCP, and an in-memory
implementation, and all three must pass the same contract test suite in
`internal/cloud/iface` (`contracttest`). The signatures below are the ones in
`internal/cloud/iface/iface.go`; responsibilities may not move across the boundary.

```go
// Dispatcher starts exactly one runner execution for a run in a workspace. It
// starts at most one execution per call. It may retry only a refusal the host
// guarantees created no execution (such as GCP's ResourceExhausted quota
// refusal), and it returns only after the host has accepted the request.
//
// When the workspace has a warm runner, that runner may execute the run instead:
// on Azure it competes with the job for the same queue message; on GCP Dispatch
// also offers the run to it after the host has accepted the execution. The offer
// is best effort and never makes Dispatch fail. Either way each runner claims the
// run by creating model.ClaimKey with ifAbsent before reading anything else, and
// only the runner whose create succeeded executes it.
//
// An error from Dispatch wraps ErrNotStarted only when the dispatcher is
// certain that no runner execution was started and none will be: the request
// was never sent (invalid input, no credential), or the host answered it with
// a refusal that creates nothing (for example a missing queue or job, a denied
// permission, or a quota refusal). Any other error, such as a timeout, a
// dropped connection, or a server error, may have followed a request the host
// accepted, and must not wrap ErrNotStarted. The caller may treat a run whose
// dispatch failed with ErrNotStarted as never started; after any other error
// its runner may still report.
type Dispatcher interface {
    Dispatch(ctx context.Context, workspace, runID string) error // ErrNotStarted
}

// Record is one stored document and the version to use for a conditional update.
type Record struct {
    Key     string
    Version string
    Data    []byte
}

// Precondition makes a Put conditional; the zero value is unconditional.
type Precondition struct {
    MustNotExist bool   // succeed only if the key is absent
    IfVersion    string // succeed only if the stored version matches
}

// RecordStore holds workspaces, assignments, runs, bundles, dedupe and possession records,
// revisions, and audit records. Kinds: "workspaces", "assignments", "runs", "dedupe",
// "bundles", "revisions", "audit".
type RecordStore interface {
    Get(ctx context.Context, kind, key string) (Record, error)                                 // ErrNotFound
    Put(ctx context.Context, kind, key string, data []byte, cond Precondition) (version string, err error) // ErrConflict
    Query(ctx context.Context, kind, keyPrefix string) ([]Record, error)                       // key order
    Append(ctx context.Context, kind string, data []byte) (key string, err error)              // insert-only
    // Delete removes a record; with IfVersion it is atomic (ErrConflict when the version
    // differs or the record is gone). Without a precondition an absent key succeeds.
    // MustNotExist is refused. Only the API deletes: retention, and its own markers.
    Delete(ctx context.Context, kind, key string, cond Precondition) error
    // Scan returns at most limit records of a kind in key order, strictly after `after`
    // (from the start when empty), so a walk continues page by page without repeating or
    // skipping a record that exists throughout. Retention walks kinds with it.
    Scan(ctx context.Context, kind, after string, limit int) ([]Record, error)
}

// BlobStore holds bundle content and output chunks.
type BlobStore interface {
    Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error // ErrExists
    Get(ctx context.Context, key string) (io.ReadCloser, error)            // ErrNotFound
    Exists(ctx context.Context, key string) (bool, error)
    List(ctx context.Context, prefix string, after string) ([]string, error)
}

// SecretStore reads a workspace's third-party credentials.
type SecretStore interface {
    Get(ctx context.Context, name string) ([]byte, error)
}

// RunnerIdentity prepares tool credentials for each state cloud. It never returns secret
// material to the caller; it writes files and returns environment variables for the tools.
type RunnerIdentity interface {
    PrepareAzure(ctx context.Context, dir string) (env map[string]string, err error)
    PrepareGCP(ctx context.Context, dir string) (env map[string]string, err error)
    StateExists(ctx context.Context, ref model.StateRef) (bool, error)
}

// Host is the set of implementations a process runs with. In a runner process Dispatcher
// and Records are nil: a runner dispatches nothing and has no access to the record store.
type Host struct {
    Dispatcher Dispatcher
    Records    RecordStore
    Blobs      BlobStore
    Secrets    SecretStore
    Identity   RunnerIdentity
}
```

`GetJSON`, `PutJSON`, and `AppendJSON` in the same package encode and decode JSON around
`RecordStore`.

## Behaviour every implementation must meet

| Interface | Requirement |
|---|---|
| Dispatcher | At most one execution per call; returns only after the host accepted the request. It may retry only a refusal the host guarantees created no execution: the GCP dispatcher retries Cloud Run's `ResourceExhausted` quota refusal ("Job run requests per minute per region") with backoff, from 5 seconds, for up to 90 seconds in all, and returns every other error at once. Nothing that could have started an execution is retried. An error wraps `ErrNotStarted` only when the dispatcher is certain nothing was started and nothing will be: on Azure a run ID it refuses, a token it could not get, or a 4xx answer other than 408 (there are no transport retries, so the answer is to that one request); on GCP an invalid workspace or run ID, or a `RunJob` answer of `InvalidArgument`, `NotFound`, `PermissionDenied`, `Unauthenticated`, `FailedPrecondition`, `ResourceExhausted`, `OutOfRange` or `Unimplemented` (one attempt per call). A timeout, a cancelled request, a broken connection, a 5xx or 408, or any other status is not certain. The Plan API rejects a run with `not_ready` only on `ErrNotStarted`, and leaves it queued for its runner or the sweep after any other error. The contract suite requires `ErrNotStarted`, with nothing started, for a malformed run ID on every host, and for a workspace with no runner on Azure and GCP. |
| RecordStore | `Put` with a precondition is atomic (used for dedupe and status transitions). `Append` can't overwrite. `Delete` with `IfVersion` is atomic, so retention never deletes a record changed since it was read. `Scan` pages through a kind in key order without repeats or gaps for records that exist throughout. **API only**: no runner identity is ever granted access, because neither host can scope it to one workspace's rows. |
| BlobStore | `Put` with `ifAbsent` is atomic, so a chunk index is written once. `List` returns keys in lexical order, so zero-padded chunk indexes list in order. A runner identity is limited by the host's access control to `ws/<workspace>/`, and to the plan policy archive (`policy/<name>.tar.gz`), which it may read by name when one is configured. |
| SecretStore | Only names assigned to the calling workspace's identity are readable; enforced by the cloud's IAM, not by code. |
| RunnerIdentity | Same-cloud: the ambient identity. Other-cloud: federation only; tokens are short-lived and written just before the tools start. |

## Who uses what

| Interface | Plan API | Runner |
|---|---|---|
| Dispatcher | Yes | No |
| RecordStore | Yes | No |
| BlobStore | All prefixes | Own `ws/<workspace>/` prefix only |
| SecretStore | No | Own workspace's secrets only |
| RunnerIdentity | No | Yes |

Audit events are written to the RecordStore and also emitted as structured log lines, which
the host's logging service collects. The API's identity can't alter or delete those logs.

## Host mapping

| Interface | Azure | GCP |
|---|---|---|
| Dispatcher | Enqueue the run ID to the workspace's Storage Queue; the event-driven job starts one execution per message. Without run claims the runner deletes the message before it uses it (`azure.QueueReceiver.Receive`), so a run executes at most once; with run claims (`SPECPLAN_RUN_CLAIM=true`) it holds the message, claims the run, and then deletes the message, and the claim keeps the run from executing twice | Run the workspace's Cloud Run job with one per-execution override, `SPECPLAN_RUN_ID`; quota refusals retried as above |
| RecordStore | Table Storage | Firestore |
| BlobStore | Blob Storage | Cloud Storage |
| SecretStore | Key Vault | Secret Manager |
| RunnerIdentity | Managed identity; GCP through a workload identity pool | Service account; Azure through a federated credential |

## Warm runner (optional, per workspace)

With `workspaces.<name>.warm_runner` on, one long-lived instance of the runner image runs under
the workspace's own identity and on the same network path as its job, waits for one run,
executes it, and exits; the platform replaces it. The Dispatcher's behaviour is otherwise
unchanged and the job is always the fallback.

| Host | Warm instance | How it learns of a run |
|---|---|---|
| Azure | A Container App with one replica and no ingress, same user-assigned identity and environment as the job | It receives a message from the workspace's queue hidden for 30 s, competing with the job's scaler for the same message, and deletes it only after it has claimed the run; a message it does not delete comes back for the job |
| GCP | A Cloud Run worker pool with one instance, same service account, subnet and network tag as the job | After `RunJob` is accepted, `Dispatch` publishes `{workspace, run_id}` to the workspace's Pub/Sub topic; the instance pulls from its own subscription. A failed publish is logged, never returned |

Every runner of such a workspace, job or warm, creates the claim object
`ws/<workspace>/runs/<run id>/out/claim` (`model.ClaimKey`, body `model.RunClaim`) with
ifAbsent before reading the run's request. Only the runner whose create succeeded executes
the run; a job that loses exits 0, and a warm instance that loses keeps waiting. With the
switch off no claim is written and nothing changes.
