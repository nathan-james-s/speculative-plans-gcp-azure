package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// TokenSource supplies the bearer token for Plan API calls. The Entra (T049) and
// Google (T055) sign-in flows implement it; callers only ever see this interface.
type TokenSource interface {
	// Token returns a current access token. It may refresh or prompt; it must
	// return ErrNotSignedIn when no credentials are available.
	Token(ctx context.Context) (string, error)
}

// ErrNotSignedIn means no token is available.
var ErrNotSignedIn = errors.New("not signed in")

// tokenSkew is how long before expiry a cached token is replaced.
const tokenSkew = 2 * time.Minute

// EnvToken reads the token from an environment variable (IAC_TOKEN).
type EnvToken struct {
	Getenv func(string) string
	Name   string
}

// Token implements TokenSource.
func (e EnvToken) Token(context.Context) (string, error) {
	t := strings.TrimSpace(e.Getenv(e.Name))
	if t == "" {
		return "", ErrNotSignedIn
	}
	return t, nil
}

// firstToken tries each source in order and moves on only when one reports
// ErrNotSignedIn. Any other failure (a refused refresh, an exposed cache) stops
// there, so a problem is reported rather than skipped.
type firstToken []TokenSource

func (f firstToken) Token(ctx context.Context) (string, error) {
	err := ErrNotSignedIn
	for _, s := range f {
		var tok string
		tok, err = s.Token(ctx)
		if err == nil {
			return tok, nil
		}
		if !errors.Is(err, ErrNotSignedIn) {
			return "", err
		}
	}
	return "", err
}

// failedToken always fails with err.
type failedToken struct{ err error }

func (f failedToken) Token(context.Context) (string, error) { return "", f.err }

// tokenSource picks the token source for a configuration. IAC_TOKEN always takes
// precedence; without it the host's sign-in is used: Entra on the Azure host, a
// Google OAuth client or gcloud on the GCP host. agent selects the Azure host's
// agent client, so `iac mcp` is recorded as local_agent.
func (a *App) tokenSource(cfg Config, agent bool) TokenSource {
	env := EnvToken{Getenv: a.Getenv, Name: "IAC_TOKEN"}
	host, err := a.hostTokens(cfg, agent)
	switch {
	case err != nil:
		return firstToken{env, failedToken{err}}
	case host == nil:
		return env
	}
	return firstToken{env, host}
}

// hostTokens returns the host's sign-in token source, or nil when no host is
// configured. Sources are kept for the life of the App, so the gcloud token is
// reused across calls instead of running gcloud for each one.
func (a *App) hostTokens(cfg Config, agent bool) (TokenSource, error) {
	var key string
	switch cfg.Host {
	case "":
		return nil, nil
	case hostAzure:
		key = fmt.Sprintf("azure|%s|%s|%s|%s|%t", cfg.TenantID, cfg.ClientID, cfg.AgentClientID, cfg.Scope, agent)
	case hostGCP:
		key = "gcp|" + cfg.ClientID
	default:
		return nil, usageErrorf("unknown host %q in the configuration; it must be azure or gcp", cfg.Host)
	}
	a.tokensMu.Lock()
	defer a.tokensMu.Unlock()
	if s, ok := a.hostSources[key]; ok {
		return s, nil
	}
	var s TokenSource
	switch {
	case cfg.Host == hostAzure:
		sess, err := a.entraSession(cfg, agent)
		if err != nil {
			return nil, err
		}
		s = sess
	case cfg.ClientID != "":
		sess, err := a.googleSession(cfg)
		if err != nil {
			return nil, err
		}
		s = sess
	default:
		s = &gcloudTokens{run: a.RunCommand, now: a.now}
	}
	if a.hostSources == nil {
		a.hostSources = map[string]TokenSource{}
	}
	a.hostSources[key] = s
	return s, nil
}

// oauthSession is a signed-in OAuth session kept in the token cache. It returns
// the cached token while it is fresh and redeems the refresh token when it is not.
type oauthSession struct {
	client     *oauthClient
	cache      *tokenCache
	key        string
	useIDToken bool   // Google: the Plan API takes the ID token, bound to the client
	loginHint  string // the command that signs in again

	mu sync.Mutex
}

// Token implements TokenSource.
func (s *oauthSession) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok, err := s.cache.get(s.key)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: run `%s`", ErrNotSignedIn, s.loginHint)
	}
	if s.client.now().Add(tokenSkew).Before(t.ExpiresAt) {
		return t.Bearer, nil
	}
	if t.RefreshToken == "" {
		return "", fmt.Errorf("%w: the sign-in has expired; run `%s`", ErrNotSignedIn, s.loginHint)
	}
	tr, err := s.client.refresh(ctx, t.RefreshToken)
	if err != nil {
		var oe *oauthError
		if errors.As(err, &oe) && oe.Code == "invalid_grant" {
			_ = s.cache.remove(s.key)
			return "", fmt.Errorf("%w: the sign-in has expired or was revoked; run `%s`", ErrNotSignedIn, s.loginHint)
		}
		return "", err
	}
	nt, err := s.fromResponse(tr, t.RefreshToken)
	if err != nil {
		return "", err
	}
	if err := s.cache.put(s.key, nt); err != nil {
		return "", err
	}
	return nt.Bearer, nil
}

// save stores a fresh sign-in.
func (s *oauthSession) save(tr tokenResponse) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.fromResponse(tr, "")
	if err != nil {
		return err
	}
	return s.cache.put(s.key, t)
}

// fromResponse builds the cache entry. A refresh that returns no new refresh
// token keeps the old one; one that does replaces it (rotation).
func (s *oauthSession) fromResponse(tr tokenResponse, prevRefresh string) (cachedToken, error) {
	now := s.client.now()
	t := cachedToken{Bearer: tr.AccessToken, ExpiresAt: tr.expiresAt(now), RefreshToken: tr.RefreshToken}
	what := "an access token"
	if s.useIDToken {
		t.Bearer, what = tr.IDToken, "an ID token"
		if exp, ok := jwtExpiry(tr.IDToken); ok {
			t.ExpiresAt = exp
		}
	}
	if t.Bearer == "" {
		return t, fmt.Errorf("the identity provider returned no %s", what)
	}
	if t.RefreshToken == "" {
		t.RefreshToken = prevRefresh
	}
	return t, nil
}
