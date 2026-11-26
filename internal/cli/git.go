package cli

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// findRoot returns the repository root above dir (the nearest directory with a
// .git entry) and whether one was found. Without one, dir itself is the root.
func findRoot(dir string) (string, bool) {
	for d := dir; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d, true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir, false
		}
		d = parent
	}
}

func isGitRepo(root string) bool {
	_, err := os.Lstat(filepath.Join(root, ".git"))
	return err == nil
}

// listFiles returns candidate repo-relative paths. In a git repository it asks git,
// so every ignore source git honours (.gitignore at any depth, .git/info/exclude,
// the global excludes file) applies, and tracked files are always included.
// Outside git it walks the tree and applies no ignore rules.
func listFiles(ctx context.Context, root string) (paths, warnings []string, err error) {
	if !isGitRepo(root) {
		return walkFiles(root)
	}
	staged, err := git(ctx, root, "ls-files", "-z", "--cached", "--stage")
	if err != nil {
		return nil, nil, fmt.Errorf("listing tracked files (is git installed?): %w", err)
	}
	for _, rec := range splitZ(staged) {
		// "<mode> <object> <stage>\t<path>"
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		if strings.HasPrefix(meta, "160000 ") {
			warnings = append(warnings, fmt.Sprintf("submodule %s is not bundled; plan it from inside the submodule", p))
			continue
		}
		paths = append(paths, p)
	}
	others, err := git(ctx, root, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, nil, fmt.Errorf("listing untracked files: %w", err)
	}
	for _, p := range splitZ(others) {
		if strings.HasSuffix(p, "/") {
			warnings = append(warnings, fmt.Sprintf("nested repository %s is not bundled", strings.TrimSuffix(p, "/")))
			continue
		}
		paths = append(paths, p)
	}
	return dedupe(paths), warnings, nil
}

func walkFiles(root string) (paths, warnings []string, err error) {
	warnings = append(warnings, "not a git repository: no ignore rules applied; the bundle root is "+root)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && excludedPath(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		paths = append(paths, rel)
		return nil
	})
	return paths, warnings, err
}

func splitZ(b []byte) []string {
	var out []string
	for _, s := range bytes.Split(b, []byte{0}) {
		if len(s) > 0 {
			out = append(out, string(s))
		}
	}
	return out
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func git(ctx context.Context, root string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...) // #nosec G204 -- fixed git subcommands
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

// gitSource reports the bundle's provenance for audit. It is best effort: a
// repository with no commits or no remote still bundles.
func gitSource(ctx context.Context, root string) model.BundleSource {
	var s model.BundleSource
	if !isGitRepo(root) {
		return s
	}
	if out, err := git(ctx, root, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		s.Revision = strings.TrimSpace(string(out))
	}
	if out, err := git(ctx, root, "remote", "get-url", "origin"); err == nil {
		s.Remote = redactRemote(strings.TrimSpace(string(out)))
	}
	if out, err := git(ctx, root, "status", "--porcelain"); err == nil {
		s.Dirty = len(bytes.TrimSpace(out)) > 0
	} else {
		s.Dirty = true
	}
	return s
}

// redactRemote is what leaves the machine of a remote: credentials stripped from
// a URL, and nothing at all for a local path or file: URL (bundle.PublicRemote).
func redactRemote(remote string) string { return bundle.PublicRemote(remote) }
