package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// meteredBlobs counts content reads of a blob store and all bytes read.
type meteredBlobs struct {
	iface.BlobStore
	gets  atomic.Int64
	bytes atomic.Int64
}

func (c *meteredBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := c.BlobStore.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(key, "content/") {
		c.gets.Add(1)
	}
	return meteredReader{rc, &c.bytes}, nil
}

type meteredReader struct {
	io.ReadCloser
	n *atomic.Int64
}

func (r meteredReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.n.Add(int64(n))
	return n, err
}

// gate is a unit finder that holds every listing until released, so listings
// can be kept in progress.
type gate struct {
	started  chan struct{}
	release  chan struct{}
	inFlight atomic.Int32
	peak     atomic.Int32
}

func newGate() *gate {
	return &gate{started: make(chan struct{}, 1000), release: make(chan struct{})}
}

func (g *gate) find(string, string, bool) ([]locate.Unit, error) {
	n := g.inFlight.Add(1)
	for p := g.peak.Load(); n > p && !g.peak.CompareAndSwap(p, n); p = g.peak.Load() {
	}
	g.started <- struct{}{}
	<-g.release
	g.inFlight.Add(-1)
	return []locate.Unit{{Dir: "."}}, nil
}

// waitStarted waits until n more listings are held by the gate.
func (g *gate) waitStarted(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-g.started:
		case <-time.After(10 * time.Second):
			t.Fatalf("%d of %d listings started", i, n)
		}
	}
}

// getUnits lists units over REST from any goroutine: it returns the status and
// the problem's check, never failing the test itself.
func getUnits(h *harness, token, query string) (int, apierr.Check, error) {
	req, err := http.NewRequest(http.MethodGet, h.srv.URL+"/v1/units?"+query, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var p apierr.Problem
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		if err := json.Unmarshal(data, &p); err != nil || p.Status != resp.StatusCode {
			return resp.StatusCode, "", fmt.Errorf("bad problem %s", data)
		}
	}
	return resp.StatusCode, p.Check, nil
}

// listUnitsTool calls list_units from any goroutine and returns the problem's
// status and check, or 200.
func listUnitsTool(cs *sdk.ClientSession, args map[string]any) (int, apierr.Check, error) {
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: mcp.ToolListUnits, Arguments: args})
	if err != nil {
		return 0, "", err
	}
	if !res.IsError {
		return http.StatusOK, "", nil
	}
	var p apierr.Problem
	if err := json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &p); err != nil {
		return 0, "", err
	}
	return p.Status, p.Check, nil
}

// putBundle stores a bundle record for principal directly, as an announcement
// under other limits would have.
func (h *harness) putBundle(principal string, m []model.ManifestEntry) string {
	h.t.Helper()
	m = bundle.Canonical(m)
	b := model.Bundle{Digest: bundle.Digest(m), Manifest: m, UploadedBy: principal, CreatedAt: h.clock.Now()}
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindBundle, bundleKey(principal, b.Digest), b, iface.Precondition{}); err != nil {
		h.t.Fatal(err)
	}
	return b.Digest
}

// A stored bundle over the bundle limits (stored before they were lowered, or
// written behind the API's back) is refused as an announcement of it would be,
// before any of its content is read: over REST, through list_units, and as a
// workspace's recorded commit.
func TestUnitListingRefusesOversizedStoredBundle(t *testing.T) {
	var blobs *meteredBlobs
	h := newHarnessHost(t, func(host *iface.Host) {
		blobs = &meteredBlobs{BlobStore: host.Blobs}
		host.Blobs = blobs
	}, func(_ *config.API, o *Options) { o.FindUnits = sampleUnits })

	// A recorded commit for payments, then a record pointing it at the
	// oversized bundle.
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	up := upstream("drift_refresh", digest, at(h, 0))
	up["commit_units"] = commitUnits(".", "payments")
	h.finish("payments", h.startRun(dev, up).ID)

	lim := bundle.DefaultLimits()
	var huge []model.ManifestEntry
	for i := range int(lim.MaxBundleBytes/lim.MaxFileBytes) + 1 {
		huge = append(huge, model.ManifestEntry{Path: fmt.Sprintf("mod/f%03d.tf", i), Size: lim.MaxFileBytes, Digest: strings.Repeat("ab", 32)})
	}
	tooMany := make([]model.ManifestEntry, lim.MaxFiles+1)
	for i := range tooMany {
		tooMany[i] = model.ManifestEntry{Path: fmt.Sprintf("m/f%05d.tf", i), Size: 1, Digest: strings.Repeat("cd", 32)}
	}
	cs := h.mustMCP(dev)
	for name, m := range map[string][]model.ManifestEntry{"bundle_size": huge, "file_count": tooMany} {
		oversized := h.putBundle(dev, m)
		blobs.gets.Store(0)
		p := h.problem(http.MethodGet, "/v1/units?bundle_digest="+oversized, dev, nil)
		if p.Status != http.StatusUnprocessableEntity || p.Check != apierr.CheckBundleValidation || len(p.Findings) != 1 || p.Findings[0].Rule != name {
			t.Errorf("%s: GET /v1/units: %+v", name, p)
		}
		p = toolProblemOf(t, call(t, cs, mcp.ToolListUnits, map[string]any{"bundle_digest": oversized}))
		if p.Status != http.StatusUnprocessableEntity || p.Check != apierr.CheckBundleValidation || len(p.Findings) != 1 || p.Findings[0].Rule != name {
			t.Errorf("%s: list_units: %+v", name, p)
		}

		code, _ := h.latest("payments")
		code.BundleDigest = oversized
		if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindRevision, latestKey("payments"), code, iface.Precondition{}); err != nil {
			t.Fatal(err)
		}
		p = h.problem(http.MethodGet, "/v1/units?workspace=payments", dev, nil)
		if p.Status != http.StatusUnprocessableEntity || p.Check != apierr.CheckBundleValidation {
			t.Errorf("%s: recorded commit: %+v", name, p)
		}
		p = toolProblemOf(t, call(t, cs, mcp.ToolListUnits, map[string]any{"workspace": "payments"}))
		if p.Status != http.StatusUnprocessableEntity || p.Check != apierr.CheckBundleValidation {
			t.Errorf("%s: list_units of the recorded commit: %+v", name, p)
		}
		if n := blobs.gets.Load(); n != 0 {
			t.Errorf("%s: %d content reads of a refused bundle", name, n)
		}
	}
	if used, n := h.api.listings.inUse(); used != 0 || n != 0 {
		t.Errorf("%d bytes and %d listings still held", used, n)
	}
}

// A stored blob longer than its manifest entry says is read one byte past the
// announced size and no further, and the listing fails.
func TestUnitListingReadsNoMoreThanTheManifestSays(t *testing.T) {
	var blobs *meteredBlobs
	h := newHarnessHost(t, func(host *iface.Host) {
		blobs = &meteredBlobs{BlobStore: host.Blobs}
		host.Blobs = blobs
	}, func(_ *config.API, o *Options) { o.FindUnits = sampleUnits })
	content := "terraform {}\n"
	digest := h.upload(dev, map[string]string{"main.tf": content})
	key := model.ContentKey(bundle.ContentDigest([]byte(content)))
	if err := h.host.Blobs.Put(context.Background(), key, bytes.NewReader(bytes.Repeat([]byte("x"), 8<<20)), false); err != nil {
		t.Fatal(err)
	}
	blobs.bytes.Store(0)
	if p := h.problem(http.MethodGet, "/v1/units?bundle_digest="+digest, dev, nil); p.Check != apierr.CheckInternal {
		t.Errorf("tampered content: %+v", p)
	}
	if n := blobs.bytes.Load(); n > int64(len(content))+1 {
		t.Errorf("read %d bytes of a %d-byte file", n, len(content))
	}
}

// syntheticBlobs serves generated content without holding it: blob i of a
// synthetic bundle is size bytes of byte(i).
type syntheticBlobs struct {
	iface.BlobStore
	sizes map[string]int64
	fill  map[string]byte
}

func (s *syntheticBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if n, ok := s.sizes[key]; ok {
		return io.NopCloser(io.LimitReader(repeatReader(s.fill[key]), n)), nil
	}
	return s.BlobStore.Get(ctx, key)
}

func (s *syntheticBlobs) Exists(ctx context.Context, key string) (bool, error) {
	if _, ok := s.sizes[key]; ok {
		return true, nil
	}
	return s.BlobStore.Exists(ctx, key)
}

type repeatReader byte

func (r repeatReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(r)
	}
	return len(p), nil
}

// A listing streams content to disk: listing a bundle of 48 MiB allocates a
// small fraction of that, where reading it whole allocated all of it.
func TestUnitListingDoesNotHoldTheBundleInMemory(t *testing.T) {
	synth := &syntheticBlobs{sizes: map[string]int64{}, fill: map[string]byte{}}
	h := newHarnessHost(t, func(host *iface.Host) {
		synth.BlobStore = host.Blobs
		host.Blobs = synth
	}, func(_ *config.API, o *Options) { o.FindUnits = sampleUnits })
	const files, size = 48, 1 << 20
	var m []model.ManifestEntry
	for i := range files {
		hash := sha256.New()
		if _, err := io.Copy(hash, io.LimitReader(repeatReader(byte(i)), size)); err != nil {
			t.Fatal(err)
		}
		d := hex.EncodeToString(hash.Sum(nil))
		synth.sizes[model.ContentKey(d)], synth.fill[model.ContentKey(d)] = size, byte(i)
		m = append(m, model.ManifestEntry{Path: fmt.Sprintf("mod/f%02d.tf", i), Size: size, Digest: d})
		if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindDedupe, possessionKey(dev, d),
			possession{Digest: d, Size: size}, iface.Precondition{}); err != nil {
			t.Fatal(err)
		}
	}
	digest := h.putBundle(dev, m)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var out struct{ Units []string }
	h.json(http.MethodGet, "/v1/units?bundle_digest="+digest, dev, nil, http.StatusOK, &out)
	runtime.ReadMemStats(&after)
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 12<<20 {
		t.Errorf("listing a %d MiB bundle allocated %d MiB", files*size>>20, alloc>>20)
	}
	if len(out.Units) != 2 {
		t.Errorf("units %v", out.Units)
	}
}

// One principal may have only UnitListingsPerCaller listings in progress, over
// REST and the remote tool together; its further listings are refused with 429
// rate_limit while other principals still list.
func TestUnitListingsPerCallerAreCapped(t *testing.T) {
	g := newGate()
	h := newHarness(t, func(_ *config.API, o *Options) { o.FindUnits = g.find })
	// dev's bundle is also payments' recorded commit.
	digest := h.uploadFrom(dev, filesOf(commitA), clean(commitA))
	up := upstream("drift_refresh", digest, at(h, 0))
	up["commit_units"] = commitUnits(".", "payments")
	h.finish("payments", h.startRun(dev, up).ID)
	other := h.upload(agent, sampleFiles)
	cs := h.mustMCP(dev)

	type answer struct {
		status int
		check  apierr.Check
		err    error
	}
	answers := make(chan answer, 10)
	for range DefaultUnitListingsPerCaller {
		go func() {
			s, c, err := getUnits(h, dev, "bundle_digest="+digest)
			answers <- answer{s, c, err}
		}()
	}
	g.waitStarted(t, DefaultUnitListingsPerCaller)

	if p := h.problem(http.MethodGet, "/v1/units?bundle_digest="+digest, dev, nil); p.Status != http.StatusTooManyRequests || p.Check != apierr.CheckRateLimit {
		t.Errorf("a listing over the cap: %+v", p)
	}
	if p := toolProblemOf(t, call(t, cs, mcp.ToolListUnits, map[string]any{"bundle_digest": digest})); p.Status != http.StatusTooManyRequests || p.Check != apierr.CheckRateLimit {
		t.Errorf("list_units over the cap: %+v", p)
	}
	// The recorded-commit listing shares the cap.
	if p := h.problem(http.MethodGet, "/v1/units?workspace=payments", dev, nil); p.Status != http.StatusTooManyRequests || p.Check != apierr.CheckRateLimit {
		t.Errorf("recorded listing over the cap: %+v", p)
	}
	if p := toolProblemOf(t, call(t, cs, mcp.ToolListUnits, map[string]any{"workspace": "payments"})); p.Check != apierr.CheckRateLimit {
		t.Errorf("list_units of the recorded commit over the cap: %+v", p)
	}
	// Another principal is not held back by dev's listings.
	go func() {
		s, c, err := getUnits(h, agent, "bundle_digest="+other)
		answers <- answer{s, c, err}
	}()
	g.waitStarted(t, 1)

	close(g.release)
	for range DefaultUnitListingsPerCaller + 1 {
		if a := <-answers; a.err != nil || a.status != http.StatusOK {
			t.Errorf("held listing: %+v", a)
		}
	}
	// The slots are given back.
	h.json(http.MethodGet, "/v1/units?bundle_digest="+digest, dev, nil, http.StatusOK, nil)
	h.json(http.MethodGet, "/v1/units?workspace=payments", dev, nil, http.StatusOK, nil)
	structured(t, call(t, cs, mcp.ToolListUnits, map[string]any{"bundle_digest": digest}), &mcp.UnitsOutput{})
	if used, n := h.api.listings.inUse(); used != 0 || n != 0 {
		t.Errorf("%d bytes and %d listings still held", used, n)
	}
}

// Many principals listing at once, over REST and the remote tool, never hold
// more than the instance's listing budget: those that find no room within the
// wait are refused with 429 rate_limit, and every listing gives its room back.
func TestUnitListingsShareTheInstanceBudget(t *testing.T) {
	g := newGate()
	h := newHarness(t, func(_ *config.API, o *Options) {
		o.FindUnits = g.find
		o.UnitListingsPerCaller = 100
	})
	const principals, each, room = 12, 3, 4
	var tokens, digests []string
	var sessions []*sdk.ClientSession
	for i := range principals {
		p := fmt.Sprintf("entra:lister%02d", i)
		h.putAssignment(model.Assignment{Principal: p, CallerType: model.CallerDeveloper, Workspace: "payments", Operations: []model.Operation{model.OpPlan}})
		tokens = append(tokens, p)
		digests = append(digests, h.upload(p, sampleFiles))
		sessions = append(sessions, h.mustMCP(p))
	}
	var b model.Bundle
	if _, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindBundle, bundleKey(tokens[0], digests[0]), &b); err != nil {
		t.Fatal(err)
	}
	// Room for exactly `room` listings of the bundle, and a short wait. No
	// request is in progress while the budget is replaced.
	h.api.listings = newListingBudget(room*listingWeight(b.Manifest, h.api.limits), 100, 100*time.Millisecond)

	type answer struct {
		status int
		check  apierr.Check
		err    error
	}
	answers := make(chan answer, principals*each)
	for i := range principals {
		for j := range each {
			go func() {
				var a answer
				if j%2 == 0 {
					a.status, a.check, a.err = getUnits(h, tokens[i], "bundle_digest="+digests[i])
				} else {
					a.status, a.check, a.err = listUnitsTool(sessions[i], map[string]any{"bundle_digest": digests[i]})
				}
				answers <- a
			}()
		}
	}
	g.waitStarted(t, room)
	refused := 0
	for range principals*each - room {
		a := <-answers
		if a.err != nil || a.status != http.StatusTooManyRequests || a.check != apierr.CheckRateLimit {
			t.Errorf("listing beyond the budget: %+v", a)
		}
		refused++
	}
	if used, n := h.api.listings.inUse(); used > h.api.listings.capacity || n != room {
		t.Errorf("%d of %d bytes held by %d listings, want %d", used, h.api.listings.capacity, n, room)
	}
	close(g.release)
	for range room {
		if a := <-answers; a.err != nil || a.status != http.StatusOK {
			t.Errorf("held listing: %+v", a)
		}
	}
	if p := g.peak.Load(); p != room {
		t.Errorf("%d listings at once, budget room for %d", p, room)
	}
	if used, n := h.api.listings.inUse(); used != 0 || n != 0 {
		t.Errorf("%d bytes and %d listings still held", used, n)
	}
	h.json(http.MethodGet, "/v1/units?bundle_digest="+digests[0], tokens[0], nil, http.StatusOK, nil)
}

// A listing that finds no room waits for it, and is served once a listing
// ahead of it ends.
func TestUnitListingWaitsForRoom(t *testing.T) {
	g := newGate()
	h := newHarness(t, func(_ *config.API, o *Options) { o.FindUnits = g.find })
	digest := h.upload(dev, sampleFiles)
	other := h.upload(agent, sampleFiles)
	var b model.Bundle
	if _, err := iface.GetJSON(context.Background(), h.host.Records, iface.KindBundle, bundleKey(dev, digest), &b); err != nil {
		t.Fatal(err)
	}
	h.api.listings = newListingBudget(listingWeight(b.Manifest, h.api.limits), 2, 10*time.Second)

	first := make(chan int, 1)
	go func() { s, _, _ := getUnits(h, dev, "bundle_digest="+digest); first <- s }()
	g.waitStarted(t, 1)
	second := make(chan int, 1)
	go func() { s, _, _ := getUnits(h, agent, "bundle_digest="+other); second <- s }()
	// The second waits: it has not reached the unit discovery.
	select {
	case <-g.started:
		t.Fatal("a second listing ran beyond the budget")
	case <-time.After(100 * time.Millisecond):
	}
	g.release <- struct{}{} // the first ends
	g.waitStarted(t, 1)
	g.release <- struct{}{}
	if s1, s2 := <-first, <-second; s1 != http.StatusOK || s2 != http.StatusOK {
		t.Errorf("statuses %d, %d", s1, s2)
	}
}

// The budget serves waiters in arrival order, a waiter that gives up lets the
// ones behind it in, and no interleaving holds more than the capacity.
func TestListingBudgetUnderContention(t *testing.T) {
	ctx := context.Background()
	l := newListingBudget(10, 1, time.Hour)
	holdA, err := l.reserve(ctx, 6)
	if err != nil {
		t.Fatal(err)
	}
	// B wants all of it and gives up; C, behind B, fits beside A.
	l.mu.Lock()
	l.wait = 50 * time.Millisecond
	l.mu.Unlock()
	bErr := make(chan error, 1)
	go func() { _, err := l.reserve(ctx, 10); bErr <- err }()
	for l.waiting() == 0 {
		time.Sleep(time.Millisecond)
	}
	l.mu.Lock()
	l.wait = 10 * time.Second
	l.mu.Unlock()
	cDone := make(chan func(), 1)
	go func() {
		rel, err := l.reserve(ctx, 4)
		if err != nil {
			t.Error(err)
		}
		cDone <- rel
	}()
	var p *apierr.Problem
	if err := <-bErr; !errors.As(err, &p) || p.Check != apierr.CheckRateLimit {
		t.Errorf("B: %v", err)
	}
	select {
	case rel := <-cDone:
		rel()
	case <-time.After(5 * time.Second):
		t.Fatal("C was not let in when B gave up")
	}
	holdA()
	holdA() // giving back twice gives back once

	// A request that ends while waiting leaves nothing reserved.
	hold, _ := l.reserve(ctx, 10)
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { _, err := l.reserve(cctx, 1); done <- err }()
	for l.waiting() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled wait: %v", err)
	}
	hold()

	// Many at once never exceed the capacity.
	var wg sync.WaitGroup
	var over atomic.Bool
	for i := range 200 {
		wg.Go(func() {
			rel, err := l.reserve(ctx, int64(i%10+1))
			if err != nil {
				t.Error(err)
				return
			}
			if used, _ := l.inUse(); used > l.capacity {
				over.Store(true)
			}
			time.Sleep(time.Duration(i%3) * time.Millisecond)
			rel()
		})
	}
	wg.Wait()
	if used, _ := l.inUse(); over.Load() || used != 0 {
		t.Errorf("over capacity %v, %d left reserved", over.Load(), used)
	}
	if _, err := l.reserve(ctx, 11); err == nil {
		t.Error("a reservation larger than the budget was accepted")
	}
}

// waiting is how many reservations are waiting for room.
func (l *listingBudget) waiting() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waiters.Len()
}

// The budget always fits the largest bundle the limits accept, whatever it is
// configured to, so no bundle that can be announced is refused forever.
func TestUnitListingBudgetFitsTheLargestBundle(t *testing.T) {
	h := newHarness(t, func(c *config.API, o *Options) {
		o.UnitListingBytes = 1
		c.Limits.MaxBundleBytes = 256 << 20
	})
	lim := h.api.limits
	largest := make([]model.ManifestEntry, lim.MaxFiles)
	left := lim.MaxBundleBytes
	for i := range largest {
		largest[i].Size = min(left, lim.MaxFileBytes)
		left -= largest[i].Size
	}
	if w := listingWeight(largest, lim); w > h.api.listings.capacity {
		t.Errorf("the largest bundle weighs %d, the budget is %d", w, h.api.listings.capacity)
	}
	if d := newHarness(t); d.api.listings.capacity != max(DefaultUnitListingBytes, maxListingWeight(d.api.limits)) ||
		d.api.listings.perCaller != DefaultUnitListingsPerCaller || d.api.listings.wait != DefaultUnitListingWait {
		t.Errorf("defaults %+v", d.api.listings)
	}
}
