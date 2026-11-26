package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The bundle format (manifest, digests, upload stream, limits, file types) is
// defined once, in internal/bundle, and shared with the Plan API and the runner.
// This file only chooses which files of a working tree go in: git's ignore rules,
// no submodules or tool caches, and the infrastructure file types.

// Bundle is a snapshot of the infrastructure files of a working tree.
type Bundle struct {
	Root     string                // absolute repository root
	Digest   string                // bundle digest, as the server computes it
	Files    []model.ManifestEntry // sorted by path
	Source   model.BundleSource
	Warnings []string
	// Omitted counts the repository's files left out of the bundle: files that
	// are not infrastructure file types, and files in tool caches.
	Omitted int
	packed  *bundle.Packed
}

// BundleError lists every file that stops the bundle from being built.
type BundleError struct {
	Problems []string
}

func (e *BundleError) Error() string {
	return "the working tree cannot be bundled:\n  " + strings.Join(e.Problems, "\n  ")
}

// isInfraFile reports whether a repo-relative path has one of the file types a
// bundle may hold (bundle.Extensions). Everything else in the repository is left
// out; that is the bundle's definition, not a silent drop.
func isInfraFile(p string) bool {
	name := strings.ToLower(path.Base(p))
	for _, s := range bundle.Extensions {
		if strings.HasSuffix(name, s) && len(name) > len(s) {
			return true
		}
	}
	return false
}

// excludedPath reports whether a repo-relative path sits in a tool cache or VCS
// directory. `.terraform.lock.hcl` is kept: it pins provider versions.
func excludedPath(p string) bool {
	parts := strings.Split(p, "/")
	for i, c := range parts {
		last := i == len(parts)-1
		switch {
		case c == ".git", c == ".terragrunt-cache":
			return true
		case strings.HasPrefix(c, ".terraform"):
			if last && c == ".terraform.lock.hcl" {
				continue
			}
			return true
		}
	}
	return false
}

// BuildBundle collects the infrastructure files under root and packs them with
// internal/bundle, so the CLI refuses exactly what the server would. Every
// offending file is named, not only the first.
func BuildBundle(ctx context.Context, root string, lim bundle.Limits) (*Bundle, error) {
	paths, warnings, err := listFiles(ctx, root)
	if err != nil {
		return nil, err
	}
	b, err := packFiles(root, paths, lim)
	if err != nil {
		return nil, err
	}
	b.Warnings = warnings
	b.Source = gitSource(ctx, root)
	return b, nil
}

// packFiles bundles the infrastructure files among paths, relative to root,
// and counts the rest.
func packFiles(root string, paths []string, lim bundle.Limits) (*Bundle, error) {
	b := &Bundle{Root: root}
	paths = slices.Clone(paths)
	sort.Strings(paths)

	// Pack stops at the first bad file, so each file is tried alone first.
	var problems, good []string
	for _, p := range paths {
		if excludedPath(p) || !isInfraFile(p) {
			b.Omitted++
			continue
		}
		_, err := bundle.Pack(root, []string{p}, lim)
		var be *bundle.Error
		switch {
		case err == nil:
			good = append(good, p)
		case errors.Is(err, fs.ErrNotExist):
			// Tracked but deleted in the working tree: the working tree wins.
		case errors.As(err, &be):
			problems = append(problems, describeProblem(be))
		default:
			return nil, fmt.Errorf("reading %s: %w", p, err)
		}
	}
	// Then together, for the rules about the bundle as a whole (total size, file
	// count, paths that collide). A failure that names a file is recorded and the
	// rest is tried again without it.
	var packed *bundle.Packed
	for len(good) > 0 {
		var err error
		packed, err = bundle.Pack(root, good, lim)
		if err == nil {
			break
		}
		var be *bundle.Error
		if !errors.As(err, &be) {
			return nil, err
		}
		problems = append(problems, describeProblem(be))
		i := slices.Index(good, be.Path)
		if i < 0 {
			break
		}
		good = slices.Delete(good, i, i+1)
	}
	if len(problems) > 0 {
		return nil, withCode(ExitUsage, &BundleError{Problems: problems})
	}
	if packed != nil {
		b.packed, b.Digest, b.Files = packed, packed.Digest, packed.Manifest
	}
	return b, nil
}

func describeProblem(e *bundle.Error) string {
	if e.Path == "" {
		return e.Reason
	}
	return fmt.Sprintf("%s: %s", e.Path, e.Reason)
}

// Manifest returns the bundle's manifest in the API's shape.
func (b *Bundle) Manifest() gen.BundleManifest {
	var m gen.BundleManifest
	m.Files = make([]struct {
		Digest string `json:"digest"`
		Path   string `json:"path"`
		Size   int    `json:"size"`
	}, len(b.Files))
	for i, f := range b.Files {
		m.Files[i].Digest = f.Digest
		m.Files[i].Path = f.Path
		m.Files[i].Size = int(f.Size)
	}
	if b.Source != (model.BundleSource{}) {
		m.Source = &struct {
			Dirty    *bool   `json:"dirty,omitempty"`
			Remote   *string `json:"remote,omitempty"`
			Revision *string `json:"revision,omitempty"`
		}{Dirty: ptr(b.Source.Dirty)}
		if b.Source.Remote != "" {
			m.Source.Remote = ptr(b.Source.Remote)
		}
		if b.Source.Revision != "" {
			m.Source.Revision = ptr(b.Source.Revision)
		}
	}
	return m
}

// UploadParts splits missing, the content digests the server lacks, into the
// parts of one upload each: in order, each part holds as many as fit in
// maxBytes of file content, and a file larger than maxBytes is a part of its
// own. The server stores each file a part carries, so a bundle uploaded in
// several requests is as complete as one uploaded in one.
func (b *Bundle) UploadParts(missing []string, maxBytes int64) [][]string {
	size := make(map[string]int64, len(b.Files))
	for _, f := range b.Files {
		size[f.Digest] = f.Size
	}
	var parts [][]string
	var cur []string
	var total int64
	for _, d := range missing {
		if len(cur) > 0 && total+size[d] > maxBytes {
			parts = append(parts, cur)
			cur, total = nil, 0
		}
		cur = append(cur, d)
		total += size[d]
	}
	if len(cur) > 0 {
		parts = append(parts, cur)
	}
	return parts
}

// WriteUpload writes the upload body for PUT /v1/bundles/{digest}/content: the
// files whose content the server said it lacks.
func (b *Bundle) WriteUpload(w io.Writer, missing []string) error {
	have := make(map[string]bool, len(b.Files))
	for _, f := range b.Files {
		have[f.Digest] = true
	}
	for _, d := range missing {
		if !have[d] {
			return fmt.Errorf("the server asked for content %q, which is not in this bundle", d)
		}
	}
	return b.packed.WriteUpload(w, missing)
}

// Materialize writes the bundle's files under dir, which the local source check
// and unit discovery then read. Each file is checked against the manifest, so
// what is checked locally is what is uploaded.
func (b *Bundle) Materialize(dir string) error {
	src, err := os.OpenRoot(b.Root)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer dst.Close()
	for _, f := range b.Files {
		native := filepath.FromSlash(f.Path)
		data, err := src.ReadFile(native)
		if err != nil {
			return err
		}
		if bundle.ContentDigest(data) != f.Digest {
			return fmt.Errorf("%s changed while it was being bundled; run the command again", f.Path)
		}
		if d := filepath.Dir(native); d != "." {
			if err := dst.MkdirAll(d, 0o750); err != nil {
				return err
			}
		}
		if err := dst.WriteFile(native, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}
