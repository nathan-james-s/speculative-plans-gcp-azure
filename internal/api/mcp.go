package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The remote MCP endpoint (T096, contracts/cli-mcp.md "Remote MCP tools").
//
// POST /mcp speaks MCP's streamable HTTP transport, stateless and with JSON
// responses: every request stands alone, so any API instance can answer it and
// nothing is kept between requests. It sits behind the same middleware as every
// REST route, so the bearer token is validated, the caller's assignments are
// loaded, and the per-address and per-principal rate limits and the body cap
// apply before anything here runs. Then:
//
//  1. A request carrying a browser Origin other than this server's own is refused
//     (MCP transport security: servers must validate Origin, so a web page can't
//     drive the tools with a token it obtained elsewhere).
//  2. A caller with no workspace assignment is refused as on every route but
//     whoami, and the refusal is audited.
//  3. The body must be a single JSON-RPC message, not a batch, so one request
//     can't carry many tool calls past the rate limit.
//
// Each tool calls the same code as its REST route with the authenticated caller,
// so a tool can't see more than the route would: a run is read only through
// visibleRun (an admin, or its requester while assigned to its workspace), and a
// bundle only by the principal that uploaded it. No tool takes file content:
// inputs are run IDs, digests, revisions, and names, and the SDK refuses any
// property a tool's schema doesn't declare. API problems come
// back unchanged as tool errors, and every result carries the data notice.

// mcpTools are the remote tool definitions, built once.
type mcpTools struct {
	status, result, units, drift *sdk.Tool
	schemas                      *sdk.SchemaCache
}

func newMCPTools() mcpTools {
	return mcpTools{
		status:  mcp.Tool[mcp.GetStatusInput](mcp.ToolGetStatus),
		result:  mcp.Tool[mcp.GetResultInput](mcp.ToolGetResult),
		units:   mcp.Tool[mcp.RemoteListUnitsInput](mcp.ToolListUnits),
		drift:   mcp.Tool[mcp.StartFullDriftInput](mcp.ToolStartFullDrift),
		schemas: sdk.NewSchemaCache(),
	}
}

// mcpInstructions are sent to clients on initialize.
const mcpInstructions = "Remote tools of the speculative plan platform. Check a run's status, fetch a " +
	"finished run's redacted result, list the units of a bundle you uploaded (by digest) or of a " +
	"workspace's recorded default-branch commit, and start a full drift check of a workspace's latest " +
	"recorded default-branch commit (or one named by revision). To plan a working tree or record the " +
	"default branch's latest commit, use the `iac` CLI or its local MCP server (`iac mcp`): no remote " +
	"tool accepts file content. " +
	mcp.DataRule

// newMCPHandler returns the streamable HTTP handler. Each request gets a server
// bound to its authenticated caller, so a tool can only ever act as that caller.
func (s *Server) newMCPHandler() http.Handler {
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		return s.mcpServer(callerFrom(r))
	}, &sdk.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: mcpBody,
	})
}

// mcpServer builds the MCP server for one request's caller.
func (s *Server) mcpServer(c authz.Caller) *sdk.Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: "specplan", Title: "Speculative plans (remote)", Version: "0.1.0"},
		&sdk.ServerOptions{Instructions: mcpInstructions, SchemaCache: s.mcpTools.schemas})
	t := s.mcpTools
	sdk.AddTool(srv, t.status, func(ctx context.Context, _ *sdk.CallToolRequest, in mcp.GetStatusInput) (*sdk.CallToolResult, any, error) {
		run, err := s.visibleRun(ctx, c, in.RunID)
		if err != nil {
			return s.toolProblem(ctx, c, err), nil, nil
		}
		return nil, mcp.StatusOutput{DataNotice: mcp.DataNotice, Run: toAPIRun(run)}, nil
	})
	sdk.AddTool(srv, t.result, func(ctx context.Context, _ *sdk.CallToolRequest, in mcp.GetResultInput) (*sdk.CallToolResult, any, error) {
		body, err := s.runResult(ctx, c, in.RunID)
		var res gen.RunResult
		if err == nil {
			err = convert(body, &res)
		}
		if err != nil {
			return s.toolProblem(ctx, c, err), nil, nil
		}
		mcp.StripPlanText(&res, in.IncludePlanText)
		return nil, mcp.ResultOutput{DataNotice: mcp.DataNotice, Result: res}, nil
	})
	sdk.AddTool(srv, t.units, func(ctx context.Context, _ *sdk.CallToolRequest, in mcp.RemoteListUnitsInput) (*sdk.CallToolResult, any, error) {
		var units []string
		var err error
		switch {
		case in.BundleDigest != "" && (in.Revision != "" || in.Workspace != ""):
			err = invalid("Send bundle_digest, or workspace and revision (a recorded default-branch commit), not both.")
		case in.BundleDigest != "":
			units, err = s.listUnits(ctx, c, in.BundleDigest)
		case in.Revision == "" && in.Workspace == "":
			err = invalid("Send bundle_digest, or workspace and revision (a recorded default-branch commit).")
		default:
			units, err = s.recordedUnits(ctx, c, in.Workspace, in.Revision)
		}
		if err != nil {
			return s.toolProblem(ctx, c, err), nil, nil
		}
		return nil, mcp.UnitsOutput{DataNotice: mcp.DataNotice, Units: units}, nil
	})
	sdk.AddTool(srv, t.drift, func(ctx context.Context, _ *sdk.CallToolRequest, in mcp.StartFullDriftInput) (*sdk.CallToolResult, any, error) {
		run, code, err := s.startFullDrift(ctx, c, in)
		if err != nil {
			return s.toolProblem(ctx, c, err), nil, nil
		}
		return nil, mcp.StartFullDriftOutput{DataNotice: mcp.DataNotice, Run: run, DriftCode: code}, nil
	})
	return srv
}

// startFullDrift answers start_full_drift: a full drift check (operation
// drift_full) of every unit under scope, in workspace, using a default-branch
// commit recorded for the workspace: the one named by revision, or the latest
// (drift.go). It goes through the same code as POST /v1/runs: the operation by
// caller type, the caller's assignment to the workspace and its drift
// operation (before any recorded commit is looked at), onboarding, the stored
// bundle, dedupe, quotas, and the service pool, with every refusal recorded and
// audited. Units under scope whose state is in another workspace are left to
// that workspace; the runner says how many, without naming them.
func (s *Server) startFullDrift(ctx context.Context, c authz.Caller, in mcp.StartFullDriftInput) (gen.Run, *gen.DriftCode, error) {
	plan := runPlan{op: model.RunDriftFull, scope: in.Scope, all: true, revision: in.Revision}
	err := func() error {
		if in.Revision != "" {
			if err := checkRevision(in.Revision); err != nil {
				return err
			}
		}
		if err := checkDir(in.Scope); err != nil {
			return invalid("scope: " + err.Error())
		}
		if !workspaceName.MatchString(in.Workspace) {
			return invalid(fmt.Sprintf("Workspace %.60q is not a valid workspace name.", in.Workspace))
		}
		return nil
	}()
	if err != nil {
		s.auditRejected(ctx, c, plan, err)
		return gen.Run{}, nil, err
	}
	plan.groups = []runGroup{{workspace: in.Workspace}}
	started, err := s.start(ctx, c, plan)
	if err != nil {
		var p *apierr.Problem
		if !errors.As(err, &p) && !failureAudited(ctx) {
			s.auditRejected(ctx, c, plan, err) // as POST /v1/runs does
		}
		return gen.Run{}, nil, err
	}
	if len(started.Runs) != 1 || started.Runs[0].Id == nil {
		return gen.Run{}, nil, fmt.Errorf("start_full_drift started %d runs", len(started.Runs))
	}
	run := started.Runs[0]
	stored, err := s.currentRun(ctx, *run.Id)
	if err != nil {
		return gen.Run{}, nil, err
	}
	return run, s.driftCodeOf(ctx, stored), nil
}

var revisionPattern = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// checkRevision validates a commit ID: 7 to 64 lowercase hex characters.
func checkRevision(rev string) error {
	if !revisionPattern.MatchString(rev) {
		return invalid("revision must be a commit ID: 7 to 64 lowercase hex characters.")
	}
	return nil
}

// convert re-encodes v into out through JSON, the way a client would read it.
func convert(v, out any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// toolProblem turns an error into a tool error carrying the API's problem
// document unchanged. Anything that isn't a problem is logged and reported as
// an opaque internal error, as the REST routes do. A tool error travels in a 200
// answer, so the middleware can't see a refusal here: one the tool didn't audit
// itself (start_full_drift does) is audited now, as on the REST routes.
func (s *Server) toolProblem(ctx context.Context, c authz.Caller, err error) *sdk.CallToolResult {
	var p *apierr.Problem
	if !errors.As(err, &p) {
		s.log.ErrorContext(ctx, "internal error in an MCP tool", "error", err)
		p = internalProblem()
		// An internal error is audited as on the REST routes, where the
		// middleware audits every 5xx answer no failure record covers.
		if !failureAudited(ctx) {
			s.auditCallerRefusal(ctx, c, apierr.CheckInternal)
		}
	} else if p.Check != apierr.CheckNotReady && !auditedAlready(ctx) {
		s.auditCallerRefusal(ctx, c, p.Check)
	}
	raw, merr := json.Marshal(p)
	if merr != nil {
		raw = []byte(`{"title":"Internal error","status":500,"check":"internal"}`)
	}
	return mcp.ProblemResult(raw)
}

// PostMcp is the remote MCP endpoint.
func (s *Server) PostMcp(w http.ResponseWriter, r *http.Request, _ gen.PostMcpParams) {
	if !sameOrigin(r) {
		s.log.WarnContext(r.Context(), "MCP request from a foreign origin refused", "principal", callerFrom(r).Principal)
		p := apierr.New(apierr.CheckAuthorization, "Origin not allowed",
			"Requests to /mcp must not come from another web origin. MCP clients send no Origin header.")
		s.problem(w, r, p)
		return
	}
	c := callerFrom(r)
	if !s.requireAssignment(w, r, c) {
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.problem(w, r, bodyError(err))
		return
	}
	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		s.problem(w, r, invalid("Send one JSON-RPC message per request; batches are not accepted."))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	tw := &mcpErrorWriter{ResponseWriter: w}
	s.mcpHandler.ServeHTTP(tw, r)
	if tw.status != 0 {
		s.problem(w, r, s.mcpTransportProblem(r, tw))
	}
}

// mcpErrorWriter holds back an error answer of the MCP transport. The SDK
// answers a request it won't serve (a Content-Type that isn't JSON, an Accept
// header without both of its media types, an unknown protocol version, a
// malformed message) in its own words: plain text or a bare JSON-RPC error,
// with statuses the contract does not list for /mcp, 415 among them. Every
// error of this API is a problem document with a status its operation
// documents, so an answer of 400 or above is captured here, not sent, and
// PostMcp answers with a problem in its place. Anything below 400 passes
// through untouched.
type mcpErrorWriter struct {
	http.ResponseWriter
	status int // the held-back status; 0 while the answer passes through
	body   bytes.Buffer
}

// How much of the transport's own answer is read, and how much of its message
// is passed on.
const (
	mcpErrorCapture = 4 << 10
	mcpErrorDetail  = 300
)

func (w *mcpErrorWriter) WriteHeader(code int) {
	if w.status != 0 {
		return
	}
	if code >= http.StatusBadRequest {
		w.status = code
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *mcpErrorWriter) Write(b []byte) (int, error) {
	if w.status != 0 {
		if room := mcpErrorCapture - w.body.Len(); room > 0 {
			w.body.Write(b[:min(room, len(b))])
		}
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// Flush passes through unless the answer is being held back.
func (w *mcpErrorWriter) Flush() {
	if w.status != 0 {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// mcpTransportProblem is the problem document for an error answer the MCP
// transport gave: 403 stays a refusal (`authorization`), 413 stays 413, a
// server error becomes the opaque internal error, and everything else (the
// transport's 400, 404, 405, 406, 409 and 415) is a malformed request: 400.
// The detail is the transport's own message, which is about the request's
// headers and shape and is the caller's to read.
func (s *Server) mcpTransportProblem(r *http.Request, w *mcpErrorWriter) *apierr.Problem {
	// What the transport set for its own answer does not describe the problem.
	h := w.Header()
	for _, k := range []string{"Content-Type", "Content-Length", "X-Content-Type-Options", "Allow"} {
		h.Del(k)
	}
	msg := strings.TrimSpace(w.body.String())
	var rpc struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(msg), &rpc) == nil && rpc.Error.Message != "" {
		msg = rpc.Error.Message
	}
	if len(msg) > mcpErrorDetail {
		msg = msg[:mcpErrorDetail]
	}
	msg = strings.ToValidUTF8(msg, "")
	switch {
	case w.status >= http.StatusInternalServerError:
		s.log.ErrorContext(r.Context(), "the MCP transport failed", "status", w.status, "error", msg)
		return internalProblem()
	case w.status == http.StatusRequestEntityTooLarge:
		return tooLarge(mcpBody)
	case w.status == http.StatusForbidden:
		return apierr.New(apierr.CheckAuthorization, "Not allowed", "The MCP endpoint refused the request: "+msg)
	}
	if msg == "" {
		msg = http.StatusText(w.status)
	}
	return invalid("The MCP endpoint did not accept the request: " + msg)
}

// sameOrigin reports whether a request carries no browser origin, or only this
// server's own. A request with no Origin header comes from a non-browser client.
// One with an Origin must name exactly the host the request was sent to, and a
// browser's Sec-Fetch-Site, when sent, must not say cross-site or same-site.
func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	origins := r.Header.Values("Origin")
	switch len(origins) {
	case 0:
		return true
	case 1:
	default:
		return false
	}
	u, err := url.Parse(origins[0])
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.Path != "" || u.RawQuery != "" || u.User != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}
