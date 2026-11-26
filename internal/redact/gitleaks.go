package redact

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// PlatformConfig is the gitleaks configuration the runner always uses. It extends
// gitleaks' default rules with a generic assignment rule, because the defaults
// miss a plain `client_secret = "..."` (research.md R7).
//
//go:embed gitleaks.toml
var PlatformConfig []byte

// Scanner finds secrets in text that exact-value scrubbing didn't know about.
type Scanner interface {
	// Scan returns every secret value found in docs. A returned error means the
	// scan did not complete and the output must be treated as unredacted.
	Scan(ctx context.Context, docs []string) ([]string, error)
}

// Gitleaks runs the gitleaks binary as a Scanner.
//
// Nothing a bundle contains can change how it runs: the configuration is passed
// with --config (which outranks every other source), the ignore file is read from
// an empty directory the scanner creates, the working directory is that same
// scratch directory, the environment is empty apart from PATH and HOME, and
// --ignore-gitleaks-allow makes in-line allow comments ineffective.
//
// In the runner, Exec and HandOver run the scan through the runner's tool
// process runner as the unprivileged tool user, never as the runner itself:
// gitleaks parses text derived from untrusted code, so it gets no more access
// than the tools that produced that text.
type Gitleaks struct {
	// Binary is the gitleaks executable.
	Binary string
	// TempDir is where the scanner creates its scratch directory. It must be
	// outside the bundle. Empty means os.TempDir().
	TempDir string
	// Timeout bounds one scan, whatever context the caller passes: output is
	// redacted after the run's own time limit may have passed, under a context
	// that is not cancelled with it. Zero means DefaultScanTimeout. A scan that
	// runs out of time fails, and the output is withheld.
	Timeout time.Duration
	// Exec, when set, runs the scanner process and returns its exit code; an
	// error means it could not run or was stopped. Nil runs it directly as the
	// current user.
	Exec func(ctx context.Context, c Command) (exitCode int, err error)
	// HandOver, when set, gives the scratch directory to the user Exec runs
	// the scanner as, once the documents are written and before the scan.
	HandOver func(dir string) error
}

// Command is one scanner process.
type Command struct {
	Path string
	Args []string
	// Dir is the working directory, the scan's own scratch directory.
	Dir string
	// Env is the complete environment.
	Env []string
}

// DefaultScanTimeout bounds a scan when Gitleaks.Timeout is not set. Output is
// capped far below what gitleaks scans in this time.
const DefaultScanTimeout = 2 * time.Minute

type finding struct {
	Secret string `json:"Secret"`
}

// Scan writes docs to a private scratch directory, scans it, and removes it.
func (g Gitleaks) Scan(ctx context.Context, docs []string) (secrets []string, err error) {
	if g.Binary == "" {
		return nil, errors.New("gitleaks: no binary configured")
	}
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = DefaultScanTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dir, err := os.MkdirTemp(g.TempDir, "gitleaks-")
	if err != nil {
		return nil, fmt.Errorf("gitleaks: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil && err == nil {
			err = fmt.Errorf("gitleaks: removing scratch directory: %w", rmErr)
		}
	}()
	target := filepath.Join(dir, "target")
	ignore := filepath.Join(dir, "ignore")
	home := filepath.Join(dir, "home")
	for _, d := range []string{target, ignore, home} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return nil, fmt.Errorf("gitleaks: %w", err)
		}
	}
	cfg := filepath.Join(dir, "platform-gitleaks.toml")
	if err := os.WriteFile(cfg, PlatformConfig, 0o600); err != nil {
		return nil, fmt.Errorf("gitleaks: %w", err)
	}
	for i, d := range docs {
		if err := os.WriteFile(filepath.Join(target, fmt.Sprintf("doc-%05d.txt", i)), []byte(d), 0o600); err != nil {
			return nil, fmt.Errorf("gitleaks: %w", err)
		}
	}
	report := filepath.Join(dir, "report.json")
	if g.HandOver != nil {
		if err := g.HandOver(dir); err != nil {
			return nil, fmt.Errorf("gitleaks: handing over the scratch directory: %w", err)
		}
	}
	c := Command{
		Path: g.Binary,
		Args: []string{"dir", target,
			"--config", cfg,
			"--gitleaks-ignore-path", ignore,
			"--ignore-gitleaks-allow",
			"--no-banner", "--no-color",
			"--log-level", "error",
			"--report-format", "json",
			"--report-path", report,
			"--exit-code", "0",
		},
		Dir: dir,
		Env: []string{"PATH=/usr/bin:/bin", "HOME=" + home},
	}
	run := g.Exec
	if run == nil {
		run = runDirect
	}
	code, err := run(ctx, c)
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("gitleaks: the scan did not finish: %w", ctx.Err())
	case err != nil:
		// gitleaks' stderr can quote the content it scanned, so it is never
		// included in the error.
		return nil, fmt.Errorf("gitleaks: scan failed: %w", err)
	case code != 0:
		return nil, fmt.Errorf("gitleaks: scan failed with exit code %d", code)
	}
	data, err := readReport(report)
	if err != nil {
		return nil, fmt.Errorf("gitleaks: reading report: %w", err)
	}
	var fs []finding
	if err := json.Unmarshal(data, &fs); err != nil {
		return nil, fmt.Errorf("gitleaks: parsing report: %w", err)
	}
	seen := map[string]bool{}
	for _, f := range fs {
		// Only the secret itself: Match also holds the surrounding key and
		// quotes, and scrubbing those would corrupt structured output.
		if s := f.Secret; s != "" && !seen[s] && s != Placeholder {
			seen[s] = true
			secrets = append(secrets, s)
		}
	}
	return secrets, nil
}

// maxReport caps the report read back from the scanner.
const maxReport = 64 << 20

// readReport reads the scanner's report. The scanner may run as another user,
// who owns the scratch directory, so the report is opened without following
// a link and must be a regular file of a sensible size.
func readReport(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxReport {
		return nil, errors.New("the report is not a regular file of a sensible size")
	}
	return root.ReadFile(name)
}

// runDirect runs the scanner as the current user.
func runDirect(ctx context.Context, c Command) (int, error) {
	// #nosec G204 -- the binary is platform configuration and every argument is a
	// path Scan created.
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	// Stop waiting shortly after a kill, even if a child still holds the pipes.
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}
