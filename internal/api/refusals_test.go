package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// refusalSummaries returns the stored summary records of refusals that were not
// stored one by one.
func (h *harness) refusalSummaries() []refusalSummary {
	h.t.Helper()
	recs, err := h.host.Records.Query(context.Background(), iface.KindAudit, "")
	if err != nil {
		h.t.Fatal(err)
	}
	var out []refusalSummary
	for _, r := range recs {
		var s refusalSummary
		if err := json.Unmarshal(r.Data, &s); err != nil {
			h.t.Fatal(err)
		}
		if s.Suppressed > 0 {
			out = append(out, s)
		}
	}
	return out
}

// countLogLines counts the JSON log lines with message msg.
func countLogLines(logs, msg string) int {
	n := 0
	for _, line := range strings.Split(logs, "\n") {
		var l struct{ Msg string }
		if json.Unmarshal([]byte(line), &l) == nil && l.Msg == msg {
			n++
		}
	}
	return n
}

// A signed-in caller with no assignment (on the GCP host's default sign-in,
// anyone with a Google account) can't grow the record store without bound:
// 1,000 refusals store the cap's worth of records one by one, and one summary
// record says how many more there were. Each is still in the logs.
func TestUnassignedRefusalsAreCappedWithASummary(t *testing.T) {
	h := newHarness(t)
	const sent = 1000
	for i := range sent {
		path := "/v1/runs"
		if i%2 == 1 {
			path = "/v1/runs/01m7mp1ng0nm5d7xzvkk5917vx"
		}
		if resp := h.do(http.MethodGet, path, stranger, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
	}
	recs := h.auditRecords()
	if n := countDecisions(recs, stranger, "authorization"); n != DefaultUnassignedRefusalsPerHour {
		t.Fatalf("%d refusal records stored one by one, want %d", n, DefaultUnassignedRefusalsPerHour)
	}
	if len(h.refusalSummaries()) != 0 {
		t.Fatal("a summary was written before its hour ended")
	}
	// The hour ends; the next sweep writes the summary.
	h.clock.Add(time.Hour)
	h.api.Sweep(context.Background())
	sums := h.refusalSummaries()
	if len(sums) != 1 {
		t.Fatalf("%d summaries, want 1", len(sums))
	}
	sum := sums[0]
	if sum.Action != model.AuditRefused || sum.Principal != stranger || sum.Decision != "authorization" ||
		sum.Status != model.StatusRejected || sum.Issuer == "" || sum.Suppressed != sent-DefaultUnassignedRefusalsPerHour ||
		!sum.WindowEnd.Equal(sum.WindowStart.Add(time.Hour)) {
		t.Errorf("summary %+v", sum)
	}
	// The stored records and the summary's count account for every refusal.
	if total := countDecisions(h.auditRecords(), stranger, "authorization") - 1 + sum.Suppressed; total != sent {
		t.Errorf("records account for %d of %d refusals", total, sent)
	}
	// Each refusal is in the logs, whether stored or counted.
	if n := countLogLines(h.logs.String(), "unassigned caller refused"); n != sent {
		t.Errorf("%d refusals logged, want %d", n, sent)
	}
	// A new hour has a new allowance.
	h.do(http.MethodGet, "/v1/runs", stranger, nil)
	if n := countDecisions(h.auditRecords(), stranger, "authorization"); n != DefaultUnassignedRefusalsPerHour+2 {
		t.Errorf("after the hour: %d records, want %d (the cap, the summary, one new)", n, DefaultUnassignedRefusalsPerHour+2)
	}
}

// The summary of an ended hour is also written by the principal's next refusal,
// and at shutdown for an hour that has not ended; an hour within the cap has no
// summary. Callers with an assignment, and admins, are never capped.
func TestRefusalSummaryOtherPaths(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.UnassignedRefusalsPerHour = 3 })
	refuse := func(n int) {
		for range n {
			h.do(http.MethodGet, "/v1/runs", stranger, nil)
		}
	}
	refuse(5)
	h.clock.Add(time.Hour)
	refuse(1) // writes the last hour's summary, and starts a new hour
	if sums := h.refusalSummaries(); len(sums) != 1 || sums[0].Suppressed != 2 {
		t.Fatalf("summaries %+v", sums)
	}
	refuse(3) // two more within this hour's cap, then one counted
	h.api.Close(context.Background())
	sums := h.refusalSummaries()
	if len(sums) != 2 || sums[1].Suppressed != 1 || !sums[1].WindowEnd.Equal(h.clock.Now()) {
		t.Fatalf("summaries %+v", sums)
	}
	h.clock.Add(time.Hour)
	refuse(2)
	h.api.Close(context.Background())
	if n := len(h.refusalSummaries()); n != 2 {
		t.Errorf("an hour within the cap wrote a summary (%d summaries)", n)
	}

	// An assigned caller's refusals and an unassigned admin's are all stored.
	for range 10 {
		h.do(http.MethodGet, "/v1/runs/01m7mp1ng0nm5d7xzvkk5917vx", dev, nil)
		h.do(http.MethodPost, "/v1/workspaces:resolve", admin, map[string]any{"locations": []any{}})
	}
	recs := h.auditRecords()
	if n := countDecisions(recs, dev, "not_found"); n != 10 {
		t.Errorf("assigned caller: %d of 10 refusals stored", n)
	}
	if n := countDecisions(recs, admin, "authorization"); n != 10 {
		t.Errorf("admin: %d of 10 refusals stored", n)
	}
}

// Beyond the principals it can track, the cap hands refusals to the
// untrusted-request budget, which is bounded per minute.
func TestRefusalCapFullTable(t *testing.T) {
	clk := &clock{t: time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)}
	rc := newRefusalCap(1, time.Hour, clk.Now)
	rc.maxKeys = 2
	take := func(p string) refusalVerdict {
		v, _ := rc.take(model.AuditRecord{Principal: p, Decision: "authorization"})
		return v
	}
	if take("a") != refusalStore || take("b") != refusalStore || take("a") != refusalCount {
		t.Fatal("cap not applied")
	}
	if take("c") != refusalUntracked {
		t.Error("a third principal was tracked beyond the table's size")
	}
	clk.Add(time.Hour)
	v, due := rc.take(model.AuditRecord{Principal: "c", Decision: "authorization"})
	if v != refusalStore || len(due) != 1 || due[0].Principal != "a" || due[0].Suppressed != 1 {
		t.Errorf("after the hour: %v %+v", v, due)
	}
}
