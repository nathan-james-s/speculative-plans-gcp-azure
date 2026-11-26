package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/runid"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const day = 24 * time.Hour

func withRetention(output, audit time.Duration) harnessOpt {
	return func(c *config.API, _ *Options) { c.Retention = config.Retention{Output: output, Audit: audit} }
}

// failingListBlobs fails List under one prefix, so a run there can't be refreshed.
type failingListBlobs struct {
	iface.BlobStore
	mu     sync.Mutex
	prefix string
}

func (b *failingListBlobs) List(ctx context.Context, prefix, after string) ([]string, error) {
	b.mu.Lock()
	p := b.prefix
	b.mu.Unlock()
	if p != "" && strings.HasPrefix(prefix, p) {
		return nil, errors.New("listing unavailable")
	}
	return b.BlobStore.List(ctx, prefix, after)
}

func (h *harness) exists(kind, key string) bool {
	h.t.Helper()
	_, err := h.host.Records.Get(context.Background(), kind, key)
	if err != nil && !errors.Is(err, iface.ErrNotFound) {
		h.t.Fatal(err)
	}
	return err == nil
}

// finishRun starts a run with a distinct scope, has it succeed, and reads its
// result, so it is terminal with a dedupe key and a read marker.
func (h *harness) finishRun(scope string) model.Run {
	h.t.Helper()
	body := planBody(h.upload(dev, sampleFiles), "payments")
	body["scope"] = scope
	run := h.startRun(dev, body)
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 0, Kind: model.ChunkPlanText, Body: "~"})
	h.writeChunk("payments", run.ID, model.OutputChunk{Index: 1, Kind: model.ChunkStatus, Body: outcome(model.StatusSucceeded, 2, nil)})
	h.json(http.MethodGet, "/v1/runs/"+run.ID+"/result", dev, nil, http.StatusOK, nil)
	return h.storedRun(run.ID)
}

// Terminal runs past output retention are deleted with everything that belongs to
// them; younger runs, and old runs that are not terminal, are never deleted.
func TestRetentionDeletesOnlyOldFinishedRuns(t *testing.T) {
	var blobs *failingListBlobs
	h := newHarnessHost(t, func(host *iface.Host) {
		blobs = &failingListBlobs{BlobStore: host.Blobs}
		host.Blobs = blobs
	}, withRetention(30*day, 365*day))
	old := h.finishRun("old")
	stuck := h.startRun(dev, planBody(h.upload(dev, sampleFiles), "search")) // never reports
	blobs.mu.Lock()
	blobs.prefix = model.RunPrefix("search", stuck.ID)
	blobs.mu.Unlock()

	h.clock.Add(29 * day)
	young := h.finishRun("young") // finished 29 days after old
	h.clock.Add(day + time.Hour)  // old finished 30 days and an hour ago

	rep := h.api.Sweep(context.Background())
	if rep.Pruned == nil {
		t.Fatal("no retention pass ran")
	}
	if h.exists(iface.KindRun, old.ID) {
		t.Error("the old finished run was kept")
	}
	for kind, key := range map[string]string{
		iface.KindRun:    authz.IndexKey(dev, old.CreatedAt, old.ID),
		iface.KindDedupe: readMarkerKey(old.ID, dev),
	} {
		if h.exists(kind, key) {
			t.Errorf("%s/%s outlived its run", kind, key)
		}
	}
	if h.exists(iface.KindDedupe, old.DedupeKey) {
		t.Error("the old run's dedupe key was kept")
	}
	if !h.exists(iface.KindRun, young.ID) || !h.exists(iface.KindRun, authz.IndexKey(dev, young.CreatedAt, young.ID)) ||
		!h.exists(iface.KindDedupe, readMarkerKey(young.ID, dev)) {
		t.Error("a run inside retention lost records")
	}
	got := h.storedRun(stuck.ID)
	if got.Status.Terminal() {
		t.Fatalf("the stuck run became %s", got.Status)
	}
	if rep.Pruned.KeptActive != 1 || rep.Pruned.Runs != 1 {
		t.Errorf("report %+v", *rep.Pruned)
	}

	// Once it can be refreshed it is timed out and audited, and deleted only by
	// a later pass.
	blobs.mu.Lock()
	blobs.prefix = ""
	blobs.mu.Unlock()
	h.clock.Add(time.Hour)
	h.api.Sweep(context.Background())
	if got := h.storedRun(stuck.ID); got.Status != model.StatusTimedOut {
		t.Fatalf("status %s", got.Status)
	}
	if n := len(completions(h.auditRecords(), stuck.ID)); n != 1 {
		t.Errorf("%d completion records before deletion", n)
	}
	h.clock.Add(31 * day)
	h.api.Sweep(context.Background())
	if h.exists(iface.KindRun, stuck.ID) {
		t.Error("the timed-out run was never deleted")
	}
}

// Audit records are deleted only when their own time is past audit retention:
// not a second early, not an undatable record, and not by key order.
func TestAuditRetentionNeverDeletesEarly(t *testing.T) {
	h := newHarness(t, withRetention(30*day, 365*day))
	ctx := context.Background()
	now := h.clock.Now()
	ages := []time.Duration{400 * day, 366 * day, 365*day - time.Second, 10 * day}
	var keys []string
	for _, age := range ages {
		k, err := iface.AppendJSON(ctx, h.host.Records, iface.KindAudit, model.AuditRecord{Time: now.Add(-age), Principal: dev, Decision: decisionAllowed})
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	garbage, _ := h.host.Records.Append(ctx, iface.KindAudit, []byte("not json"))
	undated, _ := iface.AppendJSON(ctx, h.host.Records, iface.KindAudit, model.AuditRecord{Principal: dev})
	lateOld, _ := iface.AppendJSON(ctx, h.host.Records, iface.KindAudit, model.AuditRecord{Time: now.Add(-500 * day), Principal: dev})

	h.api.Sweep(ctx)
	for i, want := range []bool{false, false, true, true} {
		if got := h.exists(iface.KindAudit, keys[i]); got != want {
			t.Errorf("audit record %s old: kept %v, want %v", ages[i], got, want)
		}
	}
	if !h.exists(iface.KindAudit, garbage) || !h.exists(iface.KindAudit, undated) {
		t.Error("an unreadable or undated audit record was deleted")
	}
	_ = lateOld // after a younger record in key order: kept by this pass, which stops there; never deleted early
}

// Zero retention days turn pruning off.
func TestRetentionOff(t *testing.T) {
	h := newHarness(t, withRetention(0, 0))
	old := h.finishRun("old")
	k, _ := iface.AppendJSON(context.Background(), h.host.Records, iface.KindAudit, model.AuditRecord{Time: h.clock.Now(), Principal: dev})
	h.clock.Add(5000 * day)
	if rep := h.api.Sweep(context.Background()); rep.Pruned != nil {
		t.Errorf("a retention pass ran: %+v", rep.Pruned)
	}
	if !h.exists(iface.KindRun, old.ID) || !h.exists(iface.KindAudit, k) {
		t.Error("records deleted with retention off")
	}
}

// A pass deletes at most PruneBatch records of a kind, and passes are at least
// PruneInterval apart across instances.
func TestRetentionPassesAreBoundedAndSpaced(t *testing.T) {
	h := newHarness(t, withRetention(30*day, 0), func(_ *config.API, o *Options) { o.PruneBatch = 3 })
	for i := range 8 {
		h.finishRun("s" + string(rune('a'+i)))
	}
	h.clock.Add(31 * day)
	count := func() int {
		n := 0
		recs, _ := h.host.Records.Query(context.Background(), iface.KindRun, "")
		for _, r := range recs {
			if runid.Valid(r.Key) {
				n++
			}
		}
		return n
	}
	other, err := NewServer(config.API{Common: config.Common{Host: config.HostMemory, Profile: "minimal"},
		Retention: config.Retention{Output: 30 * day},
		Limits:    config.Limits{RequestsPerMinute: 100, MaxConcurrentRuns: 5, MaxFileBytes: 1, MaxBundleBytes: 1}},
		h.host, slog.New(slog.NewJSONHandler(h.logs, nil)), Options{Now: h.clock.Now, PruneBatch: 3})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var reps [2]SweepReport
	wg.Go(func() { reps[0] = h.api.Sweep(context.Background()) })
	wg.Go(func() { reps[1] = other.Sweep(context.Background()) })
	wg.Wait()
	if (reps[0].Pruned != nil) == (reps[1].Pruned != nil) {
		t.Errorf("both or neither instance ran the pass: %+v %+v", reps[0].Pruned, reps[1].Pruned)
	}
	if n := count(); n != 5 {
		t.Errorf("%d runs left after one pass, want 5", n)
	}
	h.api.Sweep(context.Background())
	if n := count(); n != 5 {
		t.Errorf("a pass ran before the interval: %d runs left", n)
	}
	h.clock.Add(time.Hour)
	h.api.Sweep(context.Background())
	if n := count(); n != 2 {
		t.Errorf("%d runs left after two passes, want 2", n)
	}
}

// A record changed between the pass reading it and deleting it is kept.
func TestRetentionKeepsRecordsChangedMeanwhile(t *testing.T) {
	h, hr := newHookedHarness(t, withRetention(30*day, 0))
	old := h.finishRun("old")
	h.clock.Add(31 * day)
	hr.set(func(hr *hookedRecords) {
		hr.beforeDo = func(op, kind, key string) {
			if op == "delete" && kind == iface.KindRun && key == old.ID {
				rec, err := hr.Get(context.Background(), kind, key)
				if err == nil {
					_, _ = hr.RecordStore.Put(context.Background(), kind, key, rec.Data, iface.Precondition{})
				}
			}
		}
	})
	h.api.Sweep(context.Background())
	if !h.exists(iface.KindRun, old.ID) {
		t.Error("a run changed during the pass was deleted")
	}
}

// Bundle and possession records expire with output retention; the caller is then
// asked for its content again, and a younger bundle is untouched. A dedupe key
// whose run is still active is kept however old.
func TestRetentionOfBundlesAndDedupeKeys(t *testing.T) {
	h := newHarness(t, withRetention(30*day, 0))
	oldFiles := map[string]string{"old.tf": "old\n"}
	oldDigest := h.upload(dev, oldFiles)
	active := h.startRun(dev, planBody(oldDigest, "payments")) // never reports; deadline far off below
	activeRun := h.storedRun(active.ID)
	h.clock.Add(20 * day)
	youngDigest := h.upload(dev, map[string]string{"young.tf": "young\n"})
	h.clock.Add(11 * day)
	// Keep the active run active: give its workspace a very long time limit.
	h.putWorkspace(model.Workspace{Name: "payments", StateLocations: []model.StateLocation{azLoc("payments", "payments/")}, RunTimeout: 365 * day})
	h.api.workspaces.loaded = time.Time{}

	h.api.Sweep(context.Background())
	if h.exists(iface.KindBundle, bundleKey(dev, oldDigest)) {
		t.Error("the old bundle record was kept")
	}
	if !h.exists(iface.KindBundle, bundleKey(dev, youngDigest)) {
		t.Error("the young bundle record was deleted")
	}
	if !h.exists(iface.KindDedupe, activeRun.DedupeKey) || h.storedRun(active.ID).Status.Terminal() {
		t.Error("an active run's dedupe key was deleted, or the run was finished")
	}
	if h.exists(iface.KindDedupe, authz.QuotaKey(dev)) {
		t.Error("a quota record holding only day-old reservations was kept")
	}
	if _, missing := h.announce(dev, oldFiles); len(missing) != 1 {
		t.Errorf("after expiry the old content is missing %v, want it asked for again", missing)
	}
}
