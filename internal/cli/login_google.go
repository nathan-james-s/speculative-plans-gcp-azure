package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// GCP host sign-in (T055, research.md R14). By default the CLI sends the Google
// identity token that `gcloud auth print-identity-token` prints for the user's
// gcloud account, and keeps no credential of its own. When the deployment set
// oauth_client_id, the CLI signs in with that Desktop OAuth client through a
// loopback redirect with PKCE and sends the ID token, whose audience is the
// deployment's own client.

const (
	defaultGoogleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	defaultGoogleTokenURL = "https://oauth2.googleapis.com/token" // #nosec G101 -- an endpoint URL
)

// CommandRunner runs a program (never a shell) and returns its standard output and
// standard error. Tests replace it so no real gcloud runs.
type CommandRunner func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error)

// execCommand is the production CommandRunner.
func execCommand(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed program and arguments chosen by the CLI
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.Bytes(), errOut.Bytes(), err
}

// gcloudTokens runs `gcloud auth print-identity-token` and keeps the token in
// memory until shortly before it expires. gcloud keeps the user's credentials;
// this process never writes them anywhere.
type gcloudTokens struct {
	run CommandRunner
	now func() time.Time

	mu  sync.Mutex
	tok string
	exp time.Time
}

// Token implements TokenSource.
func (g *gcloudTokens) Token(ctx context.Context) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tok != "" && g.now().Add(tokenSkew).Before(g.exp) {
		return g.tok, nil
	}
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, errOut, err := g.run(cctx, "gcloud", "auth", "print-identity-token")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", fmt.Errorf("%w: gcloud is not installed; install the Google Cloud CLI and run `gcloud auth login`, or set IAC_TOKEN", ErrNotSignedIn)
		}
		detail := truncate(sanitize(firstLine(string(errOut))), 200)
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("%w: `gcloud auth print-identity-token` failed (%s); run `gcloud auth login`", ErrNotSignedIn, detail)
	}
	tok := strings.TrimSpace(string(out))
	exp, ok := jwtExpiry(tok)
	if !ok || strings.ContainsAny(tok, " \t\r\n") {
		// Never echo what gcloud printed: it may be a credential of another shape.
		return "", errors.New("`gcloud auth print-identity-token` printed something that is not an identity token")
	}
	g.tok, g.exp = tok, exp
	return tok, nil
}

// googleSession is the sign-in with the deployment's Desktop OAuth client.
func (a *App) googleSession(cfg Config) (*oauthSession, error) {
	if !clientIDPattern.MatchString(cfg.ClientID) {
		return nil, usageErrorf("client_id %q is not a valid OAuth client ID", cfg.ClientID)
	}
	authURL, tokenURL := a.Endpoints.GoogleAuthURL, a.Endpoints.GoogleTokenURL
	if authURL == "" {
		authURL = defaultGoogleAuthURL
	}
	if tokenURL == "" {
		tokenURL = defaultGoogleTokenURL
	}
	secret := cfg.OAuthClientSecret
	if s := a.Getenv("IAC_OAUTH_CLIENT_SECRET"); s != "" {
		secret = s
	}
	cache, err := a.tokenCache()
	if err != nil {
		return nil, err
	}
	return &oauthSession{
		client: &oauthClient{
			http:         a.idpHTTP(),
			authURL:      authURL,
			tokenURL:     tokenURL,
			clientID:     cfg.ClientID,
			clientSecret: secret,
			scopes:       []string{"openid", "email"},
			// offline access returns a refresh token; consent makes Google return
			// one again on a second sign-in.
			authParams:   url.Values{"access_type": {"offline"}, "prompt": {"consent"}},
			redirectHost: "127.0.0.1",
			now:          a.now,
			sleep:        a.sleep,
		},
		cache:      cache,
		key:        "google|" + cfg.ClientID,
		useIDToken: true,
		loginHint:  "iac login",
	}, nil
}
