// Package contracttest is the shared behaviour suite for the cloud interfaces.
// Every implementation (memory, Azure, GCP) calls these functions from its own
// tests, so the core can rely on identical behaviour on every host.
package contracttest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// RecordStore checks a RecordStore. newStore must return an empty store.
func RecordStore(t *testing.T, newStore func(t *testing.T) iface.RecordStore) {
	ctx := context.Background()

	t.Run("get missing returns ErrNotFound", func(t *testing.T) {
		_, err := newStore(t).Get(ctx, "runs", "nope")
		if !errors.Is(err, iface.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("put then get round trips and versions change", func(t *testing.T) {
		s := newStore(t)
		v1, err := s.Put(ctx, "runs", "a", []byte("one"), iface.Precondition{})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := s.Get(ctx, "runs", "a")
		if err != nil || string(rec.Data) != "one" || rec.Version != v1 || rec.Key != "a" {
			t.Fatalf("Get = %+v, %v", rec, err)
		}
		v2, err := s.Put(ctx, "runs", "a", []byte("two"), iface.Precondition{})
		if err != nil || v2 == v1 {
			t.Fatalf("second Put version = %q (first %q), err %v", v2, v1, err)
		}
	})

	t.Run("kinds are separate namespaces", func(t *testing.T) {
		s := newStore(t)
		mustPut(t, s, "runs", "k", "x")
		if _, err := s.Get(ctx, "audit", "k"); !errors.Is(err, iface.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("MustNotExist conflicts on an existing key", func(t *testing.T) {
		s := newStore(t)
		cond := iface.Precondition{MustNotExist: true}
		if _, err := s.Put(ctx, "dedupe", "k", []byte("first"), cond); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, "dedupe", "k", []byte("second"), cond); !errors.Is(err, iface.ErrConflict) {
			t.Fatalf("err = %v, want ErrConflict", err)
		}
		rec, _ := s.Get(ctx, "dedupe", "k")
		if string(rec.Data) != "first" {
			t.Fatalf("data = %q, a failed conditional write must not change the record", rec.Data)
		}
	})

	t.Run("IfVersion conflicts on a stale or missing version", func(t *testing.T) {
		s := newStore(t)
		v1 := mustPut(t, s, "runs", "k", "one")
		v2, err := s.Put(ctx, "runs", "k", []byte("two"), iface.Precondition{IfVersion: v1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, "runs", "k", []byte("stale"), iface.Precondition{IfVersion: v1}); !errors.Is(err, iface.ErrConflict) {
			t.Fatalf("stale version: err = %v, want ErrConflict", err)
		}
		if _, err := s.Put(ctx, "runs", "missing", []byte("x"), iface.Precondition{IfVersion: v2}); !errors.Is(err, iface.ErrConflict) {
			t.Fatalf("missing key: err = %v, want ErrConflict", err)
		}
	})

	t.Run("MustNotExist is atomic under concurrency", func(t *testing.T) {
		s := newStore(t)
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := s.Put(ctx, "dedupe", "race", fmt.Appendf(nil, "%d", i), iface.Precondition{MustNotExist: true})
				if err == nil {
					wins.Add(1)
				} else if !errors.Is(err, iface.ErrConflict) {
					t.Errorf("unexpected error: %v", err)
				}
			}()
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("%d writers won, want exactly 1", wins.Load())
		}
	})

	t.Run("IfVersion is atomic under concurrency", func(t *testing.T) {
		s := newStore(t)
		v := mustPut(t, s, "runs", "race", "start")
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := s.Put(ctx, "runs", "race", fmt.Appendf(nil, "%d", i), iface.Precondition{IfVersion: v})
				if err == nil {
					wins.Add(1)
				} else if !errors.Is(err, iface.ErrConflict) {
					t.Errorf("unexpected error: %v", err)
				}
			}()
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("%d writers won, want exactly 1", wins.Load())
		}
	})

	t.Run("query returns a key prefix in key order", func(t *testing.T) {
		s := newStore(t)
		for _, k := range []string{"ws-b/2", "ws-a/2", "ws-a/1", "ws-ab/1"} {
			mustPut(t, s, "runs", k, k)
		}
		mustPut(t, s, "audit", "ws-a/9", "other kind")
		recs, err := s.Query(ctx, "runs", "ws-a/")
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, r := range recs {
			keys = append(keys, r.Key)
			if string(r.Data) != r.Key {
				t.Errorf("record %q has data %q", r.Key, r.Data)
			}
		}
		if !slices.Equal(keys, []string{"ws-a/1", "ws-a/2"}) {
			t.Fatalf("keys = %v", keys)
		}
		all, err := s.Query(ctx, "runs", "")
		if err != nil || len(all) != 4 {
			t.Fatalf("empty prefix returned %d records, err %v; want 4", len(all), err)
		}
	})

	t.Run("append never overwrites and keeps order", func(t *testing.T) {
		s := newStore(t)
		var keys []string
		for i := range 5 {
			k, err := s.Append(ctx, "audit", fmt.Appendf(nil, "event-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, k)
		}
		if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != 5 {
			t.Fatalf("append keys must be unique and increasing: %v", keys)
		}
		recs, err := s.Query(ctx, "audit", "")
		if err != nil || len(recs) != 5 {
			t.Fatalf("Query returned %d records, err %v", len(recs), err)
		}
		for i, r := range recs {
			if want := fmt.Sprintf("event-%d", i); string(r.Data) != want {
				t.Errorf("record %d = %q, want %q", i, r.Data, want)
			}
		}
	})

	t.Run("append never overwrites a record a Put wrote", func(t *testing.T) {
		s := newStore(t)
		first, err := s.Append(ctx, "audit", []byte("first"))
		if err != nil {
			t.Fatal(err)
		}
		// Take keys an append could choose next: the first key with its last
		// character bumped, and the same for a few more. Any store-chosen key
		// format is fine; none of these may be overwritten.
		var taken []string
		for i := range 5 {
			k := first[:len(first)-1] + string(rune(first[len(first)-1])+rune(i+1))
			mustPut(t, s, "audit", k, "put-"+k)
			taken = append(taken, k)
		}
		for i := range 10 {
			if _, err := s.Append(ctx, "audit", fmt.Appendf(nil, "event-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		for _, k := range taken {
			rec, err := s.Get(ctx, "audit", k)
			if err != nil || string(rec.Data) != "put-"+k {
				t.Fatalf("record %s = %q, %v: an append overwrote it", k, rec.Data, err)
			}
		}
		recs, err := s.Query(ctx, "audit", "")
		if err != nil || len(recs) != 1+len(taken)+10 {
			t.Fatalf("Query returned %d records, err %v; want %d", len(recs), err, 1+len(taken)+10)
		}
	})

	t.Run("delete removes, and is idempotent without a precondition", func(t *testing.T) {
		s := newStore(t)
		mustPut(t, s, "runs", "k", "x")
		mustPut(t, s, "audit", "k", "other kind")
		if err := s.Delete(ctx, "runs", "k", iface.Precondition{}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, "runs", "k"); !errors.Is(err, iface.ErrNotFound) {
			t.Fatalf("after delete: err = %v, want ErrNotFound", err)
		}
		if err := s.Delete(ctx, "runs", "k", iface.Precondition{}); err != nil {
			t.Fatalf("deleting an absent key: %v", err)
		}
		if _, err := s.Get(ctx, "audit", "k"); err != nil {
			t.Fatalf("delete reached another kind: %v", err)
		}
		if err := s.Delete(ctx, "runs", "k", iface.Precondition{MustNotExist: true}); err == nil {
			t.Fatal("MustNotExist accepted as a delete precondition")
		}
	})

	t.Run("delete with a version is conditional", func(t *testing.T) {
		s := newStore(t)
		v1 := mustPut(t, s, "runs", "k", "one")
		v2 := mustPut(t, s, "runs", "k", "two")
		if err := s.Delete(ctx, "runs", "k", iface.Precondition{IfVersion: v1}); !errors.Is(err, iface.ErrConflict) {
			t.Fatalf("stale version: err = %v, want ErrConflict", err)
		}
		if rec, err := s.Get(ctx, "runs", "k"); err != nil || string(rec.Data) != "two" {
			t.Fatalf("a failed conditional delete changed the record: %+v, %v", rec, err)
		}
		if err := s.Delete(ctx, "runs", "k", iface.Precondition{IfVersion: v2}); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, "runs", "k", iface.Precondition{IfVersion: v2}); !errors.Is(err, iface.ErrConflict) {
			t.Fatalf("absent key with a version: err = %v, want ErrConflict", err)
		}
	})

	t.Run("scan walks a kind in bounded pages", func(t *testing.T) {
		s := newStore(t)
		want := []string{"a~1", "a~2", "b", "c-1", "c.2", "d:3"}
		for _, k := range []string{"d:3", "b", "a~2", "c.2", "a~1", "c-1"} {
			mustPut(t, s, "runs", k, k)
		}
		mustPut(t, s, "audit", "a~0", "other kind")
		var got []string
		after := ""
		for range 10 {
			page, err := s.Scan(ctx, "runs", after, 4)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) > 4 {
				t.Fatalf("page of %d records, limit 4", len(page))
			}
			if len(page) == 0 {
				break
			}
			for _, r := range page {
				if string(r.Data) != r.Key || r.Version == "" {
					t.Errorf("record %+v", r)
				}
				got = append(got, r.Key)
			}
			after = page[len(page)-1].Key
		}
		if !slices.Equal(got, want) {
			t.Fatalf("scan = %v, want %v", got, want)
		}
		if page, err := s.Scan(ctx, "runs", "", 0); err != nil || len(page) != 0 {
			t.Fatalf("limit 0 returned %d records, err %v", len(page), err)
		}
	})

	t.Run("JSON helpers round trip", func(t *testing.T) {
		s := newStore(t)
		in := model.Run{ID: "r1", Workspace: "ws", Status: model.StatusQueued}
		if _, err := iface.PutJSON(ctx, s, iface.KindRun, "r1", in, iface.Precondition{}); err != nil {
			t.Fatal(err)
		}
		var out model.Run
		if _, err := iface.GetJSON(ctx, s, iface.KindRun, "r1", &out); err != nil || out.ID != "r1" || out.Status != model.StatusQueued {
			t.Fatalf("GetJSON = %+v, %v", out, err)
		}
	})
}

func mustPut(t *testing.T, s iface.RecordStore, kind, key, data string) string {
	t.Helper()
	v, err := s.Put(context.Background(), kind, key, []byte(data), iface.Precondition{})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// BlobStore checks a BlobStore. newStore must return an empty store.
func BlobStore(t *testing.T, newStore func(t *testing.T) iface.BlobStore) {
	ctx := context.Background()
	put := func(t *testing.T, s iface.BlobStore, key, body string, ifAbsent bool) error {
		t.Helper()
		return s.Put(ctx, key, bytes.NewReader([]byte(body)), ifAbsent)
	}

	t.Run("get and exists on a missing key", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.Get(ctx, "nope"); !errors.Is(err, iface.ErrNotFound) {
			t.Fatalf("Get err = %v, want ErrNotFound", err)
		}
		if ok, err := s.Exists(ctx, "nope"); err != nil || ok {
			t.Fatalf("Exists = %v, %v", ok, err)
		}
	})

	t.Run("put then get round trips", func(t *testing.T) {
		s := newStore(t)
		if err := put(t, s, "content/abc", "hello", false); err != nil {
			t.Fatal(err)
		}
		rc, err := s.Get(ctx, "content/abc")
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		if string(b) != "hello" {
			t.Fatalf("body = %q", b)
		}
		if ok, _ := s.Exists(ctx, "content/abc"); !ok {
			t.Fatal("Exists = false after Put")
		}
	})

	t.Run("ifAbsent refuses to overwrite", func(t *testing.T) {
		s := newStore(t)
		if err := put(t, s, "k", "first", true); err != nil {
			t.Fatal(err)
		}
		if err := put(t, s, "k", "second", true); !errors.Is(err, iface.ErrExists) {
			t.Fatalf("err = %v, want ErrExists", err)
		}
		rc, _ := s.Get(ctx, "k")
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		if string(b) != "first" {
			t.Fatalf("body = %q, a refused write must not change the blob", b)
		}
	})

	t.Run("ifAbsent is atomic under concurrency", func(t *testing.T) {
		s := newStore(t)
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := s.Put(ctx, model.ChunkKey("ws", "run", 0), bytes.NewReader(fmt.Appendf(nil, "%d", i)), true)
				if err == nil {
					wins.Add(1)
				} else if !errors.Is(err, iface.ErrExists) {
					t.Errorf("unexpected error: %v", err)
				}
			}()
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("%d writers won, want exactly 1", wins.Load())
		}
	})

	t.Run("list is ordered, prefix scoped, and resumable", func(t *testing.T) {
		s := newStore(t)
		// Written out of order; index 10 must still list after index 2.
		for _, i := range []int{10, 0, 2, 1} {
			if err := put(t, s, model.ChunkKey("ws", "run-a", i), "x", true); err != nil {
				t.Fatal(err)
			}
		}
		if err := put(t, s, model.ChunkKey("ws", "run-b", 0), "x", true); err != nil {
			t.Fatal(err)
		}
		want := []string{model.ChunkKey("ws", "run-a", 0), model.ChunkKey("ws", "run-a", 1), model.ChunkKey("ws", "run-a", 2), model.ChunkKey("ws", "run-a", 10)}
		got, err := s.List(ctx, model.ChunkPrefix("ws", "run-a"), "")
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("List = %v, %v; want %v", got, err, want)
		}
		got, err = s.List(ctx, model.ChunkPrefix("ws", "run-a"), model.ChunkKey("ws", "run-a", 1))
		if err != nil || !slices.Equal(got, want[2:]) {
			t.Fatalf("List after index 1 = %v, %v; want %v", got, err, want[2:])
		}
		got, err = s.List(ctx, model.ChunkPrefix("ws", "run-a"), model.ChunkKey("ws", "run-a", 10))
		if err != nil || len(got) != 0 {
			t.Fatalf("List after the last key = %v, %v; want empty", got, err)
		}
	})
}

// Dispatched is one accepted dispatch, as observed by the test.
type Dispatched struct{ Workspace, RunID string }

// Dispatcher checks a Dispatcher. observed must return every execution the host
// has started so far for the dispatcher under test, in workspaces ws-a and
// ws-b. refused lists further dispatches the host must refuse with
// iface.ErrNotStarted, for example to a workspace that has no runner; the
// suite always adds dispatches with a malformed run ID. None of them may start
// an execution.
func Dispatcher(t *testing.T, d iface.Dispatcher, observed func(t *testing.T) []Dispatched, refused ...Dispatched) {
	ctx := context.Background()
	want := []Dispatched{{"ws-a", "run-1"}, {"ws-b", "run-2"}, {"ws-a", "run-3"}}
	for _, w := range want {
		if err := d.Dispatch(ctx, w.Workspace, w.RunID); err != nil {
			t.Fatalf("Dispatch(%v): %v", w, err)
		}
	}
	t.Run("a refused dispatch returns ErrNotStarted", func(t *testing.T) {
		cases := append([]Dispatched{
			{"ws-a", "../ws-b/runs/run-1"},
			{"ws-a", "run-1/out/claim"},
			{"ws-b", ""},
		}, refused...)
		for _, r := range cases {
			err := d.Dispatch(ctx, r.Workspace, r.RunID)
			if !errors.Is(err, iface.ErrNotStarted) {
				t.Errorf("Dispatch(%q, %q) = %v, want ErrNotStarted", r.Workspace, r.RunID, err)
			}
		}
	})
	got := observed(t)
	sortDispatched(got)
	sortDispatched(want)
	if !slices.Equal(got, want) {
		t.Fatalf("observed %v, want exactly one execution per dispatch: %v", got, want)
	}
}

func sortDispatched(d []Dispatched) {
	slices.SortFunc(d, func(a, b Dispatched) int {
		if a.RunID < b.RunID {
			return -1
		}
		if a.RunID > b.RunID {
			return 1
		}
		return 0
	})
}

// SecretStore checks a SecretStore that holds the secret `name` with `value` and
// has no secret called `missing`.
func SecretStore(t *testing.T, s iface.SecretStore, name string, value []byte, missing string) {
	ctx := context.Background()
	got, err := s.Get(ctx, name)
	if err != nil || !bytes.Equal(got, value) {
		t.Fatalf("Get(%q) returned %d bytes, err %v", name, len(got), err)
	}
	if _, err := s.Get(ctx, missing); !errors.Is(err, iface.ErrNotFound) {
		t.Fatalf("Get(%q) err = %v, want ErrNotFound", missing, err)
	}
}

// RunnerIdentity checks StateExists for one state object that exists and one that
// doesn't. Credential preparation is not checked here: it needs the host's
// identity environment, and is covered by each host's own tests and the
// integration tests.
func RunnerIdentity(t *testing.T, id iface.RunnerIdentity, existing, absent model.StateRef) {
	ctx := context.Background()
	if ok, err := id.StateExists(ctx, existing); err != nil || !ok {
		t.Fatalf("StateExists(existing) = %v, %v", ok, err)
	}
	if ok, err := id.StateExists(ctx, absent); err != nil || ok {
		t.Fatalf("StateExists(absent) = %v, %v", ok, err)
	}
}
