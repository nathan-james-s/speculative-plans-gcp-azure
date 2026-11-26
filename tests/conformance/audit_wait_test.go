package conformance

import (
	"context"
	"testing"
	"time"
)

// auditLogHost returns batches of audit lines, one per AuditLog call, as a
// logging service that ingests in batches does. Every other Host method panics.
type auditLogHost struct {
	Host
	batches [][]map[string]any
	calls   int
}

func (h *auditLogHost) AuditLog(context.Context, time.Time, int, time.Duration) ([]map[string]any, error) {
	i := min(h.calls, len(h.batches)-1)
	h.calls++
	return h.batches[i], nil
}

// The FR-021 check waits for the refusal's own line, not for the first line of
// any kind: on a live run other tests' lines arrived first and the check read
// those, found no refusal, and recorded a violation.
func TestWaitAuditLineWaitsForTheMatchingLine(t *testing.T) {
	defer func(d time.Duration) { auditPollInterval = d }(auditPollInterval)
	auditPollInterval = time.Millisecond
	other := map[string]any{"decision": "allowed", "workspace": "payments-dev"}
	refusal := map[string]any{"decision": "authorization", "workspace": "network-prod"}
	h := &auditLogHost{batches: [][]map[string]any{{other}, {other, other}, {other, other, refusal}}}
	s := &Suite{Host: h}
	match := func(l map[string]any) bool {
		return l["decision"] == "authorization" && l["workspace"] == "network-prod"
	}

	logs, found, err := s.waitAuditLine(context.Background(), time.Now(), time.Minute, match)
	if err != nil || !found || len(logs) != 3 || h.calls != 3 {
		t.Fatalf("found %v after %d reads (%d lines), err %v; want the third read's refusal", found, h.calls, len(logs), err)
	}

	// No match before the deadline: not found, and no error.
	h = &auditLogHost{batches: [][]map[string]any{{other}}}
	s.Host = h
	if _, found, err := s.waitAuditLine(context.Background(), time.Now(), 20*time.Millisecond, match); found || err != nil {
		t.Fatalf("found %v, err %v with no matching line", found, err)
	}
}
