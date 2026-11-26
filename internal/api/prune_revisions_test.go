package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/runid"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// Revision records expire with output retention: a workspace's record of an old
// commit, and a drift run's commit with its run. The latest pointer, and the
// commit it names, are never deleted however old, and a drift check of a latest
// commit whose files expired says so plainly.
func TestRetentionOfRevisionRecords(t *testing.T) {
	h := newHarness(t, withRetention(30*day, 0))
	ctx := context.Background()
	digestA := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	runA := h.startRun(dev, upstream("drift_refresh", digestA, at(h, -time.Hour)))
	h.finish("payments", runA.ID)
	h.clock.Add(10 * day)
	digestB := h.uploadFrom(dev, filesOf(commitB), clean(commitB))
	runB := h.startRun(dev, upstream("drift_refresh", digestB, at(h, -time.Hour)))
	h.finish("payments", runB.ID)
	if l, _ := h.latest("payments"); l.Revision != commitB {
		t.Fatalf("latest %+v", l)
	}
	// A service's run of the latest recorded commit.
	runS := h.startRun(service, recorded("drift_full", ""))
	h.finish("payments", runS.ID)
	// A drift run's commit left behind by its long-gone run, and a record this
	// pass doesn't know.
	orphan := runid.New(h.clock.Now().Add(-90 * day))
	for key, v := range map[string]any{runCodeKey(orphan): runCode{Selected: selectedLatest}, "ws~payments~other": driftCode{}} {
		if _, err := iface.PutJSON(ctx, h.host.Records, iface.KindRevision, key, v, iface.Precondition{}); err != nil {
			t.Fatal(err)
		}
	}

	// A was uploaded 35 days ago, B 25 days ago.
	h.clock.Add(25 * day)
	// The report counts A's record and the orphan; runA's commit is counted with
	// its run.
	if rep := h.api.Sweep(ctx); rep.Pruned == nil || rep.Pruned.Revisions != 2 || rep.Pruned.Runs != 1 {
		t.Errorf("report %+v, want 2 revision records and 1 run deleted", rep.Pruned)
	}
	for key, want := range map[string]bool{
		commitKey("payments", commitA): false, // old and not the latest
		runCodeKey(runA.ID):            false, // went with its run
		runCodeKey(orphan):             false,
		commitKey("payments", commitB): true,
		latestKey("payments"):          true,
		runCodeKey(runB.ID):            true,
		runCodeKey(runS.ID):            true,
		"ws~payments~other":            true,
	} {
		if got := h.exists(iface.KindRevision, key); got != want {
			t.Errorf("%s: kept %v, want %v", key, got, want)
		}
	}
	if h.exists(iface.KindRun, runA.ID) || !h.exists(iface.KindRun, runB.ID) {
		t.Error("runs not pruned by their own retention")
	}
	// The expired commit answers plainly.
	if p := h.problem(http.MethodPost, "/v1/runs", service, recorded("drift_full", commitA)); p.Check != apierr.CheckNotFound ||
		!strings.Contains(p.Detail, "expired") {
		t.Errorf("expired commit: %+v", p)
	}

	// Long past retention, B is still the latest: neither the pointer nor B's
	// record is deleted, though B's runs and files are gone.
	h.clock.Add(200 * day)
	h.api.Sweep(ctx)
	h.clock.Add(time.Hour)
	h.api.Sweep(ctx)
	if !h.exists(iface.KindRevision, latestKey("payments")) || !h.exists(iface.KindRevision, commitKey("payments", commitB)) {
		t.Fatal("retention deleted the workspace's latest recorded commit")
	}
	if h.exists(iface.KindRevision, runCodeKey(runB.ID)) || h.exists(iface.KindRevision, runCodeKey(runS.ID)) {
		t.Error("a drift run's commit outlived its run")
	}
	if h.exists(iface.KindBundle, bundleKey(dev, digestB)) {
		t.Error("the latest commit's bundle record outlived output retention")
	}
	for _, p := range []apierr.Problem{
		h.problem(http.MethodPost, "/v1/runs", service, recorded("drift_full", "")),
		h.problem(http.MethodPost, "/v1/runs", service, recorded("drift_full", commitB)),
		h.problem(http.MethodGet, "/v1/units?workspace=payments", service, nil),
	} {
		if p.Check != apierr.CheckNotFound || !strings.Contains(p.Detail, "no longer stored") || !strings.Contains(p.Detail, commitB) ||
			!strings.Contains(p.Detail, "iac drift") {
			t.Errorf("latest with expired files: %+v", p)
		}
	}
	// Uploading it again makes it usable at once.
	digestB = h.uploadFrom(dev, filesOf(commitB), clean(commitB))
	h.startRun(dev, upstream("drift_refresh", digestB, at(h, -time.Hour)))
	h.startRun(service, recorded("drift_full", ""))
}

// A bundle announced again counts its retention from the latest announcement
// (moved forward at most once a day), so the latest recorded commit uploaded
// every night keeps its bundle record.
func TestRetentionCountsFromTheLatestAnnouncement(t *testing.T) {
	h := newHarness(t, withRetention(30*day, 0))
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.startRun(dev, upstream("drift_refresh", digest, at(h, -time.Hour)))
	first := h.clock.Now()
	h.clock.Add(time.Hour)
	h.uploadFrom(dev, filesOf(commitA), clean(commitA)) // within a day: no write
	var b struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if _, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindBundle, bundleKey(dev, digest), &b); err != nil || !b.CreatedAt.Equal(first) {
		t.Errorf("announced again within a day: created %v, want %v (%v)", b.CreatedAt, first, err)
	}
	h.clock.Add(25 * day)
	h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.clock.Add(10 * day) // 35 days after the first announcement, 10 after the last
	h.api.Sweep(context.Background())
	if !h.exists(iface.KindBundle, bundleKey(dev, digest)) {
		t.Fatal("a bundle announced 10 days ago was pruned by its first announcement's age")
	}
	// Its content is another matter: uploaded 35 days ago, it has expired (as
	// the stored files do by the storage lifecycle), so it is asked for again
	// and the next nightly upload makes the commit usable.
	if p := h.problem(http.MethodPost, "/v1/runs", service, recorded("drift_full", "")); !strings.Contains(p.Detail, "no longer stored") {
		t.Errorf("expired content: %+v", p)
	}
	h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.startRun(service, recorded("drift_full", ""))
}

// A commit that becomes the latest while a pass is deleting it is kept: the
// upload that makes it the latest writes its record again first, so the pass's
// conditional delete fails.
func TestRetentionKeepsACommitThatBecomesTheLatest(t *testing.T) {
	h, hr := newHookedHarness(t, withRetention(30*day, 0))
	digestA := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	h.finish("payments", h.startRun(dev, upstream("drift_refresh", digestA, at(h, -48*time.Hour))).ID)
	h.clock.Add(time.Hour)
	digestB := h.uploadFrom(dev, filesOf(commitB), clean(commitB))
	h.finish("payments", h.startRun(dev, upstream("drift_refresh", digestB, at(h, -24*time.Hour))).ID)
	h.clock.Add(31 * day)
	// As the pass is about to delete A, A is uploaded again with a later commit
	// time (the branch was reset to it) and becomes the latest.
	fired := false
	hr.set(func(hr *hookedRecords) {
		hr.beforeDo = func(op, kind, key string) {
			if fired || op != "delete" || kind != iface.KindRevision || key != commitKey("payments", commitA) {
				return
			}
			fired = true
			code := driftCode{Workspace: "payments", Revision: commitA, BundleDigest: digestA, UploadedBy: dev,
				UploadedAt: h.clock.Now(), CommittedAt: at(h, 0)}
			for _, k := range []string{commitKey("payments", commitA), latestKey("payments")} {
				if _, err := iface.PutJSON(context.Background(), hr.RecordStore, iface.KindRevision, k, code, iface.Precondition{}); err != nil {
					t.Error(err)
				}
			}
		}
	})
	h.api.Sweep(context.Background())
	if !fired {
		t.Fatal("the pass never tried to delete the old commit")
	}
	if l, _ := h.latest("payments"); l.Revision != commitA || !h.exists(iface.KindRevision, commitKey("payments", commitA)) {
		t.Errorf("the commit that became the latest during the pass was deleted (latest %+v)", l)
	}
}
