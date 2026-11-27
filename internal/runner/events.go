package runner

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Progress is the body of a progress chunk. It carries a phase, a resource
// address, an action, and counts, and nothing else: no values and no tool text
// (research.md R6).
//
// What a unit's progress may say depends on whether the unit's outcome is
// known (failure.go). While a unit runs, its progress is phase-level only:
// start, validate, planning (and planning again, with the seconds elapsed,
// every heartbeatEvery), none of which depends on anything the unit's tools
// read. The progress OpenTofu's event stream gives (refresh counts, planned
// changes and drift by address, the change summary) is held in memory and
// written only once the unit has succeeded, just before its done chunk; for a
// unit that failed it is dropped, because which resources were planned before
// a plan failed, and how many, can spell a secret.
type Progress struct {
	Phase    string          `json:"phase"`
	Address  string          `json:"address,omitempty"`
	Action   string          `json:"action,omitempty"`
	Count    int             `json:"count,omitempty"`
	Counts   *ProgressCounts `json:"counts,omitempty"`
	ExitCode *int            `json:"exit_code,omitempty"`
	// Elapsed is the seconds since the unit began planning, on a planning
	// heartbeat.
	Elapsed int `json:"elapsed_s,omitempty"`
}

// ProgressCounts mirrors OpenTofu's change summary.
type ProgressCounts struct {
	Add     int `json:"add"`
	Change  int `json:"change"`
	Destroy int `json:"destroy"`
	Import  int `json:"import"`
}

// Progress phases.
const (
	PhaseStart    = "start"    // a unit began; emitted by the runner
	PhaseValidate = "validate" // the unit's static check began (static.go)
	PhasePlanning = "planning" // the unit passed its static check and its plan began; repeated as a heartbeat
	PhaseRefresh  = "refresh"  // resources refreshed (held until the unit succeeds)
	PhasePlan     = "plan"     // a planned change to one resource (held)
	PhaseDrift    = "drift"    // a resource changed outside OpenTofu (held)
	PhaseSummary  = "summary"  // the unit's change counts (held)
	PhaseDone     = "done"     // a unit finished, with its exit code
)

// event is the subset of OpenTofu's machine-readable UI events the runner reads.
// Message text (@message) is deliberately not decoded.
type event struct {
	Type   string `json:"type"`
	Change *struct {
		Resource struct {
			Addr string `json:"addr"`
		} `json:"resource"`
		Action string `json:"action"`
	} `json:"change"`
	Changes *struct {
		Add, Change, Remove, Import int
	} `json:"changes"`
	Diagnostic *struct {
		Severity string `json:"severity"`
		Summary  string `json:"summary"`
		Detail   string `json:"detail"`
		Address  string `json:"address"`
	} `json:"diagnostic"`
}

// eventReader turns the event stream into progress and keeps error
// diagnostics, which the runner shows only where they provably carry no value
// (failure.go). It never keeps any other text. The plan path's emit holds the
// progress until the unit's outcome is known (heldProgress).
type eventReader struct {
	emit             func(Progress)
	refreshed        int
	refreshDelivered bool
	errors           []string
	// diags are the error diagnostics, as OpenTofu reported them, that the
	// allowlist is judged on (failure.go).
	diags []diagnostic
	// dropped is set when an error diagnostic was not kept.
	dropped    bool
	errorBytes int
	sawSummary bool
	// overlong counts lines longer than maxEventLine, which were dropped. A
	// plan whose stream had one is reported as failed (overlongError).
	overlong int
}

// diagnostic is one error diagnostic of OpenTofu's event stream.
type diagnostic struct {
	Summary, Detail, Address string
}

// Limits on what the event stream may make the runner hold. One event is one
// line; a line longer than maxEventLine is read past, never kept, so a tool
// (or the code it evaluates) can't make the runner buffer an unbounded line.
// Error diagnostics are kept up to maxEventErrors bytes in all; the failure
// text is cut far below that after redaction.
const (
	maxEventLine   = 1 << 20
	maxEventErrors = 64 << 10
)

// overlongError is the failure text of a plan whose event stream had a line
// over the limit.
func overlongError(n int) string {
	return fmt.Sprintf("OpenTofu's event stream had %d line(s) longer than %d bytes, which the runner does not accept, so the plan's result is not used.", n, maxEventLine)
}

// read consumes the stream until EOF, so the tool never blocks on a full pipe.
// Lines that are not events are ignored; over-long lines are dropped and
// counted.
func (e *eventReader) read(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	dropping := false
	for {
		chunk, err := br.ReadSlice('\n')
		switch {
		case dropping:
		case len(line)+len(chunk) > maxEventLine:
			// Too long: drop what was kept of it and skip to its end.
			dropping, line = true, line[:0]
			e.overlong++
		default:
			line = append(line, chunk...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue // the same line goes on
		}
		if !dropping && len(line) > 0 {
			e.line(line)
		}
		line, dropping = line[:0], false
		if err != nil {
			break
		}
	}
	e.deliverRefresh()
}

// deliverRefresh emits the number of resources refreshed, once, at the end
// of the stream (heldProgress puts it first).
func (e *eventReader) deliverRefresh() {
	if e.refreshed > 0 && !e.refreshDelivered {
		e.refreshDelivered = true
		e.emit(Progress{Phase: PhaseRefresh, Count: e.refreshed})
	}
}

// keyMask stands in for a for_each key in a progress address.
const keyMask = `["…"]`

// progressAddress drops the string instance keys from a resource address.
// Progress chunks are written as the plan runs, one at a time, so they don't
// pass through the secret scan the rest of the output gets, and a for_each key
// can be any string the configuration computed, including a secret value. A key
// such as `module.db["prod"].aws_x.y["<value>"]` becomes
// `module.db["…"].aws_x.y["…"]`. Numeric count indexes can't carry a secret
// and are kept. Keys stay in the plan text and summary, which are redacted in
// full. Every character of a quoted key is dropped, including escaped quotes;
// an unterminated key drops the rest of the address.
func progressAddress(addr string) string {
	var b strings.Builder
	for i := 0; i < len(addr); i++ {
		if addr[i] != '[' || i+1 >= len(addr) || addr[i+1] != '"' {
			b.WriteByte(addr[i])
			continue
		}
		// Skip to the closing quote and bracket of the key.
		j := i + 2
		for j < len(addr) {
			if addr[j] == '\\' {
				j += 2
				continue
			}
			if addr[j] == '"' {
				break
			}
			j++
		}
		b.WriteString(keyMask)
		if j+1 < len(addr) && addr[j+1] == ']' {
			i = j + 1
			continue
		}
		// Malformed: drop everything after the opening bracket.
		break
	}
	return b.String()
}

func (e *eventReader) line(line []byte) {
	var ev event
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Type {
	case "refresh_complete":
		e.refreshed++
	case "planned_change", "resource_drift":
		if ev.Change == nil {
			return
		}
		phase := PhasePlan
		if ev.Type == "resource_drift" {
			phase = PhaseDrift
		}
		e.emit(Progress{Phase: phase, Address: progressAddress(ev.Change.Resource.Addr), Action: ev.Change.Action})
	case "change_summary":
		if ev.Changes == nil {
			return
		}
		e.sawSummary = true
		e.emit(Progress{Phase: PhaseSummary, Counts: &ProgressCounts{
			Add: ev.Changes.Add, Change: ev.Changes.Change, Destroy: ev.Changes.Remove, Import: ev.Changes.Import,
		}})
	case "diagnostic":
		if d := ev.Diagnostic; d != nil && d.Severity == "error" {
			msg := "Error: " + d.Summary
			if d.Address != "" {
				msg += " (" + d.Address + ")"
			}
			if d.Detail != "" {
				msg += "\n" + d.Detail
			}
			msg = strings.TrimSpace(msg)
			if e.errorBytes+len(msg) <= maxEventErrors {
				e.errors = append(e.errors, msg)
				e.diags = append(e.diags, diagnostic{Summary: d.Summary, Detail: d.Detail, Address: d.Address})
				e.errorBytes += len(msg)
			} else {
				// Not every error is kept, so none of them may be shown.
				e.dropped = true
			}
		}
	}
}
