package main

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Where the probe leaves its traces: the warm runner's reuse marker path, and
// a file in /dev/shm. ipcKey is the System V key of its segment and queue.
var (
	markerPath = "/var/lib/specplan/warm-used"
	shmPath    = "/dev/shm/specplan-warmprobe"
	sysvipcDir = "/proc/sysvipc"
)

const ipcKey = 0x5eca1ab1

// restart records what this container inherited, leaves the same traces for
// the next one, waits for run, and returns: the container then exits 0, and
// Container Apps decides when the next one starts.
func restart(w io.Writer, run time.Duration) error {
	seen := &Seen{}
	seen.Marker = exists(markerPath)
	seen.ShmFile = exists(shmPath)
	seen.SysVShm, seen.SysVMsg, seen.SysVIPCReadable = countSysV(sysvipcDir, ipcKey)
	emit(w, Event{Probe: "start", Container: containerID(), BootID: readTrim("/proc/sys/kernel/random/boot_id"), UptimeS: uptime(), Seen: seen})

	var errs []string
	for _, p := range []string{markerPath, shmPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if err := os.WriteFile(p, []byte(time.Now().UTC().Format(time.RFC3339Nano)), 0o600); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if err := makeSysV(ipcKey); err != nil {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		emit(w, Event{Probe: "error", Error: strings.Join(errs, "; ")})
	}
	time.Sleep(run)
	emit(w, Event{Probe: "exit"})
	return nil
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func readTrim(p string) string {
	data, err := os.ReadFile(p) // #nosec G304 -- fixed /proc paths
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func uptime() int64 {
	f := strings.Fields(readTrim("/proc/uptime"))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return int64(v)
}

var containerIDRE = regexp.MustCompile(`[0-9a-f]{64}`)

// containerID is this container's ID as the kernel's cgroup path or the mount
// table shows it, or "".
func containerID() string {
	for _, p := range []string{"/proc/self/cgroup", "/proc/self/mountinfo"} {
		if id := findContainerID(readTrim(p)); id != "" {
			return id
		}
	}
	return ""
}

// findContainerID returns the last 64-hex-digit ID in text: the innermost
// cgroup, or the container's own hostname or resolv.conf mount.
func findContainerID(text string) string {
	ids := containerIDRE.FindAllString(text, -1)
	if len(ids) == 0 {
		return ""
	}
	return ids[len(ids)-1]
}

// countSysV counts the System V shared memory segments and message queues
// with key in dir (/proc/sysvipc), and reports whether both files could be read.
func countSysV(dir string, key int) (shm, msg int, readable bool) {
	shm, okShm := countKey(filepath.Join(dir, "shm"), key)
	msg, okMsg := countKey(filepath.Join(dir, "msg"), key)
	return shm, msg, okShm && okMsg
}

// countKey reads a /proc/sysvipc table, whose first column is the key in
// decimal, and counts the rows with key.
func countKey(path string, key int) (int, bool) {
	f, err := os.Open(path) // #nosec G304 -- fixed /proc paths
	if err != nil {
		return 0, false
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		if first { // the header
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 {
			continue
		}
		if k, err := strconv.ParseInt(fields[0], 10, 64); err == nil && k == int64(key) {
			n++
		}
	}
	return n, sc.Err() == nil
}
