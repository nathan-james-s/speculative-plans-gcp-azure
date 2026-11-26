package api

import (
	"net/http"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Every audit record says what the request did. Each kind of audited request
// writes its own action, and only a drift run's records name a commit and its
// uploader.
func TestAuditRecordActions(t *testing.T) {
	const sweeper = "google:sweeper@example.com"
	h := newHarness(t, func(c *config.API, _ *Options) { c.SweepPrincipals = []string{sweeper} })
	type key struct {
		principal string
		action    model.AuditAction
		decision  string
	}
	count := func() map[key]int {
		m := map[key]int{}
		for _, a := range h.allAuditRecords() {
			m[key{a.Principal, a.Action, a.Decision}]++
		}
		return m
	}

	digest := h.upload(dev, sampleFiles) // announce, then upload
	plan := h.startRun(dev, planBody(digest, "payments"))
	h.writeChunk("payments", plan.ID, model.OutputChunk{Index: 0, Kind: model.ChunkPlanText, Body: "~"})
	h.writeChunk("payments", plan.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)})
	h.json(http.MethodGet, "/v1/runs/"+plan.ID+"/result", dev, nil, http.StatusOK, nil) // ends the run, first read
	h.json(http.MethodGet, "/v1/runs/"+plan.ID+"/result", dev, nil, http.StatusOK, nil) // not audited again
	h.problem(http.MethodPost, "/v1/runs", dev, planBody(digest, "quiet"))              // not assigned there
	h.problem(http.MethodGet, "/v1/whoami", "", nil)                                    // unauthenticated
	h.problem(http.MethodGet, "/v1/runs/"+plan.ID, agent, nil)                          // someone else's run
	h.json(http.MethodPost, "/internal/sweep", sweeper, nil, http.StatusOK, nil)

	got := count()
	for k, want := range map[key]int{
		{dev, model.AuditBundleAnnounce, decisionAllowed}: 1,
		{dev, model.AuditBundleUpload, decisionAllowed}:   1,
		{dev, model.AuditRunStart, decisionAllowed}:       1,
		{dev, model.AuditRunEnd, decisionAllowed}:         1,
		{dev, model.AuditResultRead, decisionAllowed}:     1,
		{dev, model.AuditRunStart, "authorization"}:       1,
		{"", model.AuditRefused, "authentication"}:        1,
		{agent, model.AuditRefused, "not_found"}:          1,
		{sweeper, model.AuditSweep, decisionAllowed}:      1,
	} {
		if got[k] != want {
			t.Errorf("%+v: %d records, want %d (all: %v)", k, got[k], want, got)
		}
	}
	for _, a := range h.allAuditRecords() {
		if a.CodeRevision != "" || a.CodeUploadedBy != "" {
			t.Errorf("a plan's record names drift code: %+v", a)
		}
	}

	// A drift run of a recorded commit names the commit and its uploader, who is
	// not the requester, on its start, its end, and its first read.
	up := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.finish("payments", h.startRun(dev, upstream("drift_refresh", up, at(h, 0))).ID)
	run := h.startRun(service, recorded("drift_full", ""))
	h.finish("payments", run.ID)
	h.result(service, run.ID)
	seen := map[model.AuditAction]bool{}
	for _, a := range h.allAuditRecords() {
		if a.RunID != run.ID {
			continue
		}
		seen[a.Action] = true
		if a.Principal != service || a.CodeRevision != commitA || a.CodeUploadedBy != dev {
			t.Errorf("drift run record %+v", a)
		}
	}
	if !seen[model.AuditRunStart] || !seen[model.AuditRunEnd] || !seen[model.AuditResultRead] {
		t.Errorf("drift run actions %v", seen)
	}
}
