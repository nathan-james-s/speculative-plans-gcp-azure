package runner

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

// BundleLimits bound what the runner will extract. They repeat the API's checks
// (data-model.md, Bundle) because the runner trusts nothing in the bundle.
type BundleLimits struct {
	MaxFileBytes  int64
	MaxTotalBytes int64
	// MaxFiles caps the archive's entries: files and directories alike, so an
	// archive of directories alone is bounded too. The API accepts no
	// directory entries at all.
	MaxFiles int
}

// DefaultBundleLimits match the API's defaults.
var DefaultBundleLimits = BundleLimits{MaxFileBytes: 1 << 20, MaxTotalBytes: 64 << 20, MaxFiles: 20000}

// bundleError is a bundle the runner refuses; its message is safe to show.
type bundleError struct{ msg string }

func (e *bundleError) Error() string { return e.msg }

func rejectf(format string, a ...any) error { return &bundleError{fmt.Sprintf(format, a...)} }

// reservedDirs may not appear in a bundle: the runner creates .git itself, and
// tool working directories must start empty so nothing pre-seeds providers,
// modules, or backend settings.
var reservedDirs = []string{".git", ".terraform", ".terragrunt-cache", ".terragrunt-stack"}

// extractBundle unpacks a zstd-compressed tar into dst, which must be empty. It
// accepts only regular files and directories with clean relative paths, no
// executable bits, and sizes within the limits. Files are written read-write for
// their owner and readable by others; nothing is executable.
func extractBundle(r io.Reader, dst string, lim BundleLimits) error {
	zr, err := zstd.NewReader(r, zstd.WithDecoderMaxMemory(256<<20), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return rejectf("bundle is not zstd-compressed")
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	seen := map[string]bool{}
	var total int64
	files, entries := 0, 0
	sawRoot := false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rejectf("bundle is not a valid tar archive")
		}
		isRoot := isArchiveRoot(h)
		if isRoot && !sawRoot {
			// The archive's own root, as `tar -C dir .` writes it, once. It is
			// not an entry of the bundle.
			sawRoot = true
			continue
		}
		// Every other entry counts, whatever its type, before anything is done
		// with it: the limit bounds the work and memory an archive can cost.
		if entries++; entries > lim.MaxFiles {
			return rejectf("bundle has more than %d entries (files and directories)", lim.MaxFiles)
		}
		if isRoot {
			return rejectf("bundle lists its root directory more than once")
		}
		name, err := cleanEntry(h.Name)
		if err != nil {
			return err
		}
		if seen[name] {
			return rejectf("bundle lists %q more than once", name)
		}
		seen[name] = true
		target := filepath.Join(dst, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil { // #nosec G301 -- the tool user must read it
				return err
			}
		case tar.TypeReg:
			if h.Mode&0o111 != 0 {
				return rejectf("bundle file %q is executable", name)
			}
			if h.Size < 0 || h.Size > lim.MaxFileBytes {
				return rejectf("bundle file %q is larger than %d bytes", name, lim.MaxFileBytes)
			}
			files++
			total += h.Size
			if total > lim.MaxTotalBytes {
				return rejectf("bundle is larger than %d bytes", lim.MaxTotalBytes)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { // #nosec G301 -- as above
				return err
			}
			if err := writeEntry(target, tr, h.Size); err != nil {
				return err
			}
		default:
			return rejectf("bundle entry %q is not a regular file or directory", name)
		}
	}
	if files == 0 {
		return rejectf("bundle has no files")
	}
	return nil
}

func writeEntry(target string, r io.Reader, size int64) error {
	// O_EXCL: a path is created once; nothing extracted earlier can be reused as
	// a link to somewhere else, and there are no links in the archive anyway.
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302 G304 -- path checked by cleanEntry
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != size {
		return rejectf("bundle file size does not match its header")
	}
	return nil
}

// isArchiveRoot reports whether h is the entry for the archive's own root
// directory. An archive has at most one: extractBundle and unpackPolicyArchive
// skip the first without counting it, and count and refuse any other, so an
// archive of root entries alone can't be read without end.
func isArchiveRoot(h *tar.Header) bool {
	return h.Typeflag == tar.TypeDir && (h.Name == "./" || h.Name == ".")
}

// cleanEntry validates a tar entry name and returns its clean relative form.
func cleanEntry(name string) (string, error) {
	n := strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
	switch {
	case n == "" || n == ".":
		return "", rejectf("bundle has an entry with an empty name")
	case !utf8.ValidString(n) || strings.ContainsAny(n, "\\\x00\r\n") || strings.ContainsFunc(n, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return "", rejectf("bundle entry name %q has a disallowed character", name)
	case path.IsAbs(n) || strings.Contains(n, ":"):
		return "", rejectf("bundle entry %q is not a relative path", name)
	case path.Clean(n) != n:
		return "", rejectf("bundle entry %q is not a clean path", name)
	}
	for _, part := range strings.Split(n, "/") {
		if part == ".." || part == "." {
			return "", rejectf("bundle entry %q escapes the bundle root", name)
		}
		for _, r := range reservedDirs {
			if part == r {
				return "", rejectf("bundle may not contain %q", r)
			}
		}
	}
	return n, nil
}

// initGitMetadata writes the smallest .git directory that makes the bundle root
// a repository, so Terragrunt's repository functions resolve to the bundle root
// and never to anything outside it. No git process runs.
func initGitMetadata(root string) error {
	g := filepath.Join(root, ".git")
	for _, d := range []string{"objects", "refs/heads", "refs/tags"} {
		if err := os.MkdirAll(filepath.Join(g, d), 0o755); err != nil { // #nosec G301 -- read by the tool user
			return err
		}
	}
	files := map[string]string{
		"HEAD":   "ref: refs/heads/main\n",
		"config": "[core]\n\trepositoryformatversion = 0\n\tbare = false\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(g, name), []byte(content), 0o644); err != nil { // #nosec G306 -- no secrets
			return err
		}
	}
	return nil
}
