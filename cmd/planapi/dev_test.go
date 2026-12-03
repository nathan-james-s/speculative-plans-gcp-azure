package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

const devSeedJSON = `{
  "workspaces": [
    {"name": "payments-dev", "warm_runner": true,
     "state_locations": [{"cloud":"gcp","backend":"gcs","bucket":"state","prefix":"payments-dev/","workspace":"payments-dev"}]},
    {"name": "network-prod",
     "state_locations": [{"cloud":"gcp","backend":"gcs","bucket":"state","prefix":"network-prod/","workspace":"network-prod"}]}
  ],
  "assignments": []
}`

func TestSeedReadsTheWarmRunnerSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, []byte(devSeedJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	rs := memory.NewRecordStore()
	warm, err := seed(context.Background(), rs, path)
	if err != nil || !slices.Equal(warm, []string{"payments-dev"}) {
		t.Fatalf("warm %v, %v", warm, err)
	}
	// The switch configures the dev host; it is not part of the record.
	rec, err := rs.Get(context.Background(), iface.KindWorkspace, "payments-dev")
	if err != nil || strings.Contains(string(rec.Data), "warm") {
		t.Errorf("record %s, %v", rec.Data, err)
	}
}

func TestDevDuration(t *testing.T) {
	t.Setenv("SPECPLAN_DEV_JOB_DELAY", "")
	if d, err := devDuration("SPECPLAN_DEV_JOB_DELAY", time.Second); err != nil || d != time.Second {
		t.Errorf("default: %v %v", d, err)
	}
	for _, bad := range []string{"soon", "-1s", "5"} {
		t.Setenv("SPECPLAN_DEV_JOB_DELAY", bad)
		if _, err := devDuration("SPECPLAN_DEV_JOB_DELAY", time.Second); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The harness dev mode builds never has the tests' hook that keeps a look at a
// run's directory before it is removed (runner.DevHarness.BeforeRemove): no
// setting or variable turns it on.
func TestDevHarnessHasNoTestHook(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dev := &devDispatch{log: slog.New(slog.DiscardHandler)}
	host, _ := memory.NewHost(dev.run)
	if err := dev.start(ctx, host, model.ApprovedCatalog{}, nil); err != nil {
		t.Fatal(err)
	}
	h := dev.harness.Load()
	if h == nil || h.BeforeRemove != nil {
		t.Fatalf("dev harness %+v", h)
	}
}

// The dev host with one warm workspace: its runs are claimed by the warm
// runner and its delayed job finds the claim taken; another workspace's runs
// go straight to the job and write no claim.
func TestDevHostWarmRunner(t *testing.T) {
	t.Setenv("SPECPLAN_DEV_JOB_DELAY", "300ms")
	t.Setenv("SPECPLAN_DEV_WARM_RESTART_DELAY", "10ms")
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, []byte(devSeedJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dev := &devDispatch{log: slog.New(slog.DiscardHandler)}
	host, disp := memory.NewHost(dev.run)
	warm, err := seed(ctx, host.Records, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.start(ctx, host, model.ApprovedCatalog{}, warm); err != nil {
		t.Fatal(err)
	}

	// The runs have no request, so each execution stops at step 1 and reports
	// that: enough to see who executed it, with no tool started.
	ids := []string{"01jd3k8v2m4n6p8q0r2s4t6v8a", "01jd3k8v2m4n6p8q0r2s4t6v8b"}
	var nonces []string
	for _, id := range ids {
		if err := host.Dispatcher.Dispatch(ctx, "payments-dev", id); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return statusChunks(t, host.Blobs, "payments-dev", id) == 1 })
		c, err := runner.ReadClaim(ctx, host.Blobs, "payments-dev", id)
		if err != nil || c.Executor != model.ExecutorWarm || !c.Fresh {
			t.Fatalf("claim %+v, %v", c, err)
		}
		nonces = append(nonces, c.Nonce)
		// Let the job start, lose, and the warm runner come back.
		disp.Wait()
	}
	if nonces[0] == nonces[1] {
		t.Error("two warm runs had the same nonce")
	}
	for _, id := range ids {
		if n := statusChunks(t, host.Blobs, "payments-dev", id); n != 1 {
			t.Errorf("%s: %d status chunks", id, n)
		}
	}

	const other = "01jd3k8v2m4n6p8q0r2s4t6v8c"
	if err := host.Dispatcher.Dispatch(ctx, "network-prod", other); err != nil {
		t.Fatal(err)
	}
	disp.Wait()
	if statusChunks(t, host.Blobs, "network-prod", other) != 1 {
		t.Error("the other workspace's run did not run")
	}
	if ok, _ := host.Blobs.Exists(ctx, model.ClaimKey("network-prod", other)); ok {
		t.Error("a workspace without a warm runner wrote a claim")
	}
}

func statusChunks(t *testing.T, blobs iface.BlobStore, ws, id string) int {
	t.Helper()
	keys, err := blobs.List(context.Background(), model.ChunkPrefix(ws, id), "")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, k := range keys {
		if strings.HasSuffix(k, "/claim") {
			continue
		}
		rc, err := blobs.Get(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		_ = rc.Close()
		var c model.OutputChunk
		if json.Unmarshal(data, &c) == nil && c.Kind == model.ChunkStatus {
			n++
		}
	}
	return n
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
