package api

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
)

// Concurrent requests from one caller at its concurrency quota start exactly as
// many runs as the quota allows (the service caller's quota: 1 concurrent).
func TestQuotaHoldsUnderConcurrentRequests(t *testing.T) {
	h := newHarness(t)
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := range 10 {
		body := h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": fmt.Sprint("s", i)})
		wg.Go(func() {
			resp := h.do(http.MethodPost, "/v1/runs", service, body)
			switch resp.StatusCode {
			case http.StatusAccepted:
				accepted.Add(1)
			case http.StatusTooManyRequests:
			default:
				t.Errorf("status %d", resp.StatusCode)
			}
		})
	}
	wg.Wait()
	if n := accepted.Load(); n != 1 {
		t.Errorf("%d runs started against a concurrency quota of 1", n)
	}
}

// A run that was never dispatched gives its reservation back: it counts toward
// neither the hourly nor the concurrency quota.
func TestUndispatchedRunDoesNotUseQuota(t *testing.T) {
	h := newHarness(t)
	h.api.host.Dispatcher = failingDispatcher{}
	for i := range 3 {
		h.startRun(service, h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": fmt.Sprint("f", i)}))
	}
	h.api.host.Dispatcher = memory.NewDispatcher(nil)
	h.startRun(service, h.withCode(service, map[string]any{"operation": "drift_refresh", "scope": "ok"}))
}
