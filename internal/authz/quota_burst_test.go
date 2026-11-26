package authz

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// slowRecords adds a fixed latency to every read and write, as a cloud store
// has.
type slowRecords struct {
	iface.RecordStore
	delay time.Duration
}

func (s slowRecords) Get(ctx context.Context, kind, key string) (iface.Record, error) {
	time.Sleep(s.delay)
	return s.RecordStore.Get(ctx, kind, key)
}

func (s slowRecords) Put(ctx context.Context, kind, key string, data []byte, cond iface.Precondition) (string, error) {
	time.Sleep(s.delay)
	return s.RecordStore.Put(ctx, kind, key, data, cond)
}

// A burst of one caller's run requests, within its limits, all get a
// reservation. The GCP validation's concurrency test started 200 runs at once
// as one principal on Firestore, and 5 were refused with "quota unavailable":
// every request rewrites the caller's one quota record, the old retry gave up
// after 50 short waits, and every attempt read the status of every unfinished
// run again.
func TestQuotaBurstOfOneCallerAllReserve(t *testing.T) {
	if testing.Short() {
		t.Skip("a burst against a slow store")
	}
	ctx := context.Background()
	rs := slowRecords{RecordStore: memory.NewRecordStore(), delay: 3 * time.Millisecond}
	q := &Quotas{Records: rs, MaxConcurrent: 500, Now: time.Now}
	var reads atomic.Int64
	active := func(context.Context, string) (model.RunStatus, error) {
		reads.Add(1)
		time.Sleep(time.Millisecond) // a run record read
		return model.StatusRunning, nil
	}
	const n = 150
	var failed atomic.Int32
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if p := q.Reserve(ctx, "google:ci@x", "pay", fmt.Sprint("r", i), model.CallerDeveloper, nil, active); p != nil {
				failed.Add(1)
			}
		})
	}
	wg.Wait()
	if f := failed.Load(); f != 0 {
		t.Errorf("%d of %d reservations within the limits were refused", f, n)
	}
	// Each reservation reads each other run's status at most once.
	if r := reads.Load(); r > n*n/2+n {
		t.Errorf("%d status reads for %d reservations", r, n)
	}
}
