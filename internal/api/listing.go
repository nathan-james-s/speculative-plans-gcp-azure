package api

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Unit listings (GET /v1/units and the remote list_units tool) extract a stored
// bundle into a temporary directory and run the unit discovery on it. Unlike a
// run, a listing reserves nothing in the record store, so what listings may hold
// is bounded here, on each instance, the way the request limiter is (authz.Limiter):
//
//   - What is read is bounded by the stored manifest, checked against the
//     bundle limits again before anything is read (an older bundle, or one
//     stored under larger limits, is refused as an announcement of it would
//     be), and each file's read stops one byte past its announced size.
//   - Content is streamed from the blob store to its file, hashed on the way,
//     never held in memory whole. The temporary directory is memory on hosts
//     whose file system is (Cloud Run's is), so its size is what is reserved.
//   - A principal may have UnitListingsPerCaller listings in progress at once.
//   - All listings on the instance share UnitListingBytes. A listing waits up
//     to UnitListingWait, in arrival order, for room, then is refused.
//
// Both refusals are 429 `rate_limit` ("Busy"), as for other refusals of work
// that may succeed in a moment.

const (
	// DefaultUnitListingBytes is the default listing budget of one instance.
	DefaultUnitListingBytes int64 = 128 << 20
	// DefaultUnitListingsPerCaller is the default per-principal listing cap.
	DefaultUnitListingsPerCaller = 2
	// DefaultUnitListingWait is how long a listing waits for room by default.
	DefaultUnitListingWait = 10 * time.Second

	// listingFileOverhead is reserved for each file on top of its size: the
	// smallest a file takes in a memory-backed file system (one page) and its
	// manifest entry, rounded up.
	listingFileOverhead int64 = 4 << 10
	// listingCopyBuffer is the one buffer a listing streams content through.
	listingCopyBuffer = 32 << 10
)

// listingWeight is what a listing of a bundle with manifest m reserves: every
// file's size and overhead, and room for the discovery to parse the largest
// file the limits accept.
func listingWeight(m []model.ManifestEntry, lim bundle.Limits) int64 {
	n := lim.MaxFileBytes
	for _, e := range m {
		n += max(e.Size, 0) + listingFileOverhead
	}
	return n
}

// maxListingWeight is the weight of the largest bundle the limits accept. The
// budget is never smaller, so every bundle that can be announced can be listed.
func maxListingWeight(lim bundle.Limits) int64 {
	return lim.MaxBundleBytes + int64(lim.MaxFiles)*listingFileOverhead + lim.MaxFileBytes
}

// listingBudget bounds the unit listings in progress on this instance.
type listingBudget struct {
	capacity  int64
	perCaller int
	wait      time.Duration

	mu      sync.Mutex
	used    int64
	callers map[string]int // listings in progress per principal; no zero entries
	waiters list.List      // of *listingWaiter, first come first served
}

type listingWaiter struct {
	n     int64
	ready chan struct{} // closed once n is reserved for it
}

func newListingBudget(capacity int64, perCaller int, wait time.Duration) *listingBudget {
	return &listingBudget{capacity: capacity, perCaller: max(perCaller, 1), wait: wait, callers: map[string]int{}}
}

// enter takes one of principal's listing slots, or refuses when it holds all
// of them. The returned function gives the slot back.
func (l *listingBudget) enter(principal string) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.callers[principal] >= l.perCaller {
		return nil, apierr.New(apierr.CheckRateLimit, "Busy", fmt.Sprintf(
			"You may list the units of %d bundles at a time. Wait for a listing to finish and try again.", l.perCaller))
	}
	l.callers[principal]++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.callers[principal]--; l.callers[principal] <= 0 {
				delete(l.callers, principal)
			}
		})
	}, nil
}

// reserve reserves n bytes of the budget, waiting up to the budget's wait in
// arrival order. It refuses with a rate_limit problem when no room comes in
// time, and returns ctx's error when the request ends first. The returned
// function gives the bytes back.
func (l *listingBudget) reserve(ctx context.Context, n int64) (func(), error) {
	if n > l.capacity {
		// Never true for a bundle within the limits: the budget is at least
		// the weight of the largest one.
		return nil, apierr.New(apierr.CheckBundleValidation, "Bundle rejected",
			fmt.Sprintf("The bundle is too large to list on this server (%d bytes to hold, at most %d).", n, l.capacity))
	}
	l.mu.Lock()
	if l.waiters.Len() == 0 && l.used+n <= l.capacity {
		l.used += n
		l.mu.Unlock()
		return l.releaser(n), nil
	}
	w := &listingWaiter{n: n, ready: make(chan struct{})}
	elem := l.waiters.PushBack(w)
	wait := l.wait
	l.mu.Unlock()

	t := time.NewTimer(wait)
	defer t.Stop()
	var err error
	select {
	case <-w.ready:
		return l.releaser(n), nil
	case <-t.C:
		err = apierr.New(apierr.CheckRateLimit, "Busy",
			"The server is listing the units of other bundles. Try again in a moment.")
	case <-ctx.Done():
		err = ctx.Err()
	}
	l.mu.Lock()
	select {
	case <-w.ready:
		// Granted just as the wait ended: give it back.
		l.used -= n
	default:
		l.waiters.Remove(elem)
	}
	// Whoever waited behind this one may fit now.
	l.grantLocked()
	l.mu.Unlock()
	return nil, err
}

func (l *listingBudget) releaser(n int64) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.used -= n
			l.grantLocked()
		})
	}
}

// grantLocked reserves for waiters in arrival order while the first one fits.
func (l *listingBudget) grantLocked() {
	for e := l.waiters.Front(); e != nil; e = l.waiters.Front() {
		w := e.Value.(*listingWaiter)
		if l.used+w.n > l.capacity {
			return
		}
		l.used += w.n
		l.waiters.Remove(e)
		close(w.ready)
	}
}

// inUse reports the bytes reserved and the listings in progress, for tests.
func (l *listingBudget) inUse() (int64, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.callers {
		n += c
	}
	return l.used, n
}

// listable checks a stored bundle's manifest against the bundle limits before
// any of its content is read.
func (s *Server) listable(b model.Bundle) error {
	if err := bundle.ValidateManifest(b.Manifest, s.limits); err != nil {
		return bundle.Problem(err)
	}
	return nil
}

// unitsIn lists the units in a stored bundle that is listable and complete,
// sorted. The caller holds a listing slot. gone is the problem for content
// removed since it was checked (retention).
func (s *Server) unitsIn(ctx context.Context, b model.Bundle, gone error) ([]string, error) {
	release, err := s.listings.reserve(ctx, listingWeight(b.Manifest, s.limits))
	if err != nil {
		var p *apierr.Problem
		if errors.As(err, &p) && p.Check == apierr.CheckRateLimit {
			s.log.WarnContext(ctx, "unit listing refused: the instance's listing budget is in use", "bundle", b.Digest)
		}
		return nil, err
	}
	defer release()
	dir, err := os.MkdirTemp("", "specplan-units-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := s.extractBundle(ctx, dir, b); err != nil {
		if errors.Is(err, iface.ErrNotFound) {
			return nil, gone
		}
		return nil, err
	}
	units, err := s.opts.FindUnits(dir, ".", true)
	if err != nil {
		return nil, apierr.New(apierr.CheckBundleValidation, "Units could not be listed", "The bundle's layout was not understood.")
	}
	out := []string{}
	for _, u := range units {
		out = append(out, u.Dir)
	}
	slices.Sort(out)
	return out, nil
}

// extractBundle streams a listable bundle's content from the blob store into
// dir without following links. No file is read past its announced size, and
// each must match its digest: the store is trusted for availability, not
// integrity.
func (s *Server) extractBundle(ctx context.Context, dir string, b model.Bundle) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	buf := make([]byte, listingCopyBuffer)
	for _, e := range b.Manifest {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := extractFile(ctx, s.host.Blobs, root, e, buf); err != nil {
			return err
		}
	}
	return nil
}

func extractFile(ctx context.Context, blobs iface.BlobStore, root *os.Root, e model.ManifestEntry, buf []byte) error {
	native := filepath.FromSlash(e.Path)
	if d := filepath.Dir(native); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	rc, err := blobs.Get(ctx, model.ContentKey(e.Digest))
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	f, err := root.OpenFile(native, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(f, h), io.LimitReader(rc, e.Size+1), buf)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != e.Size || hex.EncodeToString(h.Sum(nil)) != e.Digest {
		return fmt.Errorf("content %s does not match its digest", e.Digest)
	}
	return nil
}
