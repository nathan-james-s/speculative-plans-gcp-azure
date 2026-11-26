package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

type entry struct {
	hdr  tar.Header
	data []byte
}

func reg(name, body string) entry {
	return entry{tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(body))}, []byte(body)}
}

func rawTar(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.hdr
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zst(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	return buf.Bytes()
}

func gz(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	return buf.Bytes()
}

func readAll(stream []byte, lim Limits) ([]File, error) {
	var out []File
	err := ReadTar(bytes.NewReader(stream), lim, func(f File) error { out = append(out, f); return nil })
	return out, err
}

func wantRule(t *testing.T, name string, err error, rule string) {
	t.Helper()
	var be *Error
	if !errors.As(err, &be) {
		t.Errorf("%s: err = %v, want bundle error with rule %s", name, err, rule)
		return
	}
	if be.Rule != rule {
		t.Errorf("%s: rule = %s (%v), want %s", name, be.Rule, be, rule)
	}
}

func TestReadTarAcceptsValidZstdAndGzip(t *testing.T) {
	raw := rawTar(t, reg("main.tf", "resource \"x\" \"y\" {}\n"), reg("env/dev/terragrunt.hcl", "include {}\n"))
	for name, stream := range map[string][]byte{"zstd": zst(t, raw), "gzip": gz(t, raw)} {
		files, err := readAll(stream, DefaultLimits())
		if err != nil || len(files) != 2 || files[1].Path != "env/dev/terragrunt.hcl" {
			t.Errorf("%s: files %v, err %v", name, files, err)
		}
	}
}

// Each server-side rule from data-model.md, attacked through a crafted tar stream.
func TestReadTarRejects(t *testing.T) {
	small := DefaultLimits()
	small.MaxBundleBytes = 100
	big := strings.Repeat("a", 60)
	cases := []struct {
		name  string
		lim   Limits
		items []entry
		rule  string
	}{
		{"symlink", DefaultLimits(), []entry{{tar.Header{Typeflag: tar.TypeSymlink, Name: "a.tf", Linkname: "/etc/passwd", Mode: 0o644}, nil}}, "symlink"},
		{"hard link", DefaultLimits(), []entry{reg("a.tf", "x"), {tar.Header{Typeflag: tar.TypeLink, Name: "b.tf", Linkname: "a.tf", Mode: 0o644}, nil}}, "symlink"},
		{"directory", DefaultLimits(), []entry{{tar.Header{Typeflag: tar.TypeDir, Name: "mod/", Mode: 0o755}, nil}}, "special_file"},
		{"fifo", DefaultLimits(), []entry{{tar.Header{Typeflag: tar.TypeFifo, Name: "a.tf", Mode: 0o644}, nil}}, "special_file"},
		{"char device", DefaultLimits(), []entry{{tar.Header{Typeflag: tar.TypeChar, Name: "a.tf", Mode: 0o644}, nil}}, "special_file"},
		{"executable", DefaultLimits(), []entry{{tar.Header{Typeflag: tar.TypeReg, Name: "a.tf", Mode: 0o755, Size: 1}, []byte("x")}}, "executable"},
		{"setuid", DefaultLimits(), []entry{{tar.Header{Typeflag: tar.TypeReg, Name: "a.tf", Mode: 0o4644, Size: 1}, []byte("x")}}, "special_file"},
		{"parent escape", DefaultLimits(), []entry{reg("../a.tf", "x")}, "path_escape"},
		{"nested escape", DefaultLimits(), []entry{reg("mod/../../a.tf", "x")}, "path_escape"},
		{"absolute", DefaultLimits(), []entry{reg("/etc/a.tf", "x")}, "path_escape"},
		{"unclean", DefaultLimits(), []entry{reg("mod//a.tf", "x")}, "path_escape"},
		{"dot segment", DefaultLimits(), []entry{reg("./a.tf", "x")}, "path_escape"},
		{"backslash", DefaultLimits(), []entry{reg(`mod\..\a.tf`, "x")}, "path"},
		{"git dir", DefaultLimits(), []entry{reg(".git/config.json", "{}")}, "path"},
		{"tool cache", DefaultLimits(), []entry{reg("u/.terragrunt-cache/x.tf", "x")}, "path"},
		{"not infrastructure", DefaultLimits(), []entry{reg("run.sh", "rm -rf /")}, "file_type"},
		{"extension only", DefaultLimits(), []entry{reg(".tf", "x")}, "file_type"},
		{"NUL byte", DefaultLimits(), []entry{reg("a.tf", "a\x00b")}, "binary"},
		{"invalid UTF-8", DefaultLimits(), []entry{reg("a.tf", "\xff\xfe")}, "binary"},
		{"file over limit", DefaultLimits(), []entry{reg("a.tf", strings.Repeat("a", 1<<20+1))}, "file_size"},
		{"total cap", small, []entry{reg("a.tf", big), reg("b.tf", big)}, "bundle_size"},
		{"duplicate", DefaultLimits(), []entry{reg("a.tf", "x"), reg("a.tf", "y")}, "duplicate"},
	}
	for _, tc := range cases {
		_, err := readAll(zst(t, rawTar(t, tc.items...)), tc.lim)
		wantRule(t, tc.name, err, tc.rule)
	}
}

func TestReadTarRejectsBadStreams(t *testing.T) {
	raw := rawTar(t, reg("a.tf", "x"))
	_, err := readAll(raw, DefaultLimits())
	wantRule(t, "uncompressed", err, "format")
	_, err = readAll(nil, DefaultLimits())
	wantRule(t, "empty", err, "format")
	z := zst(t, raw)
	_, err = readAll(z[:len(z)/2], DefaultLimits())
	if err == nil {
		t.Error("truncated stream accepted")
	}
}

// Highly compressible content is refused once it passes the ratio floor, even when
// every file is within the per-file limit.
func TestReadTarRejectsCompressionBomb(t *testing.T) {
	one := strings.Repeat("a", 1<<20)
	var items []entry
	for i := range 8 {
		items = append(items, reg(string(rune('a'+i))+".tf", one))
	}
	stream := zst(t, rawTar(t, items...))
	if len(stream) > 64<<10 {
		t.Fatalf("test stream is not a bomb: %d bytes", len(stream))
	}
	_, err := readAll(stream, DefaultLimits())
	wantRule(t, "bomb", err, "compression_ratio")
}

func TestValidateManifest(t *testing.T) {
	d := ContentDigest([]byte("x"))
	ok := []model.ManifestEntry{{Path: "a.tf", Size: 1, Digest: d}, {Path: "mod/b.tf", Size: 1, Digest: d}}
	if err := ValidateManifest(ok, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	lim := DefaultLimits()
	lim.MaxFiles = 1
	cases := map[string]struct {
		m    []model.ManifestEntry
		lim  Limits
		rule string
	}{
		"empty":           {nil, DefaultLimits(), "manifest"},
		"too many":        {ok, lim, "file_count"},
		"bad digest":      {[]model.ManifestEntry{{Path: "a.tf", Size: 1, Digest: "ABC"}}, DefaultLimits(), "digest"},
		"upper hex":       {[]model.ManifestEntry{{Path: "a.tf", Size: 1, Digest: strings.ToUpper(d)}}, DefaultLimits(), "digest"},
		"negative size":   {[]model.ManifestEntry{{Path: "a.tf", Size: -1, Digest: d}}, DefaultLimits(), "file_size"},
		"oversize":        {[]model.ManifestEntry{{Path: "a.tf", Size: 2 << 20, Digest: d}}, DefaultLimits(), "file_size"},
		"case duplicate":  {[]model.ManifestEntry{{Path: "A.tf", Size: 1, Digest: d}, {Path: "a.tf", Size: 1, Digest: d}}, DefaultLimits(), "duplicate"},
		"file and dir":    {[]model.ManifestEntry{{Path: "m.tf", Size: 1, Digest: d}, {Path: "m.tf/x.tf", Size: 1, Digest: d}}, DefaultLimits(), "path"},
		"escape":          {[]model.ManifestEntry{{Path: "../a.tf", Size: 1, Digest: d}}, DefaultLimits(), "path_escape"},
		"total over cap":  {[]model.ManifestEntry{{Path: "a.tf", Size: 1 << 20, Digest: d}, {Path: "b.tf", Size: 1 << 20, Digest: d}}, Limits{MaxFileBytes: 1 << 20, MaxBundleBytes: 1 << 20, MaxFiles: 10, MaxRatio: 100}, "bundle_size"},
		"disallowed type": {[]model.ManifestEntry{{Path: "a.exe", Size: 1, Digest: d}}, DefaultLimits(), "file_type"},
	}
	for name, tc := range cases {
		wantRule(t, name, ValidateManifest(tc.m, tc.lim), tc.rule)
	}
}

func TestDigestIsOrderIndependentAndUnambiguous(t *testing.T) {
	a := model.ManifestEntry{Path: "a.tf", Size: 1, Digest: ContentDigest([]byte("1"))}
	b := model.ManifestEntry{Path: "b.tf", Size: 1, Digest: ContentDigest([]byte("2"))}
	if Digest([]model.ManifestEntry{a, b}) != Digest([]model.ManifestEntry{b, a}) {
		t.Error("digest depends on manifest order")
	}
	c := b
	c.Size = 2
	if Digest([]model.ManifestEntry{a, b}) == Digest([]model.ManifestEntry{a, c}) {
		t.Error("digest ignores size")
	}
	if !ValidDigest(Digest([]model.ManifestEntry{a})) {
		t.Error("bundle digest is not a valid digest")
	}
}

func TestPackRejectsLocalProblems(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string, mode os.FileMode) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("main.tf", "x", 0o644)
	write("run.tf", "x", 0o755)
	write("bin.tf", "\x00", 0o644)
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link.tf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "d.tf"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, rule := range map[string]string{"run.tf": "executable", "bin.tf": "binary", "link.tf": "symlink", "d.tf": "special_file", "../x.tf": "path_escape"} {
		_, err := Pack(dir, []string{"main.tf", name}, DefaultLimits())
		wantRule(t, name, err, rule)
	}
	if _, err := Pack(dir, []string{"missing.tf"}, DefaultLimits()); err == nil {
		t.Error("missing file accepted")
	}
}

func TestPackUploadExtractRoundTrip(t *testing.T) {
	src := t.TempDir()
	files := map[string]string{"main.tf": "a\n", "mod/x.tf": "a\n", "env/dev/terragrunt.hcl": "b\n"}
	var paths []string
	for name, body := range files {
		p := filepath.Join(src, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, name)
	}
	p, err := Pack(src, paths, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if p.Digest != Digest(p.Manifest) || len(p.Manifest) != 3 {
		t.Fatalf("packed %+v", p)
	}
	// "main.tf" and "mod/x.tf" share content, so one copy is uploaded.
	var up bytes.Buffer
	if err := p.WriteUpload(&up, []string{ContentDigest([]byte("a\n"))}); err != nil {
		t.Fatal(err)
	}
	got, err := readAll(up.Bytes(), DefaultLimits())
	if err != nil || len(got) != 1 {
		t.Fatalf("upload holds %v, %v", got, err)
	}

	var all []File
	for _, e := range p.Manifest {
		all = append(all, File{Path: e.Path, Data: []byte(files[e.Path])})
	}
	var run bytes.Buffer
	if err := WriteTar(&run, all); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	m, err := Extract(bytes.NewReader(run.Bytes()), dst, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if Digest(m) != p.Digest {
		t.Error("extracted manifest differs from the packed one")
	}
	info, err := os.Stat(filepath.Join(dst, "env", "dev", "terragrunt.hcl"))
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("extracted file: %v %v", info, err)
	}
}

func TestProblemCarriesFinding(t *testing.T) {
	err := Problem(fail("a.tf", "binary", "binary content is not accepted"))
	var p *apierr.Problem
	if !errors.As(err, &p) || p.Check != apierr.CheckBundleValidation || len(p.Findings) != 1 || p.Findings[0].File != "a.tf" {
		t.Errorf("Problem() = %#v", err)
	}
	other := errors.New("boom")
	if !errors.Is(Problem(other), other) {
		t.Error("non-validation errors must pass through")
	}
}

// The dependency lock file pins providers, so it travels in the bundle at any depth.
// OpenTofu's working directory, whose name it shares a prefix with, never does.
func TestLockFileAcceptedAndTerraformDirRefused(t *testing.T) {
	lim := DefaultLimits()
	dir := t.TempDir()
	files := map[string]string{
		".terraform.lock.hcl":              "# root lock\n",
		"live/app/.terraform.lock.hcl":     "# unit lock\n",
		"live/app/main.tf":                 "terraform {}\n",
		"live/app/.terraform/modules/m.tf": "cache\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	locks := []string{".terraform.lock.hcl", "live/app/.terraform.lock.hcl", "live/app/main.tf"}
	p, err := Pack(dir, locks, lim)
	if err != nil {
		t.Fatalf("Pack with lock files: %v", err)
	}
	if err := ValidateManifest(p.Manifest, lim); err != nil {
		t.Fatalf("ValidateManifest: %v", err)
	}
	var missing []string
	for _, e := range p.Manifest {
		missing = append(missing, e.Digest)
	}
	var upload bytes.Buffer
	if err := p.WriteUpload(&upload, missing); err != nil {
		t.Fatal(err)
	}
	got, err := readAll(upload.Bytes(), lim)
	if err != nil || len(got) != len(locks) {
		t.Fatalf("upload validation: %d files, %v", len(got), err)
	}
	out := t.TempDir()
	m, err := Extract(bytes.NewReader(upload.Bytes()), out, lim)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if Digest(m) != p.Digest {
		t.Errorf("extracted manifest digest %s, want %s", Digest(m), p.Digest)
	}
	data, err := os.ReadFile(filepath.Join(out, "live", "app", ".terraform.lock.hcl")) //nolint:gosec // a path inside the test's own directory
	if err != nil || string(data) != "# unit lock\n" {
		t.Errorf("extracted lock file = %q, %v", data, err)
	}

	for _, bad := range []string{
		".terraform/modules/m.tf",
		"live/app/.terraform/modules/m.tf",
		"live/app/.terraform/.terraform.lock.hcl",
		".terraform/terraform.tfstate.json",
	} {
		wantRule(t, "ValidatePath "+bad, ValidatePath(bad), "path")
		_, err := readAll(zst(t, rawTar(t, reg(bad, "x"))), lim)
		wantRule(t, "ReadTar "+bad, err, "path")
		_, err = Extract(bytes.NewReader(zst(t, rawTar(t, reg(bad, "x")))), t.TempDir(), lim)
		wantRule(t, "Extract "+bad, err, "path")
		wantRule(t, "ValidateManifest "+bad, ValidateManifest([]model.ManifestEntry{{Path: bad, Size: 1, Digest: ContentDigest([]byte("x"))}}, lim), "path")
	}
	_, err = Pack(dir, []string{"live/app/.terraform/modules/m.tf"}, lim)
	wantRule(t, "Pack .terraform", err, "path")
}
