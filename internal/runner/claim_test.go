package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const claimRunID = "01jd3k8v2m4n6p8q0r2s4t6v8w"

// spyBlobs records every call and can fail or misbehave on Put.
type spyBlobs struct {
	iface.BlobStore
	mu   sync.Mutex
	puts []string
	gets []string
	// putErr, when set, is returned instead of writing.
	putErr error
	// retried makes Put write, then report ErrExists, as a blob store does
	// when it retries a create that had in fact succeeded.
	retried bool
	getErr  error
}

func (s *spyBlobs) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	s.mu.Lock()
	s.puts = append(s.puts, key)
	putErr, retried := s.putErr, s.retried
	s.mu.Unlock()
	if putErr != nil {
		return putErr
	}
	if err := s.BlobStore.Put(ctx, key, r, ifAbsent); err != nil {
		return err
	}
	if retried {
		return iface.ErrExists
	}
	return nil
}

func (s *spyBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	s.gets = append(s.gets, key)
	getErr := s.getErr
	s.mu.Unlock()
	if getErr != nil {
		return nil, getErr
	}
	return s.BlobStore.Get(ctx, key)
}

func (s *spyBlobs) calls() (puts, gets []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.puts...), append([]string(nil), s.gets...)
}

func newClaimer(blobs iface.BlobStore, executor model.Executor, nonce string) *Claimer {
	return &Claimer{Blobs: blobs, Workspace: "payments-dev", Executor: executor, Nonce: nonce, Instance: "i-" + nonce,
		StartedAt: time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC), Fresh: executor == model.ExecutorWarm,
		Now: func() time.Time { return time.Date(2026, 11, 22, 10, 0, 5, 0, time.UTC) }}
}

func TestClaimIsCreatedOnce(t *testing.T) {
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	if err := newClaimer(blobs, model.ExecutorWarm, "aaaa").Claim(ctx, claimRunID); err != nil {
		t.Fatal(err)
	}
	got, err := ReadClaim(ctx, blobs, "payments-dev", claimRunID)
	if err != nil {
		t.Fatal(err)
	}
	want := model.RunClaim{RunID: claimRunID, Workspace: "payments-dev", Executor: model.ExecutorWarm, Nonce: "aaaa", Instance: "i-aaaa",
		StartedAt: time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC), Fresh: true, ClaimedAt: time.Date(2026, 11, 22, 10, 0, 5, 0, time.UTC)}
	if got != want {
		t.Errorf("claim %+v, want %+v", got, want)
	}
	// Another runner, of either kind, loses; the claim is unchanged.
	for _, ex := range []model.Executor{model.ExecutorJob, model.ExecutorWarm} {
		if err := newClaimer(blobs, ex, "bbbb").Claim(ctx, claimRunID); !errors.Is(err, ErrClaimTaken) {
			t.Errorf("%s: err = %v, want ErrClaimTaken", ex, err)
		}
	}
	if again, _ := ReadClaim(ctx, blobs, "payments-dev", claimRunID); again != want {
		t.Errorf("the claim changed: %+v", again)
	}
}

// Many runners race for one run: exactly one wins.
func TestClaimRace(t *testing.T) {
	ctx := context.Background()
	blobs := memory.NewBlobStore()
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, lost := 0, 0
	for i := range 64 {
		wg.Go(func() {
			ex := model.ExecutorJob
			if i%2 == 0 {
				ex = model.ExecutorWarm
			}
			err := newClaimer(blobs, ex, fmt.Sprintf("nonce-%02d", i)).Claim(ctx, claimRunID)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrClaimTaken):
				lost++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won != 1 || lost != 63 {
		t.Errorf("won %d, lost %d", won, lost)
	}
}

// A create the store retried after it had succeeded comes back as ErrExists;
// the claim read back carries this process's nonce, so the run is its own.
func TestRetriedClaimWithOwnNonceIsOwned(t *testing.T) {
	spy := &spyBlobs{BlobStore: memory.NewBlobStore(), retried: true}
	if err := newClaimer(spy, model.ExecutorJob, "mine").Claim(context.Background(), claimRunID); err != nil {
		t.Fatalf("err = %v, want the run owned", err)
	}
	// The same store answer with another process's claim in place is a loss.
	other := &spyBlobs{BlobStore: memory.NewBlobStore()}
	if err := newClaimer(other, model.ExecutorWarm, "theirs").Claim(context.Background(), claimRunID); err != nil {
		t.Fatal(err)
	}
	if err := newClaimer(other, model.ExecutorJob, "mine").Claim(context.Background(), claimRunID); !errors.Is(err, ErrClaimTaken) {
		t.Fatalf("err = %v, want ErrClaimTaken", err)
	}
}

// Any error but ErrExists leaves the claim's state unknown: not owned, not
// taken.
func TestClaimStoreErrorIsNotExecuted(t *testing.T) {
	boom := errors.New("storage unavailable")
	spy := &spyBlobs{BlobStore: memory.NewBlobStore(), putErr: boom}
	err := newClaimer(spy, model.ExecutorJob, "mine").Claim(context.Background(), claimRunID)
	if err == nil || errors.Is(err, ErrClaimTaken) || !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	// ErrExists but the claim can't be read back: unknown too.
	unreadable := &spyBlobs{BlobStore: memory.NewBlobStore(), getErr: boom}
	if err := newClaimer(unreadable, model.ExecutorWarm, "theirs").Claim(context.Background(), claimRunID); err != nil {
		t.Fatal(err)
	}
	err = newClaimer(unreadable, model.ExecutorJob, "mine").Claim(context.Background(), claimRunID)
	if err == nil || errors.Is(err, ErrClaimTaken) {
		t.Fatalf("unreadable claim: err = %v", err)
	}
}

// flakyPuts fails the first n claim creates, then writes.
type flakyPuts struct {
	iface.BlobStore
	mu    sync.Mutex
	n     int
	tries int
}

func (f *flakyPuts) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	f.mu.Lock()
	f.tries++
	fail := f.tries <= f.n
	f.mu.Unlock()
	if fail {
		return errors.New("storage unavailable")
	}
	return f.BlobStore.Put(ctx, key, r, ifAbsent)
}

// landedButErrored reports "connection reset" for every claim create. The
// create numbered landOn (from 1) is written all the same, as when a create
// succeeds and its answer is lost; the others write nothing.
type landedButErrored struct {
	iface.BlobStore
	mu     sync.Mutex
	landOn int
	tries  int
}

func (l *landedButErrored) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	l.mu.Lock()
	l.tries++
	land := l.tries == l.landOn
	l.mu.Unlock()
	if land {
		if err := l.BlobStore.Put(ctx, key, r, ifAbsent); err != nil {
			return err
		}
	}
	return errors.New("connection reset")
}

// A create that was written although it reported an error is this process's
// claim: the claim read back carries its nonce. Giving up instead would lose
// the run, because every later runner finds a claim that is not its own.
func TestClaimThatLandedButErroredIsOwned(t *testing.T) {
	ctx := context.Background()
	blobs := &landedButErrored{BlobStore: memory.NewBlobStore(), landOn: 1}
	if err := newClaimer(blobs, model.ExecutorJob, "mine").Claim(ctx, claimRunID); err != nil {
		t.Fatalf("err = %v, want the run owned: the claim in storage is this process's", err)
	}
	if blobs.tries != 1 {
		t.Errorf("%d creates, want 1", blobs.tries)
	}
	// Another runner then loses, as for any claimed run.
	if err := newClaimer(blobs.BlobStore, model.ExecutorWarm, "theirs").Claim(ctx, claimRunID); !errors.Is(err, ErrClaimTaken) {
		t.Errorf("a second runner: err = %v, want ErrClaimTaken", err)
	}
	// A failed create that finds another runner's claim in place is a loss,
	// not an unknown state.
	if err := newClaimer(&landedButErrored{BlobStore: blobs.BlobStore}, model.ExecutorJob, "late").Claim(ctx, claimRunID); !errors.Is(err, ErrClaimTaken) {
		t.Errorf("a failed create over another runner's claim: err = %v, want ErrClaimTaken", err)
	}
	// A failed create that wrote nothing stays unknown: not owned, not taken.
	none := &landedButErrored{BlobStore: memory.NewBlobStore()}
	if err := newClaimer(none, model.ExecutorJob, "mine").Claim(ctx, claimRunID); err == nil || errors.Is(err, ErrClaimTaken) {
		t.Errorf("a create that wrote nothing: err = %v, want an error that is not ErrClaimTaken", err)
	}
	// So does one whose claim can't be read back.
	boom := errors.New("storage unavailable")
	unreadable := &spyBlobs{BlobStore: &landedButErrored{BlobStore: memory.NewBlobStore(), landOn: 1}, getErr: boom}
	if err := newClaimer(unreadable, model.ExecutorJob, "mine").Claim(ctx, claimRunID); err == nil || errors.Is(err, ErrClaimTaken) {
		t.Errorf("an unreadable claim: err = %v, want an error that is not ErrClaimTaken", err)
	}
}

// A held run whose last claim attempt was written but reported an error is
// this runner's: the message is deleted and the run executed here. Leaving
// the message instead would lose the run (the next execution finds a claim
// with another nonce, deletes the message, and runs nothing).
func TestClaimHeldOwnsAClaimThatLandedOnTheLastAttempt(t *testing.T) {
	ctx := context.Background()
	blobs := &landedButErrored{BlobStore: memory.NewBlobStore(), landOn: claimAttempts}
	deletes := 0
	del := func(context.Context) error { deletes++; return nil }
	if err := ClaimHeld(ctx, newClaimer(blobs, model.ExecutorJob, "first"), claimRunID, del, time.Millisecond, nil); err != nil {
		t.Fatalf("err = %v, want the run owned", err)
	}
	if deletes != 1 || blobs.tries != claimAttempts {
		t.Errorf("%d deletes, %d tries", deletes, blobs.tries)
	}
	if held, err := ReadClaim(ctx, blobs, "payments-dev", claimRunID); err != nil || held.Nonce != "first" {
		t.Errorf("claim %+v, %v", held, err)
	}
}

// A runner that holds a run's message deletes it once the run is claimed,
// here or by another runner, and leaves it when the claim's state stays
// unknown.
func TestClaimHeld(t *testing.T) {
	ctx := context.Background()
	deleter := func(n *int, err error) func(context.Context) error {
		return func(context.Context) error { *n++; return err }
	}
	t.Run("claimed", func(t *testing.T) {
		deletes := 0
		if err := ClaimHeld(ctx, newClaimer(memory.NewBlobStore(), model.ExecutorJob, "j"), claimRunID, deleter(&deletes, nil), time.Millisecond, nil); err != nil || deletes != 1 {
			t.Fatalf("err %v, %d deletes", err, deletes)
		}
	})
	t.Run("claimed, delete fails", func(t *testing.T) {
		deletes := 0
		err := ClaimHeld(ctx, newClaimer(memory.NewBlobStore(), model.ExecutorJob, "j"), claimRunID, deleter(&deletes, errors.New("gone")), time.Millisecond, nil)
		if err != nil || deletes != 1 {
			t.Fatalf("err %v, %d deletes: the claimed run must still be executed", err, deletes)
		}
	})
	t.Run("taken", func(t *testing.T) {
		blobs := memory.NewBlobStore()
		if err := newClaimer(blobs, model.ExecutorWarm, "w").Claim(ctx, claimRunID); err != nil {
			t.Fatal(err)
		}
		deletes := 0
		if err := ClaimHeld(ctx, newClaimer(blobs, model.ExecutorJob, "j"), claimRunID, deleter(&deletes, nil), time.Millisecond, nil); !errors.Is(err, ErrClaimTaken) || deletes != 1 {
			t.Fatalf("err %v, %d deletes", err, deletes)
		}
	})
	t.Run("unknown, settled by a retry", func(t *testing.T) {
		f := &flakyPuts{BlobStore: memory.NewBlobStore(), n: 2}
		deletes := 0
		if err := ClaimHeld(ctx, newClaimer(f, model.ExecutorJob, "j"), claimRunID, deleter(&deletes, nil), time.Millisecond, nil); err != nil || deletes != 1 || f.tries != 3 {
			t.Fatalf("err %v, %d deletes, %d tries", err, deletes, f.tries)
		}
	})
	t.Run("unknown after every try", func(t *testing.T) {
		f := &flakyPuts{BlobStore: memory.NewBlobStore(), n: 100}
		deletes := 0
		err := ClaimHeld(ctx, newClaimer(f, model.ExecutorJob, "j"), claimRunID, deleter(&deletes, nil), time.Millisecond, nil)
		if !errors.Is(err, ErrRunLeft) || errors.Is(err, ErrClaimTaken) || deletes != 0 || f.tries != claimAttempts {
			t.Fatalf("err %v, %d deletes, %d tries: the message must be left", err, deletes, f.tries)
		}
	})
	t.Run("no delete", func(t *testing.T) {
		if err := ClaimHeld(ctx, newClaimer(memory.NewBlobStore(), model.ExecutorJob, "j"), claimRunID, nil, 0, nil); err == nil {
			t.Fatal("a held run without a delete was claimed")
		}
	})
}

// A malformed object in the claim's place was not written by this process.
func TestMalformedClaimIsTaken(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{
		"not JSON": "{", "no nonce": `{"run_id":"x"}`, "huge": `{"nonce":"` + strings.Repeat("m", maxClaimBytes) + `"}`,
	} {
		blobs := memory.NewBlobStore()
		if err := blobs.Put(ctx, model.ClaimKey("payments-dev", claimRunID), strings.NewReader(body), true); err != nil {
			t.Fatal(err)
		}
		if err := newClaimer(blobs, model.ExecutorJob, "mine").Claim(ctx, claimRunID); !errors.Is(err, ErrClaimTaken) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestClaimRefusesBadInput(t *testing.T) {
	spy := &spyBlobs{BlobStore: memory.NewBlobStore()}
	ctx := context.Background()
	for name, c := range map[string]*Claimer{
		"no nonce":         newClaimer(spy, model.ExecutorJob, ""),
		"unknown executor": newClaimer(spy, "cron", "n"),
		"no workspace":     {Blobs: spy, Executor: model.ExecutorJob, Nonce: "n"},
	} {
		if err := c.Claim(ctx, claimRunID); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, id := range []string{"", "../other/runs/x", "short", "a/b/c/d/e/f/g/h"} {
		if err := newClaimer(spy, model.ExecutorJob, "n").Claim(ctx, id); err == nil {
			t.Errorf("run ID %q accepted", id)
		}
	}
	if puts, _ := spy.calls(); len(puts) != 0 {
		t.Errorf("refused claims wrote %v", puts)
	}
}

func TestNewNonceIsRandom(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		n, err := NewNonce()
		if err != nil || len(n) != 32 || seen[n] {
			t.Fatalf("nonce %q, %v", n, err)
		}
		seen[n] = true
	}
}

// The claim body is model.RunClaim exactly; nothing else is written.
func TestClaimBodyFields(t *testing.T) {
	blobs := memory.NewBlobStore()
	if err := newClaimer(blobs, model.ExecutorJob, "j").Claim(context.Background(), claimRunID); err != nil {
		t.Fatal(err)
	}
	rc, err := blobs.Get(context.Background(), model.ClaimKey("payments-dev", claimRunID))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for k := range m {
		switch k {
		case "run_id", "workspace", "executor", "nonce", "instance", "started_at", "claimed_at":
		default:
			t.Errorf("claim carries %q", k)
		}
	}
	if _, ok := m["fresh"]; ok || !bytes.Contains(data, []byte(`"executor":"job"`)) {
		t.Errorf("job claim %s", data)
	}
}
