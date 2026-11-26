package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
)

// faultyBlobs injects faults into chunk writes. fault sees each chunk Put
// (its context, key and bytes) and says whether the write reaches the store
// and what error the caller gets. A store, like a real cloud client, refuses
// a write whose context has ended.
type faultyBlobs struct {
	iface.BlobStore
	mu      sync.Mutex
	puts    int
	refused int // writes refused because their context had ended
	fault   func(ctx context.Context, n int, key string, data []byte) (store bool, err error)
}

func (b *faultyBlobs) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	if err := ctx.Err(); err != nil {
		b.mu.Lock()
		b.refused++
		b.mu.Unlock()
		return err
	}
	if !strings.Contains(key, "/out/") || b.fault == nil {
		return b.BlobStore.Put(ctx, key, r, ifAbsent)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	b.mu.Lock()
	n := b.puts
	b.puts++
	b.mu.Unlock()
	store, ferr := b.fault(ctx, n, key, data)
	if store {
		if err := b.BlobStore.Put(ctx, key, bytes.NewReader(data), ifAbsent); err != nil {
			return err
		}
	}
	return ferr
}

func fastStatusRetries(t *testing.T) {
	t.Helper()
	old := statusRetries
	statusRetries = statusRetry{attempts: 4, timeout: 2 * time.Second, backoff: time.Millisecond}
	t.Cleanup(func() { statusRetries = old })
}

var errFlaky = errors.New("injected: the store did not answer")

// One failed progress write loses that chunk only: the run goes on, its
// output follows, and the status chunk is written last, with no gap in the
// indexes.
func TestFailedProgressWriteStillReportsStatus(t *testing.T) {
	fastStatusRetries(t)
	f := newFixture(t)
	failed := false
	f.runBlobs = &faultyBlobs{BlobStore: f.blobs, fault: func(_ context.Context, _ int, _ string, data []byte) (bool, error) {
		if !failed && bytes.Contains(data, []byte(`"kind":"progress"`)) {
			failed = true
			return false, errFlaky
		}
		return true, nil
	}}
	got, err := f.run()
	if err != nil {
		t.Fatalf("no status was written: %v", err)
	}
	if !failed {
		t.Fatal("no progress write was attempted")
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome %+v", got)
	}
	f.assertStatusLast(got)
	if len(f.chunksOf(model.ChunkPlanText)) != 1 || len(f.chunksOf(model.ChunkSummary)) != 1 {
		t.Fatal("the output after the failed progress write is missing")
	}
}

// A write whose response was lost may have landed. The next write finds this
// execution's own chunk there, keeps it, and moves on: nothing is lost,
// duplicated or reordered, and the status is still last.
func TestWriteThatLandedDespiteAnErrorIsKept(t *testing.T) {
	fastStatusRetries(t)
	f := newFixture(t)
	n := 0
	f.runBlobs = &faultyBlobs{BlobStore: f.blobs, fault: func(_ context.Context, _ int, _ string, data []byte) (bool, error) {
		if bytes.Contains(data, []byte(`"kind":"progress"`)) {
			n++
			if n == 2 {
				return true, errFlaky // stored, but the caller is told it failed
			}
		}
		return true, nil
	}}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(got)
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome %+v", got)
	}
}

// A cancellation in the middle of the plan: the store refuses every write
// under the cancelled context, so the last progress chunk is lost, but the
// status chunk is written under its own context.
func TestCancellationMidPlanStillReportsStatus(t *testing.T) {
	fastStatusRetries(t)
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.ctx = ctx
	f.proc.block = true
	f.proc.before = func(_ context.Context, c Cmd) {
		if sub(c) == "plan" {
			cancel()
		}
	}
	fb := &faultyBlobs{BlobStore: f.blobs}
	f.runBlobs = fb
	got, err := f.run()
	if err != nil {
		t.Fatalf("no status was written after the cancellation: %v", err)
	}
	if got.Status != model.StatusFailed {
		t.Fatalf("outcome %+v, want failed", got)
	}
	f.assertStatusLast(got)
	if ctx.Err() == nil {
		t.Fatal("the run was never cancelled")
	}
	if fb.refused == 0 {
		t.Fatal("no write was refused under the cancelled context; the test proves nothing")
	}
}

// The status write is retried, each attempt with its own deadline, until it
// lands.
func TestStatusWriteIsRetried(t *testing.T) {
	fastStatusRetries(t)
	f := newFixture(t)
	attempts := 0
	var deadlines []bool
	f.runBlobs = &faultyBlobs{BlobStore: f.blobs, fault: func(ctx context.Context, _ int, _ string, data []byte) (bool, error) {
		if bytes.Contains(data, []byte(`"kind":"status"`)) {
			attempts++
			_, ok := ctx.Deadline()
			deadlines = append(deadlines, ok)
			if attempts < 3 {
				return false, errFlaky
			}
		}
		return true, nil
	}}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(got)
	if attempts != 3 {
		t.Fatalf("%d status attempts, want 3", attempts)
	}
	for i, ok := range deadlines {
		if !ok {
			t.Errorf("status attempt %d had no deadline of its own", i)
		}
	}
}

// A status write that landed though its response was lost is not written
// twice.
func TestStatusThatLandedIsNotWrittenTwice(t *testing.T) {
	fastStatusRetries(t)
	f := newFixture(t)
	first := true
	f.runBlobs = &faultyBlobs{BlobStore: f.blobs, fault: func(_ context.Context, _ int, _ string, data []byte) (bool, error) {
		if first && bytes.Contains(data, []byte(`"kind":"status"`)) {
			first = false
			return true, errFlaky
		}
		return true, nil
	}}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	f.assertStatusLast(got)
}

// A status write that keeps failing ends with an error after its attempts:
// the API then times the run out.
func TestStatusWriteGivesUp(t *testing.T) {
	fastStatusRetries(t)
	f := newFixture(t)
	attempts := 0
	f.runBlobs = &faultyBlobs{BlobStore: f.blobs, fault: func(_ context.Context, _ int, _ string, data []byte) (bool, error) {
		if bytes.Contains(data, []byte(`"kind":"status"`)) {
			attempts++
			return false, errFlaky
		}
		return true, nil
	}}
	if _, err := f.run(); !errors.Is(err, errFlaky) {
		t.Fatalf("err = %v, want the store's error", err)
	}
	if attempts != statusRetries.attempts {
		t.Fatalf("%d attempts, want %d", attempts, statusRetries.attempts)
	}
}

// Another execution's chunk at an index stops the writer for good, the status
// included, even when this execution's last write had failed: the chunk there
// is not the one it tried to write.
func TestAnotherExecutionsChunkStopsTheWriter(t *testing.T) {
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	other := []byte(`{"index":0,"kind":"progress","body":"another execution"}`)
	failOnce := true
	fb := &faultyBlobs{BlobStore: blobs, fault: func(_ context.Context, _ int, key string, _ []byte) (bool, error) {
		if failOnce {
			failOnce = false
			// The write fails, and meanwhile another execution writes index 0.
			if err := blobs.Put(ctx, key, bytes.NewReader(other), true); err != nil {
				t.Fatal(err)
			}
			return false, errFlaky
		}
		return true, nil
	}}
	w := &chunkWriter{blobs: fb, workspace: testWS, runID: testRunID, scrub: redact.NewScrubber()}
	if err := w.write(ctx, model.ChunkProgress, "", "mine"); !errors.Is(err, errFlaky) {
		t.Fatalf("first write: %v", err)
	}
	if err := w.writeStatus(ctx, statusRetry{attempts: 3, timeout: time.Second}, model.RunOutcome{Status: model.StatusSucceeded}); !errors.Is(err, errNotOurs) {
		t.Fatalf("status write: %v, want errNotOurs", err)
	}
	keys, _ := blobs.List(ctx, model.ChunkPrefix(testWS, testRunID), "")
	if len(keys) != 1 {
		t.Fatalf("chunks %v, want only the other execution's", keys)
	}
}
