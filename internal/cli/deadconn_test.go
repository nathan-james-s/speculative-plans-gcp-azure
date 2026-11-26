package cli

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// blackholeProxy forwards TCP connections to a backend until blackhole is
// called; from then on the connections open at that moment pass no byte in
// either direction, but their sockets stay open: a connection that died
// somewhere in the network without a FIN or RST. New connections still work.
type blackholeProxy struct {
	ln      net.Listener
	backend string

	mu    sync.Mutex
	conns []*proxiedConn
	n     atomic.Int32 // connections accepted
}

type proxiedConn struct {
	client, server net.Conn
	dead           atomic.Bool
}

func newBlackholeProxy(t *testing.T, backend string) *blackholeProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &blackholeProxy{ln: ln, backend: backend}
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, c := range p.conns {
			_ = c.client.Close()
			_ = c.server.Close()
		}
	})
	go p.serve()
	return p
}

func (p *blackholeProxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		s, err := net.Dial("tcp", p.backend)
		if err != nil {
			_ = c.Close()
			continue
		}
		pc := &proxiedConn{client: c, server: s}
		p.mu.Lock()
		p.conns = append(p.conns, pc)
		p.mu.Unlock()
		p.n.Add(1)
		go pc.pipe(s, c)
		go pc.pipe(c, s)
	}
}

// pipe copies src to dst until the connection is blackholed; after that it
// reads and drops everything, so the sender sees no error.
func (pc *proxiedConn) pipe(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 && !pc.dead.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *blackholeProxy) blackhole() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.dead.Store(true)
	}
}

// A connection that dies silently mid-stream must not hold up the run's output:
// the client drops it and reconnects on a new one, and every chunk arrives once.
// On a real deployment the reconnect was multiplexed onto the dead HTTP/2
// connection and hung for 29 minutes.
func TestStreamSurvivesASilentlyDeadConnection(t *testing.T) {
	// Short versions of the real timeouts; the logic is the same.
	sendPingAfter, pingTimeout, streamHeaderWait = 200*time.Millisecond, 200*time.Millisecond, 5*time.Second
	t.Cleanup(func() {
		sendPingAfter, pingTimeout, streamHeaderWait = h2SendPingAfter, h2PingTimeout, streamHeaderTimeout
	})

	run := planRun("run-dead", "w", "u", 2)
	var proxy *blackholeProxy
	var streams atomic.Int32
	var lastIDs []string
	var mu sync.Mutex
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/runs/run-dead/events" {
			http.NotFound(w, r)
			return
		}
		n := streams.Add(1)
		mu.Lock()
		lastIDs = append(lastIDs, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		start := 0
		if h := r.Header.Get("Last-Event-ID"); h != "" {
			i, err := strconv.Atoi(h)
			if err != nil {
				t.Errorf("Last-Event-ID %q", h)
			}
			start = i + 1
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		fl.Flush()
		for _, ch := range run.chunks {
			if ch.Index < start {
				continue
			}
			if n == 1 && ch.Index == 3 {
				// Three chunks have gone out; the connection now dies, and the
				// rest of the output (status included) is lost on the way, as the
				// API's was.
				time.Sleep(50 * time.Millisecond)
				proxy.blackhole()
			}
			data, _ := json.Marshal(ch)
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ch.Index, ch.Kind, data); err != nil {
				return
			}
			fl.Flush()
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	proxy = newBlackholeProxy(t, srv.Listener.Addr().String())

	// The client's own default transport (NewClient with no HTTP client), only
	// told to trust the test server's certificate.
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	defaultTransportFor = func() *http.Transport {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		return tr
	}
	t.Cleanup(func() {
		defaultTransportFor = func() *http.Transport { return http.DefaultTransport.(*http.Transport).Clone() }
	})
	c, err := NewClient("https://"+proxy.ln.Addr().String(), EnvToken{Getenv: func(string) string { return "t" }, Name: "IAC_TOKEN"}, nil, "test")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var got []model.OutputChunk
	opts := streamOpts{RetryDelay: 20 * time.Millisecond, IdleTimeout: 300 * time.Millisecond, MaxReconnects: 20}
	start := time.Now()
	err = follow(ctx, c, "run-dead", opts, func(ch model.OutputChunk) { got = append(got, ch) })
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("follow: %v after %s (%d connections, %d streams, Last-Event-IDs %q): the reconnect waited on the dead connection",
			err, elapsed.Round(time.Millisecond), proxy.n.Load(), streams.Load(), lastIDs)
	}
	if len(got) != len(run.chunks) {
		t.Fatalf("got %d chunks, want %d: %+v", len(got), len(run.chunks), got)
	}
	for i, ch := range got {
		if ch.Index != i || ch.Kind != run.chunks[i].Kind {
			t.Errorf("chunk %d: %+v, want index %d kind %s (no gap, no repeat)", i, ch, i, run.chunks[i].Kind)
		}
	}
	if proxy.n.Load() < 2 {
		t.Errorf("%d connections: the output did not come over a new connection", proxy.n.Load())
	}
	if elapsed > 10*time.Second {
		t.Errorf("took %s", elapsed)
	}
}

// The transports NewClient builds for itself carry the real timeouts.
func TestNewClientTransportsHaveHealthChecks(t *testing.T) {
	for _, stream := range []bool{false, true} {
		tr := healthyTransport(stream)
		if tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout != h2SendPingAfter || tr.HTTP2.PingTimeout != h2PingTimeout {
			t.Errorf("stream=%v: HTTP/2 config %+v, want pings after %s with timeout %s", stream, tr.HTTP2, h2SendPingAfter, h2PingTimeout)
		}
		want := time.Duration(0)
		if stream {
			want = streamHeaderTimeout
		}
		if tr.ResponseHeaderTimeout != want {
			t.Errorf("stream=%v: ResponseHeaderTimeout %s, want %s", stream, tr.ResponseHeaderTimeout, want)
		}
		if !tr.ForceAttemptHTTP2 || tr.Proxy == nil {
			t.Errorf("stream=%v: not cloned from the default transport", stream)
		}
	}
}
