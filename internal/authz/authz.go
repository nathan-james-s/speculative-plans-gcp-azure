// Package authz decides what an authenticated caller may do: principal × workspace ×
// operation × caller type from assignment records (data-model.md Assignment), plus
// per-caller rate limits, quotas, and concurrency caps (FR-022, FR-026–FR-028).
//
// Assignments are declared in Terraform and written to the record store at apply;
// this package only reads them. Nothing in a token grants access by itself.
package authz

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Record keys. Keys must be valid in both Azure Table Storage and Firestore, which
// rule out '/', '\\', '#', '?', and control characters, so principals are escaped.
//
//	assignments  <PrincipalKey(principal)>~<workspace>
//	workspaces   <workspace name>

// PrincipalKey escapes a principal for use in a record key: every byte outside
// [a-z0-9.@_-] becomes %XX, so the result never contains the '~' separator.
func PrincipalKey(principal string) string {
	var b strings.Builder
	for i := 0; i < len(principal); i++ {
		c := principal[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '@' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// AssignmentKey is the record key of one assignment.
func AssignmentKey(principal, workspace string) string {
	return PrincipalKey(principal) + "~" + workspace
}

// Caller is an authenticated caller with its assignments loaded.
type Caller struct {
	auth.Identity
	// Assignments are this principal's valid assignments, sorted by workspace.
	Assignments []model.Assignment
	// Admin callers see every run (FR-020). Being an admin grants no operations.
	Admin bool
}

// Authorizer loads assignments for callers.
type Authorizer struct {
	Records iface.RecordStore
	// Admins are principals that may see every run.
	Admins []string
	// OnInvalid is told about an assignment record that fails validation and is
	// ignored. May be nil.
	OnInvalid func(key string, err error)
}

// Load returns the caller's assignments. A record that doesn't validate, or that
// names a different principal than its key, is ignored: authorization fails closed.
func (a *Authorizer) Load(ctx context.Context, id auth.Identity) (Caller, error) {
	recs, err := a.Records.Query(ctx, iface.KindAssignment, PrincipalKey(id.Principal)+"~")
	if err != nil {
		return Caller{}, fmt.Errorf("loading assignments: %w", err)
	}
	c := Caller{Identity: id, Admin: slices.Contains(a.Admins, id.Principal)}
	for _, rec := range recs {
		var as model.Assignment
		err := json.Unmarshal(rec.Data, &as)
		if err == nil {
			err = as.Validate()
		}
		if err == nil && (as.Principal != id.Principal || rec.Key != AssignmentKey(as.Principal, as.Workspace)) {
			err = fmt.Errorf("record key does not match its principal and workspace")
		}
		if err != nil {
			if a.OnInvalid != nil {
				a.OnInvalid(rec.Key, err)
			}
			continue
		}
		c.Assignments = append(c.Assignments, as)
	}
	slices.SortFunc(c.Assignments, func(x, y model.Assignment) int { return strings.Compare(x.Workspace, y.Workspace) })
	return c, nil
}

// Assignment returns the caller's assignment for a workspace.
func (c Caller) Assignment(workspace string) (model.Assignment, bool) {
	i := slices.IndexFunc(c.Assignments, func(a model.Assignment) bool { return a.Workspace == workspace })
	if i < 0 {
		return model.Assignment{}, false
	}
	return c.Assignments[i], true
}

// CallerType is the caller type the caller acts as in a workspace. A token that
// fixes its caller type (a GitHub Actions token or an Entra agent identity: always
// cloud_agent) wins over any assignment, so a mis-typed assignment can't give it
// developer operations. Otherwise it is the assignment's type, except that a
// developer acting through a local agent, by agent client or by declaration, is a
// local agent (FR-024). With no assignment for the workspace it falls back to the
// caller's first assignment, and to developer when there are none.
func (c Caller) CallerType(workspace string) model.CallerType {
	if c.Identity.CallerType != "" {
		return c.Identity.CallerType
	}
	t := model.CallerDeveloper
	if as, ok := c.Assignment(workspace); ok {
		t = as.CallerType
	} else if len(c.Assignments) > 0 {
		t = c.Assignments[0].CallerType
	}
	if t == model.CallerDeveloper && c.LocalAgent() {
		return model.CallerLocalAgent
	}
	return t
}

// CheckOperation refuses an operation that the caller's type can't run in any
// workspace it is assigned to, before anything about the request is looked at
// (FR-027): a cloud agent or service caller asking for generate gets
// operation_not_allowed, not a complaint about its bundle or its targets. Authorize
// still checks every workspace of the request.
func (c Caller) CheckOperation(op model.RunOperation) *apierr.Problem {
	perm, err := op.Permission()
	if err != nil {
		return unknownOperation(op)
	}
	workspaces := []string{""}
	for _, a := range c.Assignments {
		workspaces = append(workspaces, a.Workspace)
	}
	for _, ws := range workspaces {
		if c.CallerType(ws).Allows(perm) {
			return nil
		}
	}
	return operationNotAllowed(c.CallerType(""), op)
}

func unknownOperation(op model.RunOperation) *apierr.Problem {
	return apierr.New(apierr.CheckOperationNotAllowed, "Unknown operation",
		fmt.Sprintf("Operation %q does not exist. Use plan, drift_refresh, drift_full, or generate.", op))
}

func operationNotAllowed(ct model.CallerType, op model.RunOperation) *apierr.Problem {
	return apierr.New(apierr.CheckOperationNotAllowed, "Operation not allowed for this caller type",
		fmt.Sprintf("Caller type %s may not run %s. Import and generate are available to developers and their local agents only.", ct, op))
}

// Decision is an allowed request.
type Decision struct {
	CallerType model.CallerType
	Quota      *model.Quota
}

// Authorize checks that the caller may run op in workspace. The caller type is
// checked first and on every request, so generate is refused for cloud agents and
// service callers even if an assignment record wrongly grants it (FR-027).
func (c Caller) Authorize(workspace string, op model.RunOperation) (Decision, *apierr.Problem) {
	perm, err := op.Permission()
	if err != nil {
		return Decision{}, unknownOperation(op)
	}
	ct := c.CallerType(workspace)
	if !ct.Allows(perm) {
		return Decision{}, operationNotAllowed(ct, op)
	}
	as, ok := c.Assignment(workspace)
	if !ok {
		return Decision{}, apierr.New(apierr.CheckAuthorization, "Not assigned to workspace",
			fmt.Sprintf("%s has no assignment for workspace %q. Ask a platform admin to assign it, or choose a workspace listed by whoami.", c.Principal, workspace))
	}
	if !slices.Contains(as.Operations, perm) {
		return Decision{}, apierr.New(apierr.CheckAuthorization, "Operation not assigned",
			fmt.Sprintf("Your assignment for workspace %q does not include %s. Ask a platform admin to add it.", workspace, perm))
	}
	return Decision{CallerType: ct, Quota: as.Quota}, nil
}

// SeesRun is the one rule for reading anything about a run: its status, its
// output, its result, its place in a listing. An admin sees every run. Anyone
// else must be the run's requester and be assigned, now, to the run's workspace:
// a caller removed from a workspace stops seeing its own runs there, even while
// it stays assigned elsewhere. Any assignment counts, whatever operations it
// allows and whatever the caller type: for a cloud agent or a service caller the
// assignment is its trusted-repository or service-caller entry for the
// workspace, and a local agent acts on its developer's assignments.
func (c Caller) SeesRun(run model.Run) bool {
	if c.Admin {
		return true
	}
	if run.Requester.Principal == "" || run.Requester.Principal != c.Principal {
		return false
	}
	_, assigned := c.Assignment(run.Workspace)
	return assigned
}

// HasAssignment reports whether the caller is assigned to any workspace. A caller
// with none may authenticate but may not use the platform: it can't upload code or
// learn anything about stored content.
func (c Caller) HasAssignment() bool { return len(c.Assignments) > 0 }
