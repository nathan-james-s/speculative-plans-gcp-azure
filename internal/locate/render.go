package locate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ExecRenderer is the production Renderer. It runs
// `terragrunt render --format json --no-dependency-outputs` in the unit's
// directory, with JSON logs so ScanStderr can tell errors from warnings.
//
// It executes code from the bundle: use it only on a bundle that passed
// sourcecheck, inside the runner of the workspace being planned (or on the
// developer's own machine for local routing).
type ExecRenderer struct {
	// Binary is the terragrunt executable. Empty means "terragrunt" on PATH.
	Binary string
	// Env is the complete environment for the process. Nil means the current
	// environment with every TG_*, TERRAGRUNT_*, and TF_CLI_ARGS* variable removed,
	// so nothing outside the bundle changes how Terragrunt behaves.
	Env []string
}

// RenderArgs are the arguments ExecRenderer passes to terragrunt.
//
// Only flags that render itself acts on are listed. Terragrunt used to accept
// every flag of `run` on render and ignore the ones that apply only to a run
// (--no-hooks, --no-stack-generate); newer releases refuse them. Render runs no
// hooks and generates no stack, so leaving them out changes nothing, and the
// list works with releases on both sides of that change.
var RenderArgs = []string{
	"render", "--format", "json", "--no-dependency-outputs",
	"--non-interactive", "--no-color", "--log-format", "json",
	"--no-auto-init",
}

// Render implements Renderer.
func (e ExecRenderer) Render(ctx context.Context, bundleRoot, unitDir string) ([]byte, []byte, error) {
	dir, err := cleanRel(unitDir)
	if err != nil {
		return nil, nil, err
	}
	bin := e.Binary
	if bin == "" {
		bin = "terragrunt"
	}
	env := e.Env
	if env == nil {
		env = SanitizedEnv(os.Environ())
	}
	cmd := exec.CommandContext(ctx, bin, RenderArgs...) //nolint:gosec // the binary is platform configuration, not bundle content
	cmd.Dir = filepath.Join(bundleRoot, filepath.FromSlash(dir))
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		return stdout.Bytes(), stderr.Bytes(), fmt.Errorf("terragrunt render: %w", runErr)
	}
	return stdout.Bytes(), stderr.Bytes(), nil
}

// SanitizedEnv drops variables that change how Terragrunt or OpenTofu behave.
func SanitizedEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "TG_"), strings.HasPrefix(name, "TERRAGRUNT_"),
			strings.HasPrefix(name, "TF_CLI_ARGS"):
			continue
		}
		out = append(out, kv)
	}
	return out
}

// ErrRenderFailed means render reported an error on stderr.
var ErrRenderFailed = errors.New("render reported errors")

// ScanStderr fails on any sign of an error in render's stderr. Render's exit code
// is not reliable, so this is the check that counts. With JSON logs every line
// must be a JSON object whose level is trace, debug, info, or warn; any other
// line, including text that is not JSON, is treated as an error.
func ScanStderr(stderr []byte) error {
	sc := bufio.NewScanner(bytes.NewReader(stderr))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var msgs []string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var entry struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			msgs = append(msgs, "unexpected output: "+truncate(line))
			continue
		}
		switch strings.ToLower(entry.Level) {
		case "trace", "debug", "info", "warn", "warning":
		default:
			msgs = append(msgs, truncate(entry.Msg))
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrRenderFailed, err)
	}
	if len(msgs) > 0 {
		if len(msgs) > 5 {
			msgs = append(msgs[:5], fmt.Sprintf("and %d more", len(msgs)-5))
		}
		return fmt.Errorf("%w: %s", ErrRenderFailed, strings.Join(msgs, "; "))
	}
	return nil
}

func truncate(s string) string {
	const max = 300
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
