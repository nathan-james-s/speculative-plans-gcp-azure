package sourcecheck

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

const corpus = "../../tests/sourcecheck-corpus"

// corpusCatalog is the catalog every corpus fixture is checked against.
var corpusCatalog = model.ApprovedCatalog{
	Providers: []string{
		"registry.opentofu.org/hashicorp/azurerm 4.10.0",
		"hashicorp/random", "hashicorp/google", "hashicorp/archive", "hashicorp/http",
		"hashicorp/local", "hashicorp/tls", "hashicorp/null", "hashicorp/time",
	},
	ModuleSources: []string{"github.com/example-org/", "registry.opentofu.org/example-org"},
	DataHTTPHosts: []string{"api.example.com"},
	EnvAllowlist:  []string{"DEPLOY_REGION"},
}

// corpusOptions treats every unit under other-ws/ as another workspace.
var corpusOptions = Options{
	Workspace:     "corpus",
	SameWorkspace: func(dir string) bool { return !strings.HasPrefix(dir, "other-ws/") },
}

func describe(fs []apierr.Finding) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString("\n  ")
		b.WriteString(f.File)
		b.WriteString(":")
		b.WriteString(itoa(f.Line))
		b.WriteString(" [" + f.Rule + "] " + f.Message)
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

func subdirs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func TestCorpusAllowed(t *testing.T) {
	dir := filepath.Join(corpus, "allowed")
	names := subdirs(t, dir)
	if len(names) < 5 {
		t.Fatalf("expected at least 5 allowed fixtures, found %d", len(names))
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			res, err := check(filepath.Join(dir, name), corpusCatalog, corpusOptions)
			if err != nil {
				t.Fatal(err)
			}
			if !res.OK() {
				t.Errorf("allowed fixture was rejected:%s", describe(res.Findings))
			}
		})
	}
}

func readExpected(t *testing.T, file string) map[string]string {
	t.Helper()
	f, err := os.Open(file) //nolint:gosec // the corpus's own expected.txt
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("bad line in %s: %q", file, line)
		}
		out[fields[0]] = fields[1]
	}
	return out
}

func hasRule(fs []apierr.Finding, rule string) bool {
	for _, f := range fs {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func TestCorpusDenied(t *testing.T) {
	dir := filepath.Join(corpus, "denied")
	expected := readExpected(t, filepath.Join(dir, "expected.txt"))
	names := subdirs(t, dir)
	for _, name := range names {
		if _, ok := expected[name]; !ok {
			t.Errorf("fixture %s has no line in expected.txt", name)
		}
	}
	for name := range expected {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("expected.txt names %s, which does not exist", name)
		}
	}
	for _, name := range names {
		rule := expected[name]
		t.Run(name, func(t *testing.T) {
			res, err := check(filepath.Join(dir, name), corpusCatalog, corpusOptions)
			if err != nil {
				t.Fatal(err)
			}
			if !hasRule(res.Findings, rule) {
				t.Errorf("want a %s finding, got:%s", rule, describe(res.Findings))
			}
			for _, f := range res.Findings {
				if f.File == "" || f.Rule == "" || f.Message == "" {
					t.Errorf("incomplete finding %+v", f)
				}
			}
		})
	}
}

// TestCorpusFilesystem covers the file-level items that are not stored as
// fixture directories: symbolic links, hard links, special files, a .git
// directory, and path names a checkout may refuse.
//
// git can store a symbolic link, but the corpus cannot carry one to everything
// that reads it. The conformance suite sends every fixture directory through the
// API: its copy step reads each entry as a file, so it would follow a link and
// upload whatever the link points at on the machine running the suite, and the
// upload format takes regular files only (internal/bundle refuses a link when it
// packs and again when it unpacks, which its own tests cover). A checkout with
// core.symlinks off would also turn the link into a text file. git cannot store
// the others at all: a hard link, a fifo, or a directory named .git.
//
// So each case is built here, and expected.txt lists it in a comment, which this
// test keeps in step.
func TestCorpusFilesystem(t *testing.T) {
	listed, err := os.ReadFile(filepath.Join(corpus, "denied", "expected.txt"))
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("s3cr3t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		rule  string
		setup func(t *testing.T, root string)
	}{
		{"symlink-file", rules.FileSymlink, func(t *testing.T, root string) {
			mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "secret.txt"))
		}},
		{"symlink-tf-file", rules.FileSymlink, func(t *testing.T, root string) {
			mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "main.tf"))
		}},
		{"symlink-dir", rules.FileSymlink, func(t *testing.T, root string) {
			mustSymlink(t, outside, filepath.Join(root, "modules"))
		}},
		{"symlink-dangling", rules.FileSymlink, func(t *testing.T, root string) {
			mustSymlink(t, "/nonexistent/x", filepath.Join(root, "x.tf"))
		}},
		{"hardlink", rules.FileHardlink, func(t *testing.T, root string) {
			if runtime.GOOS == "windows" {
				t.Skip("hard link counts are not checked on Windows")
			}
			if err := os.Link(filepath.Join(outside, "secret.txt"), filepath.Join(root, "notes.txt")); err != nil {
				t.Skipf("cannot create hard link: %v", err)
			}
		}},
		{"fifo", rules.FileSpecial, func(t *testing.T, root string) {
			if runtime.GOOS == "windows" {
				t.Skip("no fifos on Windows")
			}
			if err := syscall.Mkfifo(filepath.Join(root, "pipe.tf"), 0o600); err != nil {
				t.Skipf("cannot create fifo: %v", err)
			}
		}},
		{"path-chars", rules.FilePathChars, func(t *testing.T, root string) {
			d := filepath.Join(root, `x" } data "external" "y" { program = ["id"] } #`)
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Skipf("filesystem refuses the name: %v", err)
			}
			mustWrite(t, filepath.Join(d, "terragrunt.hcl"), "inputs = {}\n")
		}},
		{"git-dir", rules.FileToolDir, func(t *testing.T, root string) {
			mustWrite(t, filepath.Join(root, ".git", "config"), "[core]\n\tfsmonitor = id\n")
		}},
		{"git-dir-nested", rules.FileToolDir, func(t *testing.T, root string) {
			mustWrite(t, filepath.Join(root, "live", "app", ".git", "config"), "[core]\n\tfsmonitor = id\n")
		}},
		{"path-chars-dollar", rules.FilePathChars, func(t *testing.T, root string) {
			mustWrite(t, filepath.Join(root, "${run_cmd(id)}.tf"), "locals {}\n")
		}},
	}
	for _, tc := range cases {
		if line := "\n#   " + tc.name + " " + tc.rule + "\n"; !strings.Contains(string(listed), line) {
			t.Errorf("expected.txt does not list the built case %q", strings.TrimSpace(line))
		}
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			mustWrite(t, filepath.Join(root, "ok.tf"), "locals {}\n")
			tc.setup(t, root)
			res, err := check(root, corpusCatalog, corpusOptions)
			if err != nil {
				t.Fatal(err)
			}
			if !hasRule(res.Findings, tc.rule) {
				t.Errorf("want a %s finding, got:%s", tc.rule, describe(res.Findings))
			}
		})
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
}

func mustWrite(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}
