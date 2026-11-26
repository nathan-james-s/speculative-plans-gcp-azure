package redact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// With Exec and HandOver set, the scan hands its scratch directory over
// first, then starts the scanner only through Exec, with its own working
// directory and an environment of PATH and HOME alone.
func TestGitleaksRunsThroughExec(t *testing.T) {
	var order []string
	var got Command
	g := Gitleaks{
		Binary:  "/opt/tools/gitleaks",
		TempDir: t.TempDir(),
		HandOver: func(dir string) error {
			order = append(order, "handover:"+dir)
			return nil
		},
		Exec: func(_ context.Context, c Command) (int, error) {
			order = append(order, "exec:"+c.Dir)
			got = c
			i := slices.Index(c.Args, "--report-path")
			if i < 0 {
				t.Fatal("no report path")
			}
			return 0, os.WriteFile(c.Args[i+1], []byte(`[{"Secret":"found-by-the-scanner"}]`), 0o600)
		},
	}
	secrets, err := g.Scan(context.Background(), []string{"doc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 1 || secrets[0] != "found-by-the-scanner" {
		t.Fatalf("secrets %v", secrets)
	}
	if len(order) != 2 || order[0] != "handover:"+got.Dir || order[1] != "exec:"+got.Dir {
		t.Fatalf("order %v", order)
	}
	if got.Path != g.Binary || len(got.Env) != 2 || got.Env[0] != "PATH=/usr/bin:/bin" || got.Env[1] != "HOME="+filepath.Join(got.Dir, "home") {
		t.Fatalf("command %+v", got)
	}
}

// A scanner that exits non-zero, can't be started, or can't be handed its
// directory fails the scan: the output is then withheld.
func TestGitleaksExecFailuresFailTheScan(t *testing.T) {
	boom := errors.New("boom")
	for name, g := range map[string]Gitleaks{
		"exit code": {Binary: "x", TempDir: t.TempDir(), Exec: func(context.Context, Command) (int, error) { return 2, nil }},
		"exec":      {Binary: "x", TempDir: t.TempDir(), Exec: func(context.Context, Command) (int, error) { return 0, boom }},
		"handover": {Binary: "x", TempDir: t.TempDir(), HandOver: func(string) error { return boom },
			Exec: func(context.Context, Command) (int, error) {
				t.Fatal("the scan ran without its hand-over")
				return 0, nil
			}},
		"no report": {Binary: "x", TempDir: t.TempDir(), Exec: func(context.Context, Command) (int, error) { return 0, nil }},
	} {
		if _, err := g.Scan(context.Background(), []string{"doc"}); err == nil {
			t.Errorf("%s: the scan succeeded", name)
		}
	}
}

// The scanner may run as another user, who owns the scratch directory, so a
// link in place of the report is refused rather than followed.
func TestGitleaksReportLinkIsRefused(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(outside, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	g := Gitleaks{Binary: "x", TempDir: t.TempDir(), Exec: func(_ context.Context, c Command) (int, error) {
		i := slices.Index(c.Args, "--report-path")
		return 0, os.Symlink(outside, c.Args[i+1])
	}}
	if _, err := g.Scan(context.Background(), []string{"doc"}); err == nil {
		t.Fatal("a linked report was read")
	}
}
