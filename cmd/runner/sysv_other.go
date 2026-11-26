//go:build !(linux && (amd64 || arm64))

package main

import "errors"

// osSysV can't inspect System V IPC on this platform, so a warm instance
// refuses to start here. The runner image is Linux; tests inject their own.
type osSysV struct{}

var errNoSysV = errors.New("can't inspect System V IPC on this platform")

// RemoveAll implements sysvIPC.
func (osSysV) RemoveAll() error { return errNoSysV }

// List implements sysvIPC.
func (osSysV) List() ([]string, error) { return nil, errNoSysV }
