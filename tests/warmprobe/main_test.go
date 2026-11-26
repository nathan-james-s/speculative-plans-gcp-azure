package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
)

// The probe's logic, offline: what it reads from /proc, how it takes a
// message, and how its lines are summarised. The probe itself runs only in a
// Container App (README.md).

func TestCountKeyReadsTheSysVIPCTable(t *testing.T) {
	dir := t.TempDir()
	key := ipcKey
	shm := "       key      shmid perms                  size  cpid  lpid nattch   uid   gid  cuid  cgid      atime      dtime      ctime                   rss                  swap\n" +
		"  " + strconv.Itoa(key) + "          0   600                  4096    12     0      0     0     0     0     0          0          0 1732262400                     0                     0\n" +
		"           7          1   600                  4096    12     0      0     0     0     0     0          0          0 1732262400                     0                     0\n"
	if err := os.WriteFile(filepath.Join(dir, "shm"), []byte(shm), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "msg"), []byte("       key      msqid perms      cbytes       qnum lspid lrpid   uid   gid  cuid  cgid      stime      rtime      ctime\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nShm, nMsg, ok := countSysV(dir, key)
	if nShm != 1 || nMsg != 0 || !ok {
		t.Errorf("shm %d msg %d readable %v", nShm, nMsg, ok)
	}
	if _, _, ok := countSysV(filepath.Join(dir, "absent"), key); ok {
		t.Error("an unreadable table counted as readable")
	}
}

func TestFindContainerID(t *testing.T) {
	id := strings.Repeat("ab", 32)
	for text, want := range map[string]string{
		"0::/kubepods/besteffort/pod1/" + id:                                                id,
		"1234 5 0:6 /containers/" + strings.Repeat("cd", 32) + "/hostname /etc/hostname rw": strings.Repeat("cd", 32),
		"0::/": "",
	} {
		if got := findContainerID(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// A container sees no trace of an earlier one when there is none, and leaves
// its own for the next.
func TestRestartLeavesTraces(t *testing.T) {
	dir := t.TempDir()
	oldM, oldS, oldD := markerPath, shmPath, sysvipcDir
	markerPath, shmPath, sysvipcDir = filepath.Join(dir, "lib", "warm-used"), filepath.Join(dir, "shm", "probe"), filepath.Join(dir, "sysvipc")
	t.Cleanup(func() { markerPath, shmPath, sysvipcDir = oldM, oldS, oldD })
	var out bytes.Buffer
	for range 2 {
		if err := restart(&out, 0); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Summarise(&out)
	if err != nil {
		t.Fatal(err)
	}
	if r.Starts != 2 || r.Marker != 1 || r.ShmFile != 1 || len(r.RestartDelays) != 1 || len(r.Runs) != 2 {
		t.Errorf("report %+v", r)
	}
}

type fakeQueue struct {
	msgs    []*azqueue.DequeuedMessage
	deleted []string
	vis     int32
}

func (q *fakeQueue) DequeueMessage(_ context.Context, o *azqueue.DequeueMessageOptions) (azqueue.DequeueMessagesResponse, error) {
	q.vis = *o.VisibilityTimeout
	var resp azqueue.DequeueMessagesResponse
	if len(q.msgs) > 0 {
		resp.Messages = q.msgs[:1]
		q.msgs = q.msgs[1:]
	}
	return resp, nil
}

func (q *fakeQueue) DeleteMessage(_ context.Context, id, _ string, _ *azqueue.DeleteMessageOptions) (azqueue.DeleteMessageResponse, error) {
	q.deleted = append(q.deleted, id)
	return azqueue.DeleteMessageResponse{}, nil
}

// One message is received with the visibility timeout, deleted, and its pickup
// time recorded from its insertion.
func TestTakeOneMessage(t *testing.T) {
	inserted := time.Date(2026, 11, 22, 8, 0, 0, 0, time.UTC)
	now := inserted.Add(1500 * time.Millisecond)
	text := base64.StdEncoding.EncodeToString([]byte(`{"run_id":"01jd3k8v2m4n6p8q0r2s4t6v8w"}`))
	id, pop, n := "m1", "p1", int64(1)
	q := &fakeQueue{msgs: []*azqueue.DequeuedMessage{{MessageID: &id, PopReceipt: &pop, InsertionTime: &inserted, MessageText: &text, DequeueCount: &n}}}
	var out bytes.Buffer
	err := takeOne(context.Background(), &out, q, queueConfig{Visibility: 300 * time.Second, Wait: time.Minute}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if q.vis != 300 || len(q.deleted) != 1 || q.deleted[0] != "m1" {
		t.Errorf("visibility %d, deleted %v", q.vis, q.deleted)
	}
	lines := out.String()
	r, err := Summarise(&out)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Pickups) != 1 || r.Pickups[0] != 1500*time.Millisecond || !strings.Contains(lines, `"run_id":"01jd3k8v2m4n6p8q0r2s4t6v8w"`) {
		t.Errorf("report %+v\n%s", r, lines)
	}

	// An empty queue: the probe gives up after Wait.
	clock := inserted
	out.Reset()
	err = takeOne(context.Background(), &out, &fakeQueue{}, queueConfig{Wait: time.Second}, func() time.Time { clock = clock.Add(time.Second); return clock })
	if err != nil || !strings.Contains(out.String(), `"probe":"empty"`) {
		t.Errorf("empty queue: %v\n%s", err, out.String())
	}
}

// The report reads the probe's lines out of a console log, in time order, and
// measures from each exit to the next start.
func TestSummariseConsoleLog(t *testing.T) {
	log := strings.Join([]string{
		`2026-11-22T08:00:10Z stdout F {"probe":"exit","time":"2026-11-22T08:00:10Z"}`,
		`2026-11-22T08:00:05Z stdout F {"probe":"start","time":"2026-11-22T08:00:05Z","container":"c1","boot_id":"b","seen":{"marker":false,"shm_file":false,"sysv_shm":0,"sysv_msg":0,"sysvipc_readable":true}}`,
		`unrelated line`,
		`{"probe":"start","time":"2026-11-22T08:00:20.2Z","container":"c2","boot_id":"b","seen":{"marker":false,"shm_file":false,"sysv_shm":0,"sysv_msg":0,"sysvipc_readable":true}}`,
		`{"probe":"exit","time":"2026-11-22T08:00:25.2Z"}`,
		`{"probe":"start","time":"2026-11-22T08:00:45.5Z","container":"c3","boot_id":"b","seen":{"marker":true,"shm_file":false,"sysv_shm":1,"sysv_msg":0,"sysvipc_readable":true}}`,
		`{"probe":"error","time":"2026-11-22T08:00:46Z","error":"boom"}`,
	}, "\n")
	r, err := Summarise(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{10200 * time.Millisecond, 20300 * time.Millisecond}
	if len(r.RestartDelays) != 2 || r.RestartDelays[0] != want[0] || r.RestartDelays[1] != want[1] {
		t.Errorf("delays %v, want %v", r.RestartDelays, want)
	}
	if r.Starts != 3 || r.Marker != 1 || r.SysVShm != 1 || r.SysVReadable != 3 || len(r.Containers) != 3 || len(r.BootIDs) != 1 || len(r.Errors) != 1 {
		t.Errorf("report %+v", r)
	}
	var out bytes.Buffer
	r.Write(&out)
	if !strings.Contains(out.String(), "restart delays (exit to next start): 10.2s, 20.3s") {
		t.Errorf("written:\n%s", out.String())
	}
}

func TestRunIDForms(t *testing.T) {
	for text, want := range map[string]string{
		`{"run_id":"r1"}`: "r1",
		base64.StdEncoding.EncodeToString([]byte(`{"run_id":"r2"}`)): "r2",
		"not a message": "",
	} {
		if got := runID(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}
