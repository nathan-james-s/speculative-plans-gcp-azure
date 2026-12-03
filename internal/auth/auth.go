// Package auth validates bearer tokens against the configured trusted issuers and
// maps each to a principal string "<kind>:<value>" (research.md R12, data-model.md
// TrustedIssuer and Assignment).
//
// Each token is checked for signature (keys from the issuer's JWKS, cached and
// refreshed on an unknown key ID), an allowed algorithm, issuer, audience, expiry,
// and not-before. Which claims form the principal depends on the issuer's kind; see
// principal.go. The Plan API authorizes from the principal; nothing in a token
// grants access by itself.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Algorithms are the only signature algorithms accepted. "none" and HMAC are never
// accepted: a trusted issuer signs with a published asymmetric key.
var Algorithms = []string{oidc.RS256, oidc.RS384, oidc.RS512, oidc.PS256, oidc.PS384, oidc.PS512, oidc.ES256, oidc.ES384}

// MaxTokenBytes bounds a token before any parsing.
const MaxTokenBytes = 16 << 10

// ErrInvalidToken is returned for every token that fails validation. The wrapped
// message never contains the token, but it may quote values from it (the
// validation library names the expiry it read, for one), and nothing in a
// refused token is verified. Log Reason(err), not the message.
var ErrInvalidToken = errors.New("invalid token")

// Reasons a token is refused, as Reason reports them. Each is a fixed word: no
// part of it comes from the token.
const (
	ReasonMissingOrOversized = "missing_or_oversized"
	ReasonMalformed          = "malformed_or_disallowed_algorithm"
	ReasonUnreadableClaims   = "unreadable_claims"
	ReasonUntrustedIssuer    = "untrusted_issuer"
	ReasonIssuerUnavailable  = "issuer_unavailable"
	ReasonExpired            = "expired"
	// ReasonVerification covers what the validation library checks and does not
	// tell apart for us: the signature, the key, the issuer, and not-before.
	ReasonVerification    = "signature_or_validity"
	ReasonAudience        = "audience_not_accepted"
	ReasonPrincipalClaims = "principal_claims"
	ReasonGcloudSignInOff = "gcloud_sign_in_off"
	// ReasonUnclassified is Reason's answer for an error Verify did not return.
	ReasonUnclassified = "invalid_token"
)

// refusal is a Verify failure with its classified reason.
type refusal struct {
	reason string
	err    error
}

func (r *refusal) Error() string { return r.err.Error() }
func (r *refusal) Unwrap() error { return r.err }

// refuse builds a Verify failure: it wraps ErrInvalidToken (and anything
// wrapped with %w in the message) and carries reason for Reason.
func refuse(reason, format string, args ...any) error {
	return &refusal{reason: reason, err: fmt.Errorf("%w: "+format, append([]any{ErrInvalidToken}, args...)...)}
}

// Reason classifies a Verify failure as one of the Reason constants, for logs.
// Unlike err.Error(), it never carries anything read from the refused token.
func Reason(err error) string {
	var r *refusal
	if errors.As(err, &r) {
		return r.reason
	}
	return ReasonUnclassified
}

// Identity is an authenticated caller.
type Identity struct {
	// Principal is "<kind>:<value>", the key used by assignments.
	Principal string
	// Kind is the trusted issuer's kind.
	Kind string
	// Issuer is the token's issuer URL, recorded in audit records.
	Issuer string
	// Subject is the token's sub claim.
	Subject string
	// ClientID is the client application the token was issued to (Entra azp or
	// appid), when the token carries one.
	ClientID string
	// AgentClient reports that the token was issued to a configured agent client,
	// so a developer acting through it is recorded as local_agent (FR-024).
	AgentClient bool
	// DeclaredAgent reports that the request declared a local agent with the
	// CallerTypeHeader (the GCP host's marker; see callertype.go).
	DeclaredAgent bool
	// CallerType is set when the token itself decides the caller type: GitHub
	// Actions tokens and Entra agent identities are always cloud agents. Empty
	// means the assignment decides.
	CallerType model.CallerType
	// Commit is the commit a GitHub Actions token was issued for: its verified
	// sha claim, a whole lowercase commit ID (40 or 64 hex characters). Empty for
	// every other issuer, and when the claim is absent or malformed.
	Commit string
	// Ref and Event are a GitHub Actions token's ref claim (such as
	// refs/heads/main or refs/pull/7/merge) and event_name claim (push,
	// pull_request, schedule, ...), when well formed. Empty for every other
	// issuer. A GitHub caller's drift upload is recorded for a workspace only
	// when they show a branch and not a pull request (internal/api/drift.go).
	Ref   string
	Event string
}

// Options configures a Verifier.
type Options struct {
	// HTTPClient fetches discovery documents and key sets. Defaults to a client with
	// a 10 second timeout.
	HTTPClient *http.Client
	// AgentClientIDs are client applications whose tokens mark a local agent.
	AgentClientIDs []string
	// Now is the clock; defaults to time.Now.
	Now func() time.Time
	// RetryAfter is how long to wait before retrying discovery for an issuer that
	// failed. Defaults to 30 seconds.
	RetryAfter time.Duration
	// RefuseGcloudSignIn refuses Google tokens issued to or for gcloud's shared
	// OAuth client (GcloudClientID), whatever the issuer's audiences say. Every
	// gcloud user gets such a token, and a developer who hands one to any other
	// service lets that service replay it here for up to an hour. With it set,
	// only the deployment's own OAuth client and service identities that ask for
	// the API's audience can sign in.
	RefuseGcloudSignIn bool
}

// GcloudClientID is gcloud's own OAuth client: the audience and authorized party
// of `gcloud auth print-identity-token`, shared by every gcloud user.
const GcloudClientID = "32555940559.apps.googleusercontent.com"

// Verifier validates tokens from a fixed set of trusted issuers.
type Verifier struct {
	opts    Options
	issuers map[string]*issuer
}

type issuer struct {
	cfg model.TrustedIssuer

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
	failedAt time.Time
}

// New returns a Verifier. Discovery for each issuer happens on first use, so the API
// starts even when an issuer is briefly unreachable.
func New(issuers []model.TrustedIssuer, opts Options) (*Verifier, error) {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.RetryAfter == 0 {
		opts.RetryAfter = 30 * time.Second
	}
	v := &Verifier{opts: opts, issuers: map[string]*issuer{}}
	for _, iss := range issuers {
		if err := iss.Validate(); err != nil {
			return nil, err
		}
		if _, dup := v.issuers[iss.Issuer]; dup {
			return nil, fmt.Errorf("trusted issuer %q is listed twice", iss.Issuer)
		}
		v.issuers[iss.Issuer] = &issuer{cfg: iss}
	}
	return v, nil
}

// Verify validates a raw bearer token and returns the caller's identity. Every
// failure wraps ErrInvalidToken.
func (v *Verifier) Verify(ctx context.Context, raw string) (Identity, error) {
	if raw == "" || len(raw) > MaxTokenBytes {
		return Identity{}, refuse(ReasonMissingOrOversized, "missing or oversized")
	}
	// The issuer is read before the signature is checked only to choose which key
	// set to check it against. Nothing else is trusted until Verify succeeds.
	tok, err := jwt.ParseSigned(raw, toJose(Algorithms))
	if err != nil {
		return Identity{}, refuse(ReasonMalformed, "malformed or disallowed algorithm")
	}
	var unverified jwt.Claims
	if err := tok.UnsafeClaimsWithoutVerification(&unverified); err != nil {
		return Identity{}, refuse(ReasonUnreadableClaims, "unreadable claims")
	}
	iss, ok := v.issuers[unverified.Issuer]
	if !ok {
		return Identity{}, refuse(ReasonUntrustedIssuer, "untrusted issuer")
	}
	verifier, err := iss.get(ctx, v.opts)
	if err != nil {
		return Identity{}, refuse(ReasonIssuerUnavailable, "issuer unavailable: %w", err)
	}
	idt, err := verifier.Verify(ctx, raw)
	if err != nil {
		reason := ReasonVerification
		var expired *oidc.TokenExpiredError
		if errors.As(err, &expired) {
			reason = ReasonExpired
		}
		return Identity{}, refuse(reason, "%w", err)
	}
	if !slices.ContainsFunc(idt.Audience, func(a string) bool { return slices.Contains(iss.cfg.Audiences, a) }) {
		return Identity{}, refuse(ReasonAudience, "audience not accepted")
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return Identity{}, refuse(ReasonUnreadableClaims, "unreadable claims")
	}
	id, err := mapPrincipal(iss.cfg.Kind, claims)
	if err != nil {
		return Identity{}, refuse(ReasonPrincipalClaims, "%w", err)
	}
	if v.opts.RefuseGcloudSignIn && iss.cfg.Kind == model.IssuerGoogle &&
		(slices.Contains(idt.Audience, GcloudClientID) || strings.EqualFold(id.ClientID, GcloudClientID)) {
		return Identity{}, refuse(ReasonGcloudSignInOff, "gcloud sign-in is turned off on this deployment")
	}
	id.Kind, id.Issuer, id.Subject = iss.cfg.Kind, idt.Issuer, idt.Subject
	// A token that fixes its caller type (a cloud agent) is never a developer's
	// agent client, whatever its client ID.
	id.AgentClient = id.CallerType == "" && isAgentClient(id.ClientID, v.opts.AgentClientIDs)
	return id, nil
}

func (i *issuer) get(ctx context.Context, opts Options) (*oidc.IDTokenVerifier, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.verifier != nil {
		return i.verifier, nil
	}
	if !i.failedAt.IsZero() && opts.Now().Sub(i.failedAt) < opts.RetryAfter {
		return nil, errors.New("discovery failed recently")
	}
	// Discovery and key fetches must outlive this request: the key set is cached
	// and refreshed later from a background context.
	dctx := oidc.ClientContext(context.WithoutCancel(ctx), opts.HTTPClient)
	p, err := oidc.NewProvider(dctx, i.cfg.Issuer)
	if err != nil {
		i.failedAt = opts.Now()
		return nil, err
	}
	var disc struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if err := p.Claims(&disc); err != nil || !strings.HasPrefix(disc.JWKSURL, "https://") {
		i.failedAt = opts.Now()
		return nil, errors.New("discovery document has no https jwks_uri")
	}
	keys := oidc.NewRemoteKeySet(dctx, disc.JWKSURL)
	i.verifier = oidc.NewVerifier(i.cfg.Issuer, keys, &oidc.Config{
		SkipClientIDCheck:    true, // audiences are checked against the configured list
		SupportedSigningAlgs: Algorithms,
		Now:                  opts.Now,
	})
	return i.verifier, nil
}

func toJose(algs []string) []jose.SignatureAlgorithm {
	out := make([]jose.SignatureAlgorithm, len(algs))
	for i, a := range algs {
		out[i] = jose.SignatureAlgorithm(a)
	}
	return out
}
