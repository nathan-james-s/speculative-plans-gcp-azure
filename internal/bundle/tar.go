package bundle

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// tarOverhead bounds the tar headers and padding allowed per file on top of content.
const tarOverhead = 2048

// zstdMaxWindow bounds decoder memory whatever the frame header claims.
const zstdMaxWindow = 8 << 20

// File is one file read from a tar stream.
type File struct {
	Path string
	Data []byte
}

// ReadTar decompresses r (zstd or gzip, detected from the magic bytes) and calls fn
// for each file in order. It validates every entry as it goes and stops at the first
// failure: only regular files, no executable bits, a valid path, allowed type, text
// content within the file limit, no repeated path, the total cap, and the
// compression ratio. fn may reject a file by returning an error.
func ReadTar(r io.Reader, lim Limits, fn func(File) error) error {
	counted := &countingReader{r: r}
	br := bufio.NewReader(counted)
	magic, err := br.Peek(4)
	if err != nil {
		return fail("", "format", "upload is empty or truncated")
	}
	maxOut := lim.MaxBundleBytes + int64(lim.MaxFiles+2)*tarOverhead
	var dec io.Reader
	switch {
	case bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(br, zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(zstdMaxWindow), zstd.WithDecoderMaxMemory(uint64(maxOut))) //nolint:gosec // maxOut is positive
		if err != nil {
			return fail("", "format", "invalid zstd stream")
		}
		defer zr.Close()
		dec = zr
	case magic[0] == 0x1f && magic[1] == 0x8b:
		gr, err := gzip.NewReader(br)
		if err != nil {
			return fail("", "format", "invalid gzip stream")
		}
		defer gr.Close()
		gr.Multistream(false)
		dec = gr
	default:
		return fail("", "format", "upload must be a zstd or gzip compressed tar stream")
	}

	out := &ratioReader{r: dec, in: counted, lim: lim, max: maxOut}
	tr := tar.NewReader(out)
	seen := map[string]bool{}
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out.err()
		}
		if err != nil {
			if e := out.err(); e != nil {
				return e
			}
			return fail("", "format", "invalid tar stream")
		}
		p := hdr.Name
		switch hdr.Typeflag {
		case tar.TypeReg:
		case tar.TypeSymlink, tar.TypeLink:
			return fail(p, "symlink", "symbolic and hard links are not accepted")
		case tar.TypeDir:
			return fail(p, "special_file", "directory entries are not accepted; send files only")
		default:
			return fail(p, "special_file", "only regular files are accepted")
		}
		if err := ValidatePath(p); err != nil {
			return err
		}
		if hdr.Mode&0o111 != 0 {
			return fail(p, "executable", "executable files are not accepted")
		}
		if hdr.Mode&^0o777 != 0 {
			return fail(p, "special_file", "setuid, setgid, and sticky bits are not accepted")
		}
		if seen[p] {
			return fail(p, "duplicate", "file appears more than once in the upload")
		}
		seen[p] = true
		if len(seen) > lim.MaxFiles {
			return fail("", "file_count", "upload has more than %d files", lim.MaxFiles)
		}
		if hdr.Size < 0 || hdr.Size > lim.MaxFileBytes {
			return fail(p, "file_size", "file is %d bytes; the limit is %d", hdr.Size, lim.MaxFileBytes)
		}
		total += hdr.Size
		if total > lim.MaxBundleBytes {
			return fail("", "bundle_size", "bundle exceeds %d bytes", lim.MaxBundleBytes)
		}
		data, err := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
		if err != nil || int64(len(data)) != hdr.Size {
			if e := out.err(); e != nil {
				return e
			}
			return fail(p, "format", "file content is truncated")
		}
		if err := ValidateContent(p, data, lim); err != nil {
			return err
		}
		if err := fn(File{Path: p, Data: data}); err != nil {
			return err
		}
	}
}

// WriteTar writes files as a zstd-compressed tar stream with mode 0644 and a fixed
// time, so the same files always produce the same bytes.
func WriteTar(w io.Writer, files []File) error {
	zw, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	for _, f := range files {
		hdr := &tar.Header{
			Typeflag: tar.TypeReg, Name: f.Path, Mode: 0o644, Size: int64(len(f.Data)),
			ModTime: time.Unix(0, 0), Format: tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

// Extract reads a bundle stream into dir, which must exist and be empty, and returns
// the manifest of what it wrote. Every file is validated as by ReadTar and written
// with mode 0644; directories are created 0755. Nothing is written outside dir.
func Extract(r io.Reader, dir string, lim Limits) ([]model.ManifestEntry, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var m []model.ManifestEntry
	err = ReadTar(r, lim, func(f File) error {
		if d := filepath.Dir(filepath.FromSlash(f.Path)); d != "." {
			if err := root.MkdirAll(d, 0o755); err != nil {
				return fmt.Errorf("creating %s: %w", d, err)
			}
		}
		out, err := root.OpenFile(filepath.FromSlash(f.Path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return fmt.Errorf("creating %s: %w", f.Path, err)
		}
		if _, err := out.Write(f.Data); err != nil {
			_ = out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		m = append(m, model.ManifestEntry{Path: f.Path, Size: int64(len(f.Data)), Digest: ContentDigest(f.Data)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return Canonical(m), nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// ratioReader stops decompression that produces too much output in total or for
// the compressed input consumed so far.
type ratioReader struct {
	r    io.Reader
	in   *countingReader
	lim  Limits
	max  int64
	n    int64
	fail *Error
}

func (z *ratioReader) Read(p []byte) (int, error) {
	if z.fail != nil {
		return 0, z.fail
	}
	if rem := z.max - z.n + 1; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := z.r.Read(p)
	z.n += int64(n)
	switch {
	case z.n > z.max:
		z.fail = fail("", "bundle_size", "decompressed upload exceeds %d bytes", z.max)
	case z.n > ratioFloor && z.n > z.lim.MaxRatio*max(z.in.n, 1):
		z.fail = fail("", "compression_ratio", "compression ratio exceeds %d:1", z.lim.MaxRatio)
	}
	if z.fail != nil {
		return n, z.fail
	}
	return n, err
}

func (z *ratioReader) err() error {
	if z.fail != nil {
		return z.fail
	}
	return nil
}
