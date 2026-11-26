package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Tools are the paths of the pinned tool binaries in the runner image.
type Tools struct {
	Tofu       string
	Terragrunt string
	Conftest   string
	Gitleaks   string
}

// lockdown is the fixed environment every tool process gets (contracts/runner.md,
// "Environment lockdown"). Tools never inherit the runner's environment.
type lockdown struct {
	home      string
	tmp       string
	cliConfig string
	tools     Tools
	// pass holds platform-set variables copied from the runner's own
	// environment, such as an egress proxy on the hardened profile.
	pass map[string]string
}

// newLockdown creates HOME and TMPDIR under dir and writes the platform CLI
// configuration: providers only from the image's filesystem mirror, never from a
// registry, and no plugin cache.
func newLockdown(dir, mirror string, tools Tools, pass map[string]string) (*lockdown, error) {
	l := &lockdown{
		home:      filepath.Join(dir, "home"),
		tmp:       filepath.Join(dir, "tmp"),
		cliConfig: filepath.Join(dir, "platform.tfrc"),
		tools:     tools,
		pass:      pass,
	}
	for _, d := range []string{l.home, l.tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil { // #nosec G301 -- the tool user must enter it
			return nil, err
		}
	}
	if err := os.WriteFile(l.cliConfig, []byte(cliConfig(mirror)), 0o444); err != nil { // #nosec G306 -- read-only, no secrets
		return nil, err
	}
	return l, nil
}

// cliConfig returns the platform OpenTofu CLI configuration (research.md R9).
func cliConfig(mirror string) string {
	return fmt.Sprintf(`# Platform CLI configuration. Providers come only from the image's mirror.
disable_checkpoint = true
plugin_cache_dir   = ""

provider_installation {
  filesystem_mirror {
    path    = %s
    include = ["*/*/*"]
  }
  direct {
    exclude = ["*/*/*"]
  }
}
`, strconv.Quote(mirror))
}

// forbiddenPrefixes and forbiddenNames are variables a caller-influenced source
// (identity preparation or the third-party credential mapping) may never set,
// because they change how the tools run, where they get providers, or what they
// trust.
var forbiddenPrefixes = []string{
	"TF_CLI_ARGS", "TF_LOG", "TF_PLUGIN", "TG_", "TERRAGRUNT_", "GITLEAKS_",
	"GIT_", "LD_", "DYLD_", "SSL_CERT_", "CONFTEST_",
}

var forbiddenNames = []string{
	"HOME", "PATH", "TMPDIR", "TF_CLI_CONFIG_FILE", "TERRAFORM_CONFIG", "TF_DATA_DIR",
	"TF_REATTACH_PROVIDERS", "TF_WORKSPACE", "TF_IN_AUTOMATION", "TF_INPUT",
	"CHECKPOINT_DISABLE", "TF_REGISTRY_DISCOVERY_RETRY", "TF_REGISTRY_CLIENT_TIMEOUT",
	"TF_PROVIDER_DOWNLOAD_RETRY", "NO_COLOR", "SHELL", "ENV", "BASH_ENV",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
}

// Forbidden reports whether a variable must never reach a tool from anywhere but
// the lockdown itself.
func Forbidden(name string) bool {
	if slices.Contains(forbiddenNames, name) {
		return true
	}
	for _, p := range forbiddenPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return name == "" || strings.ContainsAny(name, "=\x00")
}

// cloudAuthPrefixes and cloudAuthNames configure cloud authentication for the
// tools: credentials, token sources, metadata and identity endpoints, and where
// a credential configuration is read from. Only the runner's own cloud
// preparation (RunnerIdentity.PrepareAzure and PrepareGCP) sets them. A
// third-party credential that set one would hand the tools a stored cloud key
// (ARM_CLIENT_SECRET, ARM_ACCESS_KEY, GOOGLE_CREDENTIALS, AWS_SECRET_ACCESS_KEY,
// ...) or point cloud auth somewhere else (IDENTITY_ENDPOINT, GCE_METADATA_HOST,
// ...), which constitution Principle IV forbids in either direction.
var cloudAuthPrefixes = []string{
	"ARM_", "AZURE_", "MSI_", "IMDS_", "IDENTITY_",
	"GOOGLE_", "GCLOUD_", "CLOUDSDK_", "GCE_",
	"AWS_",
	"ACTIONS_ID_TOKEN_", "SYSTEM_OIDC",
}

var cloudAuthNames = []string{"SYSTEM_ACCESSTOKEN"}

// ForbiddenCredential reports whether a third-party credential mapping may not
// set the variable: everything Forbidden refuses, plus every variable that
// configures cloud authentication. The comparison ignores case, so a name
// can't slip through on a platform with case-insensitive environment names.
func ForbiddenCredential(name string) bool {
	if Forbidden(name) {
		return true
	}
	n := strings.ToUpper(name)
	if slices.Contains(cloudAuthNames, n) {
		return true
	}
	for _, p := range cloudAuthPrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// CredentialNameRules returns copies of the lists ForbiddenCredential applies:
// the prefixes and names Forbidden refuses (compared as written), and the cloud
// authentication prefixes and names (compared in any case). Both deployment
// roots refuse the same names at plan time; tests/consistency keeps them in step.
func CredentialNameRules() (toolPrefixes, toolNames, cloudPrefixes, cloudNames []string) {
	return slices.Clone(forbiddenPrefixes), slices.Clone(forbiddenNames), slices.Clone(cloudAuthPrefixes), slices.Clone(cloudAuthNames)
}

// PassThrough lists variables copied from the runner's own environment, where
// the platform's deployment set them. Nothing else is inherited.
var PassThrough = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "TZ"}

// env builds a tool environment: the fixed lockdown settings, the platform
// pass-through, then extra (credentials). It refuses a forbidden extra variable
// rather than silently dropping it, so a misconfigured mapping fails loudly.
func (l *lockdown) env(extra map[string]string, overrides map[string]string) ([]string, error) {
	tofuDir := filepath.Dir(l.tools.Tofu)
	m := map[string]string{
		"PATH":                          tofuDir + ":/usr/local/bin:/usr/bin:/bin",
		"HOME":                          l.home,
		"TMPDIR":                        l.tmp,
		"TF_CLI_CONFIG_FILE":            l.cliConfig,
		"TF_IN_AUTOMATION":              "1",
		"TF_INPUT":                      "0",
		"CHECKPOINT_DISABLE":            "1",
		"NO_COLOR":                      "1",
		"TG_NON_INTERACTIVE":            "true",
		"TG_NO_COLOR":                   "true",
		"TG_NO_HOOKS":                   "true",
		"TG_TF_PATH":                    l.tools.Tofu,
		"TG_TF_FORWARD_STDOUT":          "true",
		"TG_NO_AUTO_PROVIDER_CACHE_DIR": "true",
		"TG_NO_AUTO_RETRY":              "true",
		"GIT_TERMINAL_PROMPT":           "0",
		"GIT_CONFIG_NOSYSTEM":           "1",
		"GIT_CONFIG_GLOBAL":             "/dev/null",
	}
	for k, v := range l.pass {
		m[k] = v
	}
	for k, v := range extra {
		if Forbidden(k) {
			return nil, fmt.Errorf("credential variable %q is not allowed: it would change how the tools run", k)
		}
		m[k] = v
	}
	// Overrides come from the runner itself, such as the no-state tofu shim.
	for k, v := range overrides {
		m[k] = v
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out, nil
}

// passFromEnviron picks the PassThrough variables out of a process environment.
func passFromEnviron(environ []string) map[string]string {
	out := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && slices.Contains(PassThrough, k) && v != "" {
			out[k] = v
		}
	}
	return out
}
