package memory

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface/contracttest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func TestRecordStoreContract(t *testing.T) {
	contracttest.RecordStore(t, func(*testing.T) iface.RecordStore { return NewRecordStore() })
}

func TestBlobStoreContract(t *testing.T) {
	contracttest.BlobStore(t, func(*testing.T) iface.BlobStore { return NewBlobStore() })
}

func TestDispatcherContract(t *testing.T) {
	var handled atomic.Int32
	d := NewDispatcher(func(context.Context, string, string) { handled.Add(1) })
	contracttest.Dispatcher(t, d, func(*testing.T) []contracttest.Dispatched {
		d.Wait()
		var out []contracttest.Dispatched
		for _, s := range d.Seen() {
			out = append(out, contracttest.Dispatched{Workspace: s.Workspace, RunID: s.RunID})
		}
		return out
	})
	if handled.Load() != 3 {
		t.Fatalf("handler ran %d times, want once per dispatch (3)", handled.Load())
	}
}

func TestSecretStoreContract(t *testing.T) {
	s := NewSecretStore(map[string][]byte{"atlas-readonly": []byte("s3cret")})
	contracttest.SecretStore(t, s, "atlas-readonly", []byte("s3cret"), "absent")
}

func TestRunnerIdentityContract(t *testing.T) {
	existing := model.StateRef{Backend: model.BackendGCS, Bucket: "b", Key: "app"}
	absent := model.StateRef{Backend: model.BackendGCS, Bucket: "b", Key: "new-unit"}
	contracttest.RunnerIdentity(t, NewRunnerIdentity(existing), existing, absent)
	// What the suite's comment promises but does not check: preparing
	// credentials does not fail on the memory host.
	id := NewRunnerIdentity(existing)
	if _, err := id.PrepareAzure(context.Background(), t.TempDir()); err != nil {
		t.Errorf("PrepareAzure: %v", err)
	}
	if _, err := id.PrepareGCP(context.Background(), t.TempDir()); err != nil {
		t.Errorf("PrepareGCP: %v", err)
	}
}

// Append never overwrites a record, even one a Put wrote under the key the
// very first append would have chosen. contracttest.RecordStore checks the
// same guarantee host-independently, but only for keys after a first append,
// since it can't know a host's key format; this one knows the memory store's.
func TestAppendNeverOverwritesAPut(t *testing.T) {
	ctx := context.Background()
	s := NewRecordStore()
	taken := fmt.Sprintf("%020d", 1)
	if _, err := s.Put(ctx, "audit", taken, []byte("put"), iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for i := range 3 {
		k, err := s.Append(ctx, "audit", fmt.Appendf(nil, "event-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if rec, err := s.Get(ctx, "audit", taken); err != nil || string(rec.Data) != "put" {
		t.Fatalf("an append overwrote a put record: %q, %v", rec.Data, err)
	}
	if slices.Contains(keys, taken) || !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != 3 {
		t.Fatalf("append keys %v (put key %s)", keys, taken)
	}
	recs, err := s.Query(ctx, "audit", "")
	if err != nil || len(recs) != 4 {
		t.Fatalf("%d records, err %v; want 4", len(recs), err)
	}
}

func TestStoresDoNotAliasCallerBuffers(t *testing.T) {
	ctx := context.Background()
	s := NewRecordStore()
	buf := []byte("original")
	if _, err := s.Put(ctx, "runs", "k", buf, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	buf[0] = 'X'
	rec, _ := s.Get(ctx, "runs", "k")
	if string(rec.Data) != "original" {
		t.Fatalf("stored data changed with the caller's buffer: %q", rec.Data)
	}
	rec.Data[0] = 'Y'
	again, _ := s.Get(ctx, "runs", "k")
	if string(again.Data) != "original" {
		t.Fatalf("stored data changed through a returned record: %q", again.Data)
	}
}
