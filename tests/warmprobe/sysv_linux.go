//go:build linux

package main

import (
	"fmt"
	"syscall"
)

// makeSysV creates a System V shared memory segment and message queue with
// key, so the next container can look for them.
func makeSysV(key int) error {
	const ipcCreat = 0o1000
	if _, _, e := syscall.Syscall(syscall.SYS_SHMGET, uintptr(key), 4096, ipcCreat|0o600); e != 0 {
		return fmt.Errorf("shmget: %w", e)
	}
	if _, _, e := syscall.Syscall(syscall.SYS_MSGGET, uintptr(key), ipcCreat|0o600, 0); e != 0 {
		return fmt.Errorf("msgget: %w", e)
	}
	return nil
}
