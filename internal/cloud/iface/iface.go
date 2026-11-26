// Package iface defines the five interfaces that separate the cloud-neutral core
// from a host. Each has an Azure, a GCP, and an in-memory implementation, and all of
// them must pass the suite in the contracttest package.
//
// See specs/001-speculative-plan-platform/contracts/cloud-interfaces.md.
package iface

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

var (
	// ErrNotFound means the record, blob, or secret doesn't exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict means a RecordStore precondition failed.
	ErrConflict = errors.New("precondition failed")
	// ErrExists means a blob written with ifAbsent already exists.
	ErrExists = errors.New("already exists")
	// ErrNotStarted means a Dispatch call started no runner execution and none
	// will start from it (see Dispatcher).
	ErrNotStarted = errors.New("no runner execution was started")
)

// Dispatcher starts exactly one runner execution for a run in a workspace. It
// starts at most one execution per call. It may retry only a refusal the host
// guarantees created no execution (such as GCP's ResourceExhausted quota
// refusal), and it returns only after the host has accepted the request.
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
//
// When the workspace has a warm runner, that runner may execute the run instead:
// on Azure it competes with the job for the same queue message; on GCP Dispatch
// also offers the run to it after the host has accepted the execution. The offer
// is best effort and never makes Dispatch fail. Either way each runner claims the
// run by creating model.ClaimKey with ifAbsent before reading anything else, and
// only the runner whose create succeeded executes it.
type Dispatcher interface {
	Dispatch(ctx context.Context, workspace, runID string) error
}

// Record is one stored document and the version to use for a conditional update.
type Record struct {
	Key     string
	Version string
	Data    []byte
}

// Precondition makes a Put conditional. The zero value is an unconditional write.
type Precondition struct {
	// MustNotExist makes the write succeed only when the key is absent.
	MustNotExist bool
	// IfVersion makes the write succeed only when the stored version matches.
	IfVersion string
}

// Record kinds used by the core.
const (
	KindWorkspace  = "workspaces"
	KindAssignment = "assignments"
	KindRun        = "runs"
	KindDedupe     = "dedupe"
	KindBundle     = "bundles"
	KindRevision   = "revisions"
	KindAudit      = "audit"
)

// RecordStore holds workspaces, assignments, runs, and audit records.
//
// Only the Plan API uses it. Neither Table Storage nor Firestore can limit access to
// one workspace's rows, so a runner identity is never granted access to the record
// store. A runner gets its input from a request blob and reports through its final
// output chunk (see model.RunRequest and model.RunOutcome).
type RecordStore interface {
	// Get returns ErrNotFound when the key is absent.
	Get(ctx context.Context, kind, key string) (Record, error)
	// Put writes a record and returns its new version. With a precondition the
	// write is atomic and returns ErrConflict when the precondition fails.
	Put(ctx context.Context, kind, key string, data []byte, cond Precondition) (version string, err error)
	// Query returns the records of a kind whose key starts with keyPrefix, in key
	// order.
	Query(ctx context.Context, kind, keyPrefix string) ([]Record, error)
	// Append inserts a record under a new, store-chosen key that sorts after
	// earlier appends. It can never overwrite. It is used for audit records.
	Append(ctx context.Context, kind string, data []byte) (key string, err error)
	// Delete removes a record. With IfVersion the delete is atomic and returns
	// ErrConflict when the stored version differs or the record is gone. Without a
	// precondition, deleting an absent key succeeds. MustNotExist is refused. Only
	// the API deletes: retention pruning, and markers it keeps for itself.
	Delete(ctx context.Context, kind, key string, cond Precondition) error
	// Scan returns at most limit records of a kind, in the store's key order,
	// starting strictly after the key `after` (from the first key when it is
	// empty). Passing the last key of one page as `after` continues the walk
	// without repeating or skipping a record that exists throughout. The order is
	// lexical for keys of letters, digits, and "-._~:"; other keys may sort
	// differently on some hosts. Retention pruning uses it to walk a kind in
	// bounded passes.
	Scan(ctx context.Context, kind, after string, limit int) ([]Record, error)
}

// BlobStore holds uploaded content, per-run bundles, and output chunks.
//
// A runner identity is confined by the host's access control to its own workspace
// prefix (model.WorkspacePrefix): it reads its run's request and bundle and creates
// output chunks there. It can't read or list anything else, including the shared
// upload content, which only the API reads, except the deployment's plan policy
// archive (policy/<name>.tar.gz), which it may read by name.
type BlobStore interface {
	// Put writes a blob. With ifAbsent the write is atomic and returns ErrExists
	// when the key is already present, so an output chunk is written exactly once.
	Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error
	// Get returns ErrNotFound when the key is absent.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Exists(ctx context.Context, key string) (bool, error)
	// List returns keys under prefix in lexical order, strictly after the key
	// `after` when it is set.
	List(ctx context.Context, prefix, after string) ([]string, error)
}

// SecretStore reads a workspace's third-party credentials. Which names an identity
// may read is enforced by the cloud's access control, never by this code.
type SecretStore interface {
	// Get returns ErrNotFound when the secret doesn't exist.
	Get(ctx context.Context, name string) ([]byte, error)
}

// RunnerIdentity prepares tool credentials for each state cloud. It writes any
// files it needs under dir and returns environment variables for the tools. It
// never returns secret material to the caller.
type RunnerIdentity interface {
	PrepareAzure(ctx context.Context, dir string) (env map[string]string, err error)
	PrepareGCP(ctx context.Context, dir string) (env map[string]string, err error)
	// StateExists reports whether a unit's state object exists. A read-only
	// identity can't plan a unit with no state against the real backend, so the
	// runner needs to know before it starts.
	StateExists(ctx context.Context, ref model.StateRef) (bool, error)
}

// Host is the set of cloud implementations a process runs with. In a runner process
// Dispatcher and Records are nil: a runner dispatches nothing and has no access to
// the record store.
type Host struct {
	Dispatcher Dispatcher
	Records    RecordStore
	Blobs      BlobStore
	Secrets    SecretStore
	Identity   RunnerIdentity
}

// GetJSON reads a record and decodes it into out, returning its version.
func GetJSON(ctx context.Context, s RecordStore, kind, key string, out any) (version string, err error) {
	rec, err := s.Get(ctx, kind, key)
	if err != nil {
		return "", err
	}
	return rec.Version, json.Unmarshal(rec.Data, out)
}

// PutJSON encodes v and writes it.
func PutJSON(ctx context.Context, s RecordStore, kind, key string, v any, cond Precondition) (version string, err error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return s.Put(ctx, kind, key, data, cond)
}

// AppendJSON encodes v and appends it.
func AppendJSON(ctx context.Context, s RecordStore, kind string, v any) (key string, err error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return s.Append(ctx, kind, data)
}
