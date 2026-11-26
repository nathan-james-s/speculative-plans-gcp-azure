package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Config is the CLI's configuration. `iac login` (T049, T055) writes the file; the
// environment overrides it.
type Config struct {
	// APIURL is the Plan API's base URL, e.g. https://plan.example.com.
	APIURL string
	// Host is the deployment's host kind ("azure" or "gcp"). Sign-in flows use it.
	Host string
	// ClientID is the CLI's OAuth client ID, when the host has one.
	ClientID string
	// TenantID is the Entra tenant, for the Azure host.
	TenantID string
	// AgentClientID is the Azure host's second public client. Tokens issued to it
	// mark a developer's local agent (research.md R12); `iac mcp` uses it.
	AgentClientID string
	// Scope is the Plan API scope requested from Entra, e.g.
	// api://<app>/access_as_user.
	Scope string
	// DeviceCodeLogin is "true" when the deployment set enable_device_code_login.
	DeviceCodeLogin string
	// OAuthClientSecret is the GCP host's Desktop OAuth client "secret". Google's
	// token endpoint requires it for Desktop clients even with PKCE; Google
	// documents it as not confidential for installed apps (RFC 8252 §8.5).
	OAuthClientSecret string
	// CatalogFile is a JSON model.ApprovedCatalog used by the local source check.
	// When empty, the local check runs with the zero (strictest) catalog.
	CatalogFile string
	// Path is the file the configuration was read from, if any.
	Path string
}

// configKeys maps config-file keys to fields.
var configKeys = map[string]func(*Config) *string{
	"api_url":             func(c *Config) *string { return &c.APIURL },
	"host":                func(c *Config) *string { return &c.Host },
	"client_id":           func(c *Config) *string { return &c.ClientID },
	"tenant_id":           func(c *Config) *string { return &c.TenantID },
	"agent_client_id":     func(c *Config) *string { return &c.AgentClientID },
	"scope":               func(c *Config) *string { return &c.Scope },
	"device_code_login":   func(c *Config) *string { return &c.DeviceCodeLogin },
	"oauth_client_secret": func(c *Config) *string { return &c.OAuthClientSecret },
	"catalog_file":        func(c *Config) *string { return &c.CatalogFile },
}

// configOrder is the order `iac login` writes keys in.
var configOrder = []string{"api_url", "host", "tenant_id", "client_id", "agent_client_id", "scope",
	"device_code_login", "oauth_client_secret", "catalog_file"}

// ConfigPath returns the config file location: $IAC_CONFIG, else
// $XDG_CONFIG_HOME/iac/config.toml, else ~/.config/iac/config.toml. The contract
// names ~/.config on every OS, so os.UserConfigDir is deliberately not used.
func ConfigPath(getenv func(string) string) (string, error) {
	if p := getenv("IAC_CONFIG"); p != "" {
		return p, nil
	}
	if x := getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "iac", "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home directory for the config file: %w", err)
	}
	return filepath.Join(home, ".config", "iac", "config.toml"), nil
}

// LoadConfig reads the config file, if it exists, then applies IAC_API_URL.
func LoadConfig(getenv func(string) string) (Config, error) {
	path, err := ConfigPath(getenv)
	if err != nil {
		return Config{}, err
	}
	cfg, err := loadConfigFile(path)
	if err != nil {
		return cfg, err
	}
	if u := getenv("IAC_API_URL"); u != "" {
		cfg.APIURL = u
	}
	return cfg, nil
}

// parseConfig reads the subset of TOML the CLI writes: comments, blank lines, and
// top-level `key = "string"` pairs. Anything else is an error rather than being
// ignored, so a typo never silently changes where the CLI sends code.
func parseConfig(text string, cfg *Config) error {
	sc := bufio.NewScanner(strings.NewReader(text))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, raw, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("line %d: expected key = \"value\"", n)
		}
		key = strings.TrimSpace(key)
		raw = strings.TrimSpace(raw)
		field, known := configKeys[key]
		if !known {
			return fmt.Errorf("line %d: unknown key %q", n, key)
		}
		if i := closingQuote(raw); i > 0 {
			rest := strings.TrimSpace(raw[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return fmt.Errorf("line %d: unexpected text after the value", n)
			}
			raw = raw[:i+1]
		}
		val, err := strconv.Unquote(raw)
		if err != nil || !strings.HasPrefix(raw, `"`) {
			return fmt.Errorf("line %d: value of %q must be a double-quoted string", n, key)
		}
		*field(cfg) = val
	}
	return sc.Err()
}

// closingQuote returns the index of the quote that closes a basic string starting
// at s[0], or -1.
func closingQuote(s string) int {
	if !strings.HasPrefix(s, `"`) {
		return -1
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// apiBase validates the API URL. Plain http is allowed only to a loopback host,
// so a bearer token never crosses the network unencrypted.
func (c Config) apiBase() (string, error) {
	if c.APIURL == "" {
		return "", usageErrorf("no Plan API URL: set IAC_API_URL or api_url in %s", c.pathOrDefault())
	}
	u, err := url.Parse(c.APIURL)
	if err != nil || u.Host == "" {
		return "", usageErrorf("Plan API URL %q is not an absolute URL", c.APIURL)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return "", usageErrorf("Plan API URL %q uses http to a non-loopback host; use https", c.APIURL)
		}
	default:
		return "", usageErrorf("Plan API URL %q must use https", c.APIURL)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", usageErrorf("Plan API URL %q must not have credentials, a query, or a fragment", c.APIURL)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (c Config) pathOrDefault() string {
	if c.Path != "" {
		return c.Path
	}
	return "~/.config/iac/config.toml"
}

func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// catalog loads the approved catalog for the local source check.
func (c Config) catalog() (model.ApprovedCatalog, error) {
	var cat model.ApprovedCatalog
	if c.CatalogFile == "" {
		return cat, nil
	}
	data, err := os.ReadFile(c.CatalogFile)
	if err != nil {
		return cat, usageErrorf("reading catalog_file: %v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cat); err != nil {
		return cat, usageErrorf("catalog_file %s: %v", c.CatalogFile, err)
	}
	return cat, nil
}
