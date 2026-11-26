package azure

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

type queueCred struct{ err error }

func (c queueCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if c.err != nil {
		return azcore.AccessToken{}, c.err
	}
	return azcore.AccessToken{Token: "t", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// queueServer answers every request with status and counts the requests.
func queueServer(t *testing.T, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("x-ms-error-code", "Something")
		w.WriteHeader(status)
		if status == http.StatusCreated {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><QueueMessagesList><QueueMessage><MessageId>m</MessageId><PopReceipt>p</PopReceipt></QueueMessage></QueueMessagesList>`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func testDispatcher(t *testing.T, srv *httptest.Server, cred azcore.TokenCredential) *Dispatcher {
	t.Helper()
	opts := &azqueue.ClientOptions{}
	opts.Transport = srv.Client()
	d, err := newDispatcher(srv.URL, cred, opts)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// An enqueue the queue refused, or one never sent, started nothing and says
// so; anything that may have followed an accepted enqueue does not.
func TestDispatchNotStartedOnlyWhenCertain(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		want   bool
	}{
		"forbidden":       {http.StatusForbidden, true},
		"queue not found": {http.StatusNotFound, true},
		"bad request":     {http.StatusBadRequest, true},
		"too large":       {http.StatusRequestEntityTooLarge, true},
		"unauthorized":    {http.StatusUnauthorized, true},
		"request timeout": {http.StatusRequestTimeout, false},
		"server error":    {http.StatusInternalServerError, false},
		"server busy":     {http.StatusServiceUnavailable, false},
		"gateway timeout": {http.StatusGatewayTimeout, false},
		"accepted (201)":  {http.StatusCreated, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv, n := queueServer(t, tc.status)
			err := testDispatcher(t, srv, queueCred{}).Dispatch(context.Background(), "ws", "run-1")
			if tc.status == http.StatusCreated {
				if err != nil {
					t.Fatalf("accepted enqueue: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			if got := errors.Is(err, iface.ErrNotStarted); got != tc.want {
				t.Errorf("ErrNotStarted = %v, want %v: %v", got, tc.want, err)
			}
			if n.Load() != 1 {
				t.Errorf("%d requests, want exactly 1 (no retries)", n.Load())
			}
		})
	}
}

func TestDispatchWithoutATokenSendsNothing(t *testing.T) {
	srv, n := queueServer(t, http.StatusCreated)
	boom := errors.New("managed identity endpoint unreachable")
	err := testDispatcher(t, srv, queueCred{err: boom}).Dispatch(context.Background(), "ws", "run-1")
	if !errors.Is(err, iface.ErrNotStarted) || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want ErrNotStarted wrapping the credential's error", err)
	}
	if n.Load() != 0 {
		t.Fatalf("%d requests sent without a token", n.Load())
	}
}

// A request that ends without an answer may have been carried out.
func TestDispatchCutOffIsNotCertain(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := testDispatcher(t, srv, queueCred{}).Dispatch(ctx, "ws", "run-1")
	if err == nil || errors.Is(err, iface.ErrNotStarted) {
		t.Fatalf("err = %v, want an error without ErrNotStarted", err)
	}
	// A dropped connection is no more certain.
	drop := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(drop.Close)
	err = testDispatcher(t, drop, queueCred{}).Dispatch(context.Background(), "ws", "run-1")
	if err == nil || errors.Is(err, iface.ErrNotStarted) {
		t.Fatalf("dropped connection: err = %v, want an error without ErrNotStarted", err)
	}
}

func TestDispatchRejectsBadRunID(t *testing.T) {
	d, err := NewDispatcher("https://acct.queue.core.windows.net", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "../x", "a/b", strings.Repeat("a", 200)} {
		if err := d.Dispatch(context.Background(), "ws", id); !errors.Is(err, iface.ErrNotStarted) {
			t.Errorf("Dispatch(%q) = %v, want ErrNotStarted", id, err)
		}
	}
}
