package api

import (
	"fmt"
	"net/http"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// GetV1Whoami returns the caller's principal, caller type, and assignments.
func (s *Server) GetV1Whoami(w http.ResponseWriter, r *http.Request, _ gen.GetV1WhoamiParams) {
	c := callerFrom(r)
	type assignment struct {
		Workspace  string            `json:"workspace"`
		Operations []model.Operation `json:"operations"`
	}
	out := struct {
		Principal   string           `json:"principal"`
		CallerType  model.CallerType `json:"caller_type"`
		Assignments []assignment     `json:"assignments"`
	}{Principal: c.Principal, CallerType: c.CallerType(""), Assignments: []assignment{}}
	for _, a := range c.Assignments {
		ops := a.Operations
		// Never advertise an operation the caller type can't use.
		var allowed []model.Operation
		for _, op := range ops {
			if c.CallerType(a.Workspace).Allows(op) {
				allowed = append(allowed, op)
			}
		}
		out.Assignments = append(out.Assignments, assignment{Workspace: a.Workspace, Operations: allowed})
	}
	writeJSON(w, http.StatusOK, out)
}

const maxResolveLocations = 500

// Resolve reasons.
const (
	reasonOK           = "ok"
	reasonNotOnboarded = "not_onboarded"
	reasonNotAssigned  = "not_assigned"
)

type resolveResult struct {
	Workspace *string `json:"workspace"`
	Reason    string  `json:"reason"`
}

// PostV1WorkspacesResolve maps state locations to workspaces with a longest-prefix
// lookup over every registered location (T077). A location owned by a workspace the
// caller isn't assigned to reports not_assigned without naming the workspace, so the
// registry can't be enumerated by probing.
func (s *Server) PostV1WorkspacesResolve(w http.ResponseWriter, r *http.Request, _ gen.PostV1WorkspacesResolveParams) {
	c := callerFrom(r)
	// An unassigned caller could otherwise probe which locations are onboarded.
	if !s.requireAssignment(w, r, c) {
		return
	}
	var body gen.PostV1WorkspacesResolveJSONBody
	if err := decodeJSON(r, &body); err != nil {
		s.problem(w, r, err)
		return
	}
	if len(body.Locations) == 0 || len(body.Locations) > maxResolveLocations {
		s.problem(w, r, invalid(fmt.Sprintf("Send between 1 and %d locations.", maxResolveLocations)))
		return
	}
	refs := make([]model.StateRef, len(body.Locations))
	for i, l := range body.Locations {
		ref, err := toStateRef(l)
		if err != nil {
			s.problem(w, r, invalid(fmt.Sprintf("Location %d: %v.", i, err)))
			return
		}
		refs[i] = ref
	}
	_, locs, err := s.workspaces.get(r.Context())
	if err != nil {
		s.problem(w, r, err)
		return
	}
	results := make([]resolveResult, len(refs))
	for i, ref := range refs {
		loc, found := model.Lookup(locs, ref)
		switch _, assigned := c.Assignment(loc.Workspace); {
		case !found:
			results[i] = resolveResult{Reason: reasonNotOnboarded}
		case !assigned:
			results[i] = resolveResult{Reason: reasonNotAssigned}
		default:
			results[i] = resolveResult{Workspace: ptr(loc.Workspace), Reason: reasonOK}
		}
	}
	writeJSON(w, http.StatusOK, struct {
		Results []resolveResult `json:"results"`
	}{results})
}

func toStateRef(l gen.StateLocationRef) (model.StateRef, error) {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	ref := model.StateRef{Backend: model.Backend(l.Backend), Account: str(l.Account), Container: str(l.Container), Bucket: str(l.Bucket), Key: str(l.Key)}
	switch ref.Backend {
	case model.BackendAzureRM:
		if ref.Account == "" || ref.Container == "" || ref.Bucket != "" {
			return ref, fmt.Errorf("azurerm needs account and container and no bucket")
		}
	case model.BackendGCS:
		if ref.Bucket == "" || ref.Account != "" || ref.Container != "" {
			return ref, fmt.Errorf("gcs needs bucket and no account or container")
		}
	default:
		return ref, fmt.Errorf("backend must be azurerm or gcs")
	}
	for _, v := range []string{ref.Account, ref.Container, ref.Bucket, ref.Key} {
		if len(v) > 1024 {
			return ref, fmt.Errorf("a field is longer than 1024 bytes")
		}
	}
	return ref, nil
}
