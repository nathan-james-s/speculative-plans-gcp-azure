//go:build linux && (amd64 || arm64)

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// osSysV is the System V IPC namespace, read from /proc/sysvipc and changed
// with the IPC_RMID control calls.
type osSysV struct{}

const ipcRMID = 0 // IPC_RMID

// sysvKinds are the files of /proc/sysvipc. The second column of each is the
// object's identifier.
var sysvKinds = []string{"shm", "msg", "sem"}

func (osSysV) objects(kind string) ([]int, error) {
	data, err := os.ReadFile(filepath.Join("/proc/sysvipc", kind)) // #nosec G304 -- a fixed path
	if err != nil {
		return nil, err
	}
	return parseSysV(kind, data)
}

// parseSysV reads the identifiers from one /proc/sysvipc file.
func parseSysV(kind string, data []byte) ([]int, error) {
	var ids []int
	sc := bufio.NewScanner(bytes.NewReader(data))
	header := true
	for sc.Scan() {
		if header {
			header = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		id, err := strconv.Atoi(f[1])
		if err != nil {
			return nil, fmt.Errorf("/proc/sysvipc/%s: unexpected line", kind)
		}
		ids = append(ids, id)
	}
	return ids, sc.Err()
}

// RemoveAll implements sysvIPC.
func (s osSysV) RemoveAll() error {
	var errs []error
	for _, kind := range sysvKinds {
		ids, err := s.objects(kind)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, id := range ids {
			var e syscall.Errno
			switch kind {
			case "shm":
				_, _, e = syscall.Syscall(syscall.SYS_SHMCTL, uintptr(id), ipcRMID, 0)
			case "msg":
				_, _, e = syscall.Syscall(syscall.SYS_MSGCTL, uintptr(id), ipcRMID, 0)
			case "sem":
				_, _, e = syscall.Syscall6(syscall.SYS_SEMCTL, uintptr(id), 0, ipcRMID, 0, 0, 0)
			}
			if e != 0 {
				errs = append(errs, fmt.Errorf("removing %s %d: %w", kind, id, e))
			}
		}
	}
	return errors.Join(errs...)
}

// List implements sysvIPC.
func (s osSysV) List() ([]string, error) {
	var left []string
	for _, kind := range sysvKinds {
		ids, err := s.objects(kind)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			left = append(left, fmt.Sprintf("%s %d", kind, id))
		}
	}
	return left, nil
}
