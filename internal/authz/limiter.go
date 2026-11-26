package authz

import (
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Limiter is a per-key token bucket held in memory. It is used for cheap limits
// that must not touch the record store: requests per minute per principal, and the
// pre-authentication limit per client address. Each API instance keeps its own
// buckets, so the effective limit scales with the instance count, which the
// deployment caps.
//
// The number of buckets is bounded. When the bound is reached and no bucket has
// been idle long enough to drop, the buckets used longest ago are evicted to
// make room: a new key is never refused for the table being full, because that
// would let whoever fills the table (with addresses nobody else uses) lock
// every new client out. The cost is that an evicted key starts again with a
// full burst, which takes maxKeys other keys in between to arrange.
type Limiter struct {
	perMinute int
	burst     int
	now       func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
	maxKeys int
}

type bucket struct {
	lim  *rate.Limiter
	seen time.Time
}

// NewLimiter allows perMinute events per key with the given burst.
func NewLimiter(perMinute, burst int, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{perMinute: perMinute, burst: max(burst, 1), now: now, buckets: map[string]*bucket{}, maxKeys: 100000}
}

// Allow reports whether one more event for key is within the limit.
func (l *Limiter) Allow(key string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) > time.Minute || len(l.buckets) >= l.maxKeys {
		l.sweep(now)
	}
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			// Too many distinct keys even after a sweep: make room rather
			// than grow without bound or refuse the newcomer.
			l.evict()
		}
		b = &bucket{lim: rate.NewLimiter(rate.Limit(float64(l.perMinute)/60), l.burst)}
		l.buckets[key] = b
	}
	b.seen = now
	return b.lim.AllowN(now, 1)
}

// sweep drops buckets idle long enough to have refilled completely.
func (l *Limiter) sweep(now time.Time) {
	l.swept = now
	idle := time.Duration(float64(l.burst)/float64(max(l.perMinute, 1))*float64(time.Minute)) + time.Minute
	for k, b := range l.buckets {
		if now.Sub(b.seen) > idle {
			delete(l.buckets, k)
		}
	}
}

// evict drops the tenth of the buckets used longest ago (at least one), so
// the scan it takes is paid once per that many new keys, not once per request.
func (l *Limiter) evict() {
	type used struct {
		key  string
		seen time.Time
	}
	all := make([]used, 0, len(l.buckets))
	for k, b := range l.buckets {
		all = append(all, used{k, b.seen})
	}
	slices.SortFunc(all, func(a, b used) int {
		if c := a.seen.Compare(b.seen); c != 0 {
			return c
		}
		return strings.Compare(a.key, b.key)
	})
	for _, u := range all[:max(len(all)/10, 1)] {
		delete(l.buckets, u.key)
	}
}
