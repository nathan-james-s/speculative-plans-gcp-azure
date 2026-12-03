package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

// Cmd is one tool process.
type Cmd struct {
	// Path is the executable.
	Path string
	Args []string
	Dir  string
	// Env is the complete environment. Nothing is inherited from the runner.
	Env   []string
	Stdin io.Reader
	// Stdout, when set, receives standard output as it is produced instead of it
	// being captured. It is used for OpenTofu's event stream.
	Stdout io.Writer
	// Untrusted marks a process that runs as the tool user when one is
	// configured: Terragrunt and OpenTofu, which evaluate submitted code, and
	// the secret scanner and conftest, which read output derived from it.
	// Every tool the runner starts is one.
	Untrusted bool
}

// ProcResult is what a finished process left behind. Stdout and Stderr are kept
// in memory only and are never written to a chunk as they are.
type ProcResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// ProcRunner starts tool processes. Every process the runner starts goes through
// one, so tests can observe and order them.
type ProcRunner interface {
	// Run runs the process to completion. A non-zero exit is reported in
	// ExitCode with a nil error; an error means the process could not run or was
	// stopped because ctx ended.
	Run(ctx context.Context, c Cmd) (ProcResult, error)
}

// ToolUser is the non-root account untrusted tools run as.
type ToolUser struct {
	UID, GID uint32
}

// ErrOutputTooLarge means a process wrote more than the runner keeps.
var ErrOutputTooLarge = errors.New("tool output exceeded the size limit")

// OSProc runs processes on the host operating system.
type OSProc struct {
	// ToolUser, when set, is the account untrusted processes run as. The
	// runner must then be running as root.
	ToolUser *ToolUser
	// MaxOutput caps captured stdout and stderr, each, in bytes.
	MaxOutput int64
}

// Run implements ProcRunner.
func (p OSProc) Run(ctx context.Context, c Cmd) (ProcResult, error) {
	// #nosec G204 -- paths are platform configuration; arguments are built by
	// the runner, never taken from the bundle as a command line.
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	cmd.Stdin = c.Stdin
	limit := p.MaxOutput
	if limit <= 0 {
		limit = 512 << 20
	}
	stdout := &capped{max: limit}
	stderr := &capped{max: 1 << 20}
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	} else {
		cmd.Stdout = stdout
	}
	cmd.Stderr = stderr
	if err := configure(cmd, p.ToolUser, c.Untrusted); err != nil {
		return ProcResult{}, err
	}
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	res := ProcResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
	case err != nil:
		return res, fmt.Errorf("running %s: %w", c.Path, err)
	}
	if stdout.overflow {
		return res, ErrOutputTooLarge
	}
	return res, nil
}

// capped keeps at most max bytes and remembers whether more were written.
type capped struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	max      int64
	overflow bool
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.max - int64(c.buf.Len())
	if int64(len(p)) > room {
		c.overflow = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}

func (c *capped) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.buf.Bytes())
}
