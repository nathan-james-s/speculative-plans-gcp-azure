package bundle

import (
	"net/url"
	"strings"
)

// PublicRemote is what may be recorded of a bundle's git remote: the URL of a
// network remote with any credentials, query, and fragment removed, or "" for a
// remote that is a path on the uploader's machine (an absolute or relative path,
// "~/...", a Windows drive path, or a file: URL). A local path says nothing
// useful to anyone else and names the uploader's home directory or user name, so
// it never leaves the machine and the API never records one. scp-like remotes
// ("git@host:owner/repo.git") are kept as they are; they carry no secret part.
func PublicRemote(remote string) string {
	remote = strings.TrimSpace(remote)
	if remote == "" || isLocalRemote(remote) {
		return ""
	}
	u, err := url.Parse(remote)
	if err != nil || u.Scheme == "" {
		return remote // scp-like "git@host:path"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// isLocalRemote reports whether git would read remote as a path on this machine
// (git-clone(1), "GIT URLS").
func isLocalRemote(remote string) bool {
	lower := strings.ToLower(remote)
	switch {
	case strings.HasPrefix(lower, "file:"):
		return true
	case strings.HasPrefix(remote, "/"), strings.HasPrefix(remote, "\\"),
		strings.HasPrefix(remote, "."), strings.HasPrefix(remote, "~"):
		return true
	case len(remote) >= 2 && remote[1] == ':' && isASCIILetter(remote[0]):
		return true // C:\repo or C:/repo
	}
	if i := strings.Index(remote, "://"); i > 0 {
		return false // a URL with another scheme (https, ssh, git)
	}
	// scp-like syntax needs a colon before the first slash; anything else is a
	// relative path ("repos/estate.git").
	colon, slash := strings.Index(remote, ":"), strings.Index(remote, "/")
	return colon < 0 || (slash >= 0 && slash < colon)
}

func isASCIILetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }
