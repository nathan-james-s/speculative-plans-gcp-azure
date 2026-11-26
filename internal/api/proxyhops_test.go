package api

import (
	"net/http"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

// The client address the pre-authentication limit is keyed on, for 0, 1 and 2
// trusted proxy hops, with and without entries the client forged.
func TestClientAddrByTrustedHops(t *testing.T) {
	req := func(xff ...string) *http.Request {
		r := &http.Request{RemoteAddr: "10.9.9.9:4431", Header: http.Header{}}
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}
	for _, tc := range []struct {
		name string
		hops int
		xff  []string
		want string
	}{
		{"no proxy, no header", 0, nil, "10.9.9.9"},
		{"no proxy ignores a forged header", 0, []string{"198.51.100.1"}, "10.9.9.9"},
		{"one hop", 1, []string{"203.0.113.5"}, "203.0.113.5"},
		{"one hop, forged entries before", 1, []string{"198.51.100.1, 198.51.100.2, 203.0.113.5"}, "203.0.113.5"},
		{"one hop, forged header line before", 1, []string{"198.51.100.1", "203.0.113.5"}, "203.0.113.5"},
		{"two hops", 2, []string{"203.0.113.5, 192.0.2.10"}, "203.0.113.5"},
		{"two hops, forged entry before", 2, []string{"198.51.100.1, 203.0.113.5, 192.0.2.10"}, "203.0.113.5"},
		{"two hops across header lines", 2, []string{"198.51.100.1, 203.0.113.5", "192.0.2.10"}, "203.0.113.5"},
		{"fewer entries than hops: not through the proxies", 2, []string{"203.0.113.5"}, "10.9.9.9"},
		{"header missing behind a proxy", 1, nil, "10.9.9.9"},
		{"empty entry", 1, []string{"198.51.100.1, "}, "10.9.9.9"},
		{"port and spelling normalised", 1, []string{"[2001:DB8::1]:443"}, "2001:db8::1"},
	} {
		if got := clientAddr(req(tc.xff...), tc.hops); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// End to end: a client that forges X-Forwarded-For entries in front of what the
// trusted proxies appended still shares one limit; behind trusted hops a second
// client gets a limit of its own; with no trusted hop the header changes
// nothing, so it can't buy a fresh limit either.
func TestPreAuthLimitWithForgedHeaders(t *testing.T) {
	for _, hops := range []int{0, 1, 2} {
		h := newHarness(t, func(c *config.API, o *Options) {
			c.TrustedProxyHops = hops
			o.PreAuthPerMinute = 40 // burst 10
		})
		// What the trusted proxies appended; the test's own connection stands
		// for the last proxy.
		front := map[int]string{0: "", 1: "203.0.113.9", 2: "203.0.113.9, 192.0.2.1"}[hops]
		refused := 0
		for i := range 20 {
			xff := "10.0.0." + string(rune('a'+i)) // forged, different every time
			if front != "" {
				xff += ", " + front
			}
			if h.do(http.MethodGet, "/v1/whoami", "", nil, "X-Forwarded-For", xff).StatusCode == http.StatusTooManyRequests {
				refused++
			}
		}
		if refused == 0 {
			t.Errorf("%d hops: forged entries escaped the limit", hops)
		}
		other := "198.51.100.7"
		if hops == 2 {
			other += ", 192.0.2.1"
		}
		resp := h.do(http.MethodGet, "/v1/whoami", dev, nil, "X-Forwarded-For", other)
		switch {
		case hops == 0 && resp.StatusCode != http.StatusTooManyRequests:
			// Every request comes from the connection's address, which is
			// limited already: the header did not pick another limit.
			t.Errorf("0 hops: the header picked another limit (%d)", resp.StatusCode)
		case hops > 0 && resp.StatusCode != http.StatusOK:
			t.Errorf("%d hops: another client was limited (%d)", hops, resp.StatusCode)
		}
	}
}
