//go:build unix

package runner

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// configure puts the process in its own process group, so a timeout kills
// everything it started, and drops untrusted processes to the tool user.
func configure(cmd *exec.Cmd, user *ToolUser, untrusted bool) error {
	attr := &syscall.SysProcAttr{Setpgid: true}
	if user == nil && untrusted && os.Geteuid() == 0 {
		// Settings.CheckPrivileges refuses this at start; this is the last line
		// of defence for any other path that builds an OSProc.
		return errors.New("refusing to run untrusted code as root: no tool user is configured")
	}
	if user != nil && untrusted {
		if os.Geteuid() != 0 {
			return errors.New("a tool user is configured but the runner is not running as root, so it can't switch to it")
		}
		attr.Credential = &syscall.Credential{Uid: user.UID, Gid: user.GID, NoSetGroups: true}
	}
	cmd.SysProcAttr = attr
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// Negative pid: the whole process group.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return nil
}
