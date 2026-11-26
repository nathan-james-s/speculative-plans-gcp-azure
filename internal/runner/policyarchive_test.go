package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const testArchiveKey = "policy/plan-policy.tar.gz"

// tarEntry is one entry of a test policy archive.
type tarEntry struct {
	name     string
	body     string
	typeflag byte // default: a regular file
	link     string
	size     int64 // when set, the header's size instead of len(body)
	mode     int64
}

// tarGz builds a gzip-compressed tar from entries, in order.
func tarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typeflag, Linkname: e.link, Mode: 0o644, Format: tar.FormatPAX}
		if e.mode != 0 {
			h.Mode = e.mode
		}
		switch e.typeflag {
		case 0:
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(e.body))
			if e.size != 0 {
				h.Size = e.size
			}
		case tar.TypeDir:
			h.Mode = 0o755
		case tar.TypeXGlobalHeader:
			// What `git archive` writes first: the commit, in a pax comment.
			h = &tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "0123456789abcdef"}}
		}
		must(t, tw.WriteHeader(h))
		if h.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	must(t, tw.Close())
	must(t, zw.Close())
	return buf.Bytes()
}

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// denyRego is a policy that denies every terraform_data change.
const denyRego = `package main

deny contains msg if {
	some rc in input.resource_changes
	rc.type == "terraform_data"
	msg := sprintf("%s: terraform_data is not allowed here", [rc.address])
}
`

func goodArchive(t *testing.T) []byte {
	t.Helper()
	return tarGz(t,
		tarEntry{name: "pax_global_header", typeflag: tar.TypeXGlobalHeader},
		tarEntry{name: "./", typeflag: tar.TypeDir},
		tarEntry{name: "./rules/", typeflag: tar.TypeDir},
		tarEntry{name: "./rules/deny.rego", body: denyRego, mode: 0o755},
		tarEntry{name: "./rules/deny_test.rego", body: "package main\n"},
	)
}

func TestLoadPolicyArchiveSettings(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	if a, err := loadPolicyArchive("", ""); a != nil || err != nil {
		t.Fatalf("none: %+v, %v", a, err)
	}
	a, err := loadPolicyArchive(testArchiveKey, sum)
	if err != nil || a == nil || a.Key != testArchiveKey || a.SHA256 != sum {
		t.Fatalf("both: %+v, %v", a, err)
	}
	for name, kv := range map[string][2]string{
		"key only":          {testArchiveKey, ""},
		"digest only":       {"", sum},
		"workspace prefix":  {"ws/team-a/plan.tar.gz", sum},
		"uploads prefix":    {"content/plan.tar.gz", sum},
		"escape":            {"policy/../ws/team-a/x.tar.gz", sum},
		"nested":            {"policy/a/b.tar.gz", sum},
		"quote":             {"policy/x'.tar.gz", sum},
		"not tar.gz":        {"policy/plan.zip", sum},
		"short digest":      {testArchiveKey, "abcd"},
		"uppercase digest":  {testArchiveKey, strings.ToUpper(sum)},
		"non-hex digest":    {testArchiveKey, strings.Repeat("zz", 32)},
		"digest with space": {testArchiveKey, sum[:63] + " "},
	} {
		if a, err := loadPolicyArchive(kv[0], kv[1]); err == nil {
			t.Errorf("%s: accepted %+v", name, a)
		}
	}

	env := map[string]string{
		"SPECPLAN_STATE_LOCATIONS":            `[{"cloud":"gcp","backend":"gcs","bucket":"b","workspace":"w"}]`,
		"SPECPLAN_PLAN_POLICY_ARCHIVE":        testArchiveKey,
		"SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256": sum,
	}
	s, err := LoadSettings(func(k string) string { return env[k] })
	if err != nil || s.PolicyArchive == nil || *s.PolicyArchive != (PolicyArchive{Key: testArchiveKey, SHA256: sum}) {
		t.Fatalf("LoadSettings: %+v, %v", s.PolicyArchive, err)
	}
	cfg, _ := Production(iface.Host{}, s, model.ApprovedCatalog{}, "w", testRunID, t.TempDir(), nil, nil)
	if cfg.PolicyArchive == nil || cfg.PolicyArchive.Key != testArchiveKey {
		t.Fatalf("Production dropped the archive: %+v", cfg.PolicyArchive)
	}
	delete(env, "SPECPLAN_PLAN_POLICY_ARCHIVE_SHA256")
	if _, err := LoadSettings(func(k string) string { return env[k] }); err == nil {
		t.Fatal("LoadSettings accepted an archive without its digest")
	}
	delete(env, "SPECPLAN_PLAN_POLICY_ARCHIVE")
	if s, err := LoadSettings(func(k string) string { return env[k] }); err != nil || s.PolicyArchive != nil {
		t.Fatalf("no archive: %+v, %v", s.PolicyArchive, err)
	}
}

func TestUnpackPolicyArchive(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "policy")
	must(t, unpackPolicyArchive(bytes.NewReader(goodArchive(t)), dst, DefaultBundleLimits))
	got, err := os.ReadFile(filepath.Join(dst, "rules", "deny.rego")) // #nosec G304 -- the test's own directory
	if err != nil || string(got) != denyRego {
		t.Fatalf("deny.rego: %q, %v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dst, "rules", "deny.rego"))
	must(t, err)
	if fi.Mode().Perm()&0o111 != 0 || fi.Mode().Perm()&0o004 == 0 {
		t.Errorf("deny.rego mode %v: want readable by others, never executable", fi.Mode().Perm())
	}
	if err := policyDirProblem(dst); err != nil {
		t.Fatalf("unpacked policy: %v", err)
	}
	// An existing destination is never reused.
	if err := unpackPolicyArchive(bytes.NewReader(goodArchive(t)), dst, DefaultBundleLimits); err == nil {
		t.Fatal("unpacked into an existing directory")
	}
}

// The archive the roots' offline tests upload, made with tar and gzip as the
// operations guide says, is one the runner accepts.
func TestRootTestArchivesAreAccepted(t *testing.T) {
	for _, root := range []string{"azure", "gcp"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "deploy", root, "tests", "fixtures", "plan-policy.tar.gz")) // #nosec G304 -- a fixture in the repository
		must(t, err)
		dst := filepath.Join(t.TempDir(), "policy")
		must(t, unpackPolicyArchive(bytes.NewReader(b), dst, DefaultBundleLimits))
		if err := policyDirProblem(dst); err != nil {
			t.Fatalf("deploy/%s test archive: %v", root, err)
		}
	}
}

// Every archive the bundle rules would refuse is refused, and nothing is
// written outside the destination.
func TestUnpackPolicyArchiveRefusals(t *testing.T) {
	small := BundleLimits{MaxFileBytes: 64, MaxTotalBytes: 100, MaxFiles: 3}
	rego := func(name string) tarEntry { return tarEntry{name: name, body: "package main\n"} }
	cases := map[string][]byte{
		"parent escape":     tarGz(t, rego("../escape.rego")),
		"nested escape":     tarGz(t, rego("rules/../../escape.rego")),
		"absolute":          tarGz(t, rego("/tmp/escape.rego")),
		"backslash":         tarGz(t, rego(`rules\..\escape.rego`)),
		"symlink":           tarGz(t, tarEntry{name: "link.rego", typeflag: tar.TypeSymlink, link: "/etc/passwd"}),
		"symlink dir":       tarGz(t, tarEntry{name: "rules", typeflag: tar.TypeSymlink, link: ".."}, rego("rules/x.rego")),
		"hard link":         tarGz(t, rego("a.rego"), tarEntry{name: "b.rego", typeflag: tar.TypeLink, link: "a.rego"}),
		"fifo":              tarGz(t, tarEntry{name: "p.rego", typeflag: tar.TypeFifo}),
		"not rego":          tarGz(t, rego("a.rego"), tarEntry{name: "run.sh", body: "#!/bin/sh\n"}),
		"duplicate":         tarGz(t, rego("a.rego"), rego("./a.rego")),
		"file too large":    tarGz(t, tarEntry{name: "big.rego", body: strings.Repeat("#", 65)}),
		"total too large":   tarGz(t, tarEntry{name: "a.rego", body: strings.Repeat("#", 60)}, tarEntry{name: "b.rego", body: strings.Repeat("#", 60)}),
		"too many entries":  tarGz(t, rego("a.rego"), tarEntry{name: "d1/", typeflag: tar.TypeDir}, tarEntry{name: "d2/", typeflag: tar.TypeDir}, tarEntry{name: "d3/", typeflag: tar.TypeDir}),
		"repeated root":     tarGz(t, tarEntry{name: "./", typeflag: tar.TypeDir}, rego("a.rego"), tarEntry{name: "./", typeflag: tar.TypeDir}),
		"only roots":        tarGz(t, tarEntry{name: "./", typeflag: tar.TypeDir}, tarEntry{name: ".", typeflag: tar.TypeDir}),
		"git directory":     tarGz(t, rego(".git/hooks.rego")),
		"control character": tarGz(t, rego("a\x01.rego")),
		"not gzip":          []byte("package main\n"),
		"gzip, not tar":     gz(t, []byte(strings.Repeat("not a tar archive ", 64))),
		"truncated":         goodArchive(t)[:40],
	}
	for name, archive := range cases {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dst := filepath.Join(base, "policy")
			err := unpackPolicyArchive(bytes.NewReader(archive), dst, small)
			if err == nil {
				t.Fatal("accepted")
			}
			if name != "not gzip" && !errors.Is(err, errArchiveInvalid) {
				t.Fatalf("err = %v, want an unusable archive", err)
			}
			if _, err := os.Lstat(filepath.Join(base, "escape.rego")); err == nil {
				t.Fatal("a file was written outside the destination")
			}
		})
	}
}

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	must(t, zw.Close())
	return buf.Bytes()
}

// failingBlobs fails every Get with an error other than not-found.
type failingBlobs struct{ iface.BlobStore }

func (failingBlobs) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("403 this request is not authorized")
}

func TestFetchPolicyArchive(t *testing.T) {
	ctx := context.Background()
	good := goodArchive(t)
	put := func(b []byte) *memory.BlobStore {
		s := memory.NewBlobStore()
		must(t, s.Put(ctx, testArchiveKey, bytes.NewReader(b), false))
		return s
	}
	lim := policyArchiveLimits{MaxArchiveBytes: 4096, BundleLimits: DefaultBundleLimits}
	ok := PolicyArchive{Key: testArchiveKey, SHA256: digest(good)}

	if err := fetchPolicyArchive(ctx, put(good), ok, filepath.Join(t.TempDir(), "p"), lim); err != nil {
		t.Fatalf("matching digest: %v", err)
	}

	noise := make([]byte, 8192)
	_, _ = rand.Read(noise)
	for _, tc := range []struct {
		name  string
		blobs iface.BlobStore
		a     PolicyArchive
		want  error
	}{
		{"missing", memory.NewBlobStore(), ok, errArchiveMissing},
		{"unreadable", failingBlobs{memory.NewBlobStore()}, ok, errArchiveUnreadable},
		{"digest mismatch", put(good), PolicyArchive{Key: testArchiveKey, SHA256: digest([]byte("other"))}, errArchiveDigest},
		{"replaced after deploy", put(tarGz(t, tarEntry{name: "allow.rego", body: "package main\n"})), ok, errArchiveDigest},
		{"compressed size over the cap", put(noise), PolicyArchive{Key: testArchiveKey, SHA256: digest(noise)}, errArchiveTooLarge},
		{"bad key", put(good), PolicyArchive{Key: "ws/team-a/x.tar.gz", SHA256: digest(good)}, errArchiveConfig},
		{"matching digest, unusable archive", put([]byte("plain")), PolicyArchive{Key: testArchiveKey, SHA256: digest([]byte("plain"))}, errArchiveInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "p")
			err := fetchPolicyArchive(ctx, tc.blobs, tc.a, dst, lim)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !errors.Is(tc.want, errArchiveInvalid) {
				// Verified before unpacking: nothing is written.
				if _, err := os.Stat(dst); err == nil {
					t.Fatal("the archive was unpacked before it was verified")
				}
			}
		})
	}
}

// archiveStates are the policy archives the policy step must refuse, each
// put in a fixture's blob store under the configured key (or not at all) with
// the digest the deployment configured.
func archiveStates(t *testing.T) map[string]func(f *fixture) {
	t.Helper()
	good := goodArchive(t)
	put := func(f *fixture, b []byte) {
		must(t, f.blobs.Put(context.Background(), testArchiveKey, bytes.NewReader(b), false))
	}
	set := func(f *fixture, digestOf []byte) {
		f.cfg.PolicyArchive = &PolicyArchive{Key: testArchiveKey, SHA256: digest(digestOf)}
	}
	oversized := tarGz(t, tarEntry{name: "big.rego", body: "package main\n" + strings.Repeat("#", int(DefaultBundleLimits.MaxFileBytes))})
	escape := tarGz(t, tarEntry{name: "../../escape.rego", body: denyRego})
	empty := tarGz(t, tarEntry{name: "rules/", typeflag: tar.TypeDir}, tarEntry{name: "rules/only_test.rego", body: "package main\n"})
	return map[string]func(f *fixture){
		"mismatch":  func(f *fixture) { put(f, good); set(f, []byte("another archive")) },
		"missing":   func(f *fixture) { set(f, good) },
		"oversized": func(f *fixture) { put(f, oversized); set(f, oversized) },
		"escape":    func(f *fixture) { put(f, escape); set(f, escape) },
		"no policy": func(f *fixture) { put(f, empty); set(f, empty) },
	}
}

// With a matching archive, conftest evaluates the unpacked archive, not the
// policy directory, and its result is the run's.
func TestPolicyArchiveMatchIsEvaluated(t *testing.T) {
	for _, blocking := range []bool{true, false} {
		f := newFixture(t)
		good := goodArchive(t)
		must(t, f.blobs.Put(context.Background(), testArchiveKey, bytes.NewReader(good), false))
		// The directory would fail a blocking run: the archive replaces it.
		f.cfg.PolicyDir = filepath.Join(t.TempDir(), "no-such-dir")
		f.cfg.PolicyArchive = &PolicyArchive{Key: testArchiveKey, SHA256: digest(good)}
		f.cfg.PolicyBlocking = blocking
		f.proc.policyOut = `[{"filename":"-","namespace":"main","failures":[{"msg":"terraform_data.db: terraform_data is not allowed here"}]}]`
		var conftestPolicy string
		f.proc.before = func(_ context.Context, c Cmd) {
			if strings.Contains(c.Path, "conftest") {
				if i := slices.Index(c.Args, "--policy"); i >= 0 {
					conftestPolicy = c.Args[i+1]
					if _, err := os.Stat(filepath.Join(conftestPolicy, "rules", "deny.rego")); err != nil {
						t.Errorf("the archive is not unpacked where conftest reads: %v", err)
					}
				}
			}
		}
		got, err := f.run()
		if err != nil {
			t.Fatal(err)
		}
		want := model.StatusSucceeded
		if blocking {
			want = model.StatusDenied
		}
		if got.Status != want || got.PolicyResult != PolicyFail {
			t.Fatalf("blocking=%v: outcome %+v, want %s with policy fail", blocking, got, want)
		}
		if conftestPolicy != filepath.Join(f.cfg.WorkDir, "policy") {
			t.Fatalf("conftest read policy %q, want the unpacked archive", conftestPolicy)
		}
		f.assertStatusLast(got)
	}
}

// A mismatched, missing, oversized, escaping, or empty archive fails the run
// with blocking on, before anything runs; with blocking off the run goes on and
// says the policy was skipped, as for an unusable policy directory.
func TestPolicyArchiveStates(t *testing.T) {
	for name, setup := range archiveStates(t) {
		t.Run(name+"/blocking", func(t *testing.T) {
			f := newFixture(t)
			setup(f)
			f.cfg.PolicyBlocking = true
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusFailed || got.ExitCode == nil || *got.ExitCode != model.ExitError {
				t.Fatalf("outcome %+v, want failed", got)
			}
			f.assertStatusLast(got)
			if f.proc.count() != 0 {
				t.Fatalf("a tool ran: %v", f.tr.all())
			}
			notes := f.chunksOf(model.ChunkPlanText)
			if len(notes) != 1 || !strings.Contains(notes[0].Body, "configured to block, but its archive") {
				t.Fatalf("note %+v", notes)
			}
			assertNothingEscaped(t, f)
		})
		t.Run(name+"/advisory", func(t *testing.T) {
			f := newFixture(t)
			var logs bytes.Buffer
			f.log = slog.New(slog.NewJSONHandler(&logs, nil))
			setup(f)
			f.cfg.PolicyBlocking = false
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusSucceeded || got.PolicyResult != PolicyWarn {
				t.Fatalf("outcome %+v, want succeeded with policy warn", got)
			}
			f.assertStatusLast(got)
			ps := f.chunksOf(model.ChunkPolicy)
			if len(ps) != 1 {
				t.Fatalf("policy chunks %d, want 1", len(ps))
			}
			var rep PolicyReport
			must(t, json.Unmarshal([]byte(ps[0].Body), &rep))
			if rep.Result != PolicyWarn || len(rep.Messages) != 1 || !strings.HasPrefix(rep.Messages[0], "skipped: the plan policy was not evaluated because its archive") {
				t.Fatalf("policy chunk %+v", rep)
			}
			if !strings.Contains(logs.String(), "plan policy skipped: the policy archive can't be used") {
				t.Fatalf("no log line says the policy was skipped:\n%s", logs.String())
			}
			for _, c := range f.proc.commands() {
				if strings.Contains(c.Path, "conftest") {
					t.Fatal("conftest ran on an unusable policy archive")
				}
			}
			assertNothingEscaped(t, f)
		})
	}
}

// assertNothingEscaped checks that the escape archive wrote nothing next to the
// run's working directory.
func assertNothingEscaped(t *testing.T, f *fixture) {
	t.Helper()
	for _, p := range []string{filepath.Join(filepath.Dir(f.cfg.WorkDir), "escape.rego"), filepath.Join(f.cfg.WorkDir, "escape.rego")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("the archive wrote %s", p)
		}
	}
}

// The reason a caller sees names the kind of problem, never the archive's
// content or the digests; the log has the detail.
func TestPolicyArchiveMessagesHoldNoDetail(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	f.log = slog.New(slog.NewJSONHandler(&logs, nil))
	good := goodArchive(t)
	must(t, f.blobs.Put(context.Background(), testArchiveKey, bytes.NewReader(good), false))
	wrong := digest([]byte("another archive"))
	f.cfg.PolicyArchive = &PolicyArchive{Key: testArchiveKey, SHA256: wrong}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.PolicyResult != PolicyWarn {
		t.Fatalf("outcome %+v", got)
	}
	for _, c := range f.chunks() {
		if strings.Contains(c.Body, digest(good)) || strings.Contains(c.Body, wrong) {
			t.Fatalf("a chunk quotes a digest: %s", c.Body)
		}
	}
	if !strings.Contains(logs.String(), digest(good)) {
		t.Fatalf("the log lacks the archive's actual digest:\n%s", logs.String())
	}
}

// A repeated root entry is counted against the entry limit: with the limit
// used up, it is refused as one entry too many, not passed over.
func TestRepeatedPolicyArchiveRootEntriesAreCounted(t *testing.T) {
	root := tarEntry{name: "./", typeflag: tar.TypeDir}
	archive := tarGz(t, root, tarEntry{name: "a.rego", body: "package main\n"}, root)
	lim := BundleLimits{MaxFileBytes: 64, MaxTotalBytes: 100, MaxFiles: 1}
	err := unpackPolicyArchive(bytes.NewReader(archive), filepath.Join(t.TempDir(), "policy"), lim)
	if err == nil {
		t.Fatal("accepted: the repeated root entry was not counted")
	}
	if !errors.Is(err, errArchiveInvalid) || !strings.Contains(policyProblemDetail(err), "more than 1 entries") {
		t.Fatalf("err = %v (%s), want the repeated root counted against the entry limit", err, policyProblemDetail(err))
	}
	// One root entry is still free.
	one := tarGz(t, root, tarEntry{name: "a.rego", body: "package main\n"})
	must(t, unpackPolicyArchive(bytes.NewReader(one), filepath.Join(t.TempDir(), "policy"), lim))
}
