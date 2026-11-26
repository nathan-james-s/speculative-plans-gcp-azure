package cli

import (
	"net/url"
	"regexp"
	"strings"
)

// Azure host sign-in (T049, research.md R12, R31): the deployment registers a
// public client for the CLI and a second one for local agents, both with the
// redirect URIs http://127.0.0.1 and http://localhost; the CLI sends the first,
// the address its listener binds. Browser sign-in with PKCE is the default; the
// device-code flow is available only when the deployment set
// enable_device_code_login.

const (
	hostAzure = "azure"
	hostGCP   = "gcp"

	// defaultEntraAuthority is the Microsoft identity platform's public cloud.
	defaultEntraAuthority = "https://login.microsoftonline.com"
)

var (
	// tenantPattern accepts a tenant GUID or a verified domain; nothing that could
	// change the authority URL's path.
	tenantPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	clientIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,255}$`)
	scopePattern    = regexp.MustCompile(`^[\x21-\x7e]{1,512}$`)
)

// IdentityEndpoints overrides the identity providers' endpoints. Only tests set
// it; it is not read from the configuration or the environment.
type IdentityEndpoints struct {
	EntraAuthority string // default https://login.microsoftonline.com
	GoogleAuthURL  string // default https://accounts.google.com/o/oauth2/v2/auth
	GoogleTokenURL string // default https://oauth2.googleapis.com/token
}

// entraSession is the Entra sign-in for the CLI client, or for the agent client
// when agent is set.
func (a *App) entraSession(cfg Config, agent bool) (*oauthSession, error) {
	clientID, hint := cfg.ClientID, "iac login"
	if agent {
		clientID, hint = cfg.AgentClientID, "iac login --agent"
		if clientID == "" {
			return nil, usageErrorf("this deployment's configuration has no agent_client_id; run `iac login --from` with the deploy's login_config output")
		}
	}
	switch {
	case !tenantPattern.MatchString(cfg.TenantID):
		return nil, usageErrorf("the Azure sign-in needs a valid tenant_id; run `iac login --from` with the deploy's login_config output")
	case !clientIDPattern.MatchString(clientID):
		return nil, usageErrorf("the Azure sign-in needs a valid client_id; run `iac login --from` with the deploy's login_config output")
	case !scopePattern.MatchString(cfg.Scope):
		return nil, usageErrorf("the Azure sign-in needs the Plan API scope; run `iac login --from` with the deploy's login_config output")
	}
	authority := a.Endpoints.EntraAuthority
	if authority == "" {
		authority = defaultEntraAuthority
	}
	base := strings.TrimRight(authority, "/") + "/" + url.PathEscape(cfg.TenantID) + "/oauth2/v2.0/"
	cache, err := a.tokenCache()
	if err != nil {
		return nil, err
	}
	return &oauthSession{
		client: &oauthClient{
			http:         a.idpHTTP(),
			authURL:      base + "authorize",
			tokenURL:     base + "token",
			deviceURL:    base + "devicecode",
			clientID:     clientID,
			scopes:       []string{cfg.Scope, "offline_access"},
			redirectHost: "127.0.0.1", // the address the listener binds; registered as http://127.0.0.1
			scopeOnToken: true,
			now:          a.now,
			sleep:        a.sleep,
		},
		cache:     cache,
		key:       "entra|" + cfg.TenantID + "|" + clientID + "|" + cfg.Scope,
		loginHint: hint,
	}, nil
}
