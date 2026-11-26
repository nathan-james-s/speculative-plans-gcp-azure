package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// withUploadTimeouts shortens the CLI's timeouts for one test: every call but
// an upload must finish within call; an upload may take base plus its size at
// rate, and must make progress every idle.
func withUploadTimeouts(t *testing.T, call, base time.Duration, rate int64, idle time.Duration) {
	t.Helper()
	oldCall, oldBase, oldRate, oldIdle := callTimeout, uploadBase, uploadMinRate, uploadIdle
	callTimeout, uploadBase, uploadMinRate, uploadIdle = call, base, rate, idle
	t.Cleanup(func() { callTimeout, uploadBase, uploadMinRate, uploadIdle = oldCall, oldBase, oldRate, oldIdle })
}

func uploadClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL, EnvToken{Getenv: func(string) string { return "t" }, Name: "IAC_TOKEN"}, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// slowRead reads the body in chunks with a pause before each: a slow link,
// which backs up into the client's writes.
func slowRead(r io.Reader, chunk int, pause time.Duration) (int64, error) {
	buf := make([]byte, chunk)
	var total int64
	for {
		time.Sleep(pause)
		n, err := io.ReadFull(r, buf)
		total += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// A maximum-size bundle (64 MiB) over a throttled connection takes far longer
// than the timeout of an ordinary call, and still succeeds: its deadline is
// sized for its length. The whole body arrives, with its length declared.
func TestUploadOfAMaximumSizeBundleOverAThrottledConnection(t *testing.T) {
	const size = 64 << 20
	// Ordinary calls: 200 ms. The upload: 200 ms plus 64 MiB at 16 MiB/s, about
	// 4.2 s, and progress at least every 500 ms. The server reads at about
	// 32 MiB/s, so the upload takes about 2 s.
	withUploadTimeouts(t, 200*time.Millisecond, 200*time.Millisecond, 16<<20, 500*time.Millisecond)
	var got int64
	var declared string
	c := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		declared = r.Header.Get("Content-Length")
		n, err := slowRead(r.Body, 1<<20, 30*time.Millisecond)
		if err != nil {
			t.Errorf("server read: %v", err)
		}
		got = n
		w.WriteHeader(http.StatusNoContent)
	})
	body := bytes.Repeat([]byte("x"), size)
	start := time.Now()
	if err := c.Upload(context.Background(), strings.Repeat("a", 64), body); err != nil {
		t.Fatalf("throttled upload failed after %v: %v", time.Since(start), err)
	}
	if took := time.Since(start); took < 5*callTimeout {
		t.Errorf("the upload took %v; the test needs it well past the ordinary call timeout", took)
	}
	if got != size || declared != strconv.Itoa(size) {
		t.Errorf("server got %d bytes, Content-Length %q", got, declared)
	}
}

// An upload the server stops reading is cut off once it has made no progress
// for the idle time, long before its overall deadline.
func TestStalledUploadIsCutOffByTheCLI(t *testing.T) {
	withUploadTimeouts(t, time.Minute, time.Minute, 1<<20, 300*time.Millisecond)
	release := make(chan struct{})
	c := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, 1<<20) // reads a little, then stops
		<-release
	})
	t.Cleanup(func() { close(release) }) // before the server's Close, which waits for the handler
	body := bytes.Repeat([]byte("x"), 64<<20)
	start := time.Now()
	err := c.Upload(context.Background(), strings.Repeat("a", 64), body)
	took := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "no progress") {
		t.Fatalf("stalled upload: %v", err)
	}
	if took > 5*time.Second {
		t.Errorf("a stalled upload was cut off only after %v", took)
	}
}

// An upload whose body was sent but whose answer never comes is cut off at its
// overall deadline.
func TestUploadWithNoAnswerIsCutOff(t *testing.T) {
	withUploadTimeouts(t, time.Minute, 300*time.Millisecond, 1<<20, time.Minute)
	release := make(chan struct{})
	c := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-release
	})
	t.Cleanup(func() { close(release) })
	start := time.Now()
	err := c.Upload(context.Background(), strings.Repeat("a", 64), []byte("small"))
	if err == nil || !strings.Contains(err.Error(), "did not finish") || time.Since(start) > 5*time.Second {
		t.Fatalf("after %v: %v", time.Since(start), err)
	}
}
