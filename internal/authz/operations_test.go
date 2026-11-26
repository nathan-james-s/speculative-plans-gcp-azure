package authz

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The caller type a token fixes wins over the assignment, and a declared local
// agent is a local agent only where the assignment says developer (T082, T100).
func TestCallerTypeSources(t *testing.T) {
	all := []model.Operation{model.OpPlan, model.OpDrift, model.OpGenerate}
	devAs := model.Assignment{Principal: "x:1", CallerType: model.CallerDeveloper, Workspace: "pay", Operations: all}
	svcAs := model.Assignment{Principal: "x:1", CallerType: model.CallerService, Workspace: "pay", Operations: []model.Operation{model.OpDrift}}
	cases := []struct {
		name string
		id   auth.Identity
		as   model.Assignment
		want model.CallerType
	}{
		{"developer", auth.Identity{}, devAs, model.CallerDeveloper},
		{"agent client", auth.Identity{AgentClient: true}, devAs, model.CallerLocalAgent},
		{"declared agent", auth.Identity{DeclaredAgent: true}, devAs, model.CallerLocalAgent},
		{"declared agent can't change a service caller", auth.Identity{DeclaredAgent: true}, svcAs, model.CallerService},
		// An Entra agent identity mis-assigned as a developer is still a cloud
		// agent, so the generate grant in that assignment is useless to it.
		{"token-fixed cloud agent over a developer assignment", auth.Identity{CallerType: model.CallerCloudAgent}, devAs, model.CallerCloudAgent},
	}
	for _, tc := range cases {
		c := Caller{Identity: tc.id, Assignments: []model.Assignment{tc.as}}
		if got := c.CallerType("pay"); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	fixed := Caller{Identity: auth.Identity{CallerType: model.CallerCloudAgent}, Assignments: []model.Assignment{devAs}}
	if _, p := fixed.Authorize("pay", model.RunGenerate); p == nil || p.Check != apierr.CheckOperationNotAllowed {
		t.Errorf("token-fixed cloud agent allowed generate: %v", p)
	}
	if _, p := fixed.Authorize("pay", model.RunPlan); p != nil {
		t.Errorf("token-fixed cloud agent refused plan: %v", p)
	}
}

// CheckOperation refuses an operation the caller type can never run, whatever the
// request names, and lets everything else through to per-workspace checks (T091).
func TestCheckOperation(t *testing.T) {
	gen := []model.Operation{model.OpPlan, model.OpGenerate}
	cases := []struct {
		name string
		c    Caller
		op   model.RunOperation
		ok   bool
	}{
		{"developer generate", Caller{Assignments: []model.Assignment{{CallerType: model.CallerDeveloper, Workspace: "a", Operations: gen}}}, model.RunGenerate, true},
		{"local agent generate", Caller{Identity: auth.Identity{DeclaredAgent: true}, Assignments: []model.Assignment{{CallerType: model.CallerDeveloper, Workspace: "a", Operations: gen}}}, model.RunGenerate, true},
		{"cloud agent generate", Caller{Assignments: []model.Assignment{{CallerType: model.CallerCloudAgent, Workspace: "a"}}}, model.RunGenerate, false},
		{"service generate", Caller{Assignments: []model.Assignment{{CallerType: model.CallerService, Workspace: "a"}}}, model.RunGenerate, false},
		{"token-fixed cloud agent, no assignment", Caller{Identity: auth.Identity{CallerType: model.CallerCloudAgent}}, model.RunGenerate, false},
		{"service plan", Caller{Assignments: []model.Assignment{{CallerType: model.CallerService, Workspace: "a"}}}, model.RunDriftFull, true},
		// A principal that is a developer somewhere may ask; Authorize decides per
		// workspace.
		{"mixed types", Caller{Assignments: []model.Assignment{{CallerType: model.CallerService, Workspace: "a"}, {CallerType: model.CallerDeveloper, Workspace: "b"}}}, model.RunGenerate, true},
		// No assignments: refused later as not assigned, not here.
		{"unassigned", Caller{}, model.RunGenerate, true},
		{"unknown op", Caller{}, "apply", false},
	}
	for _, tc := range cases {
		p := tc.c.CheckOperation(tc.op)
		if tc.ok != (p == nil) || (p != nil && p.Check != apierr.CheckOperationNotAllowed) {
			t.Errorf("%s: %v", tc.name, p)
		}
	}
}

func TestServiceCallerNeedsQuota(t *testing.T) {
	q := &Quotas{Records: memory.NewRecordStore(), Now: time.Now}
	none := func(context.Context, string) (model.RunStatus, error) { return "", iface.ErrNotFound }
	for _, quota := range []*model.Quota{nil, {}, {RunsPerHour: 5}, {MaxConcurrent: 1}} {
		if p := q.Reserve(context.Background(), "google:sa@x", "pay", "r", model.CallerService, quota, none); p == nil || p.Check != apierr.CheckQuota {
			t.Errorf("service caller with quota %+v allowed: %v", quota, p)
		}
	}
	if p := q.Reserve(context.Background(), "entra:dev", "pay", "r", model.CallerDeveloper, nil, none); p != nil {
		t.Errorf("developer without quota refused: %v", p)
	}
}

// The pool admits at most Size service runs per workspace, even when many
// requests race from what could be different API instances (T095).
func TestServicePoolIsExactUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	rs := memory.NewRecordStore()
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	statuses := map[string]model.RunStatus{}
	status := func(_ context.Context, id string) (model.RunStatus, error) {
		mu.Lock()
		defer mu.Unlock()
		s, ok := statuses[id]
		if !ok {
			return "", iface.ErrNotFound
		}
		return s, nil
	}
	pool := func() *ServicePool { return &ServicePool{Records: rs, Size: 3, Now: func() time.Time { return now }} }

	const n = 40
	var admitted atomic.Int32
	var wg sync.WaitGroup
	ids := make([]string, n)
	for i := range n {
		ids[i] = "run" + string(rune('A'+i))
		wg.Go(func() {
			// A separate pool value per request, as on separate instances.
			if p := pool().Acquire(ctx, "pay", ids[i], status); p == nil {
				admitted.Add(1)
				mu.Lock()
				statuses[ids[i]] = model.StatusQueued
				mu.Unlock()
			} else if p.Check != apierr.CheckQuota || p.Status != 429 {
				t.Errorf("refusal %+v", p)
			}
		})
	}
	wg.Wait()
	if got := admitted.Load(); got != 3 {
		t.Fatalf("admitted %d concurrent service runs, want exactly 3", got)
	}
	// Another workspace has its own slots.
	if p := pool().Acquire(ctx, "search", "other", status); p != nil {
		t.Errorf("pool shared across workspaces: %v", p)
	}
	// A finished run frees its slot.
	mu.Lock()
	for id, st := range statuses {
		if st == model.StatusQueued {
			statuses[id] = model.StatusSucceeded
			break
		}
	}
	mu.Unlock()
	if p := pool().Acquire(ctx, "pay", "next", status); p != nil {
		t.Fatalf("slot of a finished run not reused: %v", p)
	}
	if p := pool().Acquire(ctx, "pay", "another", status); p == nil {
		t.Fatal("pool over capacity after reuse")
	}
}

func TestServicePoolClaimsAndRelease(t *testing.T) {
	ctx := context.Background()
	rs := memory.NewRecordStore()
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	p := &ServicePool{Records: rs, Size: 1, Now: func() time.Time { return now }}
	none := func(context.Context, string) (model.RunStatus, error) { return "", iface.ErrNotFound }

	if pr := p.Acquire(ctx, "pay", "r1", none); pr != nil {
		t.Fatal(pr)
	}
	// r1's run record isn't written yet: its claim holds within the grace period...
	if pr := p.Acquire(ctx, "pay", "r2", none); pr == nil {
		t.Fatal("a fresh claim was taken over")
	}
	// ...and is released explicitly when the run is never created.
	if err := p.Release(ctx, "pay", "r1"); err != nil {
		t.Fatal(err)
	}
	if pr := p.Acquire(ctx, "pay", "r2", none); pr != nil {
		t.Fatalf("released slot not reusable: %v", pr)
	}
	// Releasing someone else's slot does nothing.
	if err := p.Release(ctx, "pay", "r1"); err != nil {
		t.Fatal(err)
	}
	if pr := p.Acquire(ctx, "pay", "r3", none); pr == nil {
		t.Fatal("stale release freed another run's slot")
	}
	// A claim whose run never appeared is reclaimed after the grace period.
	now = now.Add(slotGrace)
	if pr := p.Acquire(ctx, "pay", "r3", none); pr != nil {
		t.Fatalf("abandoned claim never reclaimed: %v", pr)
	}
	// A store error fails closed.
	broken := func(context.Context, string) (model.RunStatus, error) { return "", context.DeadlineExceeded }
	if pr := p.Acquire(ctx, "pay", "r4", broken); pr == nil {
		t.Fatal("status error admitted a run")
	}
	// Size zero is off.
	if pr := (&ServicePool{Records: rs, Now: time.Now}).Acquire(ctx, "pay", "r5", none); pr != nil {
		t.Fatalf("disabled pool refused: %v", pr)
	}
}

// MarkFinished keeps the provenance the entry was created with.
func TestMarkFinishedKeepsProvenance(t *testing.T) {
	ctx := context.Background()
	rs := memory.NewRecordStore()
	created := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	src := model.BundleSource{Remote: "git@example.com:o/r", Revision: "abc123", Dirty: true}
	if err := Index(ctx, rs, "entra:dev", IndexEntry{RunID: "r1", Workspace: "pay", CreatedAt: created, Issuer: "https://issuer", Source: src}); err != nil {
		t.Fatal(err)
	}
	e, err := MarkFinished(ctx, rs, "entra:dev", IndexEntry{RunID: "r1", Workspace: "pay", CreatedAt: created}, false)
	if err != nil || !e.Finished || e.Issuer != "https://issuer" || e.Source != src {
		t.Fatalf("returned %+v, %v", e, err)
	}
	entries, _ := Entries(ctx, rs, IndexAll("entra:dev"))
	if len(entries) != 1 || entries[0].Issuer != "https://issuer" || entries[0].Source != src || !entries[0].Finished {
		t.Errorf("stored %+v", entries)
	}
}
