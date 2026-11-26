//go:build !unix

package conformance

import "os/exec"

// killGroupOnCancel leaves exec's default (kill the process) where process
// groups don't exist.
func killGroupOnCancel(*exec.Cmd) {}
