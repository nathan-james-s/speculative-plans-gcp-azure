package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// sseEvent is one Server-Sent Event.
type sseEvent struct {
	ID   *int
	Name string
	Data string
}

// maxSSELine bounds one line of the stream.
const maxSSELine = 8 << 20

// readSSE parses an event stream, calling onEvent for each event and onLine for
// every line read (including keep-alive comments). It returns io.EOF when the
// stream ends cleanly, or the first read error.
func readSSE(r io.Reader, onLine func(), onEvent func(sseEvent) (stop bool)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxSSELine)
	var ev sseEvent
	var data []string
	hasData := false
	for sc.Scan() {
		onLine()
		line := sc.Text()
		if line == "" {
			if hasData || ev.Name != "" {
				ev.Data = strings.Join(data, "\n")
				if onEvent(ev) {
					return nil
				}
			}
			ev, data, hasData = sseEvent{}, nil, false
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			ev.Name = value
		case "data":
			data = append(data, value)
			hasData = true
		case "id":
			if n, err := strconv.Atoi(value); err == nil {
				ev.ID = &n
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}

// streamOpts tune reconnection.
type streamOpts struct {
	RetryDelay    time.Duration // first delay between reconnects; doubles to 30 s
	IdleTimeout   time.Duration // reconnect when nothing (not even a keep-alive) arrives
	MaxReconnects int           // consecutive reconnects without progress
}

// follow streams a run's events until its status event, reconnecting with
// Last-Event-ID when the stream drops. Events at or below the last seen index are
// skipped, so output has no gaps or duplicates.
func follow(ctx context.Context, c *Client, runID string, opts streamOpts, onChunk func(model.OutputChunk)) error {
	var last *int
	failures := 0
	delay := opts.RetryDelay
	for {
		progressed, done, err := followOnce(ctx, c, runID, opts.IdleTimeout, &last, onChunk)
		if done {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status != http.StatusTooManyRequests && ae.Status < 500 {
			return err // a 4xx won't fix itself
		}
		var ee *exitError
		if errors.As(err, &ee) {
			return err // e.g. not signed in
		}
		if progressed {
			failures, delay = 0, opts.RetryDelay
		}
		failures++
		if failures > opts.MaxReconnects {
			if err == nil {
				err = errors.New("stream ended before the run finished")
			}
			return fmt.Errorf("following run %s: gave up after %d reconnects: %w", runID, opts.MaxReconnects, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
	}
}

// followOnce reads one connection. progressed reports whether any new event
// arrived; done whether the status event did. The idle timer runs from the
// request, not from the response: a connection whose response headers never
// arrive (a dead connection the stream client, which has no overall timeout,
// would otherwise wait on for as long as TCP takes to give up) is abandoned and
// reopened like one that goes quiet.
func followOnce(ctx context.Context, c *Client, runID string, idle time.Duration, last **int, onChunk func(model.OutputChunk)) (progressed, done bool, err error) {
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(idle, cancel)
	defer timer.Stop()
	resp, err := c.openEvents(connCtx, runID, *last)
	if err != nil {
		return false, false, err
	}
	defer resp.Body.Close()

	timer.Reset(idle)
	err = readSSE(resp.Body, func() { timer.Reset(idle) }, func(ev sseEvent) bool {
		if ev.ID != nil && *last != nil && *ev.ID <= **last {
			return false // already seen before a reconnect
		}
		chunk := parseChunk(ev)
		if ev.ID != nil {
			id := *ev.ID
			*last = &id
		}
		progressed = true
		onChunk(chunk)
		if chunk.Kind == model.ChunkStatus {
			done = true
			return true
		}
		return false
	})
	if done {
		return progressed, true, nil
	}
	if errors.Is(err, io.EOF) {
		err = errors.New("stream closed before the run finished")
	}
	return progressed, false, err
}

// parseChunk decodes an event's data as an OutputChunk. The event name wins over
// the body's kind; data that isn't a chunk becomes the body.
func parseChunk(ev sseEvent) model.OutputChunk {
	var ch model.OutputChunk
	if err := json.Unmarshal([]byte(ev.Data), &ch); err != nil {
		ch = model.OutputChunk{Body: ev.Data}
	}
	if ev.Name != "" {
		ch.Kind = model.ChunkKind(ev.Name)
	}
	if ev.ID != nil {
		ch.Index = *ev.ID
	}
	return ch
}
