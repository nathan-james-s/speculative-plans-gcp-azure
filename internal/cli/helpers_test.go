package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// syncBuffer is a goroutine-safe buffer.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeChecker records what it was asked to check.
type fakeChecker struct {
	findings []apierr.Finding
	err      error
	checked  []string // files seen under root
	catalog  model.ApprovedCatalog
}

func (f *fakeChecker) Check(root string, cat model.ApprovedCatalog, _ sourcecheck.Options) (sourcecheck.Result, error) {
	f.catalog = cat
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			f.checked = append(f.checked, filepath.ToSlash(rel))
		}
		return nil
	})
	return sourcecheck.Result{Findings: f.findings}, f.err
}

// fakeLocator returns fixed units and state refs.
type fakeLocator struct {
	units    []locate.Unit
	unitsErr error
	refs     map[string]model.StateRef
	refErr   error
	scopes   []string
}

func (f *fakeLocator) FindUnits(_, scope string, _ bool) ([]locate.Unit, error) {
	f.scopes = append(f.scopes, scope)
	return f.units, f.unitsErr
}

func (f *fakeLocator) StateRef(_ context.Context, _ string, u locate.Unit) (model.StateRef, error) {
	if f.refErr != nil {
		return model.StateRef{}, f.refErr
	}
	r, ok := f.refs[u.Dir]
	if !ok {
		return r, errors.New("no backend")
	}
	return r, nil
}

type testApp struct {
	*App
	out, err *syncBuffer
	env      map[string]string
}

func newTestApp(t *testing.T, apiURL string) *testApp {
	t.Helper()
	out, errOut := &syncBuffer{}, &syncBuffer{}
	env := map[string]string{
		"IAC_API_URL": apiURL,
		"IAC_TOKEN":   "test-token",
		"IAC_CONFIG":  filepath.Join(t.TempDir(), "absent.toml"),
	}
	app := &App{
		Stdout:        out,
		Stderr:        errOut,
		Getenv:        func(k string) string { return env[k] },
		Version:       "test",
		Checker:       &fakeChecker{},
		Locator:       &fakeLocator{units: []locate.Unit{{Dir: "live/app"}}},
		RetryDelay:    5 * time.Millisecond,
		IdleTimeout:   2 * time.Second,
		MaxReconnects: 3,
		ResultWait:    2 * time.Second,
	}
	return &testApp{App: app, out: out, err: errOut, env: env}
}

func (ta *testApp) run(args ...string) int {
	return ta.Run(context.Background(), args)
}

// makeRepo creates a git repository with the given files.
func makeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	gitRun(t, root, "init", "-q")
	writeFiles(t, root, files)
	return root
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- test helper
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
