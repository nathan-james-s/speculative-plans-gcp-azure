package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
)

// errStatusWritten means something tried to write after the status chunk.
var errStatusWritten = errors.New("the status chunk has been written; nothing may follow it")

// errNotOurs means a chunk index already holds a chunk this execution did not
// write: another execution of the same run has written output. This execution
// must write nothing more, its status included.
var errNotOurs = errors.New("another execution has written this run's output")

// maxChunkBytes caps how much of an existing chunk is read back to tell
// whether this execution wrote it.
const maxChunkBytes = 16 << 20

// chunkWriter writes output chunks in index order, each exactly once. Every body
// passes the scrubber one last time on the way out, whatever produced it.
//
// A failed write is not fatal to the writer: the run's end must always be
// reported (the status chunk), so a failed progress or output write only loses
// that chunk. The next write reuses the index. A failed write may still have
// reached the store (its response was lost), so the writer remembers the
// bytes it last failed to write: when the next write at that index finds a
// chunk there, it reads it back, and if it holds exactly those bytes it was
// this execution's own write, which then stands. Any other chunk at the index
// means another execution owns the run's output, and that alone stops the
// writer for good.
type chunkWriter struct {
	mu        sync.Mutex
	blobs     iface.BlobStore
	workspace string
	runID     string
	scrub     *redact.Scrubber
	next      int
	done      bool
	// err is set only when another execution owns the output (errNotOurs).
	err error
	// pending holds the bytes of the last write that failed at index next.
	pending []byte
}

func (w *chunkWriter) write(ctx context.Context, kind model.ChunkKind, unit, body string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	if w.done {
		return errStatusWritten
	}
	c := model.OutputChunk{Index: w.next, Kind: kind, Unit: w.scrub.String(unit), Body: w.scrub.String(body)}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	for {
		err := w.blobs.Put(ctx, model.ChunkKey(w.workspace, w.runID, w.next), bytes.NewReader(data), true)
		if err == nil {
			break
		}
		if !errors.Is(err, iface.ErrExists) {
			w.pending = data
			return fmt.Errorf("writing chunk %d: %w", w.next, err)
		}
		// Something is at this index. It can only be this execution's own
		// write if the last write here failed.
		if w.pending == nil || !w.holds(ctx, w.pending) {
			w.err = fmt.Errorf("writing chunk %d: %w", w.next, errNotOurs)
			return w.err
		}
		same := bytes.Equal(w.pending, data)
		w.pending = nil
		if same {
			// The write that seemed to fail is this one, and it landed.
			break
		}
		// An earlier chunk landed after all: it keeps its index, and this one
		// takes the next.
		w.next++
		c.Index = w.next
		if data, err = json.Marshal(c); err != nil {
			return err
		}
	}
	w.pending = nil
	w.next++
	if kind == model.ChunkStatus {
		w.done = true
	}
	return nil
}

// holds reports whether the chunk at the current index is exactly want.
func (w *chunkWriter) holds(ctx context.Context, want []byte) bool {
	rc, err := w.blobs.Get(ctx, model.ChunkKey(w.workspace, w.runID, w.next))
	if err != nil {
		return false
	}
	defer rc.Close()
	got, err := io.ReadAll(io.LimitReader(rc, maxChunkBytes))
	return err == nil && bytes.Equal(got, want)
}

func (w *chunkWriter) writeJSON(ctx context.Context, kind model.ChunkKind, unit string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return w.write(ctx, kind, unit, string(b))
}

// progress writes a progress chunk. Progress is best effort: a failed write
// loses that chunk and nothing else.
func (w *chunkWriter) progress(ctx context.Context, unit string, p Progress) {
	_ = w.writeJSON(ctx, model.ChunkProgress, unit, p)
}

// statusRetry is how the status chunk is written: each attempt under its own
// context with a deadline, detached from the run's own context, so a run that
// was cancelled or timed out still reports its end.
type statusRetry struct {
	attempts int
	timeout  time.Duration
	backoff  time.Duration
}

// statusRetries is how every run writes its status chunk. Tests shorten it.
var statusRetries = statusRetry{attempts: 5, timeout: 30 * time.Second, backoff: time.Second}

// writeStatus writes the status chunk. It retries a failed write with backoff
// unless the failure is final: another execution owns the output, or a status
// chunk was already written.
func (w *chunkWriter) writeStatus(ctx context.Context, r statusRetry, outcome model.RunOutcome) error {
	base := context.WithoutCancel(ctx)
	delay := r.backoff
	var err error
	for i := range max(r.attempts, 1) {
		if i > 0 {
			time.Sleep(delay)
			delay *= 2
		}
		attempt, cancel := context.WithTimeout(base, r.timeout)
		err = w.writeJSON(attempt, model.ChunkStatus, "", outcome)
		cancel()
		if err == nil || errors.Is(err, errNotOurs) || errors.Is(err, errStatusWritten) {
			return err
		}
	}
	return err
}
