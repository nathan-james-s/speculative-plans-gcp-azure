//go:build linux && (amd64 || arm64)

package main

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// The tests never call RemoveAll: on a shared machine it would remove other
// processes' objects.
func TestParseSysV(t *testing.T) {
	shm := "       key      shmid perms                  size  cpid  lpid nattch   uid   gid  cuid  cgid      atime      dtime      ctime                   rss                  swap\n" +
		"         0         3  1600                 65536  1234  1234      0  1000  1000  1000  1000          0          0 1732270000                     0                     0\n" +
		"  12345678     32769   600                  4096  1235  1235      1     0     0     0     0          0          0 1732270000                  4096                     0\n"
	ids, err := parseSysV("shm", []byte(shm))
	if err != nil || !slices.Equal(ids, []int{3, 32769}) {
		t.Errorf("shm: %v, %v", ids, err)
	}
	ids, err = parseSysV("sem", []byte("       key      semid perms      nsems   uid   gid  cuid  cgid      otime      ctime\n"))
	if err != nil || len(ids) != 0 {
		t.Errorf("empty: %v, %v", ids, err)
	}
	if _, err := parseSysV("msg", []byte("key msqid\n 0 notanumber\n")); err == nil {
		t.Error("a malformed line was accepted")
	}
}

// List reads the real namespace without error, so a warm instance on Linux
// can verify it.
func TestSysVListReads(t *testing.T) {
	if _, err := (osSysV{}).List(); err != nil {
		t.Skipf("no /proc/sysvipc here: %v", err)
	}
}

// Objects an earlier container left in a shared IPC namespace are removed and
// the fresh-start check then passes. RemoveAll removes every object in the
// namespace, so this runs only when SPECPLAN_TEST_SYSV_REMOVE=1, in a private
// IPC namespace such as a container's:
//
//	docker run --rm -e SPECPLAN_TEST_SYSV_REMOVE=1 ... go test -run TestSysVRemoveAll ./cmd/runner
func TestSysVRemoveAll(t *testing.T) {
	if os.Getenv("SPECPLAN_TEST_SYSV_REMOVE") != "1" {
		t.Skip("removes every System V IPC object in the namespace; set SPECPLAN_TEST_SYSV_REMOVE=1 in a private IPC namespace")
	}
	const ipcCreat = 0o1000 // IPC_CREAT
	for _, mk := range []struct {
		name string
		call func() (uintptr, syscall.Errno)
	}{
		{"shm", func() (uintptr, syscall.Errno) {
			r, _, e := syscall.Syscall(syscall.SYS_SHMGET, 0, 4096, ipcCreat|0o600)
			return r, e
		}},
		{"msg", func() (uintptr, syscall.Errno) {
			r, _, e := syscall.Syscall(syscall.SYS_MSGGET, 0, ipcCreat|0o600, 0)
			return r, e
		}},
		{"sem", func() (uintptr, syscall.Errno) {
			r, _, e := syscall.Syscall(syscall.SYS_SEMGET, 0, 1, ipcCreat|0o600)
			return r, e
		}},
	} {
		if _, e := mk.call(); e != 0 {
			t.Fatalf("creating %s: %v", mk.name, e)
		}
	}
	left, err := (osSysV{}).List()
	if err != nil || len(left) < 3 {
		t.Fatalf("planted objects not listed: %v, %v", left, err)
	}
	f := freshCheck{Marker: filepath.Join(t.TempDir(), "warm-used"), SysV: osSysV{}}
	if err := f.check(); err != nil {
		t.Fatalf("fresh-start check after cleaning: %v", err)
	}
	if left, err := (osSysV{}).List(); err != nil || len(left) != 0 {
		t.Errorf("left: %v, %v", left, err)
	}
}
