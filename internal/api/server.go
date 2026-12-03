// Package api is the Plan API's HTTP layer. Routes and types come from the OpenAPI
// contract through the generated package gen.
//
// Every request is authenticated before its body is read (middleware.go), then
// authorized per workspace and operation (internal/authz). Only this process reads
// and writes the record store; runners get their input from blobs under their own
// workspace prefix and report through their final output chunk (research.md R28,
// R29).
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// UnitFinder lists the units under scope in an extracted bundle. locate.FindUnits
// satisfies it.
type UnitFinder func(root, scope string, all bool) ([]locate.Unit, error)

// Options tune a Server. The zero value is production behaviour.
type Options struct {
	// Now is the clock. Defaults to time.Now.
	Now func() time.Time
	// HTTPClient fetches issuer discovery documents and keys.
	HTTPClient *http.Client
	// Verifier overrides token validation; used by tests.
	Verifier TokenVerifier
	// FindUnits discovers units for GET /v1/units. Defaults to locate.FindUnits.
	FindUnits UnitFinder
	// PollInterval is how often a stream checks for new chunks. Default 1s.
	PollInterval time.Duration
	// KeepAlive is the SSE comment interval. Default 15s.
	KeepAlive time.Duration
	// MaxStream is how long one stream stays open before the server closes it and
	// the client reconnects. Default 10 minutes.
	MaxStream time.Duration
	// AccessRecheck is how often an open event stream re-reads its caller's
	// assignments, so a caller removed from the run's workspace stops getting
	// output within this long. Default 30s.
	AccessRecheck time.Duration
	// TimeoutGrace is added to a workspace's run timeout before a run with no
	// status chunk is marked timed_out. Default 5 minutes.
	TimeoutGrace time.Duration
	// PreAuthPerMinute is the per-address request limit applied before
	// authentication. Default 600.
	PreAuthPerMinute int
	// ServiceRunsPerWorkspace is how many service-caller runs may be unfinished in
	// one workspace at once, across all service callers, so scheduled load can't
	// fill the workspace's runner (T095). Keep it below the runner's concurrent
	// execution limit. Default 3; negative turns the pool off.
	ServiceRunsPerWorkspace int
	// UntrustedAuditPerMinute bounds how many audit records of refused
	// unauthenticated requests (and of a run request's extra workspaces its caller
	// is not assigned to) are stored per minute on this instance; each client
	// address or principal may use a fifth of it. Every such refusal is still
	// logged. Refusals of signed-in callers have their own rules (refusals.go).
	// Default 30.
	UntrustedAuditPerMinute int
	// SweepInterval is how often Run sweeps while the instance is alive
	// (sweep.go). Default 1 minute; negative turns the loop off.
	SweepInterval time.Duration
	// PruneInterval is the least time between retention passes across all
	// instances (prune.go). Default 1 hour.
	PruneInterval time.Duration
	// PruneBatch bounds the records one retention pass deletes per kind.
	// Default 200.
	PruneBatch int
	// UnassignedRefusalsPerHour caps the refusals stored one by one per signed-in
	// principal with no assignment, per check, per hour, on this instance.
	// Beyond it each refusal is logged, and one summary record per principal and
	// check says how many were not stored. Default 20.
	UnassignedRefusalsPerHour int
	// BodyIdleTimeout cuts off a request body that sends nothing for this long.
	// Default 1 minute.
	BodyIdleTimeout time.Duration
	// MinBodyBytesPerSecond sizes each request body's deadline: the route's body
	// limit at this rate, plus BodyIdleTimeout. Default 100 KiB a second.
	MinBodyBytesPerSecond int64
	// UnitListingBytes bounds what the unit listings in progress on this
	// instance hold at once (listing.go): each reserves its bundle's size, 4 KiB
	// per file, and the largest file size. Default 128 MiB, and never less than
	// one listing of the largest bundle the bundle limits accept.
	UnitListingBytes int64
	// UnitListingsPerCaller is how many unit listings one principal may have in
	// progress on this instance at once. Default 2.
	UnitListingsPerCaller int
	// UnitListingWait is how long a listing waits for room in UnitListingBytes
	// before it is refused. Default 10 seconds.
	UnitListingWait time.Duration
}

// TokenVerifier validates a bearer token. *auth.Verifier satisfies it.
type TokenVerifier interface {
	Verify(ctx context.Context, raw string) (auth.Identity, error)
}

// Server implements the generated gen.ServerInterface.
type Server struct {
	cfg  config.API
	host iface.Host
	log  *slog.Logger
	opts Options

	verifier   TokenVerifier
	authorizer *authz.Authorizer
	quotas     *authz.Quotas
	pool       *authz.ServicePool
	callerRate *authz.Limiter
	ipRate     *authz.Limiter
	limits     bundle.Limits
	workspaces *workspaceCache
	untrusted  untrustedAudit
	refusals   *refusalCap
	assigned   *assignedCache
	listings   *listingBudget
	mcpTools   mcpTools
	mcpHandler http.Handler
	// sweepMu is held by the sweep in progress on this instance.
	sweepMu sync.Mutex
}

var _ gen.ServerInterface = (*Server)(nil)

// NewServer returns the Plan API server.
//
// On the memory host with no trusted issuers it accepts a development token,
// "Bearer <kind>:<value>", taken literally as the principal. That mode exists for
// the local harness (`make dev`) only and is impossible on a cloud host.
func NewServer(cfg config.API, host iface.Host, log *slog.Logger, opts Options) (*Server, error) {
	if host.Records == nil || host.Blobs == nil || host.Dispatcher == nil {
		return nil, errors.New("api: the host must provide a record store, a blob store, and a dispatcher")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.FindUnits == nil {
		opts.FindUnits = locate.FindUnits
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = time.Second
	}
	if opts.KeepAlive == 0 {
		opts.KeepAlive = 15 * time.Second
	}
	if opts.MaxStream == 0 {
		opts.MaxStream = 10 * time.Minute
	}
	if opts.AccessRecheck <= 0 {
		opts.AccessRecheck = 30 * time.Second
	}
	if opts.TimeoutGrace == 0 {
		opts.TimeoutGrace = 5 * time.Minute
	}
	if opts.PreAuthPerMinute == 0 {
		opts.PreAuthPerMinute = 600
	}
	if opts.ServiceRunsPerWorkspace == 0 {
		opts.ServiceRunsPerWorkspace = 3
	}
	if opts.UntrustedAuditPerMinute <= 0 {
		opts.UntrustedAuditPerMinute = 30
	}
	if opts.SweepInterval == 0 {
		opts.SweepInterval = time.Minute
	}
	if opts.PruneInterval <= 0 {
		opts.PruneInterval = time.Hour
	}
	if opts.PruneBatch <= 0 {
		opts.PruneBatch = 200
	}
	if opts.UnassignedRefusalsPerHour <= 0 {
		opts.UnassignedRefusalsPerHour = DefaultUnassignedRefusalsPerHour
	}
	if opts.BodyIdleTimeout <= 0 {
		opts.BodyIdleTimeout = DefaultBodyIdleTimeout
	}
	if opts.MinBodyBytesPerSecond <= 0 {
		opts.MinBodyBytesPerSecond = DefaultMinBodyBytesPerSecond
	}
	if opts.UnitListingBytes <= 0 {
		opts.UnitListingBytes = DefaultUnitListingBytes
	}
	if opts.UnitListingsPerCaller <= 0 {
		opts.UnitListingsPerCaller = DefaultUnitListingsPerCaller
	}
	if opts.UnitListingWait <= 0 {
		opts.UnitListingWait = DefaultUnitListingWait
	}
	s := &Server{cfg: cfg, host: host, log: log, opts: opts}

	switch {
	case opts.Verifier != nil:
		s.verifier = opts.Verifier
	case cfg.Host == config.HostMemory && len(cfg.Issuers) == 0:
		log.Warn("development authentication: any \"<kind>:<value>\" bearer token is accepted as that principal")
		s.verifier = devVerifier{}
	default:
		v, err := auth.New(cfg.Issuers, auth.Options{HTTPClient: opts.HTTPClient, AgentClientIDs: cfg.AgentClientIDs, Now: opts.Now,
			RefuseGcloudSignIn: cfg.RefuseGcloudSignIn})
		if err != nil {
			return nil, fmt.Errorf("api: %w", err)
		}
		s.verifier = v
		if cfg.RefuseGcloudSignIn {
			for _, iss := range cfg.Issuers {
				if iss.Kind == model.IssuerGoogle && slices.Contains(iss.Audiences, auth.GcloudClientID) {
					log.Warn("gcloud sign-in is turned off but is the only developer sign-in configured; developers can't sign in until the deployment sets its own OAuth client",
						"issuer", iss.Issuer)
				}
			}
		}
	}

	s.authorizer = &authz.Authorizer{
		Records: host.Records,
		Admins:  cfg.Admins,
		OnInvalid: func(key string, err error) {
			log.Warn("ignoring invalid assignment record", "key", key, "error", err)
		},
	}
	s.quotas = &authz.Quotas{Records: host.Records, MaxConcurrent: cfg.Limits.MaxConcurrentRuns, Now: opts.Now}
	s.pool = &authz.ServicePool{Records: host.Records, Size: max(opts.ServiceRunsPerWorkspace, 0), Now: opts.Now}
	s.untrusted = newUntrustedAudit(opts.UntrustedAuditPerMinute, opts.Now)
	s.refusals = newRefusalCap(opts.UnassignedRefusalsPerHour, time.Hour, opts.Now)
	s.assigned = newAssignedCache(opts.Now)
	rpm := cfg.Limits.RequestsPerMinute
	if rpm <= 0 {
		rpm = 120
	}
	s.callerRate = authz.NewLimiter(rpm, max(rpm/4, 1), opts.Now)
	s.ipRate = authz.NewLimiter(opts.PreAuthPerMinute, max(opts.PreAuthPerMinute/4, 10), opts.Now)
	s.limits = bundle.DefaultLimits()
	if cfg.Limits.MaxFileBytes > 0 {
		s.limits.MaxFileBytes = cfg.Limits.MaxFileBytes
	}
	if cfg.Limits.MaxBundleBytes > 0 {
		s.limits.MaxBundleBytes = cfg.Limits.MaxBundleBytes
	}
	s.listings = newListingBudget(max(opts.UnitListingBytes, maxListingWeight(s.limits)), opts.UnitListingsPerCaller, opts.UnitListingWait)
	s.workspaces = &workspaceCache{records: host.Records, now: opts.Now, ttl: 30 * time.Second, log: log}
	s.mcpTools = newMCPTools()
	s.mcpHandler = s.newMCPHandler()
	return s, nil
}

// Handler returns the HTTP handler: every route in the contract plus /healthz,
// behind the request-hardening middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
	})
	// Not in the contract: the host's scheduled trigger (sweep.go).
	mux.HandleFunc("POST /internal/sweep", s.postSweep)
	h := gen.HandlerWithOptions(s, gen.StdHTTPServerOptions{
		BaseRouter: mux,
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			s.problem(w, r, invalid(err.Error()))
		},
	})
	return s.middleware(h)
}

func (s *Server) problem(w http.ResponseWriter, r *http.Request, err error) {
	var p *apierr.Problem
	if !errors.As(err, &p) {
		s.log.ErrorContext(r.Context(), "internal error", "error", err, "method", r.Method, "path", r.URL.Path)
		p = internalProblem()
		err = p
	}
	markProblem(r.Context(), p.Check)
	apierr.Write(w, r, s.log, err)
}

// internalProblem is what a caller sees of an internal error: status 500, check
// internal, and no detail about the cause. It is not not_ready, which tells a
// client to wait for something to finish: the CLI waits on not_ready for up to
// its deadline, and retries an internal error only briefly.
func internalProblem() *apierr.Problem {
	return &apierr.Problem{Title: "Internal error", Status: http.StatusInternalServerError, Check: apierr.CheckInternal,
		Detail: "The platform could not complete the request. Try again; if it keeps failing, tell a platform admin."}
}

// invalid is a malformed request: a usage error by the caller, not a check that
// denied its code. The contract has no check value for that and `check` is
// required, so it says bundle_validation, as the generated parameter errors do,
// with HTTP 400 instead of that check's 422. The status is what separates a usage
// error (the CLI exits 5) from a bundle the checks refused (422, exit 3).
func invalid(detail string) *apierr.Problem {
	p := apierr.New(apierr.CheckBundleValidation, "Invalid request", detail)
	p.Status = http.StatusBadRequest
	return p
}

func notFound(what string) *apierr.Problem {
	return apierr.New(apierr.CheckNotFound, "Not found", what+" was not found, or you can't see it.")
}

// devVerifier is the memory-host development authenticator.
type devVerifier struct{}

func (devVerifier) Verify(_ context.Context, raw string) (auth.Identity, error) {
	id, err := devIdentity(raw)
	if err != nil {
		return auth.Identity{}, fmt.Errorf("%w: %w", auth.ErrInvalidToken, err)
	}
	return id, nil
}
