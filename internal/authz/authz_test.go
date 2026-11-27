package authz

import (
	"context"
	"fmt"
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

func put(t *testing.T, rs iface.RecordStore, a model.Assignment) {
	t.Helper()
	if _, err := iface.PutJSON(context.Background(), rs, iface.KindAssignment, AssignmentKey(a.Principal, a.Workspace), a, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
}

func TestPrincipalKey(t *testing.T) {
	cases := map[string]string{
		"entra:abc-1":         "entra%3Aabc-1",
		"github:12/34":        "github%3A12%2F34",
		"google:a.b@x.com":    "google%3Aa.b@x.com",
		"google:a~b#c?d\\e/f": "google%3Aa%7Eb%23c%3Fd%5Ce%2Ff",
	}
	for in, want := range cases {
		if got := PrincipalKey(in); got != want {
			t.Errorf("PrincipalKey(%q) = %q, want %q", in, got, want)
		}
	}
	// One principal's prefix must not match another principal's keys.
	if AssignmentKey("github:1/2", "ws")[:len(PrincipalKey("github:1")+"~")] == PrincipalKey("github:1")+"~" {
		t.Error("principal prefixes collide")
	}
}

func TestLoadAndAuthorize(t *testing.T) {
	ctx := context.Background()
	rs := memory.NewRecordStore()
	q := &model.Quota{RunsPerHour: 5, MaxConcurrent: 1}
	put(t, rs, model.Assignment{Principal: "entra:dev", CallerType: model.CallerDeveloper, Workspace: "pay", Operations: []model.Operation{model.OpPlan, model.OpGenerate}})
	put(t, rs, model.Assignment{Principal: "entra:dev", CallerType: model.CallerDeveloper, Workspace: "search", Operations: []model.Operation{model.OpDrift}})
	put(t, rs, model.Assignment{Principal: "github:1/2", CallerType: model.CallerCloudAgent, Workspace: "pay", Operations: []model.Operation{model.OpPlan}})
	put(t, rs, model.Assignment{Principal: "google:sa@x", CallerType: model.CallerService, Workspace: "pay", Operations: []model.Operation{model.OpDrift}, Quota: q})
	// Records that must be ignored: a generate grant to a cloud agent written
	// around the apply-time check, a record filed under another principal's key,
	// and garbage.
	_, _ = iface.PutJSON(ctx, rs, iface.KindAssignment, AssignmentKey("github:1/2", "search"),
		model.Assignment{Principal: "github:1/2", CallerType: model.CallerCloudAgent, Workspace: "search", Operations: []model.Operation{model.OpGenerate}}, iface.Precondition{})
	_, _ = iface.PutJSON(ctx, rs, iface.KindAssignment, AssignmentKey("entra:dev", "stolen"),
		model.Assignment{Principal: "entra:other", CallerType: model.CallerDeveloper, Workspace: "stolen", Operations: []model.Operation{model.OpPlan}}, iface.Precondition{})
	_, _ = rs.Put(ctx, iface.KindAssignment, AssignmentKey("entra:dev", "junk"), []byte("{"), iface.Precondition{})

	var invalid []string
	a := &Authorizer{Records: rs, Admins: []string{"entra:admin"}, OnInvalid: func(k string, _ error) { invalid = append(invalid, k) }}
	load := func(id auth.Identity) Caller {
		c, err := a.Load(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	dev := load(auth.Identity{Principal: "entra:dev"})
	if len(dev.Assignments) != 2 || dev.Admin || len(invalid) != 2 {
		t.Fatalf("dev assignments %+v, invalid %v", dev.Assignments, invalid)
	}
	agent := load(auth.Identity{Principal: "github:1/2"})
	if len(agent.Assignments) != 1 {
		t.Fatalf("cloud agent kept a generate grant: %+v", agent.Assignments)
	}
	local := load(auth.Identity{Principal: "entra:dev", AgentClient: true})
	svc := load(auth.Identity{Principal: "google:sa@x"})
	stranger := load(auth.Identity{Principal: "entra:nobody"})
	admin := load(auth.Identity{Principal: "entra:admin"})
	if !admin.Admin {
		t.Error("admin not recognised")
	}

	cases := []struct {
		name  string
		c     Caller
		ws    string
		op    model.RunOperation
		check apierr.Check
		ct    model.CallerType
	}{
		{"dev plan", dev, "pay", model.RunPlan, "", model.CallerDeveloper},
		{"dev generate", dev, "pay", model.RunGenerate, "", model.CallerDeveloper},
		{"dev drift not assigned op", dev, "pay", model.RunDriftFull, apierr.CheckAuthorization, ""},
		{"dev drift other ws", dev, "search", model.RunDriftRefresh, "", model.CallerDeveloper},
		{"dev unassigned ws", dev, "other", model.RunPlan, apierr.CheckAuthorization, ""},
		{"local agent generate", local, "pay", model.RunGenerate, "", model.CallerLocalAgent},
		{"cloud agent plan", agent, "pay", model.RunPlan, "", model.CallerCloudAgent},
		{"cloud agent generate", agent, "pay", model.RunGenerate, apierr.CheckOperationNotAllowed, ""},
		{"cloud agent generate forged record", agent, "search", model.RunGenerate, apierr.CheckOperationNotAllowed, ""},
		{"service generate", svc, "pay", model.RunGenerate, apierr.CheckOperationNotAllowed, ""},
		{"service drift", svc, "pay", model.RunDriftRefresh, "", model.CallerService},
		{"stranger", stranger, "pay", model.RunPlan, apierr.CheckAuthorization, ""},
		{"admin is not an operator", admin, "pay", model.RunPlan, apierr.CheckAuthorization, ""},
		{"unknown op", dev, "pay", "apply", apierr.CheckOperationNotAllowed, ""},
	}
	for _, tc := range cases {
		d, p := tc.c.Authorize(tc.ws, tc.op)
		switch {
		case tc.check == "" && p != nil:
			t.Errorf("%s: denied: %v", tc.name, p)
		case tc.check != "" && (p == nil || p.Check != tc.check):
			t.Errorf("%s: problem %v, want check %s", tc.name, p, tc.check)
		case tc.check == "" && d.CallerType != tc.ct:
			t.Errorf("%s: caller type %s, want %s", tc.name, d.CallerType, tc.ct)
		}
	}
	if d, _ := svc.Authorize("pay", model.RunDriftRefresh); d.Quota == nil || *d.Quota != *q {
		t.Error("service quota not returned")
	}
}

func TestQuotas(t *testing.T) {
	ctx := context.Background()
	rs := memory.NewRecordStore()
	now := time.Date(2026, 11, 17, 0, 30, 0, 0, time.UTC) // just after midnight: spans two days
	q := &Quotas{Records: rs, MaxConcurrent: 3, Now: func() time.Time { return now }}
	statuses := map[string]model.RunStatus{}
	status := func(_ context.Context, id string) (model.RunStatus, error) {
		s, ok := statuses[id]
		if !ok {
			return "", iface.ErrNotFound
		}
		return s, nil
	}
	const who = "google:sa@x"
	quota := &model.Quota{RunsPerHour: 2, MaxConcurrent: 1}
	reserve := func(id, ws string, ct model.CallerType, quota *model.Quota) *apierr.Problem {
		p := q.Reserve(ctx, who, ws, id, ct, quota, status)
		if p == nil {
			statuses[id] = model.StatusQueued
		}
		return p
	}

	if p := reserve("r1", "pay", model.CallerService, quota); p != nil {
		t.Fatalf("empty history refused: %v", p)
	}
	statuses["r1"] = model.StatusRunning
	now = now.Add(50 * time.Minute) // past midnight: no day buckets to cross
	if p := reserve("x", "pay", model.CallerService, quota); p == nil || p.Check != apierr.CheckQuota {
		t.Fatalf("concurrency cap not enforced: %v", p)
	}
	statuses["r1"] = model.StatusSucceeded
	if p := reserve("r2", "pay", model.CallerService, quota); p != nil {
		t.Fatalf("second run refused: %v", p)
	}
	statuses["r2"] = model.StatusFailed
	if p := reserve("x", "pay", model.CallerService, quota); p == nil || p.Status != 429 {
		t.Fatalf("hourly quota not enforced: %v", p)
	}
	if p := reserve("s1", "search", model.CallerService, quota); p != nil {
		t.Fatalf("quota leaked across workspaces: %v", p)
	}
	statuses["s1"] = model.StatusSucceeded
	// Runs older than an hour don't count toward the hourly quota.
	now = now.Add(time.Hour)
	if p := reserve("r3", "pay", model.CallerService, quota); p != nil {
		t.Fatalf("old runs counted: %v", p)
	}
	statuses["r3"] = model.StatusSucceeded
	// The global cap counts unfinished runs in every workspace.
	for i, ws := range []string{"w1", "w2", "w3"} {
		if p := reserve(fmt.Sprint("a", i), ws, model.CallerDeveloper, nil); p != nil {
			t.Fatal(p)
		}
	}
	if p := reserve("x", "w4", model.CallerDeveloper, nil); p == nil {
		t.Fatal("global concurrent cap not enforced")
	}
	// A released reservation counts for nothing; a finished run frees its slot.
	if err := q.Release(ctx, who, "a2"); err != nil {
		t.Fatal(err)
	}
	if p := reserve("a3", "w4", model.CallerDeveloper, nil); p != nil {
		t.Fatalf("released reservation counted: %v", p)
	}
	statuses["a3"] = model.StatusSucceeded
	if p := reserve("a4", "w4", model.CallerDeveloper, nil); p != nil {
		t.Fatalf("finished run counted: %v", p)
	}
	// Finished entries are not read again, and expired ones are dropped.
	delete(statuses, "a3")
	now = now.Add(25 * time.Hour)
	if p := reserve("late", "w4", model.CallerDeveloper, nil); p != nil {
		t.Fatalf("day-old runs counted: %v", p)
	}
	var rec QuotaRecord
	if _, err := iface.GetJSON(ctx, rs, iface.KindDedupe, QuotaKey(who), &rec); err != nil || len(rec.Runs) != 1 {
		t.Errorf("record kept %d runs, want only the new one: %+v", len(rec.Runs), rec)
	}
	if rec.Expired(now) || !rec.Expired(now.Add(activeWindow+time.Minute)) {
		t.Error("Expired is wrong")
	}
}

// Below every limit a reservation looks up none of the caller's runs; at a limit
// it looks up each unfinished run once per request, also across retries. Before,
// every reservation looked up every unfinished run on every attempt, and on a live
// deployment 100 concurrent submissions of one caller (limit 400) took over two
// minutes each.
func TestReserveLooksUpRunsOnlyAtALimit(t *testing.T) {
	ctx := context.Background()
	rs := memory.NewRecordStore()
	q := &Quotas{Records: rs, MaxConcurrent: 400, Now: time.Now}
	var lookups atomic.Int32
	var mu sync.Mutex
	statuses := map[string]model.RunStatus{}
	status := func(_ context.Context, id string) (model.RunStatus, error) {
		lookups.Add(1)
		mu.Lock()
		defer mu.Unlock()
		if s, ok := statuses[id]; ok {
			return s, nil
		}
		return model.StatusRunning, nil
	}
	var wg sync.WaitGroup
	var refused atomic.Int32
	for i := range 100 {
		wg.Go(func() {
			if q.Reserve(ctx, "entra:dev", "pay", fmt.Sprint("r", i), model.CallerDeveloper, nil, status) != nil {
				refused.Add(1)
			}
		})
	}
	wg.Wait()
	if refused.Load() != 0 || lookups.Load() != 0 {
		t.Fatalf("100 concurrent reservations below the limit: %d refused, %d run look-ups, want none", refused.Load(), lookups.Load())
	}

	// At a limit of 100, with half of the runs finished: one reservation looks
	// each unfinished run up once, marks the finished ones, and passes.
	q.MaxConcurrent = 100
	mu.Lock()
	for i := range 50 {
		statuses[fmt.Sprint("r", i)] = model.StatusSucceeded
	}
	mu.Unlock()
	if p := q.Reserve(ctx, "entra:dev", "pay", "next", model.CallerDeveloper, nil, status); p != nil {
		t.Fatalf("finished runs counted at the limit: %v", p)
	}
	if n := lookups.Load(); n != 100 {
		t.Errorf("%d look-ups at the limit, want one per unfinished run (100)", n)
	}
	// The finished runs are on record now: the next reservation, under the limit
	// (51 unfinished), looks nothing up.
	lookups.Store(0)
	if p := q.Reserve(ctx, "entra:dev", "pay", "after", model.CallerDeveloper, nil, status); p != nil || lookups.Load() != 0 {
		t.Errorf("after the limit was checked: %v, %d look-ups", p, lookups.Load())
	}
	// Still at the limit after the look-ups: refused.
	q.MaxConcurrent = 52
	if p := q.Reserve(ctx, "entra:dev", "pay", "over", model.CallerDeveloper, nil, status); p == nil || p.Check != apierr.CheckQuota {
		t.Errorf("over the limit after look-ups: %v", p)
	}
}

// Requests racing at a limit, as from several API instances, can't all pass:
// the check and the reservation are one conditional write.
func TestQuotaReservationIsExactUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	rs := memory.NewRecordStore()
	q := &Quotas{Records: rs, MaxConcurrent: 3, Now: time.Now}
	active := func(context.Context, string) (model.RunStatus, error) { return model.StatusRunning, nil }
	quota := &model.Quota{RunsPerHour: 100, MaxConcurrent: 2}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Go(func() {
			if q.Reserve(ctx, "google:sa@x", "pay", fmt.Sprint("r", i), model.CallerService, quota, active) == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if n := wins.Load(); n != 2 {
		t.Errorf("%d reservations passed a concurrency quota of 2", n)
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter(60, 2, func() time.Time { return now })
	first, second, third := l.Allow("a"), l.Allow("a"), l.Allow("a")
	if !first || !second || third {
		t.Fatal("burst not enforced")
	}
	if !l.Allow("b") {
		t.Fatal("limit leaked across keys")
	}
	now = now.Add(time.Second)
	if !l.Allow("a") {
		t.Fatal("bucket did not refill")
	}
	now = now.Add(time.Hour)
	if l.Allow("idle"); len(l.buckets) != 1 {
		t.Errorf("idle keys were not swept: %d buckets", len(l.buckets))
	}
}

// A full table never refuses a new key: the keys used longest ago make room,
// the table stays within its bound, and keys in use keep their state.
func TestLimiterEvictsRatherThanRefusing(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter(60, 1, func() time.Time { return now })
	l.maxKeys = 20
	// Twenty clients, each at its limit, one a millisecond.
	for i := range 20 {
		now = now.Add(time.Millisecond)
		k := fmt.Sprintf("client-%02d", i)
		if !l.Allow(k) || l.Allow(k) {
			t.Fatalf("%s: burst of 1 not enforced", k)
		}
	}
	// Nothing is idle long enough to sweep, and the table is full: a flood of
	// new keys is still served, each within its own limit.
	for i := range 100 {
		now = now.Add(time.Millisecond)
		k := fmt.Sprintf("new-%03d", i)
		if !l.Allow(k) {
			t.Fatalf("%s was refused because the table is full", k)
		}
		if l.Allow(k) {
			t.Fatalf("%s: a new key in a full table has no limit", k)
		}
		if len(l.buckets) > l.maxKeys {
			t.Fatalf("%d buckets, bound %d", len(l.buckets), l.maxKeys)
		}
	}
	// The most recently used keys are the ones kept, still at their limit.
	if l.Allow("new-099") {
		t.Error("the most recent key lost its bucket")
	}
	if _, kept := l.buckets["client-00"]; kept {
		t.Error("the key used longest ago was kept while newer ones were evicted")
	}
}

// Eviction takes the keys used longest ago, a tenth of the table at a time.
func TestLimiterEvictionOrder(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter(60, 5, func() time.Time { return now })
	l.maxKeys = 30
	for i := range 30 {
		now = now.Add(time.Millisecond)
		l.Allow(fmt.Sprintf("k%02d", i))
	}
	now = now.Add(time.Millisecond)
	l.Allow("k00") // the oldest key is used again
	now = now.Add(time.Millisecond)
	if !l.Allow("newcomer") {
		t.Fatal("newcomer refused")
	}
	for _, gone := range []string{"k01", "k02", "k03"} {
		if _, ok := l.buckets[gone]; ok {
			t.Errorf("%s, among the three used longest ago, was kept", gone)
		}
	}
	for _, kept := range []string{"k00", "k04", "k29", "newcomer"} {
		if _, ok := l.buckets[kept]; !ok {
			t.Errorf("%s was evicted", kept)
		}
	}
	if len(l.buckets) != 28 {
		t.Errorf("%d buckets after evicting a tenth of 30 and adding one, want 28", len(l.buckets))
	}
}

// SeesRun: an admin sees every run; anyone else must be the requester and be
// assigned to the run's workspace now. The operations the assignment allows and
// the caller type don't matter: the rule is assignment.
func TestSeesRun(t *testing.T) {
	run := func(principal, ws string) model.Run {
		return model.Run{ID: "r", Workspace: ws, Requester: model.Requester{Principal: principal}}
	}
	assigned := func(id auth.Identity, ops []model.Operation, workspaces ...string) Caller {
		c := Caller{Identity: id}
		for _, ws := range workspaces {
			c.Assignments = append(c.Assignments, model.Assignment{Principal: id.Principal, Workspace: ws, CallerType: model.CallerDeveloper, Operations: ops})
		}
		return c
	}
	plan := []model.Operation{model.OpPlan}
	dev := auth.Identity{Principal: "entra:dev"}
	localAgent := auth.Identity{Principal: "entra:dev", AgentClient: true}
	cloudAgent := auth.Identity{Principal: "github:1/2", CallerType: model.CallerCloudAgent}
	service := auth.Identity{Principal: "google:sa@example.com", CallerType: model.CallerService}
	for _, tc := range []struct {
		name string
		c    Caller
		run  model.Run
		want bool
	}{
		{"requester assigned to the run's workspace", assigned(dev, plan, "a", "b"), run("entra:dev", "a"), true},
		{"requester assigned elsewhere only", assigned(dev, plan, "b"), run("entra:dev", "a"), false},
		{"requester with no assignment", assigned(dev, plan), run("entra:dev", "a"), false},
		{"another caller assigned to the workspace", assigned(dev, plan, "a"), run("entra:other", "a"), false},
		{"a run with no requester", assigned(dev, plan, "a"), run("", "a"), false},
		{"assignment narrowed to another operation", assigned(dev, []model.Operation{model.OpDrift}, "a"), run("entra:dev", "a"), true},
		{"local agent of an assigned developer", assigned(localAgent, plan, "a"), run("entra:dev", "a"), true},
		{"local agent of a developer removed from the workspace", assigned(localAgent, plan, "b"), run("entra:dev", "a"), false},
		{"cloud agent with its repository entry", assigned(cloudAgent, plan, "a"), run("github:1/2", "a"), true},
		{"cloud agent whose repository entry was removed", assigned(cloudAgent, plan, "b"), run("github:1/2", "a"), false},
		{"service caller with its entry", assigned(service, plan, "a"), run("google:sa@example.com", "a"), true},
		{"service caller whose entry was removed", assigned(service, plan, "b"), run("google:sa@example.com", "a"), false},
		{"admin with no assignment", Caller{Identity: auth.Identity{Principal: "entra:admin"}, Admin: true}, run("entra:dev", "a"), true},
	} {
		if got := tc.c.SeesRun(tc.run); got != tc.want {
			t.Errorf("%s: SeesRun = %v, want %v", tc.name, got, tc.want)
		}
	}
}
