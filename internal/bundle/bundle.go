// Package bundle packs a working tree into a content-addressed bundle and validates
// bundles on the server. The same rules run on both sides: the CLI fails early with
// the file named, and the API and the runner enforce them again because nothing a
// caller sends is trusted.
//
// Formats, shared by the CLI (W4), the API (W3), and the runner (W2):
//
//   - A content digest is the lowercase hex SHA-256 of a file's bytes.
//   - A manifest is a list of {path, size, digest}, sorted by path. Its digest, the
//     bundle digest, is the lowercase hex SHA-256 of the canonical encoding (see
//     Digest).
//   - An upload (PUT /v1/bundles/{digest}/content) is a tar stream compressed with
//     zstd or gzip whose entries are regular files named by their manifest path.
//     It holds some or all of the manifest's files; the server stores each under
//     model.ContentKey(digest).
//   - A run bundle (model.BundleKey) is a zstd tar of every manifest file, mode 0644,
//     written by the API for one run and read by that run's runner.
//
// See data-model.md (Bundle) and research.md R29.
package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Limits bound a bundle. The zero value is not usable; start from DefaultLimits.
type Limits struct {
	// MaxFileBytes is the largest single file.
	MaxFileBytes int64
	// MaxBundleBytes caps the total size of all files.
	MaxBundleBytes int64
	// MaxFiles caps the number of files in a manifest.
	MaxFiles int
	// MaxRatio is the largest accepted ratio of uncompressed to compressed bytes
	// once more than ratioFloor bytes have been decompressed.
	MaxRatio int64
}

// DefaultLimits are the limits from data-model.md: 1 MiB per file, 64 MiB in total.
func DefaultLimits() Limits {
	return Limits{MaxFileBytes: 1 << 20, MaxBundleBytes: 64 << 20, MaxFiles: 10000, MaxRatio: 100}
}

// ratioFloor is how much output a stream may produce before the compression ratio
// is enforced, so tiny, highly compressible bundles are not refused.
const ratioFloor = 1 << 20

// maxPathLen bounds one path in a manifest.
const maxPathLen = 512

// Extensions are the infrastructure file types a bundle may contain. A name matches
// when it ends with one of them. Lock files (.terraform.lock.hcl) match ".hcl".
var Extensions = []string{
	".tf", ".tofu", ".tf.json", ".tofu.json", ".hcl", ".tfvars", ".tfvars.json",
	".json", ".yaml", ".yml", ".tftpl", ".tpl", ".tmpl",
}

// Error is a validation failure. It names the file when there is one.
type Error struct {
	Path   string
	Rule   string
	Reason string
}

func (e *Error) Error() string {
	if e.Path == "" {
		return fmt.Sprintf("bundle: %s", e.Reason)
	}
	return fmt.Sprintf("bundle: %s: %s", e.Path, e.Reason)
}

func fail(p, rule, format string, args ...any) *Error {
	return &Error{Path: p, Rule: rule, Reason: fmt.Sprintf(format, args...)}
}

// Problem converts a validation error to the API's bundle_validation problem with
// a finding per failure. Other errors pass through unchanged.
func Problem(err error) error {
	var be *Error
	if !errors.As(err, &be) {
		return err
	}
	return apierr.New(apierr.CheckBundleValidation, "Bundle rejected", be.Error()).
		WithFindings([]apierr.Finding{{File: be.Path, Rule: be.Rule, Message: be.Reason}})
}

// ContentDigest returns the content digest of data.
func ContentDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ValidDigest reports whether s is a well-formed digest: 64 lowercase hex characters.
// Digests become blob and record keys, so nothing else is accepted.
func ValidDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ValidatePath checks one bundle path: relative, forward slashes, already clean,
// inside the bundle, not under a VCS or tool-cache directory, and an allowed type.
func ValidatePath(p string) error {
	switch {
	case p == "" || len(p) > maxPathLen:
		return fail(p, "path", "path must be 1-%d bytes", maxPathLen)
	case !utf8.ValidString(p):
		return fail(p, "path", "path is not valid UTF-8")
	case strings.ContainsAny(p, "\\\x00:"):
		return fail(p, "path", "path must not contain a backslash, colon, or NUL")
	case strings.HasPrefix(p, "/"):
		return fail(p, "path_escape", "path must be relative")
	case path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fail(p, "path_escape", "path must be clean and stay inside the bundle")
	}
	for _, part := range strings.Split(p, "/") {
		for _, r := range part {
			if r < 0x20 || r == 0x7f {
				return fail(p, "path", "path contains a control character")
			}
		}
		switch part {
		case ".git", ".terraform", ".terragrunt-cache":
			return fail(p, "path", "files under %s are not accepted", part)
		}
	}
	if !allowedType(p) {
		return fail(p, "file_type", "only infrastructure file types are accepted (%s)", strings.Join(Extensions, ", "))
	}
	return nil
}

func allowedType(p string) bool {
	name := strings.ToLower(path.Base(p))
	for _, ext := range Extensions {
		if strings.HasSuffix(name, ext) && len(name) > len(ext) {
			return true
		}
	}
	return false
}

// ValidateContent checks a file's bytes: within the size limit and text, not binary.
func ValidateContent(p string, data []byte, lim Limits) error {
	if int64(len(data)) > lim.MaxFileBytes {
		return fail(p, "file_size", "file is %d bytes; the limit is %d", len(data), lim.MaxFileBytes)
	}
	if slices.Contains(data, 0) || !utf8.Valid(data) {
		return fail(p, "binary", "binary content is not accepted")
	}
	return nil
}

// Canonical returns a sorted copy of a manifest.
func Canonical(m []model.ManifestEntry) []model.ManifestEntry {
	out := slices.Clone(m)
	slices.SortFunc(out, func(a, b model.ManifestEntry) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// ValidateManifest checks every entry and the manifest as a whole: unique paths
// (also when compared without case, so a bundle extracts the same on every file
// system), no file that is also a directory, and the size and count limits.
func ValidateManifest(m []model.ManifestEntry, lim Limits) error {
	if len(m) == 0 {
		return fail("", "manifest", "manifest is empty")
	}
	if len(m) > lim.MaxFiles {
		return fail("", "file_count", "manifest has %d files; the limit is %d", len(m), lim.MaxFiles)
	}
	seen := make(map[string]bool, len(m))
	files := make(map[string]bool, len(m))
	var total int64
	for _, e := range m {
		if err := ValidatePath(e.Path); err != nil {
			return err
		}
		if !ValidDigest(e.Digest) {
			return fail(e.Path, "digest", "digest must be 64 lowercase hex characters")
		}
		if e.Size < 0 || e.Size > lim.MaxFileBytes {
			return fail(e.Path, "file_size", "file is %d bytes; the limit is %d", e.Size, lim.MaxFileBytes)
		}
		folded := strings.ToLower(e.Path)
		if seen[folded] {
			return fail(e.Path, "duplicate", "path appears more than once (paths are compared without case)")
		}
		seen[folded] = true
		files[folded] = true
		total += e.Size
		if total > lim.MaxBundleBytes {
			return fail("", "bundle_size", "bundle exceeds %d bytes", lim.MaxBundleBytes)
		}
	}
	for _, e := range m {
		for dir := path.Dir(e.Path); dir != "."; dir = path.Dir(dir) {
			if files[strings.ToLower(dir)] {
				return fail(e.Path, "path", "%s is both a file and a directory", dir)
			}
		}
	}
	return nil
}

// Digest returns the bundle digest of a manifest: SHA-256 over each entry, sorted by
// path, encoded as "<path>\x00<size>\x00<digest>\n". Validate the manifest first.
func Digest(m []model.ManifestEntry) string {
	h := sha256.New()
	for _, e := range Canonical(m) {
		fmt.Fprintf(h, "%s\x00%d\x00%s\n", e.Path, e.Size, e.Digest)
	}
	return hex.EncodeToString(h.Sum(nil))
}
