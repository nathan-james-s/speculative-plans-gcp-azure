// Package cli is the logic of the `iac` command. cmd/iac only wires it to the
// process. See specs/001-speculative-plan-platform/contracts/cli-mcp.md.
package cli

import (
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
