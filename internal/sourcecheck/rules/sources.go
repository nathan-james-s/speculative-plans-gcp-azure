package rules

import (
	"fmt"
	"net/url"
	"strings"
)

// DefaultRegistry is the registry host OpenTofu assumes for short provider and
// module addresses.
const DefaultRegistry = "registry.opentofu.org"

// NormalizeProvider turns a provider source address into its full lower-case form,
// host/namespace/type. A catalog entry may carry a version after a space or '@';
// it is ignored here because the provider mirror pins versions.
func NormalizeProvider(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if i := strings.IndexAny(addr, " @="); i >= 0 {
		addr = addr[:i]
	}
	addr = strings.ToLower(addr)
	parts := strings.Split(addr, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("provider address %q is not valid", addr)
		}
	}
	switch len(parts) {
	case 1:
		return DefaultRegistry + "/hashicorp/" + parts[0], nil
	case 2:
		return DefaultRegistry + "/" + addr, nil
	case 3:
		return addr, nil
	}
	return "", fmt.Errorf("provider address %q is not valid", addr)
}

// builtinProvider is OpenTofu's built-in provider (terraform_data,
// terraform_remote_state). It needs no catalog entry.
const builtinProvider = "terraform.io/builtin/terraform"

// sourceKind classifies a module source.
type sourceKind int

const (
	sourceLocal sourceKind = iota
	sourceRemote
)

// classifyTofuSource follows OpenTofu: local sources start with ./ or ../, and
// everything else is fetched.
func classifyTofuSource(src string) sourceKind {
	if strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") || src == "." || src == ".." {
		return sourceLocal
	}
	return sourceRemote
}

// classifyTGSource follows go-getter's detectors closely enough to be safe: a
// source with a getter, a scheme, an scp-style user@host:path, or a first segment
// that looks like a host name is remote; anything else is a path in the bundle.
func classifyTGSource(src string) sourceKind {
	if strings.Contains(src, "::") || strings.Contains(src, "://") {
		return sourceRemote
	}
	if strings.HasPrefix(src, "/") || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") || src == "." || src == ".." {
		return sourceLocal
	}
	first := src
	if i := strings.IndexAny(first, "/?"); i >= 0 {
		first = first[:i]
	}
	if strings.Contains(first, ".") || strings.Contains(first, "@") || strings.Contains(first, ":") {
		return sourceRemote
	}
	return sourceLocal
}

// splitSubdir separates go-getter's "//subdir" from a local source.
func splitSubdir(src string) (base, sub string) {
	if i := strings.Index(src, "//"); i >= 0 {
		return src[:i], src[i+2:]
	}
	return src, ""
}

// canonicalRemote reduces a remote source to host/path (lower-case host, no
// scheme, credentials, query, or subdirectory) for matching against the catalog.
// It refuses sources that could mean something other than what they look like.
func canonicalRemote(src string, tofuRegistry bool) (string, error) {
	if strings.ContainsAny(src, "%\\ \t\r\n") {
		return "", fmt.Errorf("it contains characters that are not allowed in a module source")
	}
	s := src
	getter := ""
	if i := strings.Index(s, "::"); i > 0 && !strings.ContainsAny(s[:i], "/:.") {
		getter, s = s[:i], s[i+2:]
	}
	switch getter {
	case "", "git":
	default:
		return "", fmt.Errorf("the %q getter is not supported; use a git or registry source", getter)
	}
	if q := strings.Index(s, "?"); q >= 0 {
		s = s[:q]
	}
	var host, p string
	switch {
	case strings.HasPrefix(s, "tfr://"):
		rest := strings.TrimPrefix(s, "tfr://")
		i := strings.Index(rest, "/")
		if i < 0 {
			return "", fmt.Errorf("it is not a valid registry source")
		}
		host, p = rest[:i], rest[i:]
		if host == "" {
			host = DefaultRegistry
		}
	case strings.Contains(s, "://"):
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("it is not a valid URL")
		}
		switch u.Scheme {
		case "https", "ssh", "git+ssh":
		default:
			return "", fmt.Errorf("the %q scheme is not allowed; use https or ssh", u.Scheme)
		}
		if u.User != nil && (u.User.Username() != "git" || hasPassword(u.User)) {
			return "", fmt.Errorf("it carries credentials; the platform supplies access to module hosts")
		}
		host, p = u.Host, u.Path
	case strings.Contains(s, "@") && strings.Contains(s, ":"):
		// scp-like git@host:path
		at := strings.Index(s, "@")
		if s[:at] != "git" {
			return "", fmt.Errorf("it carries credentials; the platform supplies access to module hosts")
		}
		rest := s[at+1:]
		c := strings.Index(rest, ":")
		host, p = rest[:c], "/"+rest[c+1:]
	default:
		if i := strings.Index(s, "//"); i >= 0 {
			s = s[:i]
		}
		parts := strings.Split(s, "/")
		if tofuRegistry && len(parts) == 3 && !strings.Contains(parts[0], ".") {
			// namespace/name/provider[/subdir...] on the default registry
			host, p = DefaultRegistry, "/"+s
		} else {
			i := strings.Index(s, "/")
			if i < 0 {
				return "", fmt.Errorf("it is not a recognized source")
			}
			host, p = s[:i], s[i:]
		}
	}
	if i := strings.Index(p, "//"); i >= 0 {
		p = p[:i]
	}
	if host == "" || strings.Contains(host, "@") {
		return "", fmt.Errorf("it has no valid host")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return "", fmt.Errorf("it contains a %q path segment", seg)
		}
	}
	return strings.ToLower(host) + strings.TrimSuffix(p, "/"), nil
}

func hasPassword(u *url.Userinfo) bool {
	_, ok := u.Password()
	return ok
}

// canonicalEntry normalizes a catalog module_sources entry the same way.
func canonicalEntry(entry string) string {
	e := strings.TrimSpace(entry)
	e = strings.TrimPrefix(e, "git::")
	for _, scheme := range []string{"https://", "ssh://", "git+ssh://", "tfr://"} {
		e = strings.TrimPrefix(e, scheme)
	}
	e = strings.TrimPrefix(e, "git@")
	e = strings.Replace(e, ":", "/", 1)
	i := strings.Index(e, "/")
	if i < 0 {
		return strings.ToLower(e)
	}
	return strings.ToLower(e[:i]) + e[i:]
}

// IsLocalSource reports whether OpenTofu treats a module source as a local path.
func IsLocalSource(src string) bool { return classifyTofuSource(src) == sourceLocal }

// RemoteSourceProblem returns why a remote module source, as OpenTofu records
// it in its module manifest, is not allowed, or "" when it is on the module
// source allowlist. It applies exactly the rule a module call in the bundle
// gets.
func RemoteSourceProblem(src string, allowlist []string) string {
	canon, err := canonicalRemote(src, true)
	if err != nil {
		return fmt.Sprintf("module source %q is not allowed: %v", src, err)
	}
	if !sourceAllowed(canon, allowlist) {
		return fmt.Sprintf("module source %q (%s) is not on the module source allowlist", src, canon)
	}
	return ""
}

// sourceAllowed reports whether a canonical remote source matches a catalog
// entry. Matching is by prefix on a path boundary, so "github.com/org" does not
// match "github.com/orgevil/x".
func sourceAllowed(canon string, entries []string) bool {
	for _, raw := range entries {
		e := strings.TrimSuffix(canonicalEntry(raw), "/")
		if e == "" {
			continue
		}
		if canon == e || strings.HasPrefix(canon, e+"/") {
			return true
		}
	}
	return false
}
