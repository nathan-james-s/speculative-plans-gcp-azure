package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
)

// limits returns the default limits with the two size caps replaced.
func limits(maxFile, maxBundle int64) bundle.Limits {
	lim := bundle.DefaultLimits()
	lim.MaxFileBytes, lim.MaxBundleBytes = maxFile, maxBundle
	return lim
}

func bundlePaths(b *Bundle) []string {
	var out []string
	for _, f := range b.Files {
		out = append(out, f.Path)
	}
	return out
}

func TestBundleSelectsInfrastructureFilesAndHonoursIgnores(t *testing.T) {
	repo := makeRepo(t, map[string]string{
		".gitignore":                            "secrets/\n*.local.tfvars\n",
		"live/app/main.tf":                      "a",
		"live/app/terragrunt.hcl":               "b",
		"live/app/prod.local.tfvars":            "ignored",
		"live/app/vars.tfvars.json":             "{}",
		"live/app/.terraform.lock.hcl":          "lock",
		"live/app/.terraform/modules/m.tf":      "cache",
		"live/app/.terraform/terraform.tfstate": "state",
		"live/app/.terragrunt-cache/x/y.tf":     "cache",
		"live/app/README.md":                    "docs",
		"live/app/script.sh":                    "echo",
		"secrets/creds.tf":                      "ignored dir",
		"modules/net/main.tofu":                 "c",
		"modules/net/templates/user.tftpl":      "d",
		"config/values.yaml":                    "e",
		"modules/net/templates/cfg.tmpl":        "g",
	})
	// A tracked file inside an ignored pattern stays: git tracks it.
	writeFiles(t, repo, map[string]string{"tracked/keep.local.tfvars": "tracked"})
	gitRun(t, repo, "add", "-f", "tracked/keep.local.tfvars")

	b, err := BuildBundle(context.Background(), repo, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"config/values.yaml",
		"live/app/.terraform.lock.hcl",
		"live/app/main.tf",
		"live/app/terragrunt.hcl",
		"live/app/vars.tfvars.json",
		"modules/net/main.tofu",
		"modules/net/templates/cfg.tmpl",
		"modules/net/templates/user.tftpl",
		"tracked/keep.local.tfvars",
	}
	if got := bundlePaths(b); !slices.Equal(got, want) {
		t.Errorf("bundle files\n got %v\nwant %v", got, want)
	}
	if !slices.IsSorted(bundlePaths(b)) {
		t.Error("manifest not sorted")
	}
	m := b.Manifest()
	if m.Files[0].Digest != digestOf("e") || m.Files[0].Size != 1 {
		t.Errorf("manifest entry %+v", m.Files[0])
	}
	if m.Source == nil || m.Source.Dirty == nil || !*m.Source.Dirty {
		t.Errorf("source %+v, want dirty", m.Source)
	}
}

func TestBundleDeletedTrackedFileIsSkipped(t *testing.T) {
	repo := makeRepo(t, map[string]string{"a.tf": "a", "b.tf": "b"})
	gitRun(t, repo, "add", ".")
	if err := os.Remove(filepath.Join(repo, "b.tf")); err != nil {
		t.Fatal(err)
	}
	b, err := BuildBundle(context.Background(), repo, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if got := bundlePaths(b); !slices.Equal(got, []string{"a.tf"}) {
		t.Errorf("got %v", got)
	}
}

func TestBundleRejectsAndNamesBadFiles(t *testing.T) {
	repo := makeRepo(t, map[string]string{
		"ok.tf":      "fine",
		"big.tf":     strings.Repeat("x", 2048),
		"bin.tf":     "abc\x00def",
		"latin1.hcl": "caf\xe9",
		"notes.md":   "\x00 binary but not an infra type, so not bundled",
	})
	if runtime.GOOS != "windows" {
		writeFiles(t, repo, map[string]string{"bad:name.tf": "x"})
	}
	if err := os.Symlink("ok.tf", filepath.Join(repo, "link.tf")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		writeFiles(t, repo, map[string]string{"exec.tf": "x"})
		if err := os.Chmod(filepath.Join(repo, "exec.tf"), 0o700); err != nil { // #nosec G302 -- the test needs an executable file
			t.Fatal(err)
		}
	}
	_, err := BuildBundle(context.Background(), repo, limits(1024, 1<<20))
	var be *BundleError
	if !errors.As(err, &be) {
		t.Fatalf("err = %v, want BundleError", err)
	}
	if codeOf(err) != ExitUsage {
		t.Errorf("exit %d, want %d", codeOf(err), ExitUsage)
	}
	msg := err.Error()
	for _, s := range []string{"big.tf: file is 2048 bytes; the limit is 1024", "bin.tf: binary content is not accepted",
		"latin1.hcl: binary content is not accepted", "link.tf: symbolic links are not accepted", "bad:name.tf: path must not contain"} {
		if !strings.Contains(msg, s) {
			t.Errorf("error lacks %q:\n%s", s, msg)
		}
	}
	if runtime.GOOS != "windows" && !strings.Contains(msg, "exec.tf: executable files are not accepted") {
		t.Errorf("executable file not named:\n%s", msg)
	}
	if strings.Contains(msg, "notes.md") || strings.Contains(msg, "ok.tf:") {
		t.Errorf("error names a file that is fine or out of scope:\n%s", msg)
	}
}

func TestBundleTotalLimit(t *testing.T) {
	repo := makeRepo(t, map[string]string{"a.tf": strings.Repeat("a", 600), "b.tf": strings.Repeat("b", 600)})
	_, err := BuildBundle(context.Background(), repo, limits(1000, 1000))
	if err == nil || !strings.Contains(err.Error(), "bundle exceeds 1000 bytes") {
		t.Fatalf("err = %v", err)
	}
}

func TestBundleOutsideGitWalksTree(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"main.tf": "a", ".terraform/x.tf": "b", "sub/.terragrunt-cache/y.hcl": "c"})
	b, err := BuildBundle(context.Background(), dir, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if got := bundlePaths(b); !slices.Equal(got, []string{"main.tf"}) {
		t.Errorf("got %v", got)
	}
	if len(b.Warnings) == 0 || !strings.Contains(b.Warnings[0], "not a git repository") {
		t.Errorf("warnings %v", b.Warnings)
	}
}

func TestWriteUploadIsTheServersFormat(t *testing.T) {
	repo := makeRepo(t, map[string]string{"a.tf": "same", "b/a.tf": "same", "c.tf": "other"})
	b, err := BuildBundle(context.Background(), repo, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	same, other := digestOf("same"), digestOf("other")
	var body bytes.Buffer
	if err := b.WriteUpload(&body, []string{other, same, same}); err != nil {
		t.Fatal(err)
	}
	// Entries are named by manifest path, one per distinct content, and pass the
	// server's reader.
	got := map[string]string{}
	err = bundle.ReadTar(&body, bundle.DefaultLimits(), func(f bundle.File) error {
		got[f.Path] = string(f.Data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"a.tf": "same", "c.tf": "other"}; !maps.Equal(got, want) {
		t.Errorf("upload entries %v, want %v", got, want)
	}
	if err := b.WriteUpload(io.Discard, []string{digestOf("not in bundle")}); err == nil {
		t.Error("packing unknown content succeeded")
	}
}

func TestBundleDigestMatchesTheServers(t *testing.T) {
	repo := makeRepo(t, map[string]string{"b.tf": "b", "a/x.hcl": "a"})
	b, err := BuildBundle(context.Background(), repo, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := bundle.ValidateManifest(b.Files, bundle.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if b.Digest == "" || b.Digest != bundle.Digest(b.Files) {
		t.Errorf("digest %q, want %q", b.Digest, bundle.Digest(b.Files))
	}
}

func TestMaterializeRefusesAFileThatChanged(t *testing.T) {
	repo := makeRepo(t, map[string]string{"a.tf": "before"})
	b, err := BuildBundle(context.Background(), repo, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, repo, map[string]string{"a.tf": "after"})
	if err := b.Materialize(t.TempDir()); err == nil || !strings.Contains(err.Error(), "a.tf changed") {
		t.Fatalf("err = %v, want a changed-file error", err)
	}
}

func TestExcludedPaths(t *testing.T) {
	for p, want := range map[string]bool{
		".terraform/x.tf":       true,
		"a/.terraform.d/x.tf":   true,
		"a/.terraform.lock.hcl": false,
		".terraform.lock.hcl":   false,
		"a/.terragrunt-cache/x": true,
		".git/config":           true,
		"a/b.tf":                false,
	} {
		if got := excludedPath(p); got != want {
			t.Errorf("excludedPath(%q) = %v", p, got)
		}
	}
}

func TestRedactRemote(t *testing.T) {
	for in, want := range map[string]string{ // #nosec G101 -- fake credential
		"https://user:ghp_secret@github.com/o/r.git": "https://github.com/o/r.git",
		"https://github.com/o/r.git?token=x":         "https://github.com/o/r.git",
		"git@github.com:o/r.git":                     "git@github.com:o/r.git",
		"/Users/someone/origin.git":                  "",
		"file:///home/someone/origin.git":            "",
	} {
		if got := redactRemote(in); got != want {
			t.Errorf("redactRemote(%q) = %q", in, got)
		}
	}
}
