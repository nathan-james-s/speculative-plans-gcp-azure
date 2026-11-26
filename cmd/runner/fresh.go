package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// warmMarker is the reuse marker's path in the container's writable layer. The
// directory does not exist in the image, so only an instance of this container
// can have created it.
const warmMarker = "/var/lib/specplan/warm-used"

// ipcDirs are the POSIX IPC filesystems a container may share with an earlier
// one through its IPC namespace.
var ipcDirs = []string{"/dev/shm", "/dev/mqueue"}

// freshCheck is the warm instance's fresh-start check (warm.go, step 1). An
// earlier warm instance ran untrusted tools; nothing it left may reach the run
// this instance executes.
type freshCheck struct {
	// Marker is written before the instance waits. If it exists at start, this
	// container has started a warm instance before: the process was restarted
	// in place, and it refuses.
	Marker string
	// IPCDirs are emptied and then checked empty. A directory that doesn't
	// exist is skipped: nothing is mounted there to share.
	IPCDirs []string
	// SysV removes and then lists System V IPC objects.
	SysV sysvIPC
}

// sysvIPC is the System V IPC namespace (shared memory, message queues,
// semaphores).
type sysvIPC interface {
	// RemoveAll removes every object it can.
	RemoveAll() error
	// List returns the objects left, one short description each.
	List() ([]string, error)
}

func osWarm() warmProcess {
	return warmProcess{
		sources: warmSources,
		fresh:   freshCheck{Marker: warmMarker, IPCDirs: ipcDirs, SysV: osSysV{}},
		afterFunc: func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		},
		exit: os.Exit,
		now:  time.Now,
		pause: func(ctx context.Context, d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
			case <-t.C:
			}
		},
	}
}

var errReused = errors.New("the reuse marker exists: this container has started a warm instance before")

// check runs the fresh-start check.
func (f freshCheck) check() error {
	if f.Marker == "" || f.SysV == nil {
		return errors.New("the fresh-start check is not configured")
	}
	switch _, err := os.Lstat(f.Marker); {
	case err == nil:
		return errReused
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("checking the reuse marker: %w", err)
	}
	for _, dir := range f.IPCDirs {
		if err := emptyDir(dir); err != nil {
			return err
		}
	}
	// A failure to remove shows in the listing that follows.
	_ = f.SysV.RemoveAll()
	left, err := f.SysV.List()
	if err != nil {
		return fmt.Errorf("listing System V IPC objects: %w", err)
	}
	if len(left) > 0 {
		return fmt.Errorf("%d System V IPC objects could not be removed: %v", len(left), left)
	}
	return nil
}

// emptyDir removes everything in dir and checks that nothing is left. Entries
// are removed, never followed.
func emptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	for _, e := range entries {
		// os.RemoveAll removes a symbolic link itself, not its target.
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
	entries, err = os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	if len(entries) > 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return fmt.Errorf("%s is not empty after cleaning: %v", dir, names)
	}
	return nil
}

// mark writes the reuse marker. It fails if the marker exists.
func (f freshCheck) mark() error {
	if err := os.MkdirAll(filepath.Dir(f.Marker), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(f.Marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "%s\n", time.Now().UTC().Format(time.RFC3339))
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	return err
}
