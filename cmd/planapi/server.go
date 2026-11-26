package main

import (
	"net/http"
	"time"
)

// Connection timeouts. The server bounds the time to read a request's headers
// and nothing else about a request: a body has its own deadline, sized per route
// for the largest body the route accepts at a minimum rate, and must keep
// arriving (the API's middleware). A single whole-request read timeout can't do
// both: short enough to cut off a stalled request, it also cut off an upload of
// a large bundle over a slow link. There is no write timeout: event streams stay
// open, and the API closes them itself.
const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 64 << 10
)

func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}
