package runner

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// allocated returns how many bytes f allocates.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// patternReader yields n bytes of a repeated pattern and then tail, without
// ever holding more than the pattern.
type patternReader struct {
	pattern []byte
	left    int64
	tail    io.Reader
	off     int
}

func (r *patternReader) Read(p []byte) (int, error) {
	if r.left <= 0 {
		return r.tail.Read(p)
	}
	n := 0
	for n < len(p) && r.left > 0 {
		c := copy(p[n:], r.pattern[r.off:])
		if int64(c) > r.left {
			c = int(r.left)
		}
		n += c
		r.left -= int64(c)
		r.off = (r.off + c) % len(r.pattern)
	}
	return n, nil
}

// An event-stream line of 256 MiB is read past, not held: the reader's
// memory stays bounded, the events around it still count, and the line is
// reported.
func TestOverlongEventLineIsDroppedWithBoundedMemory(t *testing.T) {
	const long = 256 << 20
	before := `{"type":"planned_change","change":{"resource":{"addr":"terraform_data.a"},"action":"create"}}` + "\n"
	after := "\n" + `{"type":"change_summary","changes":{"add":1,"change":0,"remove":0,"import":0}}` + "\n"
	var got []Progress
	e := &eventReader{emit: func(p Progress) { got = append(got, p) }}
	used := allocated(func() {
		e.read(io.MultiReader(strings.NewReader(before), &patternReader{
			pattern: []byte(`{"type":"diagnostic","diagnostic":{"severity":"error","summary":"xxxxxxxx`),
			left:    long,
			tail:    strings.NewReader(after),
		}))
	})
	if e.overlong != 1 {
		t.Fatalf("overlong = %d, want 1", e.overlong)
	}
	if used > 16<<20 {
		t.Fatalf("reading a %d MiB line allocated %d MiB; the limit is %d MiB a line", long>>20, used>>20, maxEventLine>>20)
	}
	if len(got) != 2 || got[0].Phase != PhasePlan || got[1].Phase != PhaseSummary {
		t.Fatalf("progress %+v, want the events before and after the long line", got)
	}
	if len(e.errors) != 0 {
		t.Fatalf("the over-long line's text was kept: %d errors", len(e.errors))
	}
}

// A line just under the limit is still an event.
func TestEventLineUnderTheLimitIsRead(t *testing.T) {
	pad := strings.Repeat("x", maxEventLine-200)
	line := `{"type":"planned_change","change":{"resource":{"addr":"terraform_data.a"},"action":"create"},"pad":"` + pad + `"}` + "\n"
	var got []Progress
	e := &eventReader{emit: func(p Progress) { got = append(got, p) }}
	e.read(strings.NewReader(line))
	if e.overlong != 0 || len(got) != 1 {
		t.Fatalf("overlong %d, progress %+v", e.overlong, got)
	}
}

// Error diagnostics are kept up to a total; the rest are dropped.
func TestEventErrorsAreBounded(t *testing.T) {
	var b strings.Builder
	for i := range 10000 {
		fmt.Fprintf(&b, `{"type":"diagnostic","diagnostic":{"severity":"error","summary":"error %d %s"}}`+"\n", i, strings.Repeat("y", 100))
	}
	e := &eventReader{emit: func(Progress) {}}
	e.read(strings.NewReader(b.String()))
	if e.errorBytes > maxEventErrors || len(e.errors) == 0 || len(e.errors) >= 10000 {
		t.Fatalf("kept %d errors, %d bytes", len(e.errors), e.errorBytes)
	}
}

// A plan whose event stream had an over-long line fails the unit, and the run
// still reports its end. The unit's text is the withheld line: the line's
// length is the plan's output, which can depend on a secret (failure.go).
func TestPlanWithOverlongEventLineFails(t *testing.T) {
	f := newFixture(t)
	f.proc.planEvents = `{"type":"version"}` + "\n" + strings.Repeat("z", maxEventLine+10) + "\n"
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusFailed {
		t.Fatalf("outcome %+v, want failed", got)
	}
	f.assertStatusLast(got)
	text := f.chunksOf(model.ChunkPlanText)
	if len(text) != 1 || text[0].Body != FailedText("app") {
		t.Fatalf("plan text %+v", text)
	}
}

// dirArchive streams a tar of n directory entries, built as it is read, so
// the test itself never holds the archive.
func dirArchive(t *testing.T, n int) io.Reader {
	t.Helper()
	return streamedDirs(t, n, func(i int) string { return fmt.Sprintf("d%07d/", i) })
}

// streamedDirs is dirArchive with each entry's name from name.
func streamedDirs(t *testing.T, n int, name func(i int) string) io.Reader {
	t.Helper()
	pr, pw := io.Pipe()
	// Unblocks the writer once the reader has given up.
	t.Cleanup(func() { _ = pr.Close() })
	go func() {
		zw, err := zstd.NewWriter(pw)
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		tw := tar.NewWriter(zw)
		for i := range n {
			if err := tw.WriteHeader(&tar.Header{Name: name(i), Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		_ = tw.Close()
		_ = zw.Close()
		_ = pw.Close()
	}()
	return pr
}

// A bundle of directories only is refused once it passes the entry limit,
// with a clear error, before it has made more than that many directories.
func TestBundleOfDirectoriesOnlyIsRefused(t *testing.T) {
	lim := BundleLimits{MaxFileBytes: 1 << 10, MaxTotalBytes: 1 << 20, MaxFiles: 100}
	dst := t.TempDir()
	r := dirArchive(t, 1_000_000)
	err := extractBundle(r, dst, lim)
	var be *bundleError
	if !errors.As(err, &be) || !strings.Contains(be.msg, "more than 100 entries") {
		t.Fatalf("err = %v, want the entry limit", err)
	}
	entries, rerr := os.ReadDir(dst)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(entries) > lim.MaxFiles {
		t.Fatalf("%d directories made, limit %d", len(entries), lim.MaxFiles)
	}
}

// Files and directories together count against the one limit.
func TestBundleEntriesCountFilesAndDirectories(t *testing.T) {
	hdrs := []tar.Header{
		{Name: "a/", Mode: 0o755, Typeflag: tar.TypeDir},
		{Name: "a/main.tf", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg},
		{Name: "b/", Mode: 0o755, Typeflag: tar.TypeDir},
	}
	data := rawBundle(t, hdrs, []string{"", "x", ""})
	if err := extractBundle(bytes.NewReader(data), t.TempDir(), BundleLimits{MaxFileBytes: 10, MaxTotalBytes: 10, MaxFiles: 2}); err == nil {
		t.Fatal("three entries passed a limit of two")
	}
	if err := extractBundle(bytes.NewReader(data), t.TempDir(), BundleLimits{MaxFileBytes: 10, MaxTotalBytes: 10, MaxFiles: 3}); err != nil {
		t.Fatalf("three entries with a limit of three: %v", err)
	}
	// The archive's own root entry is not an entry of the bundle.
	root := rawBundle(t, append([]tar.Header{{Name: "./", Mode: 0o755, Typeflag: tar.TypeDir}}, hdrs...), []string{"", "", "x", ""})
	if err := extractBundle(bytes.NewReader(root), t.TempDir(), BundleLimits{MaxFileBytes: 10, MaxTotalBytes: 10, MaxFiles: 3}); err != nil {
		t.Fatalf("root entry counted: %v", err)
	}
}

// The archive's own root entry is skipped once. A repeated one is counted
// against the entry limit like any other entry and refused, so an archive of
// root entries alone is not read to its end: here the reader stops long before
// the million entries the archive would stream.
func TestRepeatedBundleRootEntriesAreCountedAndRefused(t *testing.T) {
	lim := BundleLimits{MaxFileBytes: 1 << 10, MaxTotalBytes: 1 << 20, MaxFiles: 100}
	for _, root := range []string{"./", "."} {
		var read atomic.Int64
		r := streamedDirs(t, 1_000_000, func(int) string { read.Add(1); return root })
		err := extractBundle(r, t.TempDir(), lim)
		var be *bundleError
		if !errors.As(err, &be) || !strings.Contains(be.msg, "root directory more than once") {
			t.Fatalf("%q: err = %v, want the repeated root refused", root, err)
		}
		if n := read.Load(); n > 10_000 {
			t.Errorf("%q: %d root entries were produced before the bundle was refused", root, n)
		}
	}
	// Counted: with the limit already used up, the repeat is over the limit.
	hdrs := []tar.Header{
		{Name: "./", Mode: 0o755, Typeflag: tar.TypeDir},
		{Name: "main.tf", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg},
		{Name: "./", Mode: 0o755, Typeflag: tar.TypeDir},
	}
	err := extractBundle(bytes.NewReader(rawBundle(t, hdrs, []string{"", "x", ""})), t.TempDir(),
		BundleLimits{MaxFileBytes: 10, MaxTotalBytes: 10, MaxFiles: 1})
	var be *bundleError
	if !errors.As(err, &be) || !strings.Contains(be.msg, "more than 1 entries") {
		t.Fatalf("err = %v, want the repeated root counted against the entry limit", err)
	}
}
