package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// `iac login` (T049, T055). It records the deployment's sign-in settings in the
// config file, signs in with the host's identity provider, and checks the result
// with GET /v1/whoami.
//
// The deploy roots output login_config; `iac login --from FILE` reads it (as
// written by `terraform output -json login_config`), so the adopter hands out one
// file rather than several IDs.

func (a *App) cmdLogin(ctx context.Context, args []string) error {
	fs := newFlags("login")
	device := fs.Bool("device", false, "sign in with a device code (Azure host, when the deployment enables it)")
	agent := fs.Bool("agent", false, "sign in the local agent client that `iac mcp` uses (Azure host)")
	from := fs.String("from", "", "the deploy's login_config output as JSON, or - to read it from stdin")
	pos, err := parseFlags(fs, args, 1)
	if err != nil {
		return err
	}
	path, err := ConfigPath(a.Getenv)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	cfg, err := loadConfigFile(path)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	before := cfg
	if *from != "" {
		lc, err := a.readLoginConfig(*from)
		if err != nil {
			return err
		}
		if err := a.applyLoginConfig(&cfg, lc, path); err != nil {
			return err
		}
	}
	if len(pos) == 1 {
		cfg.APIURL = pos[0]
	}
	if cfg.APIURL == "" {
		cfg.APIURL = a.Getenv("IAC_API_URL")
	}
	base, err := cfg.apiBase()
	if err != nil {
		return err
	}
	switch cfg.Host {
	case hostAzure, hostGCP:
	case "":
		return usageErrorf("the deployment's sign-in settings are unknown: run `terraform output -json login_config > login.json` in the deploy root, then `iac login --from login.json`")
	default:
		return usageErrorf("host %q is not azure or gcp", cfg.Host)
	}
	if *agent && cfg.Host == hostGCP {
		return usageErrorf("--agent is for the Azure host; on the GCP host `iac mcp` uses your own sign-in")
	}
	if *device && (cfg.Host != hostAzure || cfg.DeviceCodeLogin != "true") {
		return usageErrorf("device-code sign-in is off for this deployment (the Azure root's enable_device_code_login); sign in with the browser")
	}
	// Validate the settings (hostTokens does) before saving them.
	src, err := a.hostTokens(cfg, *agent)
	if err != nil {
		return err
	}
	if cfg != before {
		if err := saveConfig(path, cfg); err != nil {
			return err
		}
		fmt.Fprintf(a.Stderr, "iac: saved the sign-in settings in %s\n", path)
	}
	if sess, ok := src.(*oauthSession); ok {
		var tr tokenResponse
		if *device {
			tr, err = sess.client.deviceCode(ctx, a.Stderr)
		} else {
			tr, err = sess.client.loopback(ctx, a.OpenBrowser, a.Stderr)
		}
		if err != nil {
			return withCode(ExitAuth, err)
		}
		if err := sess.save(tr); err != nil {
			return err
		}
		fmt.Fprintf(a.Stderr, "iac: signed in; the session is kept in %s\n", sess.cache.path)
	} else {
		fmt.Fprintln(a.Stderr, "iac: this deployment uses your gcloud sign-in (`gcloud auth print-identity-token`); iac keeps no credential of its own")
	}

	// Check the sign-in against the Plan API with the new credential, not IAC_TOKEN.
	c, err := NewClient(base, src, a.HTTPClient, "iac/"+a.Version)
	if err != nil {
		return err
	}
	who, err := c.WhoAmI(ctx)
	if err != nil {
		return err
	}
	caller := ""
	if who.CallerType != nil {
		caller = string(*who.CallerType)
	}
	fmt.Fprintf(a.Stdout, "signed in to %s as %s (%s)\n", sanitize(base), sanitize(deref(who.Principal)), sanitize(caller))
	if a.Getenv("IAC_TOKEN") != "" {
		a.warn("IAC_TOKEN is set and takes precedence over this sign-in; unset it to use the sign-in")
	}
	return nil
}

// readLoginConfig reads the login_config JSON from a file or stdin.
func (a *App) readLoginConfig(from string) (map[string]any, error) {
	var data []byte
	var err error
	if from == "-" {
		data, err = io.ReadAll(io.LimitReader(a.Stdin, 1<<20))
	} else {
		data, err = os.ReadFile(from) // #nosec G304 -- a file the user names
	}
	if err != nil {
		return nil, usageErrorf("reading the login config: %v", err)
	}
	var lc map[string]any
	if err := json.Unmarshal(data, &lc); err != nil {
		return nil, usageErrorf("the login config is not a JSON object (use `terraform output -json login_config`): %v", err)
	}
	return lc, nil
}

// applyLoginConfig replaces the sign-in settings with those in a login_config
// output. Settings it doesn't carry (catalog_file, oauth_client_secret) are kept.
// The deployment's approved catalog, when present, is written to catalog.json
// beside the config file at configPath and becomes catalog_file, so the local
// source check approves what the deployment approves.
func (a *App) applyLoginConfig(cfg *Config, lc map[string]any, configPath string) error {
	str := func(k string) (string, error) {
		v, ok := lc[k]
		if !ok || v == nil {
			return "", nil
		}
		s, ok := v.(string)
		if !ok {
			return "", usageErrorf("login config: %s must be a string", k)
		}
		return s, nil
	}
	next := Config{CatalogFile: cfg.CatalogFile, OAuthClientSecret: cfg.OAuthClientSecret}
	fields := map[string]*string{
		"host": &next.Host, "api_url": &next.APIURL, "tenant_id": &next.TenantID,
		"client_id": &next.ClientID, "agent_client_id": &next.AgentClientID, "scope": &next.Scope,
	}
	var ignored []string
	for k := range lc {
		var err error
		switch k {
		case "host", "api_url", "tenant_id", "client_id", "agent_client_id", "scope":
			*fields[k], err = str(k)
		case "oauth_client_id": // GCP: empty means gcloud identity tokens
			next.ClientID, err = str(k)
		case "device_code_login":
			b, ok := lc[k].(bool)
			if !ok {
				return usageErrorf("login config: device_code_login must be true or false")
			}
			next.DeviceCodeLogin = strconv.FormatBool(b)
		case "oauth_client_secret": // GCP desktop clients; not confidential
			next.OAuthClientSecret, err = str(k)
		case "catalog":
			next.CatalogFile, err = writeLoginCatalog(lc[k], configPath)
		case "project_id", "sign_in":
			// Informational: the sign-in follows from oauth_client_id.
		default:
			ignored = append(ignored, k)
		}
		if err != nil {
			return err
		}
	}
	if len(ignored) > 0 {
		sort.Strings(ignored)
		a.warn("login config: ignoring unknown settings %s", strings.Join(ignored, ", "))
	}
	if next.Host != hostGCP {
		next.OAuthClientSecret = ""
	}
	*cfg = next
	return nil
}

// writeLoginCatalog checks the catalog from a login_config output and writes it
// beside the config file. Unknown keys are refused: a catalog this CLI only half
// understands must not silently approve less, or more, than the deployment does.
func writeLoginCatalog(v any, configPath string) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", usageErrorf("login config: catalog: %v", err)
	}
	var cat model.ApprovedCatalog
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cat); err != nil {
		return "", usageErrorf("login config: catalog: %v", err)
	}
	data, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return "", usageErrorf("login config: catalog: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		return "", withCode(ExitUsage, err)
	}
	path := filepath.Join(filepath.Dir(configPath), "catalog.json")
	if err := writePrivateFile(path, append(data, '\n')); err != nil {
		return "", withCode(ExitUsage, err)
	}
	return path, nil
}

// loadConfigFile reads only the config file, without environment overrides.
func loadConfigFile(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path) // #nosec G304 -- the user's own config path
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return cfg, nil
	case err != nil:
		return cfg, fmt.Errorf("reading %s: %w", path, err)
	}
	if err := parseConfig(string(data), &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	cfg.Path = path
	return cfg, nil
}

// encode writes the configuration in the subset of TOML that parseConfig reads.
func (c Config) encode() []byte {
	var b strings.Builder
	b.WriteString("# Written by `iac login`. See specs/001-speculative-plan-platform/contracts/cli-mcp.md.\n")
	for _, k := range configOrder {
		v := *configKeys[k](&c)
		if v != "" {
			fmt.Fprintf(&b, "%s = %s\n", k, strconv.Quote(v))
		}
	}
	return []byte(b.String())
}

// saveConfig writes the config file with mode 0600 (it may hold the Google
// Desktop client's non-confidential secret).
func saveConfig(path string, cfg Config) error {
	cfg.Path = ""
	return writePrivateFile(path, cfg.encode())
}

// openBrowser opens a URL in the user's browser without a shell.
func openBrowser(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u) // #nosec G204 -- the CLI's own authorization URL
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u) // #nosec G204 -- as above
	default:
		cmd = exec.Command("xdg-open", u) // #nosec G204 -- as above
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// tokenCache returns the session cache beside the config file.
func (a *App) tokenCache() (*tokenCache, error) {
	p, err := tokenCachePath(a.Getenv)
	if err != nil {
		return nil, err
	}
	a.cacheMu.Lock()
	defer a.cacheMu.Unlock()
	if a.cache == nil || a.cache.path != p {
		a.cache = &tokenCache{path: p}
	}
	return a.cache, nil
}

// idpHTTP is the HTTP client for identity providers.
func (a *App) idpHTTP() *http.Client {
	if a.HTTPClient != nil {
		c := *a.HTTPClient
		if c.Timeout == 0 {
			c.Timeout = 30 * time.Second
		}
		return &c
	}
	return &http.Client{Timeout: 30 * time.Second}
}
