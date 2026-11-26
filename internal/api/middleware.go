package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Request hardening (T118, FR-055, research.md R33):
//
//  1. A per-address limit runs before anything else, so unauthenticated floods cost
//     one map lookup each.
//  2. The bearer token is validated before any body is read or any record is
//     touched. Failures get a 401 without detail about why.
//  3. The caller's assignments are loaded and a per-principal rate limit applies.
//  4. Each route gets a body cap, checked against Content-Length up front and
//     enforced while reading.
//
// Logs never contain tokens, other headers, query strings, or bodies.

type ctxKey struct{}

// callerFrom returns the authenticated caller. Every handler behind the middleware
// has one.
func callerFrom(r *http.Request) authz.Caller {
	c, _ := r.Context().Value(ctxKey{}).(authz.Caller)
	return c
}

const (
	smallBody    = 64 << 10
	manifestBody = 8 << 20
	// No remote MCP tool takes file content; its messages are small.
	mcpBody = 64 << 10
)

// bodyLimit returns the largest body a route accepts.
func (s *Server) bodyLimit(r *http.Request) int64 {
	switch {
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/bundles/"):
		// A compressed upload of text is smaller than its content; allow the tar
		// overhead on top for content that doesn't compress.
		return s.limits.MaxBundleBytes + int64(s.limits.MaxFiles)*2048
	case r.Method == http.MethodPost && r.URL.Path == "/v1/bundles":
		return manifestBody
	case r.URL.Path == "/mcp":
		return mcpBody
	}
	return smallBody
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := s.opts.Now()
		rw := &statusWriter{ResponseWriter: w}
		var principal string
		// caller is who the request is audited as once its token is verified;
		// mark follows what the handler audited.
		var caller authz.Caller
		var mark *auditMark
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler { //nolint:errorlint // sentinel compared as net/http does
					panic(v)
				}
				s.log.ErrorContext(r.Context(), "handler panic", "panic", fmt.Sprint(v), "method", r.Method, "path", r.URL.Path)
				if rw.status == 0 {
					apierr.Write(rw, r, s.log, internalProblem())
				}
			}
			// Every internal error answered to a signed-in caller is audited
			// unless the handler already recorded the failure (a run request's
			// run_start record, say). One before authentication can't happen:
			// nothing before it touches a store.
			if rw.status >= 500 && principal != "" && !mark.failureAudited() {
				s.auditCallerRefusal(r.Context(), caller, apierr.CheckInternal)
			}
			s.log.InfoContext(r.Context(), "request", "method", r.Method, "path", r.URL.Path,
				"status", rw.status, "principal", principal, "duration_ms", s.opts.Now().Sub(start).Milliseconds())
		}()

		addr := s.clientAddr(r)
		// One limit, and one share of the untrusted-audit budget, per network:
		// see rateKey. The log lines name the address itself.
		network := rateKey(addr)
		if !s.ipRate.Allow(network) {
			// Nothing about the caller is known yet: audited within the
			// untrusted-request budget, like a failed authentication.
			stored := s.auditUntrusted(r.Context(), "addr:"+network, model.AuditRecord{
				Action: model.AuditRefused, Decision: string(apierr.CheckRateLimit), Status: model.StatusRejected,
			})
			s.log.WarnContext(r.Context(), "request refused by the per-address limit", "method", r.Method, "path", r.URL.Path,
				"client", addr, "refused_unauthenticated", true, "decision", string(apierr.CheckRateLimit), "audit_stored", stored)
			rw.Header().Set("Retry-After", "60")
			s.problem(rw, r, apierr.New(apierr.CheckRateLimit, "Too many requests", "Too many requests from your address. Wait a minute and try again."))
			return
		}
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(rw, r)
			return
		}

		id, err := s.authenticate(r)
		if err != nil {
			// Audited without anything from the presented token, not even its
			// claimed issuer: none of it is verified, and the token is a credential.
			stored := s.auditUntrusted(r.Context(), "addr:"+network, model.AuditRecord{
				Action: model.AuditRefused, Decision: string(apierr.CheckAuthentication), Status: model.StatusRejected,
			})
			// The reason is a fixed word (authReason), never the error's text:
			// the validation library quotes values it read from the refused
			// token, and nothing in a refused token is verified.
			s.log.WarnContext(r.Context(), "authentication failed", "method", r.Method, "path", r.URL.Path,
				"reason", authReason(err), "client", addr, "refused_unauthenticated", true,
				"decision", string(apierr.CheckAuthentication), "audit_stored", stored)
			s.problem(rw, r, apierr.New(apierr.CheckAuthentication, "Authentication required",
				"Send a valid bearer token from a trusted issuer. Sign in again with `iac login`."))
			return
		}
		principal = id.Principal
		// Until the caller's assignments are loaded, it is audited as this
		// instance last knew it (assignedCache), or by its token alone.
		caller, _ = s.assigned.get(id.Principal)
		caller.Identity = id
		// The per-principal limit runs before any record is read, so a flood of
		// refused requests costs no store reads. Its refusal is audited with the
		// caller type this instance learned from the caller's earlier, allowed
		// requests (refusal needs a used-up burst, so there were some).
		if !s.callerRate.Allow(id.Principal) {
			rw.Header().Set("Retry-After", "60")
			p := apierr.New(apierr.CheckRateLimit, "Rate limit exceeded",
				fmt.Sprintf("You may send %d requests a minute. Wait and try again.", s.cfg.Limits.RequestsPerMinute))
			s.auditRefusal(r, caller, p)
			s.problem(rw, r, p)
			return
		}
		loaded, err := s.authorizer.Load(r.Context(), id)
		if err != nil {
			s.problem(rw, r, err) // a 500, audited above
			return
		}
		caller = loaded
		s.assigned.remember(caller)
		declared, err := auth.Declare(caller.Identity, r.Header.Values(auth.CallerTypeHeader))
		if err != nil {
			p := invalid("Send at most one " + auth.CallerTypeHeader + " header, with the value local_agent or developer.")
			s.auditRefusal(r, caller, p)
			s.problem(rw, r, p)
			return
		}
		caller.Identity = declared

		limit := s.bodyLimit(r)
		if r.ContentLength > limit {
			p := tooLarge(limit)
			if !takesBody(r) {
				// The contract lists 413 only where a body is expected. No
				// handler of these operations reads a body, so one of unknown
				// length is never looked at and needs no answer.
				p = invalid("This operation takes no request body, and the one sent is larger than the API ignores.")
			}
			s.auditRefusal(r, caller, p)
			s.problem(rw, r, p)
			return
		}
		// The body is bounded in size, and in time: it must keep arriving, and
		// finish within a deadline sized for the route's largest body
		// (bodyDeadline). The server itself bounds only the headers.
		body := s.timedBody(rw, r, limit)
		r.Body = http.MaxBytesReader(rw, body, limit)
		mark = &auditMark{}
		ctx := context.WithValue(context.WithValue(r.Context(), ctxKey{}, caller), auditMarkKey{}, mark)
		if db, ok := body.(*deadlineBody); ok {
			ctx = context.WithValue(ctx, bodyTimerKey{}, db)
		}
		r = r.WithContext(ctx)
		next.ServeHTTP(rw, r)
		// A refusal the handler did not audit itself (a body over its cap found
		// while reading, an identical run being started, a bundle the checks
		// refused, a run the caller can't see) is audited here, so every refusal of
		// a signed-in caller has a record. not_ready ("not finished, try later") is
		// not a refusal.
		if rw.status >= 400 && rw.status < 500 {
			if check, ok := mark.unaudited(rw.status); ok && check != apierr.CheckNotReady {
				s.auditRefusal(r, caller, apierr.New(check, "", ""))
			}
		}
	})
}

// auditRefusal records a refusal of a signed-in caller: whoever holds a valid
// token is accountable for the request. A caller with no assignment has its
// refusals stored within a cap, and counted beyond it (refusals.go).
func (s *Server) auditRefusal(r *http.Request, c authz.Caller, p *apierr.Problem) {
	s.auditCallerRefusal(r.Context(), c, p.Check)
}

func tooLarge(limit int64) *apierr.Problem {
	p := invalid(fmt.Sprintf("The request body is larger than this route accepts (%d bytes).", limit))
	p.Title, p.Status = "Request too large", http.StatusRequestEntityTooLarge
	return p
}

// bodyError maps a body read failure to a problem.
func bodyError(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return tooLarge(mbe.Limit)
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return stalledBody()
	}
	return err
}

// takesBody reports whether a request's method is one whose operations read a
// body. Every GET operation in the contract takes none.
func takesBody(r *http.Request) bool {
	return r.Method != http.MethodGet && r.Method != http.MethodHead
}

// headerError is a request refused for its Authorization header, before any
// token is looked at. Its text is fixed.
type headerError string

func (e headerError) Error() string { return string(e) }

const (
	errNoAuthorization = headerError("missing_or_repeated_authorization_header")
	errNotBearer       = headerError("not_a_bearer_token")
)

func (s *Server) authenticate(r *http.Request) (auth.Identity, error) {
	h := r.Header.Values("Authorization")
	if len(h) != 1 {
		return auth.Identity{}, errNoAuthorization
	}
	scheme, token, ok := strings.Cut(h[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return auth.Identity{}, errNotBearer
	}
	return s.verifier.Verify(r.Context(), strings.TrimSpace(token))
}

// authReason is what the log says about a failed authentication: one of a
// fixed set of words, so nothing from the request or its token reaches the log
// through an error message.
func authReason(err error) string {
	var he headerError
	if errors.As(err, &he) {
		return string(he)
	}
	return auth.Reason(err)
}

// rateKey is the key of the pre-authentication limit for a client address. An
// IPv4 address is its own key. An IPv6 address is keyed by its /64: a network
// hands a single subscriber at least that much, so a limit per address would
// give one client 2^64 limits (and as many buckets to fill the limiter with).
// Anything that is not an address is its own key.
func rateKey(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	p, err := ip.Prefix(64)
	if err != nil {
		return addr
	}
	return p.String()
}

// clientAddr is the address the pre-authentication limit is keyed on.
//
// Each proxy in front of the API appends the address it received the request
// from to X-Forwarded-For; anything to the left of what the trusted proxies
// appended was written by the client and can be anything. With N trusted proxy
// hops (SPECPLAN_TRUSTED_PROXY_HOPS) the client is the Nth entry from the right,
// counted across every X-Forwarded-For header in order. With 0, or when the
// header has fewer entries than that (the request did not come through the
// proxies), the connection's own address is used and the header ignored.
func (s *Server) clientAddr(r *http.Request) string {
	return clientAddr(r, s.cfg.TrustedProxyHops)
}

func clientAddr(r *http.Request, hops int) string {
	if hops > 0 {
		var entries []string
		for _, h := range r.Header.Values("X-Forwarded-For") {
			for _, part := range strings.Split(h, ",") {
				entries = append(entries, strings.TrimSpace(part))
			}
		}
		if len(entries) >= hops {
			if a := entries[len(entries)-hops]; a != "" {
				return canonicalAddr(a)
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// canonicalAddr makes equivalent spellings of one address one limiter key: an
// IP is normalised (with any port a proxy added dropped); anything else is kept
// as sent, bounded in length.
func canonicalAddr(a string) string {
	if host, _, err := net.SplitHostPort(a); err == nil {
		a = host
	}
	if ip := net.ParseIP(strings.Trim(a, "[]")); ip != nil {
		return ip.String()
	}
	if len(a) > 64 {
		a = a[:64]
	}
	return a
}

// Request body time limits. The server bounds only the time to read headers
// (cmd/planapi); a body is bounded here, per route, so an upload of the largest
// bundle over a slow link still fits while a stalled one is cut off.
const (
	// DefaultBodyIdleTimeout is the default of Options.BodyIdleTimeout.
	DefaultBodyIdleTimeout = time.Minute
	// DefaultMinBodyBytesPerSecond is the default of Options.MinBodyBytesPerSecond:
	// about 0.8 Mbit/s. A 64 MiB bundle may take up to about 12 minutes.
	DefaultMinBodyBytesPerSecond = 100 << 10
)

// bodyDeadline is how long a body of up to limit bytes may take in all.
func (s *Server) bodyDeadline(limit int64) time.Duration {
	return s.opts.BodyIdleTimeout + time.Duration(float64(limit)/float64(s.opts.MinBodyBytesPerSecond)*float64(time.Second))
}

// timedBody bounds the time to read r's body: each read must make progress
// within BodyIdleTimeout, and the whole body must arrive within bodyDeadline of
// the route's limit. Both are connection read deadlines, so a stalled read fails
// rather than waiting; the deadline is cleared once the body has been read, so
// it never touches a long response such as an event stream.
func (s *Server) timedBody(w http.ResponseWriter, r *http.Request, limit int64) io.ReadCloser {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return r.Body
	}
	return &deadlineBody{
		ReadCloser: r.Body,
		rc:         http.NewResponseController(w),
		now:        time.Now, // connection deadlines are wall-clock times
		idle:       s.opts.BodyIdleTimeout,
		end:        time.Now().Add(s.bodyDeadline(limit)),
	}
}

type deadlineBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	now  func() time.Time
	idle time.Duration
	end  time.Time
	done bool
	// stalled is set when a read hit a deadline. A handler may ask from
	// another goroutine than the one reading (the MCP SDK), hence atomic.
	stalled atomic.Bool
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	if b.done {
		return b.ReadCloser.Read(p)
	}
	d := b.now().Add(b.idle)
	if d.After(b.end) {
		d = b.end
	}
	// Without support for deadlines (a test recorder) the body is unbounded in
	// time, as it would be anyway.
	_ = b.rc.SetReadDeadline(d)
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.done = true
		_ = b.rc.SetReadDeadline(time.Time{})
		if errors.Is(err, os.ErrDeadlineExceeded) {
			b.stalled.Store(true)
		}
	}
	return n, err
}

type bodyTimerKey struct{}

// bodyStalled reports whether r's body was cut off for arriving too slowly.
// Readers that turn read errors into their own (the tar reader) hide the
// cause, so handlers ask here.
func bodyStalled(r *http.Request) bool {
	b, ok := r.Context().Value(bodyTimerKey{}).(*deadlineBody)
	return ok && b.stalled.Load()
}

// stalledBody is the answer to a body cut off for arriving too slowly.
func stalledBody() *apierr.Problem {
	return invalid("The request body stopped arriving, or arrived too slowly to finish in time. Try again on a faster or steadier connection.")
}

// devIdentity parses a development token "<kind>:<value>". A "+agent" suffix on the
// kind marks a local agent, e.g. "entra+agent:alice".
func devIdentity(raw string) (auth.Identity, error) {
	kind, value, ok := strings.Cut(raw, ":")
	if !ok || value == "" || len(raw) > 256 {
		return auth.Identity{}, errors.New("development token must be \"<kind>:<value>\"")
	}
	agent := false
	if k, found := strings.CutSuffix(kind, "+agent"); found {
		kind, agent = k, true
	}
	if !slices.Contains([]string{model.IssuerEntra, model.IssuerGoogle, model.IssuerGitHub}, kind) {
		return auth.Identity{}, errors.New("unknown principal kind")
	}
	id := auth.Identity{Principal: kind + ":" + value, Kind: kind, Issuer: "dev", Subject: value, AgentClient: agent}
	if kind == model.IssuerGitHub {
		// As with a real GitHub Actions token.
		id.CallerType, id.AgentClient = model.CallerCloudAgent, false
	}
	return id, nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush lets the event stream push each event through the wrapper.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// writeJSON sends v with a status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = jsonEncoder(w).Encode(v)
}
