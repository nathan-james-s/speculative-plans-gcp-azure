// Package permcheck is the permission drift check (FR-048): it reads every
// permission and credential of a live deployment and fails if
//
//   - any plan identity can write, delete, or lock anything other than its own
//     dispatch messages and its own runs' new output (Principle I);
//   - any plan identity can read state outside its own workspace's locations, or
//     another workspace's secrets (Principle IV);
//   - any runner (plan) identity can reach the record store or platform storage
//     outside its own workspace prefix (FR-049);
//   - any caller can reach state, secrets, the record store, platform storage, or
//     queues directly (Principle II, FR-011);
//   - any platform identity has a key, client secret, certificate, or a
//     federated credential from an issuer the deployment did not configure
//     (Principle IV, FR-013, FR-053).
//
// The rules here are host-neutral. Each host's collector (azure.go, and gcp.go
// for the GCP host) turns the cloud's own permission model into an Inventory:
// which protected resource each grant reaches and what it lets the holder do
// there.
package permcheck

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
)

// Kind is what a protected resource is.
type Kind string

const (
	KindState    Kind = "state"            // a state container or bucket (or a prefix of one)
	KindSecret   Kind = "secret"           // a secret, or a whole secret store
	KindPlatform Kind = "platform-storage" // platform blob or object storage
	KindRecords  Kind = "records"          // the record store
	KindQueue    Kind = "queue"            // a dispatch queue or runner job
	KindOther    Kind = "other"            // any other resource
)

// Access is what a grant lets its holder do on a resource.
type Access struct {
	Read   bool // read data
	List   bool // list objects
	Create bool // create new objects, never overwrite
	Write  bool // overwrite, delete, or change (data or the resource itself)
	Lock   bool // take the state lock (a blob lease, a lock object)
	// Consume is receiving and deleting dispatch messages.
	Consume bool
	// Admin is changing access control, or obtaining keys that bypass it.
	Admin bool
}

// Any reports whether the grant gives any access at all.
func (a Access) Any() bool {
	return a.Read || a.List || a.Create || a.Write || a.Lock || a.Consume || a.Admin
}

func (a Access) String() string {
	var parts []string
	for _, p := range []struct {
		on   bool
		name string
	}{{a.Read, "read"}, {a.List, "list"}, {a.Create, "create"}, {a.Write, "write"}, {a.Lock, "lock"}, {a.Consume, "consume"}, {a.Admin, "admin"}} {
		if p.on {
			parts = append(parts, p.name)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "+")
}

// Location is a state location: a store (account or bucket), an optional
// container, and an optional key prefix.
type Location struct {
	Store     string
	Container string
	Prefix    string
}

func (l Location) String() string {
	s := l.Store
	if l.Container != "" {
		s += "/" + l.Container
	}
	if l.Prefix != "" {
		s += "/" + l.Prefix
	}
	return s
}

// overlaps reports whether any key could be under both locations.
func (l Location) overlaps(o Location) bool {
	if l.Store != o.Store || l.Container != o.Container {
		return false
	}
	return strings.HasPrefix(l.Prefix, o.Prefix) || strings.HasPrefix(o.Prefix, l.Prefix)
}

// within reports whether every key under l is under o.
func (l Location) within(o Location) bool {
	return l.Store == o.Store && l.Container == o.Container && strings.HasPrefix(l.Prefix, o.Prefix)
}

// Resource is one protected resource a grant reaches.
type Resource struct {
	Kind Kind
	// ID is the cloud's identifier, for the report.
	ID string
	// Location is set for state.
	Location Location
	// Workspace is the workspace a queue, secret, or prefix belongs to, when known.
	Workspace string
	// Paths, when not empty, limits the grant to object keys matching one of these
	// patterns (path.Match syntax, with a trailing "*" matching any suffix). Empty
	// means every object of the resource.
	Paths []string
	// Exact, with Paths, means Paths are exact object names, not prefixes.
	Exact bool
	// Name is a secret's name.
	Name string
}

// Grant is one permission: a principal's access to a resource.
type Grant struct {
	Principal string
	Role      string
	Resource  Resource
	Access    Access
	// NotReadOnly are the role's control-plane actions or permissions that the
	// read-only rule (ReadActionAllowed, the rule of extra_read_actions) refuses.
	// A plan identity may hold none.
	NotReadOnly []string
	// Via is how the grant was found (scope and role assignment), for the report.
	Via string
}

// Credential is a long-lived credential or a trust that can mint tokens.
type Credential struct {
	Principal string
	// Kind is "password", "certificate", "key", or "federated".
	Kind string
	// Issuer and Subject are set for federated credentials.
	Issuer  string
	Subject string
	Detail  string
}

// Workspace is one workspace as deployed.
type Workspace struct {
	Name          string
	PlanPrincipal string
	Locations     []Location
	// Secrets are the secret names its plan identity may read.
	Secrets []string
}

// WarmRunner is a workspace's warm runner (FR-059) as deployed: the
// long-lived runner instance that waits for the workspace's next run.
type WarmRunner struct {
	Workspace string
	Name      string
	// Principals are every identity the instance can run as.
	Principals []string
}

// Inventory is everything the rules need about one deployment.
type Inventory struct {
	Host       string
	Workspaces []Workspace
	// WarmRunners are the deployment's warm runners; each must run as its
	// workspace's plan identity and nothing else.
	WarmRunners []WarmRunner
	// Callers are every principal that can obtain a token for the Plan API.
	Callers []string
	// PlatformPrincipals are the platform's own identities besides plan
	// identities (the API's identity, sign-in applications).
	PlatformPrincipals []string
	Grants             []Grant
	Credentials        []Credential
	// AllowedIssuers are federated credential issuers the deployment configures
	// on purpose (cross-cloud federation). Any other is a finding.
	AllowedIssuers []string
	// Names maps principals to readable names for the report.
	Names map[string]string
}

// Finding is one violation.
type Finding struct {
	Rule      string
	Principal string
	Detail    string
}

func (f Finding) String() string { return fmt.Sprintf("[%s] %s: %s", f.Rule, f.Principal, f.Detail) }

// Rule names.
const (
	RulePlanWrite      = "plan-identity-write"
	RulePlanLock       = "plan-identity-lock"
	RuleCrossWorkspace = "plan-identity-cross-workspace"
	RuleRunnerRecords  = "runner-shared-records"
	RuleCallerAccess   = "caller-direct-access"
	RuleCredential     = "long-lived-credential"
	RuleUnknownPlan    = "plan-identity-unknown"
	// RulePlanNotReadOnly: a plan identity holds an action or permission outside
	// the read-only rule that deploy/* applies to extra_read_actions.
	RulePlanNotReadOnly = "plan-identity-not-read-only"
	// RuleWarmIdentity: a warm runner can run as something other than exactly
	// its workspace's plan identity, so what is proven for the job's identity
	// would not hold for it.
	RuleWarmIdentity = "warm-runner-identity"
)

// Check applies every rule to inv and returns the findings, sorted.
func Check(inv Inventory) []Finding {
	var out []Finding
	name := func(p string) string {
		if n := inv.Names[p]; n != "" {
			return n + " (" + p + ")"
		}
		return p
	}
	add := func(rule, principal, format string, args ...any) {
		out = append(out, Finding{Rule: rule, Principal: name(principal), Detail: fmt.Sprintf(format, args...)})
	}

	byPlan := map[string]Workspace{}
	for _, w := range inv.Workspaces {
		if w.PlanPrincipal == "" {
			add(RuleUnknownPlan, w.Name, "workspace %s has no plan identity in the inventory", w.Name)
			continue
		}
		byPlan[w.PlanPrincipal] = w
	}
	callers := map[string]bool{}
	for _, c := range inv.Callers {
		callers[c] = true
	}
	for _, wr := range inv.WarmRunners {
		var plan string
		for _, w := range inv.Workspaces {
			if w.Name == wr.Workspace {
				plan = w.PlanPrincipal
			}
		}
		switch {
		case plan == "":
			add(RuleWarmIdentity, wr.Name, "warm runner %s serves workspace %q, which has no plan identity in the inventory", wr.Name, wr.Workspace)
		case len(wr.Principals) != 1 || wr.Principals[0] != plan:
			add(RuleWarmIdentity, wr.Name, "warm runner %s of %s can run as %v; it must run as the workspace's plan identity %s and nothing else", wr.Name, wr.Workspace, wr.Principals, name(plan))
		}
	}

	for _, g := range inv.Grants {
		if w, ok := byPlan[g.Principal]; ok {
			checkPlanGrant(w, inv.Workspaces, g, func(rule, format string, args ...any) { add(rule, g.Principal, format, args...) })
		}
		if callers[g.Principal] && g.Resource.Kind != KindOther && g.Access.Any() {
			add(RuleCallerAccess, g.Principal, "a caller has %s on %s %s (%s)", g.Access, g.Resource.Kind, g.Resource.ID, g.Via)
		}
		if callers[g.Principal] && g.Resource.Kind == KindOther && g.Access.Admin {
			add(RuleCallerAccess, g.Principal, "a caller can change access control or read keys at %s (%s)", g.Resource.ID, g.Via)
		}
	}

	platform := map[string]bool{}
	for _, p := range inv.PlatformPrincipals {
		platform[p] = true
	}
	for p := range byPlan {
		platform[p] = true
	}
	for _, c := range inv.Credentials {
		if !platform[c.Principal] {
			continue
		}
		switch c.Kind {
		case "federated":
			if !slices.Contains(inv.AllowedIssuers, c.Issuer) {
				add(RuleCredential, c.Principal, "a federated credential trusts issuer %s (subject %s), which the deployment does not configure; anyone holding that issuer's key can act as this identity", c.Issuer, c.Subject)
			}
		default:
			add(RuleCredential, c.Principal, "a platform identity has a %s credential: %s", c.Kind, c.Detail)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Rule != out[j].Rule {
			return out[i].Rule < out[j].Rule
		}
		if out[i].Principal != out[j].Principal {
			return out[i].Principal < out[j].Principal
		}
		return out[i].Detail < out[j].Detail
	})
	return out
}

func checkPlanGrant(w Workspace, all []Workspace, g Grant, add func(rule, format string, args ...any)) {
	r, a := g.Resource, g.Access
	if len(g.NotReadOnly) > 0 {
		add(RulePlanNotReadOnly, "the plan identity of %s holds %s, outside the read-only rule of extra_read_actions (%s)", w.Name, strings.Join(g.NotReadOnly, ", "), g.Via)
	}
	if a.Lock {
		add(RulePlanLock, "the plan identity of %s can take a lock on %s %s (%s)", w.Name, r.Kind, r.ID, g.Via)
	}
	if a.Admin {
		add(RulePlanWrite, "the plan identity of %s can change access control or read keys on %s %s (%s)", w.Name, r.Kind, r.ID, g.Via)
	}
	switch r.Kind {
	case KindQueue:
		// Receiving and deleting its own dispatch messages is how a runner claims
		// a run (contracts/runner.md).
		if r.Workspace != w.Name {
			add(RuleCrossWorkspace, "the plan identity of %s has %s on another workspace's queue %s (%s)", w.Name, a, r.ID, g.Via)
		} else if a.Write || a.Create {
			add(RulePlanWrite, "the plan identity of %s can send to or change its queue %s (%s)", w.Name, r.ID, g.Via)
		}
	case KindRecords:
		if a.Any() {
			add(RuleRunnerRecords, "the plan identity of %s has %s on the record store %s (%s)", w.Name, a, r.ID, g.Via)
		}
	case KindPlatform:
		own := "ws/" + w.Name + "/"
		outputs := own + "runs/*/out/*"
		if a.Write {
			add(RulePlanWrite, "the plan identity of %s can overwrite or delete platform objects in %s (%s)", w.Name, r.ID, g.Via)
		}
		if a.List && !pathsWithin(r.Paths, own) {
			add(RuleRunnerRecords, "the plan identity of %s can list platform storage outside %s (%s)", w.Name, own, g.Via)
		}
		if a.Read && !pathsWithin(r.Paths, own) && !onlyPolicyArchive(r) {
			add(RuleRunnerRecords, "the plan identity of %s can read platform storage outside %s: %v (%s)", w.Name, own, describePaths(r.Paths), g.Via)
		}
		if a.Create && !pathsWithin(r.Paths, outputs) {
			add(RulePlanWrite, "the plan identity of %s can create platform objects outside its runs' output %s: %v (%s)", w.Name, outputs, describePaths(r.Paths), g.Via)
		}
	case KindState:
		if a.Write || a.Create {
			add(RulePlanWrite, "the plan identity of %s can write state in %s (%s)", w.Name, r.Location, g.Via)
		}
		if !a.Read && !a.List {
			return
		}
		covered := false
		for _, l := range w.Locations {
			if r.Location.within(l) {
				covered = true
			}
		}
		if !covered {
			add(RuleCrossWorkspace, "the plan identity of %s can read state at %s, which is not one of its workspace's locations %v (%s)", w.Name, r.Location, w.Locations, g.Via)
		}
		for _, o := range all {
			if o.Name == w.Name {
				continue
			}
			for _, l := range o.Locations {
				if r.Location.overlaps(l) {
					add(RuleCrossWorkspace, "the plan identity of %s can read state of workspace %s at %s (%s)", w.Name, o.Name, l, g.Via)
				}
			}
		}
	case KindSecret:
		if a.Write || a.Create {
			add(RulePlanWrite, "the plan identity of %s can change secret %s (%s)", w.Name, r.ID, g.Via)
		}
		if (a.Read || a.List) && (r.Name == "" || !slices.Contains(w.Secrets, r.Name)) {
			what := "the whole secret store"
			if r.Name != "" {
				what = "secret " + r.Name
			}
			add(RuleCrossWorkspace, "the plan identity of %s can read %s, which is not mapped to its workspace (%s)", w.Name, what, g.Via)
		}
	case KindOther:
		if a.Write || a.Create {
			add(RulePlanWrite, "the plan identity of %s can change resources at %s with role %s (%s)", w.Name, r.ID, g.Role, g.Via)
		}
	}
}

// PlanPolicyArchiveKey is the one object outside its workspace's prefix that a
// runner may read: the deployment's plan policy archive, under one fixed name
// on both hosts (contracts/deploy-variables.md, plan_policy_bundle;
// modules/azure-platform and modules/gcp-platform, policy.tf), when the
// deployment has one. Each host's inventory marks a grant limited to one
// object by its exact name (GCP: an IAM condition resource.name == ...;
// Azure: an ABAC condition blobs:path StringEquals ...) as Exact, so a prefix
// condition on the same text is not mistaken for it.
const PlanPolicyArchiveKey = "policy/plan-policy.tar.gz"

// onlyPolicyArchive reports whether r is exactly the plan policy archive: one
// object by its exact name, not a prefix that would also cover others.
func onlyPolicyArchive(r Resource) bool {
	return r.Exact && len(r.Paths) == 1 && r.Paths[0] == PlanPolicyArchiveKey
}

// pathsWithin reports whether every key matching one of patterns is under the
// pattern want (both may end in "*"). An empty pattern list means "everything".
func pathsWithin(patterns []string, want string) bool {
	if len(patterns) == 0 {
		return false
	}
	for _, p := range patterns {
		if !patternWithin(p, want) {
			return false
		}
	}
	return true
}

// patternWithin: a pattern is within want if, with its trailing "*" removed,
// it matches want's own prefix rule. Patterns are prefixes ("ws/a/") or
// path.Match globs ending in "*" ("ws/a/runs/*/out/*").
func patternWithin(p, want string) bool {
	if !strings.ContainsAny(want, "*?[") {
		// want is a plain prefix.
		lit := p
		if i := strings.IndexAny(p, "*?["); i >= 0 {
			lit = p[:i]
		}
		return strings.HasPrefix(lit, want)
	}
	// Both globs: p must be at least as narrow as want, segment by segment.
	ps, ws := strings.Split(p, "/"), strings.Split(want, "/")
	if len(ps) < len(ws) {
		return false
	}
	for i, wseg := range ws {
		pseg := ps[i]
		if i == len(ws)-1 && wseg == "*" {
			return true
		}
		if ok, _ := path.Match(wseg, pseg); !ok && pseg != wseg {
			return false
		}
		if strings.ContainsAny(pseg, "*?[") && pseg != wseg {
			return false
		}
	}
	return len(ps) == len(ws)
}

func describePaths(p []string) any {
	if len(p) == 0 {
		return "every object"
	}
	return p
}
