package bundle

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Packed is a bundle built from a working tree.
type Packed struct {
	Digest   string
	Manifest []model.ManifestEntry
	files    map[string][]byte // by manifest path
}

// Pack reads the named files under root and builds a bundle. paths are relative to
// root with forward slashes; choosing them (ignore rules, infrastructure types,
// excluding caches) is the caller's job. Pack fails, naming the file, on anything the
// server would reject: a symlink or special file, an executable bit, a path escape, a
// binary or oversized file, or a bundle over the total cap. Nothing is dropped
// silently.
func Pack(root string, paths []string, lim Limits) (*Packed, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	p := &Packed{files: make(map[string][]byte, len(paths))}
	for _, rel := range paths {
		if err := ValidatePath(rel); err != nil {
			return nil, err
		}
		native := filepath.FromSlash(rel)
		info, err := r.Lstat(native)
		if err != nil {
			return nil, fmt.Errorf("bundle: %s: %w", rel, err)
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			return nil, fail(rel, "symlink", "symbolic links are not accepted")
		case !info.Mode().IsRegular():
			return nil, fail(rel, "special_file", "only regular files are accepted")
		case info.Mode().Perm()&0o111 != 0:
			return nil, fail(rel, "executable", "executable files are not accepted; clear the executable bit")
		case info.Size() > lim.MaxFileBytes:
			return nil, fail(rel, "file_size", "file is %d bytes; the limit is %d", info.Size(), lim.MaxFileBytes)
		}
		f, err := r.Open(native)
		if err != nil {
			return nil, fmt.Errorf("bundle: %s: %w", rel, err)
		}
		data, err := io.ReadAll(io.LimitReader(f, lim.MaxFileBytes+1))
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("bundle: %s: %w", rel, err)
		}
		if err := ValidateContent(rel, data, lim); err != nil {
			return nil, err
		}
		p.files[rel] = data
		p.Manifest = append(p.Manifest, model.ManifestEntry{Path: rel, Size: int64(len(data)), Digest: ContentDigest(data)})
	}
	p.Manifest = Canonical(p.Manifest)
	if err := ValidateManifest(p.Manifest, lim); err != nil {
		return nil, err
	}
	p.Digest = Digest(p.Manifest)
	return p, nil
}

// WriteUpload writes the upload stream for the files whose content digest is in
// missing, the list the API returned from POST /v1/bundles.
func (p *Packed) WriteUpload(w io.Writer, missing []string) error {
	want := make(map[string]bool, len(missing))
	for _, d := range missing {
		want[d] = true
	}
	var files []File
	for _, e := range p.Manifest {
		if want[e.Digest] {
			files = append(files, File{Path: e.Path, Data: p.files[e.Path]})
			delete(want, e.Digest) // one copy of each content is enough
		}
	}
	return WriteTar(w, files)
}
