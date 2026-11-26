package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// countingBlobs counts reads of stored bundle content.
type countingBlobs struct {
	iface.BlobStore
	contentReads atomic.Int64
}

func (b *countingBlobs) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasPrefix(key, contentPrefix) {
		b.contentReads.Add(1)
	}
	return b.BlobStore.Get(ctx, key)
}

var contentPrefix = strings.TrimSuffix(model.ContentKey(strings.Repeat("0", 64)), strings.Repeat("0", 64))

// A caller at its concurrency cap is refused before its bundle's content is
// read into memory: over-cap requests can't make the API hold bundles. A
// request that only attaches to an identical run reads nothing either.
func TestQuotaIsReservedBeforeTheBundleIsRead(t *testing.T) {
	var blobs *countingBlobs
	h := newHarnessHost(t, func(host *iface.Host) {
		blobs = &countingBlobs{BlobStore: host.Blobs}
		host.Blobs = blobs
	}, func(c *config.API, _ *Options) { c.Limits.MaxConcurrentRuns = 1 })
	digest := h.upload(dev, sampleFiles)
	first := planBody(digest, "payments")
	h.startRun(dev, first)
	read := blobs.contentReads.Load()
	if read == 0 {
		t.Fatal("the first run did not read its bundle")
	}
	for i := range 5 {
		body := planBody(digest, "payments")
		body["scope"] = "other" + string(rune('a'+i))
		if p := h.problem(http.MethodPost, "/v1/runs", dev, body); p.Check != "quota" {
			t.Fatalf("over the cap: %+v", p)
		}
	}
	if n := blobs.contentReads.Load() - read; n != 0 {
		t.Errorf("%d bundle content reads for requests over the concurrency cap", n)
	}
	// Attaching to the identical run reads nothing.
	h.startRun(dev, first)
	if n := blobs.contentReads.Load() - read; n != 0 {
		t.Errorf("%d bundle content reads to attach to an identical run", n)
	}
}
