package api

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

// A request body is bounded in time per route, not by a whole-request read
// timeout: a maximum-size bundle uploaded over a slow but steady connection
// succeeds even though it takes many idle timeouts, while a stalled upload, or
// one that drips in too slowly to finish within the route's deadline, is cut
// off.

const (
	testMaxBundle = 512 << 10
	testIdle      = 300 * time.Millisecond
)

// uploadHarness is a harness with a small bundle cap and short body timeouts:
// the upload route's deadline is testIdle plus its body limit at minRate.
func uploadHarness(t *testing.T, minRate int64) *harness {
	return newHarness(t, func(c *config.API, o *Options) {
		c.Limits.MaxBundleBytes = testMaxBundle
		c.Limits.MaxFileBytes = 64 << 10
		o.BodyIdleTimeout = testIdle
		o.MinBodyBytesPerSecond = minRate
	})
}

// maxBundleUpload announces a bundle whose files fill the bundle cap with text
// that hardly compresses, and returns its digest and the upload body.
func maxBundleUpload(h *harness) (string, []byte) {
	h.t.Helper()
	dir := h.t.TempDir()
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // repeatable test content, not a secret
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 "
	var paths []string
	for i := range testMaxBundle / (64 << 10) {
		var b strings.Builder
		for b.Len() < 64<<10 {
			if b.Len()%80 == 79 {
				b.WriteByte('\n')
				continue
			}
			b.WriteByte(letters[rng.IntN(len(letters))])
		}
		name := fmt.Sprintf("m%d.tf", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b.String()), 0o600); err != nil {
			h.t.Fatal(err)
		}
		paths = append(paths, name)
	}
	lim := bundle.DefaultLimits()
	lim.MaxBundleBytes, lim.MaxFileBytes = testMaxBundle, 64<<10
	p, err := bundle.Pack(dir, paths, lim)
	if err != nil {
		h.t.Fatal(err)
	}
	var ann struct{ Missing []string }
	h.json(http.MethodPost, "/v1/bundles", dev, map[string]any{"files": p.Manifest}, http.StatusOK, &ann)
	var buf bytes.Buffer
	if err := p.WriteUpload(&buf, ann.Missing); err != nil {
		h.t.Fatal(err)
	}
	return p.Digest, buf.Bytes()
}

// throttled sends data in chunks with a pause before each, and then, if stall
// is set, blocks (a client that stopped sending) until the test ends.
type throttled struct {
	data  []byte
	chunk int
	pause time.Duration
	stall chan struct{}
}

func (r *throttled) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		if r.stall != nil {
			<-r.stall
		}
		return 0, io.EOF
	}
	time.Sleep(r.pause)
	n := copy(p[:min(len(p), r.chunk)], r.data)
	r.data = r.data[n:]
	return n, nil
}

// put uploads body to digest's content and returns the status (0 when the
// connection failed) and how long the server took to answer.
func put(h *harness, digest string, body io.Reader) (int, string, time.Duration) {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPut, h.srv.URL+"/v1/bundles/"+digest+"/content", body)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+dev)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	took := time.Since(start)
	if err != nil {
		return 0, err.Error(), took
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data), took
}

func TestMaxBundleUploadOverAThrottledConnection(t *testing.T) {
	// The upload route's body limit (bundle cap plus tar overhead per file) at
	// this rate gives a deadline of about 3 seconds.
	h := uploadHarness(t, (testMaxBundle+int64(bundle.DefaultLimits().MaxFiles)*2048)/3)
	digest, body := maxBundleUpload(h)
	// About 1.5 seconds, five times the idle timeout: chunks of a 40th of the
	// body, 40 ms apart.
	chunk := len(body)/40 + 1
	status, answer, took := put(h, digest, &throttled{data: body, chunk: chunk, pause: 40 * time.Millisecond})
	if status != http.StatusNoContent {
		t.Fatalf("throttled upload of %d bytes: %d %s", len(body), status, answer)
	}
	if took < 4*testIdle {
		t.Errorf("the upload took %v; the test needs it slower than several idle timeouts", took)
	}
	// The bundle is complete and usable.
	run := h.startRun(dev, planBody(digest, "payments"))
	if run.Status != "queued" {
		t.Errorf("run %+v", run)
	}
}

func TestStalledUploadIsCutOff(t *testing.T) {
	h := uploadHarness(t, 1<<30) // the deadline is about the idle timeout
	h2 := uploadHarness(t, (testMaxBundle+int64(bundle.DefaultLimits().MaxFiles)*2048)/3)
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })

	// Sends half, then nothing: cut off after the idle timeout.
	digest, body := maxBundleUpload(h2)
	status, answer, took := put(h2, digest, &throttled{data: body[:len(body)/2], chunk: 32 << 10, pause: time.Millisecond, stall: stall})
	if took > 10*testIdle {
		t.Errorf("a stalled upload held the request for %v", took)
	}
	t.Logf("stalled upload answered %d after %v", status, took)
	if status != 0 && (status != http.StatusBadRequest || !strings.Contains(answer, "stopped arriving")) {
		t.Errorf("stalled upload: %d %s", status, answer)
	}

	// Never stalls for an idle timeout, but drips in too slowly to finish
	// within the route's deadline: cut off at the deadline.
	digest, body = maxBundleUpload(h)
	start := time.Now()
	status, answer, _ = put(h, digest, &throttled{data: body, chunk: 512, pause: testIdle / 3})
	if took := time.Since(start); took > 3*h.api.bodyDeadline(testMaxBundle+int64(bundle.DefaultLimits().MaxFiles)*2048) {
		t.Errorf("a slow drip held the request for %v", took)
	}
	if status == http.StatusNoContent {
		t.Errorf("a drip slower than the minimum rate was accepted: %s", answer)
	}
}
