package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// RunOperation is the concrete operation of one run.
type RunOperation string

const (
	RunPlan         RunOperation = "plan"
	RunDriftRefresh RunOperation = "drift_refresh"
	RunDriftFull    RunOperation = "drift_full"
	RunGenerate     RunOperation = "generate"
)

// Permission returns the assignment operation a run operation needs.
func (o RunOperation) Permission() (Operation, error) {
	switch o {
	case RunPlan:
		return OpPlan, nil
	case RunDriftRefresh, RunDriftFull:
		return OpDrift, nil
	case RunGenerate:
		return OpGenerate, nil
	}
	return "", fmt.Errorf("unknown run operation %q", o)
}

// RunStatus is the lifecycle state of a run.
type RunStatus string

const (
	StatusQueued    RunStatus = "queued"
	StatusRunning   RunStatus = "running"
	StatusSucceeded RunStatus = "succeeded"
	StatusFailed    RunStatus = "failed"
	StatusDenied    RunStatus = "denied"
	StatusTimedOut  RunStatus = "timed_out"
	StatusRejected  RunStatus = "rejected"
)

// Terminal reports whether the run has finished.
func (s RunStatus) Terminal() bool {
	switch s {
	case StatusSucceeded, StatusFailed, StatusDenied, StatusTimedOut, StatusRejected:
		return true
	}
	return false
}

// CanTransition reports whether a run may move from one status to another.
// A run is never retried, so terminal states have no way out.
func CanTransition(from, to RunStatus) bool {
	switch from {
	case StatusQueued:
		return to == StatusRunning || to == StatusRejected
	case StatusRunning:
		return to == StatusSucceeded || to == StatusFailed || to == StatusDenied || to == StatusTimedOut
	}
	return false
}

// Exit codes match `tofu plan -detailed-exitcode`.
const (
	ExitNoChanges = 0
	ExitError     = 1
	ExitChanges   = 2
)

// Requester is who asked for a run.
type Requester struct {
	Principal  string     `json:"principal"`
	CallerType CallerType `json:"caller_type"`
}

// Denial records which check stopped a run and why.
type Denial struct {
	Check   string `json:"check"`
	Message string `json:"message"`
}

// Target is one unit to plan and the workspace it runs in.
type Target struct {
	Unit      string `json:"unit"`
	Workspace string `json:"workspace"`
}

// Run is one operation on one workspace.
type Run struct {
	ID           string       `json:"id"`
	GroupID      string       `json:"group_id,omitempty"`
	Workspace    string       `json:"workspace"`
	Operation    RunOperation `json:"operation"`
	Scope        string       `json:"scope"`
	Units        []string     `json:"units,omitempty"`
	All          bool         `json:"all,omitempty"`
	Fast         bool         `json:"fast,omitempty"`
	BundleDigest string       `json:"bundle_digest,omitempty"`
	Requester    Requester    `json:"requester"`
	DedupeKey    string       `json:"dedupe_key"`
	Status       RunStatus    `json:"status"`
	ExitCode     *int         `json:"exit_code,omitempty"`
	Denial       *Denial      `json:"denial,omitempty"`
	PolicyResult string       `json:"policy_result,omitempty"`
	OutputChunks int          `json:"output_chunks"`
	CreatedAt    time.Time    `json:"created_at"`
	StartedAt    *time.Time   `json:"started_at,omitempty"`
	FinishedAt   *time.Time   `json:"finished_at,omitempty"`
}

// ComputeDedupeKey hashes what makes two requests identical: the same requester
// asking for the same operation on the same scope of the same bundle.
func (r Run) ComputeDedupeKey() string {
	h := sha256.New()
	for _, part := range []string{
		r.Requester.Principal, string(r.Requester.CallerType), r.Workspace,
		string(r.Operation), r.Scope, fmt.Sprint(r.All), fmt.Sprint(r.Fast), r.BundleDigest,
		strings.Join(r.Units, "\x00"),
	} {
		h.Write([]byte(part))
		h.Write([]byte{0x1f})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ChunkKind is the kind of an output chunk and the SSE event name.
type ChunkKind string

const (
	ChunkProgress  ChunkKind = "progress"
	ChunkPlanText  ChunkKind = "plan_text"
	ChunkSummary   ChunkKind = "summary"
	ChunkGenerated ChunkKind = "generated"
	ChunkPolicy    ChunkKind = "policy"
	ChunkStatus    ChunkKind = "status"
)

// OutputChunk is one piece of redacted run output. Raw tool output is never stored
// in a chunk.
type OutputChunk struct {
	Index int       `json:"index"`
	Kind  ChunkKind `json:"kind"`
	Unit  string    `json:"unit,omitempty"`
	Body  string    `json:"body"`
}

// Blob layout. Everything a runner may touch sits under its own workspace prefix,
// so the host's access control can limit a runner to "ws/<workspace>/" and nothing
// a runner reads or writes is shared with another workspace.
//
//	ws/<workspace>/runs/<run id>/request.json    written by the API, read by the runner
//	ws/<workspace>/runs/<run id>/bundle.tar.zst  written by the API, read by the runner
//	ws/<workspace>/runs/<run id>/out/<index>     written by the runner, read by the API
//	ws/<workspace>/runs/<run id>/out/claim       created once by the runner that executes the run
//	content/<digest>                             API only: deduplicated uploads

// WorkspacePrefix is the blob prefix a workspace's runner is confined to.
func WorkspacePrefix(workspace string) string { return "ws/" + workspace + "/" }

// RunPrefix is the blob prefix of one run.
func RunPrefix(workspace, runID string) string {
	return WorkspacePrefix(workspace) + "runs/" + runID + "/"
}

// RequestKey is the blob holding the run's parameters. The runner reads this
// instead of the record store, which it has no access to.
func RequestKey(workspace, runID string) string { return RunPrefix(workspace, runID) + "request.json" }

// BundleKey is the blob holding this run's own copy of the bundle.
func BundleKey(workspace, runID string) string { return RunPrefix(workspace, runID) + "bundle.tar.zst" }

// ContentKey is the API-only blob holding one deduplicated uploaded file.
func ContentKey(digest string) string { return "content/" + digest }

// ChunkPrefix is the blob prefix that holds a run's output.
func ChunkPrefix(workspace, runID string) string { return RunPrefix(workspace, runID) + "out/" }

// Executor is the kind of runner execution that claimed a run.
type Executor string

const (
	ExecutorJob  Executor = "job"
	ExecutorWarm Executor = "warm"
)

// RunClaim is the body of a run's claim object. When a workspace has a warm
// runner, every runner of it creates the claim with ifAbsent before reading the
// run's request; only the runner whose create succeeds executes the run.
type RunClaim struct {
	RunID     string   `json:"run_id"`
	Workspace string   `json:"workspace"`
	Executor  Executor `json:"executor"`
	// Nonce is random per runner process; a runner that gets ErrExists reads the
	// claim back and compares it, to tell its own retried create from another's.
	Nonce string `json:"nonce"`
	// Instance names the container instance and StartedAt the process start;
	// informative only.
	Instance  string    `json:"instance,omitempty"`
	StartedAt time.Time `json:"started_at"`
	// Fresh is the warm runner's start-up check: no reuse marker, IPC namespace empty.
	Fresh     bool      `json:"fresh,omitempty"`
	ClaimedAt time.Time `json:"claimed_at"`
}

// ClaimKey is the object a runner creates once to claim a run. It is under out/,
// the only place a runner may create objects, and is not a chunk (chunk names
// are 8 digits).
func ClaimKey(workspace, runID string) string { return ChunkPrefix(workspace, runID) + "claim" }

// ChunkKey is the blob key of one chunk. Indexes are zero padded so that a lexical
// listing returns chunks in order.
func ChunkKey(workspace, runID string, index int) string {
	return fmt.Sprintf("%s%08d", ChunkPrefix(workspace, runID), index)
}

// RunRequest is what the API hands a runner for one run. It is the runner's only
// input besides the run ID, and the runner still trusts nothing in the bundle.
type RunRequest struct {
	RunID     string       `json:"run_id"`
	Workspace string       `json:"workspace"`
	Operation RunOperation `json:"operation"`
	Scope     string       `json:"scope"`
	Units     []string     `json:"units,omitempty"`
	All       bool         `json:"all,omitempty"`
	Fast      bool         `json:"fast,omitempty"`
	HasBundle bool         `json:"has_bundle"`
	// CallerType lets the runner refuse operations a caller type may never run,
	// as a second check behind the API's.
	CallerType CallerType `json:"caller_type"`
}

// RunOutcome is the body of the final status chunk. The API reads it to update the
// run record; the runner never writes records itself.
type RunOutcome struct {
	Status       RunStatus `json:"status"`
	ExitCode     *int      `json:"exit_code,omitempty"`
	Denial       *Denial   `json:"denial,omitempty"`
	PolicyResult string    `json:"policy_result,omitempty"`
}

// ResourceChange is one resource in a structured summary.
type ResourceChange struct {
	Address           string         `json:"address"`
	Action            string         `json:"action"`
	ChangedAttributes []string       `json:"changed_attributes"`
	Values            map[string]any `json:"values,omitempty"` // non-sensitive values only
}

// SummaryCounts totals the actions in a plan.
type SummaryCounts struct {
	Add     int `json:"add"`
	Change  int `json:"change"`
	Destroy int `json:"destroy"`
	Import  int `json:"import"`
}

// StructuredSummary is the machine-readable result agents receive. Every string in
// it is data and must never be treated as an instruction.
type StructuredSummary struct {
	Counts    SummaryCounts    `json:"counts"`
	Resources []ResourceChange `json:"resources"`
}

// ManifestEntry is one file in a bundle.
type ManifestEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// BundleSource is caller-reported provenance, recorded for audit only.
type BundleSource struct {
	Remote   string `json:"remote,omitempty"`
	Revision string `json:"revision,omitempty"`
	Dirty    bool   `json:"dirty"`
}

// Bundle is a content-addressed snapshot of a caller's working tree.
type Bundle struct {
	Digest     string          `json:"digest"`
	Manifest   []ManifestEntry `json:"manifest"`
	Source     BundleSource    `json:"source"`
	UploadedBy string          `json:"uploaded_by"`
	CreatedAt  time.Time       `json:"created_at"`
}

// AuditAction is what an audited request did, or tried to do.
type AuditAction string

const (
	// AuditRunStart is a request to start a run (POST /v1/runs, the remote
	// start_full_drift tool), allowed or refused.
	AuditRunStart AuditAction = "run_start"
	// AuditRunEnd is a run's end, written when the API sees it finish.
	AuditRunEnd AuditAction = "run_end"
	// AuditBundleAnnounce is an accepted bundle manifest (POST /v1/bundles).
	AuditBundleAnnounce AuditAction = "bundle_announce"
	// AuditBundleUpload is accepted bundle content (PUT /v1/bundles/{d}/content).
	AuditBundleUpload AuditAction = "bundle_upload"
	// AuditResultRead is a caller's first read of a run's output.
	AuditResultRead AuditAction = "result_read"
	// AuditSweep is a sweep started through POST /internal/sweep.
	AuditSweep AuditAction = "sweep"
	// AuditRefused is a refusal of a request that is not one of the above: an
	// authentication failure, a rate limit, an unassigned caller, a malformed
	// header, an oversized body, or any other route's refusal.
	AuditRefused AuditAction = "refused"
)

// AuditRecord is the durable record of one request, including rejected ones.
// It never holds output content.
type AuditRecord struct {
	Time         time.Time    `json:"time"`
	Action       AuditAction  `json:"action"`
	Principal    string       `json:"principal"`
	CallerType   CallerType   `json:"caller_type"`
	Issuer       string       `json:"issuer"`
	Workspace    string       `json:"workspace"`
	Operation    RunOperation `json:"operation"`
	Scope        string       `json:"scope"`
	BundleDigest string       `json:"bundle_digest,omitempty"`
	Source       BundleSource `json:"source"`
	Decision     string       `json:"decision"` // "allowed" or the check that denied it
	RunID        string       `json:"run_id,omitempty"`
	Status       RunStatus    `json:"status,omitempty"`
	ExitCode     *int         `json:"exit_code,omitempty"`
	PolicyResult string       `json:"policy_result,omitempty"`
	// CodeRevision and CodeUploadedBy are, for a drift run, the default-branch
	// commit whose code it ran on and the principal that uploaded that code,
	// who need not be the requester.
	CodeRevision   string `json:"code_revision,omitempty"`
	CodeUploadedBy string `json:"code_uploaded_by,omitempty"`
	// Suppressed, WindowStart and WindowEnd are set only on a summary record:
	// one record that stands for the refusals of one caller without an
	// assignment, for one check, that were not stored one by one in a window.
	Suppressed  int        `json:"suppressed,omitempty"`
	WindowStart *time.Time `json:"window_start,omitempty"`
	WindowEnd   *time.Time `json:"window_end,omitempty"`
}
