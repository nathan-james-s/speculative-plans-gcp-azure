package model

import (
	"strings"
	"testing"
)

func az(ws, container, prefix string) StateLocation {
	return StateLocation{Cloud: CloudAzure, Backend: BackendAzureRM, Account: "st", Container: container, Prefix: prefix, Workspace: ws}
}

func gcs(ws, bucket, prefix string) StateLocation {
	return StateLocation{Cloud: CloudGCP, Backend: BackendGCS, Bucket: bucket, Prefix: prefix, Workspace: ws}
}

func TestStateLocationValidate(t *testing.T) {
	cases := []struct {
		name string
		loc  StateLocation
		ok   bool
	}{
		{"azurerm ok", az("a", "c", ""), true},
		{"gcs ok", gcs("a", "b", "team/"), true},
		{"azurerm without container", StateLocation{Cloud: CloudAzure, Backend: BackendAzureRM, Account: "st", Workspace: "a"}, false},
		{"gcs with account", StateLocation{Cloud: CloudGCP, Backend: BackendGCS, Bucket: "b", Account: "st", Workspace: "a"}, false},
		{"backend and cloud disagree", StateLocation{Cloud: CloudGCP, Backend: BackendAzureRM, Account: "st", Container: "c", Workspace: "a"}, false},
		{"unsupported backend", StateLocation{Cloud: CloudAzure, Backend: "s3", Workspace: "a"}, false},
		{"prefix escapes", az("a", "c", "../x/"), false},
		{"absolute prefix", az("a", "c", "/x/"), false},
		{"no workspace", az("", "c", ""), false},
	}
	for _, tc := range cases {
		if err := tc.loc.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: Validate() error = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

func TestOverlapsAndLookup(t *testing.T) {
	if !Overlaps(az("a", "c", ""), az("b", "c", "team/")) {
		t.Error("whole container must overlap a prefix inside it")
	}
	if !Overlaps(az("a", "c", "team/"), az("b", "c", "team/dev/")) {
		t.Error("nested prefixes must overlap")
	}
	if Overlaps(az("a", "c", "a/"), az("b", "c", "b/")) {
		t.Error("sibling prefixes must not overlap")
	}
	if Overlaps(az("a", "c1", ""), az("b", "c2", "")) {
		t.Error("different containers must not overlap")
	}
	if Overlaps(az("a", "x", ""), gcs("b", "x", "")) {
		t.Error("different backends must not overlap")
	}

	locs := []StateLocation{az("payments", "shared", "payments/"), az("search", "shared", "search/"), gcs("payments", "state", "payments-dev/")}
	if err := ValidateLocations(locs); err != nil {
		t.Fatalf("ValidateLocations: %v", err)
	}
	got, ok := Lookup(locs, StateRef{Backend: BackendAzureRM, Account: "st", Container: "shared", Key: "search/app/terraform.tfstate"})
	if !ok || got.Workspace != "search" {
		t.Errorf("Lookup = %+v, %v; want workspace search", got, ok)
	}
	if _, ok := Lookup(locs, StateRef{Backend: BackendAzureRM, Account: "st", Container: "shared", Key: "other/app.tfstate"}); ok {
		t.Error("Lookup must report an unregistered location as not found")
	}
	if _, ok := Lookup(locs, StateRef{Backend: BackendAzureRM, Account: "other", Container: "shared", Key: "search/x"}); ok {
		t.Error("Lookup must not match a different storage account")
	}
	got, ok = Lookup(locs, StateRef{Backend: BackendGCS, Bucket: "state", Key: "payments-dev/unit"})
	if !ok || got.Workspace != "payments" {
		t.Errorf("gcs Lookup = %+v, %v", got, ok)
	}

	if err := ValidateLocations(append(locs, az("intruder", "shared", "search/sub/"))); err == nil {
		t.Error("ValidateLocations must reject an overlapping location")
	}
}

func TestWorkspaceValidate(t *testing.T) {
	good := Workspace{Name: "payments-dev", StateLocations: []StateLocation{az("payments-dev", "c", "")}}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid workspace rejected: %v", err)
	}
	if good.Timeout() != DefaultRunTimeout {
		t.Errorf("Timeout() = %v, want default", good.Timeout())
	}
	for _, name := range []string{"ab", "Payments", "pay_ments", "-pay", "pay-", strings.Repeat("a", 41), ""} {
		w := good
		w.Name = name
		w.StateLocations = []StateLocation{az(name, "c", "")}
		if err := w.Validate(); err == nil {
			t.Errorf("workspace name %q accepted", name)
		}
	}
	w := good
	w.StateLocations = nil
	if err := w.Validate(); err == nil {
		t.Error("workspace without state locations accepted")
	}
	w = good
	w.StateLocations = []StateLocation{az("someone-else", "c", "")}
	if err := w.Validate(); err == nil {
		t.Error("workspace holding another workspace's location accepted")
	}

	a := Workspace{Name: "team-a", StateLocations: []StateLocation{az("team-a", "shared", "")}}
	b := Workspace{Name: "team-b", StateLocations: []StateLocation{az("team-b", "shared", "b/")}}
	if err := ValidateWorkspaces([]Workspace{a, b}); err == nil {
		t.Error("overlap across workspaces accepted")
	}
	if err := ValidateWorkspaces([]Workspace{a, a}); err == nil {
		t.Error("duplicate workspace name accepted")
	}
}

func TestAssignmentValidate(t *testing.T) {
	q := &Quota{RunsPerHour: 10, MaxConcurrent: 2}
	cases := []struct {
		name string
		a    Assignment
		ok   bool
	}{
		{"developer all ops", Assignment{"entra:abc", CallerDeveloper, "ws", []Operation{OpPlan, OpDrift, OpGenerate}, nil}, true},
		{"cloud agent plan and drift", Assignment{"github:1/2", CallerCloudAgent, "ws", []Operation{OpPlan, OpDrift}, nil}, true},
		{"cloud agent generate", Assignment{"github:1/2", CallerCloudAgent, "ws", []Operation{OpPlan, OpGenerate}, nil}, false},
		{"service generate", Assignment{"google:sa@x", CallerService, "ws", []Operation{OpGenerate}, q}, false},
		{"service without quota", Assignment{"google:sa@x", CallerService, "ws", []Operation{OpPlan}, nil}, false},
		{"service with zero quota", Assignment{"google:sa@x", CallerService, "ws", []Operation{OpPlan}, &Quota{}}, false},
		{"service with quota", Assignment{"google:sa@x", CallerService, "ws", []Operation{OpDrift}, q}, true},
		{"local agent can't be assigned", Assignment{"entra:abc", CallerLocalAgent, "ws", []Operation{OpPlan}, nil}, false},
		{"bad principal kind", Assignment{"okta:abc", CallerDeveloper, "ws", []Operation{OpPlan}, nil}, false},
		{"principal without value", Assignment{"entra:", CallerDeveloper, "ws", []Operation{OpPlan}, nil}, false},
		{"no operations", Assignment{"entra:abc", CallerDeveloper, "ws", nil, nil}, false},
		{"no workspace", Assignment{"entra:abc", CallerDeveloper, "", []Operation{OpPlan}, nil}, false},
		{"unknown operation", Assignment{"entra:abc", CallerDeveloper, "ws", []Operation{"apply"}, nil}, false},
	}
	for _, tc := range cases {
		if err := tc.a.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: Validate() error = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
	if !CallerLocalAgent.Allows(OpGenerate) || CallerService.Allows(OpGenerate) {
		t.Error("generate must be allowed for local agents and refused for service callers")
	}
}

func TestRunTransitions(t *testing.T) {
	allowed := map[[2]RunStatus]bool{
		{StatusQueued, StatusRunning}:    true,
		{StatusQueued, StatusRejected}:   true,
		{StatusRunning, StatusSucceeded}: true,
		{StatusRunning, StatusFailed}:    true,
		{StatusRunning, StatusDenied}:    true,
		{StatusRunning, StatusTimedOut}:  true,
	}
	all := []RunStatus{StatusQueued, StatusRunning, StatusSucceeded, StatusFailed, StatusDenied, StatusTimedOut, StatusRejected}
	for _, from := range all {
		for _, to := range all {
			if got := CanTransition(from, to); got != allowed[[2]RunStatus{from, to}] {
				t.Errorf("CanTransition(%s, %s) = %v", from, to, got)
			}
		}
		if from.Terminal() == (from == StatusQueued || from == StatusRunning) {
			t.Errorf("Terminal(%s) wrong", from)
		}
	}
}

func TestDedupeKeyAndChunkKey(t *testing.T) {
	base := Run{Workspace: "ws", Operation: RunPlan, Scope: "app", BundleDigest: "d1",
		Requester: Requester{Principal: "entra:abc", CallerType: CallerDeveloper}}
	same := base
	if base.ComputeDedupeKey() != same.ComputeDedupeKey() {
		t.Error("identical requests must share a dedupe key")
	}
	for name, mutate := range map[string]func(*Run){
		"requester": func(r *Run) { r.Requester.Principal = "entra:other" },
		"workspace": func(r *Run) { r.Workspace = "other" },
		"operation": func(r *Run) { r.Operation = RunDriftFull },
		"scope":     func(r *Run) { r.Scope = "db" },
		"bundle":    func(r *Run) { r.BundleDigest = "d2" },
		"fast":      func(r *Run) { r.Fast = true },
		"all":       func(r *Run) { r.All = true },
	} {
		other := base
		mutate(&other)
		if other.ComputeDedupeKey() == base.ComputeDedupeKey() {
			t.Errorf("changing %s must change the dedupe key", name)
		}
	}
	// Field boundaries must not be ambiguous.
	a, b := base, base
	a.Workspace, a.Scope = "ab", "c"
	b.Workspace, b.Scope = "a", "bc"
	if a.ComputeDedupeKey() == b.ComputeDedupeKey() {
		t.Error("dedupe key must separate fields")
	}

	if ChunkKey("ws", "r1", 2) >= ChunkKey("ws", "r1", 10) {
		t.Error("chunk keys must sort in index order")
	}
	// Everything a runner touches must sit under its own workspace prefix.
	for _, key := range []string{ChunkKey("ws", "r1", 0), RequestKey("ws", "r1"), BundleKey("ws", "r1")} {
		if !strings.HasPrefix(key, WorkspacePrefix("ws")) {
			t.Errorf("%q is outside the workspace prefix", key)
		}
		if strings.HasPrefix(key, WorkspacePrefix("ws-other")) || strings.HasPrefix(key, WorkspacePrefix("w")) {
			t.Errorf("%q falls under another workspace's prefix", key)
		}
	}
	if strings.HasPrefix(ContentKey("abc"), "ws/") {
		t.Error("shared upload content must not sit under any workspace prefix")
	}
	for op, want := range map[RunOperation]Operation{RunPlan: OpPlan, RunDriftRefresh: OpDrift, RunDriftFull: OpDrift, RunGenerate: OpGenerate} {
		if got, err := op.Permission(); err != nil || got != want {
			t.Errorf("Permission(%s) = %s, %v", op, got, err)
		}
	}
	if _, err := RunOperation("apply").Permission(); err == nil {
		t.Error("unknown run operation must be an error")
	}
}
