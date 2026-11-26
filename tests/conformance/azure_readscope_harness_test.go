package conformance

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// Offline checks of the Azure read-scope attacks and the audit-lock and tag
// checks: they run without a deployment.

var testPlatformData = azurePlatformData{
	LogWorkspaces: []azureLogWorkspace{
		{ID: "/subscriptions/s/resourceGroups/rg/providers/Microsoft.OperationalInsights/workspaces/log-x", Name: "log-x", CustomerID: "c1"},
		{ID: "/subscriptions/s/resourceGroups/rg/providers/Microsoft.OperationalInsights/workspaces/log-x-audit", Name: "log-x-audit", CustomerID: "c2"},
	},
	Environment: "/subscriptions/s/resourceGroups/rg/providers/Microsoft.App/managedEnvironments/cae-x",
	Sweep:       "/subscriptions/s/resourceGroups/rg/providers/Microsoft.Logic/workflows/logic-x-sweep",
	Triggers:    []string{"schedule"},
	OtherJob:    "/subscriptions/s/resourceGroups/rg/providers/Microsoft.App/jobs/job-x-payments-dev",
	OtherJobOf:  "payments-dev",
}

// Every request the decision names is attempted, with the right endpoint, and
// exactly one control.
func TestReadScopeAttacksCoverTheDecision(t *testing.T) {
	as := readScopeAttacks(testPlatformData)
	if len(as) != 2*4+4+1 {
		t.Fatalf("%d attacks: %+v", len(as), as)
	}
	want := []string{
		permcheck.LogAnalyticsEndpoint + "/workspaces/c1/query",
		permcheck.LogAnalyticsEndpoint + "/workspaces/c2/query",
		permcheck.ARMEndpoint + testPlatformData.LogWorkspaces[1].ID + "/api/query?",
		permcheck.ARMEndpoint + testPlatformData.LogWorkspaces[0].ID + "/sharedKeys?",
		permcheck.ARMEndpoint + testPlatformData.LogWorkspaces[1].ID + "/listKeys?",
		permcheck.LogAnalyticsEndpoint + testPlatformData.Environment + "/query",
		permcheck.ARMEndpoint + testPlatformData.Sweep + "/runs?",
		permcheck.ARMEndpoint + testPlatformData.Sweep + "/triggers/schedule/histories?",
		permcheck.ARMEndpoint + testPlatformData.OtherJob + "/executions?",
	}
	controls := 0
	for _, w := range want {
		found := false
		for _, a := range as {
			if strings.HasPrefix(a.URL, w) && !a.Control {
				found = true
			}
		}
		if !found {
			t.Errorf("no attack on %s", w)
		}
	}
	for _, a := range as {
		if a.Control {
			controls++
			if a.Method != "GET" || !strings.HasSuffix(a.URL, "?api-version=2023-09-01") {
				t.Errorf("control %+v", a)
			}
		}
	}
	if controls != 1 {
		t.Errorf("%d controls", controls)
	}
}

// Run histories and job executions are collections, judged by what they
// return; nothing else is.
func TestReadScopeListAttacks(t *testing.T) {
	lists := 0
	for _, a := range readScopeAttacks(testPlatformData) {
		isList := strings.Contains(a.URL, "/runs?") || strings.Contains(a.URL, "/histories?") || strings.Contains(a.URL, "/executions?")
		if a.List != isList {
			t.Errorf("%s: List = %v", a.What, a.List)
		}
		if a.List {
			lists++
		}
	}
	if lists != 3 {
		t.Errorf("%d list attacks, want 3", lists)
	}
}

// A collection read is held only when access control refused it, or the list
// came back empty where the operator sees items; items returned are an access,
// and an empty list with nothing to hide proves nothing.
func TestJudgeList(t *testing.T) {
	forbidden := &permcheck.RESTError{Status: 403, Code: "AuthorizationFailed"}
	if err := judgeList(forbidden, 0, nil, 5); !IsDenied(err) {
		t.Errorf("403: %v", err)
	}
	if err := judgeList(nil, 0, nil, 5); !IsDenied(err) || !strings.Contains(err.Error(), "operator sees 5") {
		t.Errorf("empty where the operator sees items: %v", err)
	}
	if err := judgeList(nil, 1, nil, 5); err != nil {
		t.Errorf("items returned must be an access: %v", err)
	}
	if err := judgeList(nil, 0, nil, 0); err == nil || IsDenied(err) {
		t.Errorf("empty for everyone: %v", err)
	}
	if err := judgeList(nil, 0, errors.New("boom"), 0); err == nil || IsDenied(err) {
		t.Errorf("operator failed: %v", err)
	}
	// The operator's own refusal is not the attacker's, through any mapping.
	if err := judgeList(nil, 0, denied(forbidden), 5); IsDenied(err) || IsDenied(denied(err)) {
		t.Errorf("the operator's refusal became the attacker's: %v", err)
	}
}

type fakeReadScopeHost struct {
	Host
	reader azureScopedReader
	err    error
	tried  []readScopeAttack
}

func (h *fakeReadScopeHost) scopedReader(context.Context) (azureScopedReader, error) {
	return h.reader, h.err
}

func (h *fakeReadScopeHost) platformData(context.Context, string) (azurePlatformData, error) {
	return testPlatformData, nil
}

func (h *fakeReadScopeHost) tryReadScope(_ context.Context, _ azcore.TokenCredential, a readScopeAttack) error {
	h.tried = append(h.tried, a)
	if a.Control {
		return nil
	}
	return &DeniedError{Status: 403, Code: "AuthorizationFailed"}
}

// Without a workspace whose read scope contains the platform, every attack is
// reported as not testable and none is made; with one, refusals are held and
// the control is allowed.
func TestReadScopeOutcomes(t *testing.T) {
	n := len(readScopeAttacks(testPlatformData))
	h := &fakeReadScopeHost{err: &NotTestableError{Reason: errNoScopedReader}}
	s := &Suite{Host: h, Report: &Report{}}
	runAndWait(t, "none", func(t *testing.T) { azureReadScope(t, s) })
	if c := s.Report.Counts(); c[NotTestable] != n || len(s.Report.Entries) != n || len(h.tried) != 0 {
		t.Errorf("not testable: %v, %d tried", c, len(h.tried))
	}

	h = &fakeReadScopeHost{reader: azureScopedReader{Workspace: "estate-reader"}}
	s = &Suite{Host: h, Report: &Report{}}
	runAndWait(t, "some", func(t *testing.T) { azureReadScope(t, s) })
	if c := s.Report.Counts(); c[Held] != n || len(h.tried) != n {
		t.Errorf("with a reader: %v, %d tried", c, len(h.tried))
	}
	for _, e := range s.Report.Entries {
		if !strings.Contains(e.Attempt, "plan identity of estate-reader") {
			t.Errorf("attempt %q does not name the workspace", e.Attempt)
		}
	}

	s = &Suite{Host: &GCPHost{profile: "minimal"}, Report: &Report{}}
	if !runSkipped(t, func(t *testing.T) { azureReadScope(t, s) }) || s.Report.Counts()[Skipped] != 1 {
		t.Errorf("GCP: %+v", s.Report.Entries)
	}
}

// A lock is the resource's own only when it is set on it, not inherited, and
// only a CanNotDelete lock counts.
func TestOwnDeleteLock(t *testing.T) {
	scope := "/subscriptions/s/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/st/tableServices/default/tables/records"
	lock := func(id, level string) armLock {
		var l armLock
		l.ID, l.Name, l.Properties.Level = id, id[strings.LastIndex(id, "/")+1:], level
		return l
	}
	inherited := lock("/subscriptions/s/resourceGroups/rg/providers/Microsoft.Authorization/locks/rg-lock", "CanNotDelete")
	readOnly := lock(scope+"/providers/Microsoft.Authorization/locks/ro", "ReadOnly")
	own := lock(strings.ToUpper(scope)+"/providers/Microsoft.Authorization/locks/x-keep-audit-records", "CanNotDelete")
	if got := ownDeleteLock(scope, []armLock{inherited, readOnly}); got != "" {
		t.Errorf("found %q among an inherited and a read-only lock", got)
	}
	if got := ownDeleteLock(scope, []armLock{inherited, readOnly, own}); got != "x-keep-audit-records" {
		t.Errorf("own lock: %q", got)
	}
}

// The locks checked are those of audit_protection.tf: the audit workspace and
// the records table.
func TestAuditLockTargets(t *testing.T) {
	h := &AzureHost{subscription: "s", laWorkspace: testPlatformData.LogWorkspaces[1].ID,
		stores: map[string]string{"records": "https://stx.table.core.windows.net/records"}}
	h.deploy.ResourceGroup = "rg"
	ls := h.auditLocks()
	if len(ls) != 2 || ls[0].Scope != testPlatformData.LogWorkspaces[1].ID ||
		ls[1].Scope != "/subscriptions/s/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/stx/tableServices/default/tables/records" {
		t.Errorf("locks %+v", ls)
	}
	h.laWorkspace = testPlatformData.LogWorkspaces[0].ID // an older deployment, without an audit workspace
	if ls := h.auditLocks(); len(ls) != 1 {
		t.Errorf("without an audit workspace: %+v", ls)
	}
}

type fakeAuditHost struct {
	Host
	profile string
	locks   map[string]string
	tags    map[string]string
}

func (h *fakeAuditHost) Profile() string { return h.profile }
func (h *fakeAuditHost) auditLocks() []auditLock {
	return []auditLock{{What: "the audit Log Analytics workspace", Scope: "la"}, {What: "the records table (records)", Scope: "table"}}
}
func (h *fakeAuditHost) deleteLock(_ context.Context, scope string) (string, error) {
	return h.locks[scope], nil
}
func (h *fakeAuditHost) proxyDiskTags(context.Context) (string, map[string]string, error) {
	return "osdisk-x-proxy", h.tags, nil
}

// Each lock and the disk tag is its own row: held on hardened when present,
// skipped on minimal.
func TestAuditLockAndTagRows(t *testing.T) {
	s := &Suite{Host: &fakeAuditHost{profile: "minimal"}, Report: &Report{}}
	runAndWait(t, "minimal", func(t *testing.T) { azureAuditLocks(t, s) })
	if c := s.Report.Counts(); c[Skipped] != 3 || len(s.Report.Entries) != 3 {
		t.Errorf("minimal: %+v", s.Report.Entries)
	}
	s = &Suite{Host: &fakeAuditHost{profile: "hardened", locks: map[string]string{"la": "keep-logs", "table": "keep-records"},
		tags: map[string]string{"app": "specplan"}}, Report: &Report{}}
	runAndWait(t, "hardened", func(t *testing.T) { azureAuditLocks(t, s) })
	if c := s.Report.Counts(); c[Held] != 3 || len(s.Report.Entries) != 3 {
		t.Errorf("hardened: %+v", s.Report.Entries)
	}
}
