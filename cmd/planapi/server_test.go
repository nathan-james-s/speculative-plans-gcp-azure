package main

import (
	"net/http"
	"testing"
)

// The server bounds only the time to read headers: a body has the API's own
// per-route deadline, and an event stream may stay open.
func TestHTTPServerTimeouts(t *testing.T) {
	srv := newHTTPServer(":0", http.NotFoundHandler())
	if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Errorf("whole-request timeouts set: read %v, write %v", srv.ReadTimeout, srv.WriteTimeout)
	}
	if srv.ReadHeaderTimeout <= 0 || srv.MaxHeaderBytes <= 0 || srv.IdleTimeout <= 0 {
		t.Errorf("header timeout %v, header bytes %d, idle %v", srv.ReadHeaderTimeout, srv.MaxHeaderBytes, srv.IdleTimeout)
	}
}
