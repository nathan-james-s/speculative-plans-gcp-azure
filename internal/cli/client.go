package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
)

// maxResponseBytes caps any JSON response body the CLI reads.
const maxResponseBytes = 64 << 20

// APIError is a failed Plan API call. Problem is set when the server sent a
// problem document.
type APIError struct {
	Op      string
	Status  int
	Problem *gen.Problem
	// Raw is the problem document exactly as the server sent it, so the MCP
	// server can return it unchanged.
	Raw  json.RawMessage
	Body string // a short excerpt when there is no problem document
}

func (e *APIError) Error() string {
	var b strings.Builder
	if e.Problem != nil {
		p := e.Problem
		check := string(p.Check)
		if check == "" {
			check = "unknown"
		}
		fmt.Fprintf(&b, "%s: denied by check %q: %s", e.Op, check, p.Title)
		if p.Detail != nil && *p.Detail != "" {
			fmt.Fprintf(&b, ": %s", *p.Detail)
		}
		if p.Findings != nil {
			for _, f := range *p.Findings {
				b.WriteString("\n  ")
				b.WriteString(formatFinding(deref(f.File), derefInt(f.Line), deref(f.Rule), deref(f.Message)))
			}
		}
		return b.String()
	}
	fmt.Fprintf(&b, "%s: HTTP %d", e.Op, e.Status)
	if e.Body != "" {
		fmt.Fprintf(&b, ": %s", e.Body)
	}
	return b.String()
}

// Check returns the problem's check, or "".
func (e *APIError) Check() string {
	if e.Problem == nil {
		return ""
	}
	return string(e.Problem.Check)
}

// ExitCode maps the failure to the contract's exit codes.
func (e *APIError) ExitCode() int {
	// A malformed request is a usage error whatever its check says: the API sends
	// it as 400 with check bundle_validation, the contract having no usage check.
	if e.Status == http.StatusBadRequest {
		return ExitUsage
	}
	if code, ok := exitForCheck(e.Check()); ok {
		return code
	}
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ExitAuth
	}
	return ExitError
}

// Checks the CLI reacts to beyond their exit code.
const (
	// checkNotReady: not finished, or not possible right now; try again later.
	checkNotReady = "not_ready"
	// checkInternal: the platform failed (HTTP 500). Retried briefly at most.
	checkInternal = "internal"
)

// exitForCheck maps a check name to an exit code. not_found, not_ready, and
// internal are run errors, not denials.
func exitForCheck(check string) (int, bool) {
	switch check {
	case "authentication", "authorization", "operation_not_allowed":
		return ExitAuth, true
	case "quota", "rate_limit", "bundle_validation", "not_onboarded",
		"source_policy", "location_rule", "plan_policy":
		return ExitDenied, true
	case "not_found", checkNotReady, checkInternal:
		return ExitError, true
	}
	return 0, false
}

func formatFinding(file string, line int, rule, msg string) string {
	loc := file
	if line > 0 {
		loc = fmt.Sprintf("%s:%d", file, line)
	}
	if loc == "" {
		loc = "(bundle)"
	}
	return fmt.Sprintf("%s: %s: %s", loc, rule, msg)
}

// Client wraps the generated Plan API client with auth and error decoding.
type Client struct {
	api    *gen.Client // calls with an overall timeout
	stream *gen.Client // event streams, which have no overall timeout
	// upload sends bundle content: its timeout is set per call, from the
	// body's size (uploadDeadline).
	upload *gen.Client
	tokens TokenSource
	// headers are sent on every request. Only the MCP server sets any: it
	// declares the caller type (callerTypeHeader).
	headers map[string]string
}

// callerTypeHeader declares a developer's local agent to the Plan API, which
// records the caller as local_agent (auth.CallerTypeHeader; the GCP host's marker,
// harmless on Azure where the agent client already marks it). Only `iac mcp`
// sends it.
const callerTypeHeader = "Specplan-Caller-Type"

// Connection health. The Plan API is reached over HTTP/2 through a cloud load
// balancer, and a connection there can die without a FIN or RST: bytes stop
// arriving in either direction while the socket stays open. A dead HTTP/2
// connection stays in the pool, and every later request, a stream's reconnect
// included, is multiplexed onto it and hangs until the operating system gives
// the connection up, which took 29 minutes on a real Azure deployment. So:
const (
	// h2SendPingAfter: ping a connection that has received no frame for this
	// long. Event streams get a keep-alive every 15 s, so a live stream is
	// never pinged.
	h2SendPingAfter = 15 * time.Second
	// h2PingTimeout: close the connection if the ping is not answered in this
	// time, so a dead one is gone within about 30 s and the next request opens
	// a new one.
	h2PingTimeout = 15 * time.Second
	// streamHeaderTimeout bounds the wait for an event stream's response
	// headers (the stream itself has no overall timeout). It allows the API's
	// start from zero instances, measured at up to about 50 s on Azure, and is
	// the same as the overall timeout of the other API calls.
	streamHeaderTimeout = 2 * time.Minute
	// apiTimeout is the overall timeout of every API call but event streams
	// and bundle uploads.
	apiTimeout = 2 * time.Minute
	// An upload's body can be the largest bundle, which a fixed timeout can't
	// fit on every link. Its deadline is apiTimeout (for the API's start from
	// zero and the answer) plus its size at uploadMinBytesPerSecond, about 0.8
	// Mbit/s, the rate the Plan API also sizes its own body deadline at; and
	// an upload that makes no progress for uploadIdleTimeout is cut off. The
	// idle time is as long as apiTimeout because a front end may hold the body
	// back while the API starts from zero instances.
	uploadMinBytesPerSecond = 100 << 10
	uploadIdleTimeout       = 2 * time.Minute
	// uploadPartMaxBytes bounds the file content sent in one upload request:
	// a bundle's missing content is sent in as many parts as it needs. Cloud
	// Run's front end refuses an HTTP/1 request to the container larger than
	// 32 MiB, after the whole body was sent (measured: a 31.8 MiB upload
	// stored, 32.6 MiB answered 413 by the front end), while a bundle may hold
	// 64 MiB. 24 MiB of content stays below that limit compressed or not: zstd
	// adds a few bytes per block to incompressible data, and tar headers
	// compress well.
	uploadPartMaxBytes = 24 << 20
)

// Overridable by tests, which can't wait for the real timeouts.
var (
	sendPingAfter       = h2SendPingAfter
	pingTimeout         = h2PingTimeout
	streamHeaderWait    = streamHeaderTimeout
	callTimeout         = apiTimeout
	uploadBase          = apiTimeout
	uploadMinRate       = int64(uploadMinBytesPerSecond)
	uploadIdle          = uploadIdleTimeout
	uploadPartBytes     = int64(uploadPartMaxBytes)
	defaultTransportFor = func() *http.Transport { return http.DefaultTransport.(*http.Transport).Clone() }
)

// uploadDeadline is how long an upload of size bytes may take in all.
func uploadDeadline(size int) time.Duration {
	return uploadBase + time.Duration(float64(size)/float64(uploadMinRate)*float64(time.Second))
}

// healthyTransport is the default transport with HTTP/2 health checks, and, for
// event streams, a bound on the wait for response headers.
func healthyTransport(stream bool) *http.Transport {
	t := defaultTransportFor()
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: sendPingAfter, PingTimeout: pingTimeout}
	if stream {
		t.ResponseHeaderTimeout = streamHeaderWait
	}
	return t
}

// NewClient builds a client for base. httpClient may be nil. When it is nil or
// has no Transport of its own, the client uses the default transport with
// HTTP/2 health checks (h2SendPingAfter, h2PingTimeout); a caller's own
// transport is used as given.
func NewClient(base string, tokens TokenSource, httpClient *http.Client, userAgent string) (*Client, error) {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	timed := *httpClient
	if timed.Timeout == 0 {
		timed.Timeout = callTimeout
	}
	streaming := *httpClient
	streaming.Timeout = 0
	// A caller's own overall timeout applies to uploads too; otherwise the
	// upload's context carries its deadline.
	uploading := *httpClient
	if httpClient.Transport == nil {
		timed.Transport = healthyTransport(false)
		streaming.Transport = healthyTransport(true)
		uploading.Transport = timed.Transport
	}

	c := &Client{tokens: tokens}
	auth := func(ctx context.Context, req *http.Request) error {
		tok, err := tokens.Token(ctx)
		if err != nil {
			if errors.Is(err, ErrNotSignedIn) {
				return withCode(ExitAuth, fmt.Errorf("%w; sign in with `iac login`, or set IAC_TOKEN to a bearer token for the Plan API", err))
			}
			return withCode(ExitAuth, fmt.Errorf("getting a token: %w", err))
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("User-Agent", userAgent)
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		return nil
	}
	var err error
	if c.api, err = gen.NewClient(base+"/", gen.WithHTTPClient(&timed), gen.WithRequestEditorFn(auth)); err != nil {
		return nil, err
	}
	if c.stream, err = gen.NewClient(base+"/", gen.WithHTTPClient(&streaming), gen.WithRequestEditorFn(auth)); err != nil {
		return nil, err
	}
	if c.upload, err = gen.NewClient(base+"/", gen.WithHTTPClient(&uploading), gen.WithRequestEditorFn(auth)); err != nil {
		return nil, err
	}
	return c, nil
}

// decode checks the status and decodes a JSON body into out (which may be nil).
func decode(op string, resp *http.Response, err error, want int, out any) error {
	if err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return err
		}
		return fmt.Errorf("%s: %w", op, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%s: reading response: %w", op, err)
	}
	if resp.StatusCode != want {
		return apiError(op, resp.StatusCode, body)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s: decoding response: %w", op, err)
	}
	return nil
}

// apiError builds an APIError, decoding a problem document when there is one.
func apiError(op string, status int, body []byte) *APIError {
	e := &APIError{Op: op, Status: status}
	var p gen.Problem
	if json.Unmarshal(body, &p) == nil && (p.Check != "" || p.Title != "") {
		e.Problem = &p
		e.Raw = append(json.RawMessage(nil), body...)
		return e
	}
	excerpt := strings.TrimSpace(string(body))
	if len(excerpt) > 200 {
		excerpt = excerpt[:200] + "…"
	}
	e.Body = excerpt
	return e
}

// WhoAmI calls GET /v1/whoami.
func (c *Client) WhoAmI(ctx context.Context) (gen.WhoAmI, error) {
	var out gen.WhoAmI
	resp, err := c.api.GetV1Whoami(ctx, nil)
	return out, decode("whoami", resp, err, http.StatusOK, &out)
}

// ResolveResult is one entry of a workspaces:resolve response.
type ResolveResult struct {
	Workspace *string `json:"workspace"`
	Reason    string  `json:"reason"`
}

// Resolve calls POST /v1/workspaces:resolve.
func (c *Client) Resolve(ctx context.Context, locs []gen.StateLocationRef) ([]ResolveResult, error) {
	var out struct {
		Results []ResolveResult `json:"results"`
	}
	resp, err := c.api.PostV1WorkspacesResolve(ctx, nil, gen.PostV1WorkspacesResolveJSONRequestBody{Locations: locs})
	if err := decode("resolving workspaces", resp, err, http.StatusOK, &out); err != nil {
		return nil, err
	}
	if len(out.Results) != len(locs) {
		return nil, fmt.Errorf("resolving workspaces: sent %d locations, got %d results", len(locs), len(out.Results))
	}
	return out.Results, nil
}

// AnnounceResult is the response to POST /v1/bundles.
type AnnounceResult struct {
	BundleDigest string   `json:"bundle_digest"`
	Missing      []string `json:"missing"`
}

// Announce calls POST /v1/bundles.
func (c *Client) Announce(ctx context.Context, m gen.BundleManifest) (AnnounceResult, error) {
	var out AnnounceResult
	resp, err := c.api.PostV1Bundles(ctx, nil, m)
	if err := decode("announcing the bundle", resp, err, http.StatusOK, &out); err != nil {
		return out, err
	}
	if out.BundleDigest == "" {
		return out, errors.New("announcing the bundle: the server returned no bundle digest")
	}
	return out, nil
}

// Upload calls PUT /v1/bundles/{digest}/content with a compressed tar stream.
// It may take uploadDeadline(len(body)) in all, and is cut off when the body
// makes no progress for uploadIdle (the server stopped reading, or the link
// stalled).
func (c *Client) Upload(ctx context.Context, bundleDigest string, body []byte) error {
	ctx, cancel := context.WithTimeoutCause(ctx, uploadDeadline(len(body)),
		fmt.Errorf("the upload did not finish within %v", uploadDeadline(len(body)).Round(time.Second)))
	defer cancel()
	ctx, stall := context.WithCancelCause(ctx)
	defer stall(nil)
	watched := &progressReader{r: bytes.NewReader(body)}
	watched.timer = time.AfterFunc(uploadIdle, func() {
		stall(fmt.Errorf("the upload made no progress for %v", uploadIdle))
	})
	defer watched.timer.Stop()
	// The watched reader hides the body's length from net/http: restore it, so
	// the API can refuse an oversized body before reading it, and let the
	// transport resend the body on a fresh connection.
	sized := func(_ context.Context, req *http.Request) error {
		req.ContentLength = int64(len(body))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(&progressReader{r: bytes.NewReader(body), timer: watched.timer}), nil
		}
		return nil
	}
	resp, err := c.upload.PutV1BundlesDigestContentWithBody(ctx, bundleDigest, nil, "application/octet-stream", watched, sized)
	if err != nil && context.Cause(ctx) != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	return decode("uploading bundle content", resp, err, http.StatusNoContent, nil)
}

// progressReader restarts its timer on every read that returns data. Once the
// body is sent, the wait for the answer is bounded by the overall deadline.
type progressReader struct {
	r     io.Reader
	timer *time.Timer
	done  bool
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 && !p.done {
		p.timer.Reset(uploadIdle)
	}
	if err != nil && !p.done {
		p.done = true
		p.timer.Stop()
	}
	return n, err
}

// CreateRunResult is the response to POST /v1/runs.
type CreateRunResult struct {
	GroupID *string   `json:"group_id"`
	Runs    []gen.Run `json:"runs"`
	// Omitted is how many repository files the uploaded bundle left out (set
	// by the CLI, not the API).
	Omitted *int `json:"-"`
}

// CreateRun calls POST /v1/runs.
func (c *Client) CreateRun(ctx context.Context, req gen.RunRequest) (CreateRunResult, error) {
	var out CreateRunResult
	resp, err := c.api.PostV1Runs(ctx, nil, req)
	if err := decode("starting the run", resp, err, http.StatusAccepted, &out); err != nil {
		return out, err
	}
	if len(out.Runs) == 0 {
		return out, errors.New("starting the run: the server returned no runs")
	}
	for _, r := range out.Runs {
		if deref(r.Id) == "" {
			return out, errors.New("starting the run: the server returned a run without an ID")
		}
	}
	return out, nil
}

// RecordedUnits calls GET /v1/units for a default-branch commit recorded for a
// workspace. An empty workspace is the caller's only workspace with drift.
func (c *Client) RecordedUnits(ctx context.Context, workspace, revision string) ([]string, error) {
	var out struct {
		Units []string `json:"units"`
	}
	params := &gen.GetV1UnitsParams{Revision: &revision}
	if workspace != "" {
		params.Workspace = &workspace
	}
	resp, err := c.api.GetV1Units(ctx, params)
	return out.Units, decode("listing the units of commit "+revision, resp, err, http.StatusOK, &out)
}

// GetRun calls GET /v1/runs/{id}.
func (c *Client) GetRun(ctx context.Context, id string) (gen.Run, error) {
	var out gen.Run
	resp, err := c.api.GetV1RunsId(ctx, id, nil)
	return out, decode("getting run "+id, resp, err, http.StatusOK, &out)
}

// GetResult calls GET /v1/runs/{id}/result.
func (c *Client) GetResult(ctx context.Context, id string) (gen.RunResult, error) {
	var out gen.RunResult
	resp, err := c.api.GetV1RunsIdResult(ctx, id, nil)
	return out, decode("getting the result of run "+id, resp, err, http.StatusOK, &out)
}

// openEvents opens the event stream. The caller closes the body.
func (c *Client) openEvents(ctx context.Context, id string, lastEventID *int) (*http.Response, error) {
	resp, err := c.stream.GetV1RunsIdEvents(ctx, id, &gen.GetV1RunsIdEventsParams{LastEventID: lastEventID})
	if err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return nil, err
		}
		return nil, fmt.Errorf("opening the event stream: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, apiError("opening the event stream", resp.StatusCode, body)
	}
	return resp, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func derefInt(i *int) int {
	if i == nil {
		return 0
	}
	return *i
}

func ptr[T any](v T) *T { return &v }
