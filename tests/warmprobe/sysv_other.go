//go:build !linux

package main

import "errors"

// makeSysV is Linux only: the probe runs in a Linux container.
func makeSysV(int) error { return errors.New("the probe creates System V IPC objects only on Linux") }
