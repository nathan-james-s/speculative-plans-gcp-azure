// Command warmprobe measures what Azure Container Apps does to a container that
// exits on its own, which the Azure warm runner relies on (it serves one run per
// container and exits). It runs as a Container App with the warm runner's
// settings, never in the platform. See README.md for how to run it and read its
// results; nothing in the test suites starts it.
//
//	warmprobe restart   record what this container inherited from the previous one, wait, exit 0
//	warmprobe queue     take one message from a workspace's queue as the warm runner does, hold it, exit 0
//	warmprobe report    summarise the probe's lines from its console log (stdin)
//
// Each mode writes one JSON object per line to stdout, with "probe" set, so the
// lines can be picked out of the environment's console log.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "restart":
		err = restart(os.Stdout, envSeconds("PROBE_RUN_SECONDS", 5))
	case "queue":
		err = queue(context.Background(), os.Stdout, queueConfig{
			QueueURL:   os.Getenv("PROBE_QUEUE_URL"),
			ClientID:   os.Getenv("AZURE_CLIENT_ID"),
			Poll:       envSeconds("PROBE_POLL_SECONDS", 3),
			Visibility: envSeconds("PROBE_VISIBILITY_SECONDS", 300),
			Hold:       envSeconds("PROBE_HOLD_SECONDS", 90),
			Wait:       envSeconds("PROBE_WAIT_SECONDS", 600),
		})
	case "report":
		var r Report
		r, err = Summarise(os.Stdin)
		if err == nil {
			r.Write(os.Stdout)
		}
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "warmprobe:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: warmprobe restart | queue | report < console.log")
	os.Exit(2)
}

func envSeconds(name string, def int) time.Duration {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v >= 0 {
		return time.Duration(v) * time.Second
	}
	return time.Duration(def) * time.Second
}

// Event is one line the probe writes.
type Event struct {
	Probe string    `json:"probe"` // "start", "exit", "took", "empty", "error"
	Time  time.Time `json:"time"`

	// start: this container, and what it found of the previous one.
	Container string `json:"container,omitempty"` // from /proc/self/cgroup or /proc/self/mountinfo
	BootID    string `json:"boot_id,omitempty"`
	UptimeS   int64  `json:"uptime_s,omitempty"`
	Seen      *Seen  `json:"seen,omitempty"`

	// took: a queue message.
	MessageID string    `json:"message_id,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	Inserted  time.Time `json:"inserted,omitzero"`
	PickupMS  int64     `json:"pickup_ms,omitempty"`
	Dequeues  int64     `json:"dequeues,omitempty"`

	Error string `json:"error,omitempty"`
}

// Seen is what a container found that an earlier container of the same
// replica left behind.
type Seen struct {
	Marker          bool `json:"marker"`           // the file under /var/lib/specplan (writable layer)
	ShmFile         bool `json:"shm_file"`         // the file in /dev/shm
	SysVShm         int  `json:"sysv_shm"`         // System V shared memory segments with the probe's key
	SysVMsg         int  `json:"sysv_msg"`         // System V message queues with the probe's key
	SysVIPCReadable bool `json:"sysvipc_readable"` // /proc/sysvipc could be read
}

func emit(w io.Writer, e Event) {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	data, _ := json.Marshal(e)
	fmt.Fprintln(w, string(data))
}
