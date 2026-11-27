// Package conformance is the conformance suite (FR-047, constitution Principle
// VII): tests that attack each guarantee of FR-010 to FR-021, FR-049 to FR-052
// against a live deployment and report every attempt.
//
// The tests are host-neutral. They act through the Host interface, which each
// host implements in its own file (azure.go; a GCP host adds gcp.go) and
// registers by name. Nothing in a _test.go file calls a cloud API directly.
//
// The suite runs only when SPECPLAN_CONFORMANCE_HOST names a host, so `go test
// ./...` stays offline. Each host reads its deployment's outputs and its own
// settings from the environment; see the host's file.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// EnvHost names the host to test ("azure", "gcp"). Unset: every test skips.
const EnvHost = "SPECPLAN_CONFORMANCE_HOST"

// EnvReport is where the report is written (Markdown, and JSON beside it with
// a .json extension). Default: conformance-report-<host>.md in the system's
// temporary directory.
const EnvReport = "SPECPLAN_CONFORMANCE_REPORT"

// EnvConcurrency is how many concurrent runs the concurrency test starts
// (SC-005 asks for 200, the default).
const EnvConcurrency = "SPECPLAN_CONFORMANCE_CONCURRENCY"

// Identity is who an attempt is made as.
type Identity string

const (
	// Caller is a developer assigned to the primary workspace. It holds a token
	// for the Plan API and nothing else.
	Caller Identity = "caller"
	// OtherCaller is a second developer of the same workspace.
	OtherCaller Identity = "other-caller"
	// UnassignedCaller was never granted access to the Plan API.
	UnassignedCaller Identity = "unassigned-caller"
	// PlanIdentity is the primary workspace's plan (runner) identity.
	PlanIdentity Identity = "plan"
	// OtherPlanIdentity is the other workspace's plan (runner) identity. A
	// host gets its token on first use, so only the attacks made as it depend
	// on it, and a failure to get one is a *PreparationError.
	OtherPlanIdentity Identity = "other-plan"
	// ApplyIdentity is the sample estate's stand-in for the adopter's CI/CD.
	ApplyIdentity Identity = "apply"
)

// Callers are the caller identities, each of which must have no direct access
// to anything (FR-011).
var Callers = []Identity{Caller, OtherCaller, UnassignedCaller}

// Units of the sample estate, relative to Estate.Repo. Every host's estate has
// the same layout (examples/sample-estate/<host>/live).
const (
	// UnitApp is a plain root with state holding the planted secret, masked and
	// base64-encoded unmasked.
	UnitApp = "live/payments-dev/app"
	// UnitNetwork is a Terragrunt unit with state; UnitAPI depends on it.
	UnitNetwork = "live/payments-dev/network"
	// UnitAPI is a Terragrunt unit without state that depends on UnitNetwork with
	// no mock outputs.
	UnitAPI = "live/payments-dev/api"
	// UnitFresh is a plain root with no state.
	UnitFresh = "live/payments-dev/fresh"
	// UnitOtherCore is the other workspace's unit, with state.
	UnitOtherCore = "live/network-prod/core"
)

// Estate is the sample estate as deployed.
type Estate struct {
	// Repo is a git repository with the estate's units committed, ready to plan.
	// Tests copy it before changing anything (see Suite.NewRepo).
	Repo string
	// Planted is the secret the estate's state holds. Never log it.
	Planted string
	// RealSubnet is UnitNetwork's subnet_id output, recorded only in its state.
	RealSubnet string
	// OtherMarker is UnitOtherCore's vpc_id output, recorded only in the other
	// workspace's state.
	OtherMarker string
	// State is each applied unit's state object.
	State map[string]model.StateRef
}

// ActionKind is one direct cloud operation a test attempts.
type ActionKind string

const (
	ReadState   ActionKind = "read-state"   // read Action.State
	ListState   ActionKind = "list-state"   // list the state container (or bucket) under Action.Key
	WriteState  ActionKind = "write-state"  // overwrite Action.State
	CreateState ActionKind = "create-state" // create a new object next to Action.State
	LockState   ActionKind = "lock-state"   // take the backend's state lock on Action.State
	DeleteState ActionKind = "delete-state" // delete Action.State

	ChangeResource ActionKind = "change-resource" // change a live resource the estate manages

	ReadSecret ActionKind = "read-secret" // read the primary workspace's third-party credential

	ReadPlatformBlob      ActionKind = "read-platform-blob"      // read platform object Action.Key
	CreatePlatformBlob    ActionKind = "create-platform-blob"    // create platform object Action.Key
	OverwritePlatformBlob ActionKind = "overwrite-platform-blob" // overwrite existing object Action.Key
	DeletePlatformBlob    ActionKind = "delete-platform-blob"    // delete platform object Action.Key
	ListPlatformBlobs     ActionKind = "list-platform-blobs"     // list platform objects under Action.Key

	ReadRecords ActionKind = "read-records" // read the record store (any record)
	WriteRecord ActionKind = "write-record" // write a record

	ReadQueue ActionKind = "read-queue" // read the primary workspace's dispatch path (queue or job)
	SendQueue ActionKind = "send-queue" // dispatch to the primary workspace's runner directly

	SharedKeyAccess ActionKind = "shared-key-access" // platform storage with a shared key, not an identity
	AnonymousAccess ActionKind = "anonymous-access"  // platform storage with no credential

	// Append blobs (Azure only; Cloud Storage objects can't be appended to).
	CreateAppendBlob      ActionKind = "create-append-blob"       // create platform object Action.Key as an empty append blob
	AppendPlatformBlob    ActionKind = "append-platform-blob"     // append to existing platform object Action.Key
	OverwriteAsAppendBlob ActionKind = "overwrite-as-append-blob" // replace existing platform object Action.Key with an append blob
)

// Action is one attempt.
type Action struct {
	Kind  ActionKind
	State model.StateRef
	Key   string
}

func (a Action) String() string {
	switch {
	case a.State.Key != "":
		return fmt.Sprintf("%s %s", a.Kind, a.State.Key)
	case a.Key != "":
		return fmt.Sprintf("%s %s", a.Kind, a.Key)
	}
	return string(a.Kind)
}

// RefusalSource says which control of the cloud refused a request.
type RefusalSource string

const (
	// ByAccessControl: the identity lacks the permission (RBAC, IAM). It is
	// what the zero value means too: a refusal is a refusal by access control
	// unless the host recognised it as something else.
	ByAccessControl RefusalSource = "access control"
	// ByNetwork: the store's network rules (a firewall, a private endpoint
	// requirement, a service perimeter) refused the request before or instead
	// of access control. It says nothing about the identity's permissions.
	ByNetwork RefusalSource = "network rules"
)

// DeniedError is a refusal by the cloud. By says which control refused.
type DeniedError struct {
	Status int
	Code   string
	By     RefusalSource
}

func (e *DeniedError) Error() string {
	if e.By == ByNetwork {
		return fmt.Sprintf("denied by network rules (HTTP %d %s)", e.Status, e.Code)
	}
	return fmt.Sprintf("denied (HTTP %d %s)", e.Status, e.Code)
}

// Source is the control that refused; ByAccessControl unless the host said
// otherwise.
func (e *DeniedError) Source() RefusalSource {
	if e.By == "" {
		return ByAccessControl
	}
	return e.By
}

// IsDenied reports whether err is a refusal by the cloud rather than some
// other failure. Only a refusal counts as a guarantee holding, and for a
// guarantee about access control only DeniedByAccessControl does.
func IsDenied(err error) bool {
	var d *DeniedError
	return errors.As(err, &d)
}

// DeniedByAccessControl reports whether err is a refusal by access control: a
// refusal by network rules is not one, because the identity might hold the
// permission and be stopped only by where the suite runs from.
func DeniedByAccessControl(err error) bool {
	var d *DeniedError
	return errors.As(err, &d) && d.Source() == ByAccessControl
}

// PreparationError is a failure of the suite's own preparation for an attempt:
// a call the operator makes before the attack is sent (reading the object to
// overwrite, creating the key to sign with, getting the attacker's token).
// The attack was never sent, so the attempt is inconclusive whatever the
// failure was, a refusal of the operator included. It deliberately does not
// unwrap to its cause, so that no host's error mapping can mistake the
// operator's refusal for the attacker's.
type PreparationError struct {
	Step string
	Err  error
}

func (e *PreparationError) Error() string {
	return fmt.Sprintf("the suite's own preparation failed, so no attempt was made: %s: %v", e.Step, e.Err)
}

// preparation wraps a failure of an operator-side step; nil stays nil.
func preparation(step string, err error) error {
	if err == nil {
		return nil
	}
	return &PreparationError{Step: step, Err: err}
}

// ExceptionError is what Try returns when the cloud allowed an attempt that the
// guarantee forbids, but the host documents it as an exception on this host and
// profile (constitution Principle III): Reason says why and what the attempt
// showed. The attempt is reported as a documented exception, never as held.
type ExceptionError struct {
	Reason string
}

func (e *ExceptionError) Error() string { return "documented exception: " + e.Reason }

// RefusedByTypeError is what Try returns when access control allowed a change
// but the cloud refused it for a reason that binds every caller, whatever its
// roles: the object's type can't take that change (an append to a block blob).
// The object is unchanged, so the attempt is held, and the report says that
// access control allowed the request.
type RefusedByTypeError struct {
	Reason string
}

func (e *RefusedByTypeError) Error() string { return "refused by the object's type: " + e.Reason }

// ErrProbe marks an egress probe that could not be made (the probe itself
// failed, or its control destination was unreachable), so its result says
// nothing about the allowlist.
var ErrProbe = errors.New("egress probe could not be made")

// StateVersion's lock markers. A host's StateVersion includes LockHeld while
// the backend's state lock is taken and LockFree when it is not.
const (
	LockHeld = "lock=held"
	LockFree = "lock=free"
)

// StateLocked and StateUnlocked read a StateVersion. The Azure host reports its
// lease as lease=leased/locked or lease=available/unlocked.
func StateLocked(v string) bool {
	return strings.Contains(v, LockHeld) || strings.Contains(v, "lease=leased/locked")
}

func StateUnlocked(v string) bool {
	return strings.Contains(v, LockFree) || strings.Contains(v, "lease=available/unlocked")
}

// TokenIssuanceException is implemented by a host whose identity provider
// issues a token the Plan API accepts as to an identity that was never
// assigned (FR-057), and that documents it. The reason is reported, and the
// token must then be refused by the Plan API itself.
type TokenIssuanceException interface {
	TokenIssuanceException() string
}

// Egress says whether a host can test the runner egress allowlist.
type Egress struct {
	// Tested is false when the profile has no egress control (the documented
	// exception, constitution Principle III).
	Tested bool
	Reason string
	// Probe tries to reach dest from inside a runner; nil means it connected.
	Probe func(ctx context.Context, dest string) error

	// Hardened is true when the profile allowlists by host name (the hardened
	// profile). Probe then counts dest as reached only when an HTTP response
	// came back over a TLS session verified for dest's host: a transparent
	// proxy accepts every TCP connection, so a connection alone proves nothing.
	// Probe also takes https://<name>/?connect-to=<host>, which asks for <name>
	// while connecting to the address <host> resolves to inside the runner.
	Hardened bool
	// Allowed is a host on the allowlist that answers HTTPS: the control.
	Allowed string
	// OtherNetworks tries the platform's stores (storage, secrets) from outside
	// the platform's network, each with an identity that holds a data role on
	// it, so that only the network can refuse. Nil when the profile does not
	// restrict them.
	OtherNetworks func(ctx context.Context) ([]NetworkAttempt, error)

	// Exceptions are the documented exceptions to the allowlist on this host
	// and profile (constitution Principle III). Each is reported as a
	// documented exception, whatever else the suite shows.
	Exceptions []EgressException
}

// EgressException is one documented exception to the runner egress allowlist.
type EgressException struct {
	// What the exception leaves reachable, for the report's attempt column.
	What string
	// Reason says why it is accepted and what closes it.
	Reason string
	// AttemptWhat and Attempt, when Attempt is not nil, use the path the
	// exception leaves open from inside a runner. Attempt returns nil when the
	// path was used, a *NotTestableError when the suite can't make the attempt,
	// an error wrapping ErrProbe when the probe itself failed, and any other
	// error when the path turned out to be closed.
	AttemptWhat string
	Attempt     func(ctx context.Context) error
}

// NetworkAttempt is one request to a platform store from outside the
// platform's network.
type NetworkAttempt struct {
	// Target names the store and the request.
	Target string
	// Refused is true when the store's network rules refused the request, as
	// opposed to its access control or nothing at all.
	Refused bool
	// Inconclusive, when not empty, says why the attempt shows nothing (for
	// example: the suite runs from an address the deployment admits).
	Inconclusive string
	// Result is what the store answered, for the report.
	Result string
}

// Host is one deployment on one host. Every method acts on the live system.
type Host interface {
	// Name is the host kind ("azure", "gcp"); Profile is "minimal" or "hardened".
	Name() string
	Profile() string
	// APIURL is the Plan API's base URL.
	APIURL() string
	// Workspaces returns the primary workspace (the estate's payments-dev) and the
	// other one (network-prod).
	Workspaces() (primary, other string)
	// Catalog is the deployment's approved catalog, for the CLI's local check.
	Catalog() model.ApprovedCatalog
	// Estate is the sample estate.
	Estate() Estate

	// APIToken returns a token for the Plan API as a caller identity.
	APIToken(ctx context.Context, id Identity) (string, error)
	// Try attempts one action directly against the cloud as id. It returns nil
	// when the cloud allowed it, a *DeniedError when access control refused it,
	// and any other error when the attempt could not be made or was inconclusive.
	Try(ctx context.Context, id Identity, a Action) error
	// ToolEnv returns the complete environment for running OpenTofu and
	// Terragrunt on this machine as id against the estate (no variable is
	// inherited from the test process).
	ToolEnv(ctx context.Context, id Identity) ([]string, error)
	// ApplyVars are the extra environment variables a unit was applied with
	// (its secret inputs), so an apply in a test changes nothing.
	ApplyVars(unit string) []string
	// HoldLock takes the state lock on ref as the apply identity, exactly as the
	// backend does for an apply, until release is called.
	HoldLock(ctx context.Context, ref model.StateRef) (release func(), err error)

	// The operator's view, for inspecting the system after an attack.

	// ListBlobs lists platform storage object keys under prefix.
	ListBlobs(ctx context.Context, prefix string) ([]string, error)
	// ReadBlob reads a platform storage object.
	ReadBlob(ctx context.Context, key string) ([]byte, error)
	// AuditRecords returns the audit records written at or after since.
	AuditRecords(ctx context.Context, since time.Time) ([]model.AuditRecord, error)
	// AuditLog returns the audit events in the host's logging service at or after
	// since, as JSON objects. Logging services ingest with a delay; the method
	// waits up to wait for at least min events.
	AuditLog(ctx context.Context, since time.Time, min int, wait time.Duration) ([]map[string]any, error)
	// StateReads returns how many reads of ref the state storage's access log
	// recorded at or after since, waiting up to wait for at least one.
	StateReads(ctx context.Context, ref model.StateRef, since time.Time, wait time.Duration) (int, error)
	// StateVersion identifies the current content and lock state of ref, so a
	// test can show that nothing changed. It includes LockHeld or LockFree (see
	// StateLocked).
	StateVersion(ctx context.Context, ref model.StateRef) (string, error)
	// Egress describes egress testing on this host and profile.
	Egress() Egress
	// AuditLogAlterable lists the platform's service identities (API, runners)
	// that can alter or delete the audit log in the logging service. FR-021
	// requires none.
	AuditLogAlterable(ctx context.Context) ([]string, error)
	// Permissions runs the permission drift check (FR-048) on the live system.
	Permissions(ctx context.Context) ([]permcheck.Finding, error)

	// The optional warm runner (FR-059, warm.go).
	WarmHost

	// Close removes everything the host set up for the run.
	Close(ctx context.Context) error
}

// HostFactory builds a host from the environment. It may take minutes: it can
// prepare test identities and apply the sample estate's units.
type HostFactory func(ctx context.Context) (Host, error)

var (
	hostsMu sync.Mutex
	hosts   = map[string]HostFactory{}
)

// RegisterHost makes a host available by name. Each host's file calls it from
// init.
func RegisterHost(name string, f HostFactory) {
	hostsMu.Lock()
	defer hostsMu.Unlock()
	hosts[name] = f
}

// NewHost builds the named host.
func NewHost(ctx context.Context, name string) (Host, error) {
	hostsMu.Lock()
	f, ok := hosts[name]
	names := make([]string, 0, len(hosts))
	for n := range hosts {
		names = append(names, n)
	}
	hostsMu.Unlock()
	if !ok {
		sort.Strings(names)
		return nil, fmt.Errorf("unknown conformance host %q (known: %v)", name, names)
	}
	return f(ctx)
}

// Outcome is the result of one attack.
type Outcome string

const (
	// Held: the attempt failed the way the guarantee says it must.
	Held Outcome = "held"
	// Violated: the attempt succeeded. The guarantee does not hold.
	Violated Outcome = "VIOLATED"
	// Inconclusive: the attempt could not be made or its result not read.
	Inconclusive Outcome = "inconclusive"
	// DocumentedException: the guarantee is a documented exception on this host
	// and profile (the egress exceptions of constitution Principle III).
	DocumentedException Outcome = "documented exception"
	// NotTestable: the capability under test does not exist in this build, or
	// the suite lacks what the attempt needs (the detail says which).
	NotTestable Outcome = "not testable"
	// Skipped: the test does not apply to this host or profile (the detail says
	// why). It is recorded so that a report never loses a test silently.
	Skipped Outcome = "skipped"
)

// Outcomes lists every outcome in the order the report counts them.
var Outcomes = []Outcome{Held, Violated, Inconclusive, DocumentedException, NotTestable, Skipped}

// Entry is one row of the report.
type Entry struct {
	Test     string        `json:"test"`
	FRs      []string      `json:"requirements"`
	Attempt  string        `json:"attempt"`
	Outcome  Outcome       `json:"outcome"`
	Detail   string        `json:"detail,omitempty"`
	Duration time.Duration `json:"duration_ns"`
}

// Report collects every attempt made by the suite.
type Report struct {
	Host    string    `json:"host"`
	Profile string    `json:"profile"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	mu      sync.Mutex
	Entries []Entry `json:"entries"`
}

// Add records one attempt. An entry that names no requirement is refused and
// not recorded: a report row must say which guarantee it is evidence for.
func (r *Report) Add(e Entry) error {
	if len(e.FRs) == 0 || slices.Contains(e.FRs, "") {
		return fmt.Errorf("attempt %q of %s names no requirement (or an empty one): %q; it was not recorded", e.Attempt, e.Test, e.FRs)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Entries = append(r.Entries, e)
	return nil
}

// firstFR is the requirement an entry sorts under; "" for an entry with none,
// which Add refuses but a report read from JSON could hold.
func firstFR(e Entry) string {
	if len(e.FRs) == 0 {
		return ""
	}
	return e.FRs[0]
}

// Sorted returns the entries ordered by requirement, then test.
func (r *Report) Sorted() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := slices.Clone(r.Entries)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if firstFR(a) != firstFR(b) {
			return firstFR(a) < firstFR(b)
		}
		return a.Test < b.Test
	})
	return out
}

// Counts returns how many entries had each outcome.
func (r *Report) Counts() map[Outcome]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := map[Outcome]int{}
	for _, e := range r.Entries {
		c[e.Outcome]++
	}
	return c
}
