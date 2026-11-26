//go:build !unix

package runner

import (
	"errors"
	"os/exec"
)

// configure refuses to run tools: the runner only supports Unix hosts, where it
// can isolate the process group and switch users.
func configure(*exec.Cmd, *ToolUser, bool) error {
	return errors.New("the runner only runs on Unix")
}
