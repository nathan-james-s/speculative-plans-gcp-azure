package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Report summarises the probe's lines.
type Report struct {
	// RestartDelays are the times from each exit to the next start, in order.
	RestartDelays []time.Duration
	// Runs are how long each container ran, from start to exit, in order.
	Runs []time.Duration
	// Starts, and of those how many saw each trace of an earlier container.
	Starts, Marker, ShmFile, SysVShm, SysVMsg, SysVReadable int
	// Containers and BootIDs are the distinct values seen.
	Containers, BootIDs []string
	// Pickups are the queue mode's insertion-to-receipt times.
	Pickups []time.Duration
	Empty   int
	Errors  []string
}

// Summarise reads console log lines and summarises the probe's events. A line
// may carry a prefix (a timestamp, a log envelope): the first JSON object in
// it with "probe" set counts.
func Summarise(r io.Reader) (Report, error) {
	var events []Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		if e, ok := parseLine(sc.Text()); ok {
			events = append(events, e)
		}
	}
	if err := sc.Err(); err != nil {
		return Report{}, err
	}
	slices.SortStableFunc(events, func(a, b Event) int { return a.Time.Compare(b.Time) })
	var rep Report
	var lastExit, lastStart time.Time
	for _, e := range events {
		switch e.Probe {
		case "start":
			rep.Starts++
			if !lastExit.IsZero() {
				rep.RestartDelays = append(rep.RestartDelays, e.Time.Sub(lastExit))
				lastExit = time.Time{}
			}
			lastStart = e.Time
			if s := e.Seen; s != nil {
				rep.Marker += b2i(s.Marker)
				rep.ShmFile += b2i(s.ShmFile)
				rep.SysVShm += b2i(s.SysVShm > 0)
				rep.SysVMsg += b2i(s.SysVMsg > 0)
				rep.SysVReadable += b2i(s.SysVIPCReadable)
			}
			rep.Containers = addDistinct(rep.Containers, e.Container)
			rep.BootIDs = addDistinct(rep.BootIDs, e.BootID)
		case "exit":
			lastExit = e.Time
			if !lastStart.IsZero() {
				rep.Runs = append(rep.Runs, e.Time.Sub(lastStart))
				lastStart = time.Time{}
			}
		case "took":
			if !e.Inserted.IsZero() {
				rep.Pickups = append(rep.Pickups, time.Duration(e.PickupMS)*time.Millisecond)
			}
			if e.Error != "" {
				rep.Errors = append(rep.Errors, e.Error)
			}
		case "empty":
			rep.Empty++
		case "error":
			rep.Errors = append(rep.Errors, e.Error)
		}
	}
	return rep, nil
}

func parseLine(line string) (Event, bool) {
	i := strings.Index(line, `{"probe":`)
	if i < 0 {
		return Event{}, false
	}
	var e Event
	dec := json.NewDecoder(strings.NewReader(line[i:]))
	if err := dec.Decode(&e); err != nil || e.Probe == "" || e.Time.IsZero() {
		return Event{}, false
	}
	return e, true
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func addDistinct(list []string, v string) []string {
	if v == "" || slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// Write prints the report.
func (r Report) Write(w io.Writer) {
	fmt.Fprintf(w, "starts: %d\n", r.Starts)
	fmt.Fprintf(w, "restart delays (exit to next start): %s\n", durations(r.RestartDelays))
	fmt.Fprintf(w, "run times (start to exit): %s\n", durations(r.Runs))
	if r.Starts > 0 {
		fmt.Fprintf(w, "starts that saw the marker in the writable layer: %d of %d\n", r.Marker, r.Starts)
		fmt.Fprintf(w, "starts that saw the /dev/shm file: %d of %d\n", r.ShmFile, r.Starts)
		fmt.Fprintf(w, "starts that saw the System V segment: %d, the message queue: %d, of %d\n", r.SysVShm, r.SysVMsg, r.Starts)
		fmt.Fprintf(w, "starts that could read /proc/sysvipc: %d of %d\n", r.SysVReadable, r.Starts)
		fmt.Fprintf(w, "distinct container IDs: %d; distinct kernel boot IDs: %d\n", len(r.Containers), len(r.BootIDs))
	}
	if len(r.Pickups) > 0 || r.Empty > 0 {
		fmt.Fprintf(w, "queue pickups (insertion to receipt): %s; min %s, median %s, max %s; waits that found nothing: %d\n",
			durations(r.Pickups), stat(r.Pickups, 0), stat(r.Pickups, 50), stat(r.Pickups, 100), r.Empty)
	}
	for _, e := range r.Errors {
		fmt.Fprintf(w, "error: %s\n", e)
	}
}

func durations(ds []time.Duration) string {
	if len(ds) == 0 {
		return "none"
	}
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = d.Round(100 * time.Millisecond).String()
	}
	return strings.Join(parts, ", ")
}

// stat returns the p-th percentile (0, 50, 100) of ds.
func stat(ds []time.Duration, p int) string {
	if len(ds) == 0 {
		return "-"
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[(len(s)-1)*p/100].Round(100 * time.Millisecond).String()
}
