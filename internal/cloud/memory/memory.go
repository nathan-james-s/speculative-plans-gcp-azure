// Package memory implements the cloud interfaces in process memory. It backs unit
// tests and the local dev harness, and it is the reference the Azure and GCP
// implementations are compared against through the shared contract suite.
package memory

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// RecordStore is an in-memory iface.RecordStore.
type RecordStore struct {
	mu      sync.Mutex
	kinds   map[string]map[string]entry
	version uint64
	appends uint64
}

type entry struct {
	version string
	data    []byte
}

// NewRecordStore returns an empty store.
func NewRecordStore() *RecordStore {
	return &RecordStore{kinds: map[string]map[string]entry{}}
}

func (s *RecordStore) Get(_ context.Context, kind, key string) (iface.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.kinds[kind][key]
	if !ok {
		return iface.Record{}, fmt.Errorf("%s/%s: %w", kind, key, iface.ErrNotFound)
	}
	return iface.Record{Key: key, Version: e.version, Data: bytes.Clone(e.data)}, nil
}

func (s *RecordStore) Put(_ context.Context, kind, key string, data []byte, cond iface.Precondition) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, exists := s.kinds[kind][key]
	if cond.MustNotExist && exists {
		return "", fmt.Errorf("%s/%s exists: %w", kind, key, iface.ErrConflict)
	}
	if cond.IfVersion != "" && (!exists || cur.version != cond.IfVersion) {
		return "", fmt.Errorf("%s/%s version mismatch: %w", kind, key, iface.ErrConflict)
	}
	return s.put(kind, key, data), nil
}

func (s *RecordStore) put(kind, key string, data []byte) string {
	if s.kinds[kind] == nil {
		s.kinds[kind] = map[string]entry{}
	}
	s.version++
	v := strconv.FormatUint(s.version, 10)
	s.kinds[kind][key] = entry{version: v, data: bytes.Clone(data)}
	return v
}

func (s *RecordStore) Query(_ context.Context, kind, keyPrefix string) ([]iface.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []iface.Record
	for k, e := range s.kinds[kind] {
		if strings.HasPrefix(k, keyPrefix) {
			out = append(out, iface.Record{Key: k, Version: e.version, Data: bytes.Clone(e.data)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (s *RecordStore) Append(_ context.Context, kind string, data []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Append can never overwrite (iface.RecordStore): skip any key a Put has
	// already taken. The counter only grows, so appends still sort after
	// earlier appends.
	for {
		s.appends++
		key := fmt.Sprintf("%020d", s.appends)
		if _, taken := s.kinds[kind][key]; taken {
			continue
		}
		s.put(kind, key, data)
		return key, nil
	}
}

func (s *RecordStore) Delete(_ context.Context, kind, key string, cond iface.Precondition) error {
	if cond.MustNotExist {
		return fmt.Errorf("delete %s/%s: MustNotExist is not a delete precondition", kind, key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, exists := s.kinds[kind][key]
	if cond.IfVersion != "" && (!exists || cur.version != cond.IfVersion) {
		return fmt.Errorf("%s/%s version mismatch: %w", kind, key, iface.ErrConflict)
	}
	delete(s.kinds[kind], key)
	return nil
}

func (s *RecordStore) Scan(_ context.Context, kind, after string, limit int) ([]iface.Record, error) {
	if limit <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.kinds[kind]))
	for k := range s.kinds[kind] {
		if k > after {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]iface.Record, 0, min(limit, len(keys)))
	for _, k := range keys[:min(limit, len(keys))] {
		e := s.kinds[kind][k]
		out = append(out, iface.Record{Key: k, Version: e.version, Data: bytes.Clone(e.data)})
	}
	return out, nil
}

// BlobStore is an in-memory iface.BlobStore.
type BlobStore struct {
	mu    sync.Mutex
	blobs map[string][]byte
}

// NewBlobStore returns an empty store.
func NewBlobStore() *BlobStore { return &BlobStore{blobs: map[string][]byte{}} }

func (s *BlobStore) Put(_ context.Context, key string, r io.Reader, ifAbsent bool) error {
	// Read before taking the lock so a slow reader can't block other callers.
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.blobs[key]; exists && ifAbsent {
		return fmt.Errorf("%s: %w", key, iface.ErrExists)
	}
	s.blobs[key] = data
	return nil
}

func (s *BlobStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.blobs[key]
	if !ok {
		return nil, fmt.Errorf("%s: %w", key, iface.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(data))), nil
}

func (s *BlobStore) Exists(_ context.Context, key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.blobs[key]
	return ok, nil
}

func (s *BlobStore) List(_ context.Context, prefix, after string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for k := range s.blobs {
		if strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

// Dispatch is one accepted dispatch.
type Dispatch struct{ Workspace, RunID string }

// Dispatcher is an in-memory iface.Dispatcher. It records every dispatch and, when
// a handler is set, runs it once per dispatch in its own goroutine, the way a host
// starts one runner execution.
type Dispatcher struct {
	mu      sync.Mutex
	seen    []Dispatch
	handler func(ctx context.Context, workspace, runID string)
	wg      sync.WaitGroup
	// offers and jobDelay are set by SetWarm (warm.go).
	offers   *Offers
	jobDelay time.Duration
	// queue is set by SetQueue, jobHold by SetJobHold (warm.go).
	queue   *Queue
	jobHold jobHold
}

// NewDispatcher returns a dispatcher. handler may be nil.
func NewDispatcher(handler func(ctx context.Context, workspace, runID string)) *Dispatcher {
	return &Dispatcher{handler: handler}
}

// runIDPattern is the run IDs a dispatch accepts, as on the cloud hosts.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// Dispatch implements iface.Dispatcher. Like the cloud hosts it refuses a
// malformed run ID or an empty workspace with iface.ErrNotStarted; it
// accepts everything else.
func (d *Dispatcher) Dispatch(_ context.Context, workspace, runID string) error {
	if workspace == "" || !runIDPattern.MatchString(runID) {
		return fmt.Errorf("memory dispatch: %w: invalid workspace %q or run ID %q", iface.ErrNotStarted, workspace, runID)
	}
	d.mu.Lock()
	d.seen = append(d.seen, Dispatch{workspace, runID})
	h := d.handler
	offers, delay, queue := d.offers, d.jobDelay, d.queue
	d.mu.Unlock()
	if queue.Send(workspace, Offer{Workspace: workspace, RunID: runID}) {
		// The queue's scaler starts the execution (SetQueue).
		return nil
	}
	warm := offers.On(workspace)
	if warm {
		// Best effort, and never a reason to fail the dispatch: the job below
		// is the fallback.
		offers.Send(workspace, Offer{Workspace: workspace, RunID: runID})
	}
	if h != nil {
		// The execution outlives the request that dispatched it, as it does on a
		// real host, so it must not inherit the request's context.
		d.wg.Go(func() {
			if warm && delay > 0 {
				time.Sleep(delay) // the job's container start
			}
			h(context.Background(), workspace, runID)
		})
	}
	return nil
}

// Seen returns every dispatch accepted so far.
func (d *Dispatcher) Seen() []Dispatch {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Dispatch(nil), d.seen...)
}

// Wait blocks until every started handler has returned.
func (d *Dispatcher) Wait() { d.wg.Wait() }

// SecretStore is an in-memory iface.SecretStore.
type SecretStore struct {
	mu      sync.Mutex
	secrets map[string][]byte
}

// NewSecretStore returns a store holding the given secrets.
func NewSecretStore(secrets map[string][]byte) *SecretStore {
	s := &SecretStore{secrets: map[string][]byte{}}
	for k, v := range secrets {
		s.secrets[k] = bytes.Clone(v)
	}
	return s
}

func (s *SecretStore) Get(_ context.Context, name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.secrets[name]
	if !ok {
		return nil, fmt.Errorf("secret %s: %w", name, iface.ErrNotFound)
	}
	return bytes.Clone(v), nil
}

// RunnerIdentity is an in-memory iface.RunnerIdentity. It prepares no credentials,
// which suits local backends, and answers StateExists from a fixed set.
type RunnerIdentity struct {
	mu     sync.Mutex
	states map[model.StateRef]bool
}

// NewRunnerIdentity returns an identity that reports the given state objects as
// existing.
func NewRunnerIdentity(existing ...model.StateRef) *RunnerIdentity {
	id := &RunnerIdentity{states: map[model.StateRef]bool{}}
	for _, ref := range existing {
		id.states[ref] = true
	}
	return id
}

func (*RunnerIdentity) PrepareAzure(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (*RunnerIdentity) PrepareGCP(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (id *RunnerIdentity) StateExists(_ context.Context, ref model.StateRef) (bool, error) {
	id.mu.Lock()
	defer id.mu.Unlock()
	return id.states[ref], nil
}

// NewHost returns a complete in-memory host. handler receives each dispatch and may
// be nil.
func NewHost(handler func(ctx context.Context, workspace, runID string)) (iface.Host, *Dispatcher) {
	d := NewDispatcher(handler)
	return iface.Host{
		Dispatcher: d,
		Records:    NewRecordStore(),
		Blobs:      NewBlobStore(),
		Secrets:    NewSecretStore(nil),
		Identity:   NewRunnerIdentity(),
	}, d
}
