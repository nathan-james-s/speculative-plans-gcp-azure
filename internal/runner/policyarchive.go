package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// PolicyArchive names the adopter's plan policy archive in platform blob
// storage: a gzip-compressed tar of Rego files that the deployment uploaded
// under a fixed key outside every workspace prefix, and its SHA-256. A runner
// identity may read that one object and nothing else outside its own prefix.
// When it is set, the runner evaluates it instead of Config.PolicyDir.
type PolicyArchive struct {
	// Key is the archive's blob key, under PolicyArchivePrefix.
	Key string
	// SHA256 is the archive's digest as 64 lowercase hex digits. The runner
	// refuses an archive whose bytes don't match it.
	SHA256 string
}

// PolicyArchivePrefix is where the deployment puts the policy archive. It is
// outside ws/ (workspace run data) and content/ (uploads), so no workspace's
// grant, and no retention rule, reaches it.
const PolicyArchivePrefix = "policy/"

var (
	policyArchiveKeyPattern = regexp.MustCompile(`^policy/[a-z0-9][a-z0-9._-]{0,99}\.tar\.gz$`)
	sha256HexPattern        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Validate checks the archive's settings.
func (a PolicyArchive) Validate() error {
	if !policyArchiveKeyPattern.MatchString(a.Key) || strings.Contains(a.Key, "..") {
		return fmt.Errorf("the policy archive key %q must be policy/<name>.tar.gz, in lowercase letters, digits, '.', '_' and '-'", a.Key)
	}
	if !sha256HexPattern.MatchString(a.SHA256) {
		return errors.New("the policy archive's SHA-256 must be 64 lowercase hexadecimal digits")
	}
	return nil
}

// loadPolicyArchive reads the archive settings (SPECPLAN_PLAN_POLICY_ARCHIVE
// and SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256): neither set means no archive; one
// without the other, or either malformed, is refused, so a runner never starts
// with a policy archive it can't verify.
func loadPolicyArchive(key, digest string) (*PolicyArchive, error) {
	if key == "" && digest == "" {
		return nil, nil
	}
	if key == "" || digest == "" {
		return nil, errors.New("SPECPLAN_PLAN_POLICY_ARCHIVE and SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256 are set together or not at all")
	}
	a := &PolicyArchive{Key: key, SHA256: digest}
	if err := a.Validate(); err != nil {
		return nil, fmt.Errorf("SPECPLAN_PLAN_POLICY_ARCHIVE: %w", err)
	}
	return a, nil
}

// policyArchiveLimits bound what the runner downloads and unpacks. The archive
// comes from the deployment, not from a caller, but it is treated as untrusted
// input all the same: the unpack applies the bundle's path rules and limits.
type policyArchiveLimits struct {
	// MaxArchiveBytes caps the compressed archive, read into memory to check
	// its digest before anything is unpacked.
	MaxArchiveBytes int64
	BundleLimits
}

// defaultPolicyArchiveLimits: the bundle's per-file, total, and entry limits,
// and at most 16 MiB compressed.
var defaultPolicyArchiveLimits = policyArchiveLimits{MaxArchiveBytes: 16 << 20, BundleLimits: DefaultBundleLimits}

// Why a policy archive can't be used; each completes "its archive ...". The
// text is shown to callers in the policy chunk or the failure note, so it says
// what kind of problem it is and nothing from the archive itself.
var (
	errArchiveConfig     = errors.New("is not configured correctly")
	errArchiveMissing    = errors.New("is missing from platform storage")
	errArchiveUnreadable = errors.New("can't be read from platform storage")
	errArchiveTooLarge   = errors.New("is larger than the runner accepts")
	errArchiveDigest     = errors.New("does not match its configured SHA-256")
	errArchiveInvalid    = errors.New("is not a usable policy archive (a gzip-compressed tar of .rego files with clean relative paths)")
)

// policyArchiveError carries the detail behind one of the errors above, for
// the runner's log only (an adopter fixing their archive reads it there).
type policyArchiveError struct {
	kind   error
	detail string
}

func (e *policyArchiveError) Error() string { return e.kind.Error() }
func (e *policyArchiveError) Unwrap() error { return e.kind }

func archiveErr(kind error, format string, a ...any) error {
	return &policyArchiveError{kind: kind, detail: fmt.Sprintf(format, a...)}
}

// policyProblemDetail is what the log says about a policy that can't be used.
func policyProblemDetail(err error) string {
	var ae *policyArchiveError
	if errors.As(err, &ae) && ae.detail != "" {
		return ae.detail
	}
	return err.Error()
}

// fetchPolicyArchive reads the archive through the blob store, checks its
// size and digest, and only then unpacks it into dst, which must not exist
// yet. The archive is read with the runner's own identity, which may read this
// one object; the tool user never sees the download.
func fetchPolicyArchive(ctx context.Context, blobs iface.BlobStore, a PolicyArchive, dst string, lim policyArchiveLimits) error {
	if err := a.Validate(); err != nil {
		return archiveErr(errArchiveConfig, "%v", err)
	}
	rc, err := blobs.Get(ctx, a.Key)
	if errors.Is(err, iface.ErrNotFound) {
		return archiveErr(errArchiveMissing, "no object at %s", a.Key)
	}
	if err != nil {
		return archiveErr(errArchiveUnreadable, "reading %s: %v", a.Key, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, lim.MaxArchiveBytes+1))
	if err != nil {
		return archiveErr(errArchiveUnreadable, "reading %s: %v", a.Key, err)
	}
	if int64(len(data)) > lim.MaxArchiveBytes {
		return archiveErr(errArchiveTooLarge, "%s is larger than %d bytes", a.Key, lim.MaxArchiveBytes)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != a.SHA256 {
		return archiveErr(errArchiveDigest, "%s has SHA-256 %s, the deployment expects %s", a.Key, got, a.SHA256)
	}
	return unpackPolicyArchive(bytes.NewReader(data), dst, lim.BundleLimits)
}

// unpackPolicyArchive unpacks a gzip-compressed tar of Rego files into dst,
// which it creates and which must not exist. It applies the bundle's rules
// (cleanEntry, extractBundle): clean relative names that stay inside dst, no
// links or devices, each file and the whole within the size limits, and every
// entry counted against the entry limit. Beyond them, only directories and
// .rego files are accepted, and a pax global header (which `git archive`
// writes) is skipped. conftest runs as the tool user (evaluatePolicy), so
// directories and files are created readable by everyone; they stay owned by
// the runner, which never hands this directory to the tool user, so no tool
// can change them (TestPolicyRunsAsToolUserAsRoot).
func unpackPolicyArchive(r io.Reader, dst string, lim BundleLimits) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return archiveErr(errArchiveInvalid, "not gzip-compressed: %v", err)
	}
	defer zr.Close()
	if err := os.Mkdir(dst, 0o755); err != nil { // #nosec G301 -- conftest, run as the tool user, reads it; only the runner can write it
		return fmt.Errorf("creating the policy directory: %w", err)
	}
	// Every write goes through an os.Root, so on top of cleanEntry's checks
	// nothing can be created outside dst, even through a link.
	root, err := os.OpenRoot(dst)
	if err != nil {
		return fmt.Errorf("opening the policy directory: %w", err)
	}
	defer root.Close()
	tr := tar.NewReader(zr)
	seen := map[string]bool{}
	var total int64
	entries := 0
	sawRoot := false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return archiveErr(errArchiveInvalid, "not a valid tar archive: %v", err)
		}
		isRoot := isArchiveRoot(h)
		if isRoot && !sawRoot {
			// The archive's own root, as `tar -C dir .` writes it, once.
			sawRoot = true
			continue
		}
		if entries++; entries > lim.MaxFiles {
			return archiveErr(errArchiveInvalid, "more than %d entries", lim.MaxFiles)
		}
		if isRoot {
			return archiveErr(errArchiveInvalid, "the root directory is listed more than once")
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name, err := cleanEntry(h.Name)
		if err != nil {
			return archiveErr(errArchiveInvalid, "entry refused: %v", err)
		}
		if seen[name] {
			return archiveErr(errArchiveInvalid, "%q is listed more than once", name)
		}
		seen[name] = true
		target := filepath.FromSlash(name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(target, 0o755); err != nil {
				return archiveErr(errArchiveInvalid, "directory %q: %v", name, err)
			}
		case tar.TypeReg:
			if !strings.HasSuffix(name, ".rego") {
				return archiveErr(errArchiveInvalid, "%q is not a .rego file", name)
			}
			if h.Size < 0 || h.Size > lim.MaxFileBytes {
				return archiveErr(errArchiveInvalid, "%q is larger than %d bytes", name, lim.MaxFileBytes)
			}
			total += h.Size
			if total > lim.MaxTotalBytes {
				return archiveErr(errArchiveInvalid, "the files add up to more than %d bytes", lim.MaxTotalBytes)
			}
			if err := root.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return archiveErr(errArchiveInvalid, "directory of %q: %v", name, err)
			}
			if err := writePolicyFile(root, target, tr, h.Size); err != nil {
				return archiveErr(errArchiveInvalid, "%q: %v", name, err)
			}
		default:
			return archiveErr(errArchiveInvalid, "%q is not a regular file or directory", name)
		}
	}
	return nil
}

// writePolicyFile creates name under root, once (O_EXCL), readable by the tool
// user and never executable, with exactly size bytes from r.
func writePolicyFile(root *os.Root, name string, r io.Reader, size int64) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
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
		return errors.New("its size does not match its header")
	}
	return nil
}
