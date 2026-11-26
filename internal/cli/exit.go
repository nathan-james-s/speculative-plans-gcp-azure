// Package cli is the logic of the `iac` command. cmd/iac only wires it to the
// process. See specs/001-speculative-plan-platform/contracts/cli-mcp.md.
package cli

import (
	"context"
	"errors"
	"fmt"
)

// Exit codes from the CLI contract.
const (
	ExitNoChanges = 0 // the plan has no changes, or the command succeeded
	ExitError     = 1 // the run or the command failed
	ExitChanges   = 2 // the plan has changes
	ExitDenied    = 3 // a check denied the request
	ExitAuth      = 4 // authentication or authorization failure
	ExitUsage     = 5 // usage or local validation error

	// ExitInterrupted is the shell convention for a process stopped by SIGINT,
	// which the contract adopts. The run keeps going on the server.
	ExitInterrupted = 130
)

// exitError is an error that carries the exit code the command should end with.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// withCode wraps err so the command ends with code.
func withCode(code int, err error) error {
	if err == nil {
		return nil
	}
	return &exitError{code: code, err: err}
}

// usageErrorf is a usage or local validation error (exit 5).
func usageErrorf(format string, args ...any) error {
	return withCode(ExitUsage, fmt.Errorf(format, args...))
}

// codeOf returns the exit code an error should end the process with.
func codeOf(err error) int {
	if err == nil {
		return ExitNoChanges
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.ExitCode()
	}
	return ExitError
}

// interruption turns the error of a command that was interrupted into exit
// code 130, for every command (contracts/cli-mcp.md). ctx is the command's
// context, which is cancelled by SIGINT and by nothing else.
//
// An interrupt surfaces in many shapes: a cancelled request, a subprocess
// that was killed or took the signal itself, a wait that was cut short, and
// some of those are reported as usage errors by the step that saw them. So
// once the context is cancelled, any failure is the interruption, except an
// outcome that was already complete: one the command has reported itself
// (the exit code of finished runs, or the interruption of a followed run,
// which also says how to attach), an answer the API gave, and a local check
// that denied the code. A command that succeeded keeps its exit code.
func (a *App) interruption(ctx context.Context, cmd string, err error) error {
	if err == nil || ctx.Err() == nil {
		return err
	}
	var ae *APIError
	if errors.Is(err, errSilent) || errors.As(err, &ae) || codeOf(err) == ExitDenied {
		return err
	}
	fmt.Fprintf(a.Stderr, "iac %s: interrupted\n", cmd)
	return withCode(ExitInterrupted, errSilent)
}
