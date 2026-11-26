package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// sanitize removes control characters (except newline and tab) from server text
// before it reaches a terminal. Plan output carries values from submitted code and
// cloud state, so escape sequences in it must not drive the terminal.
func sanitize(s string) string {
	if !strings.ContainsFunc(s, isUnsafeRune) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isUnsafeRune(r) {
			return -1
		}
		return r
	}, s)
}

func isUnsafeRune(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return unicode.IsControl(r) || r == ' ' || r == ' ' || unicode.Is(unicode.Bidi_Control, r)
}

// renderer turns stream chunks into human output: progress on stderr, then plan
// text per unit and policy results on stdout.
type renderer struct {
	out, errOut io.Writer
	quiet       bool // --json: progress only, nothing on stdout
	section     string
	atLineStart bool
}

func newRenderer(out, errOut io.Writer, quiet bool) *renderer {
	return &renderer{out: out, errOut: errOut, quiet: quiet, atLineStart: true}
}

func (r *renderer) chunk(ch model.OutputChunk) {
	body := sanitize(ch.Body)
	unit := sanitize(ch.Unit)
	switch ch.Kind {
	case model.ChunkProgress:
		prefix := ""
		if unit != "" {
			prefix = "[" + unit + "] "
		}
		fmt.Fprintf(r.errOut, "%s%s\n", prefix, progressLine(body))
	case model.ChunkPlanText:
		r.text("plan", unit, body)
	case model.ChunkGenerated:
		r.text("generated configuration", unit, body)
	case model.ChunkPolicy:
		if r.quiet {
			return
		}
		r.endSection()
		r.section = ""
		fmt.Fprintf(r.out, "\n=== policy%s ===\n", unitSuffix(unit))
		var p struct {
			Result   string   `json:"result"`
			Messages []string `json:"messages"`
		}
		if json.Unmarshal([]byte(ch.Body), &p) == nil && p.Result != "" {
			fmt.Fprintf(r.out, "result: %s\n", sanitize(p.Result))
			for _, m := range p.Messages {
				fmt.Fprintf(r.out, "  - %s\n", sanitize(m))
			}
		} else {
			fmt.Fprintln(r.out, strings.TrimRight(body, "\n"))
		}
	case model.ChunkSummary, model.ChunkStatus:
		// The summary is in the result; the status ends the stream.
	default:
		// Unknown kinds from a newer server are shown as progress, never dropped.
		fmt.Fprintf(r.errOut, "%s%s\n", unitPrefix(unit), strings.TrimRight(body, "\n"))
	}
}

func (r *renderer) text(what, unit, body string) {
	if r.quiet {
		return
	}
	key := what + "\x00" + unit
	if r.section != key {
		r.endSection()
		fmt.Fprintf(r.out, "\n=== %s%s ===\n", what, unitSuffix(unit))
		r.section = key
		r.atLineStart = true
	}
	if body == "" {
		return
	}
	_, _ = io.WriteString(r.out, body)
	r.atLineStart = strings.HasSuffix(body, "\n")
}

// endSection finishes a partial last line.
func (r *renderer) endSection() {
	if !r.atLineStart {
		fmt.Fprintln(r.out)
		r.atLineStart = true
	}
}

func unitSuffix(unit string) string {
	if unit == "" {
		return ""
	}
	return ": " + unit
}

func unitPrefix(unit string) string {
	if unit == "" {
		return ""
	}
	return "[" + unit + "] "
}

// runExitCode maps a finished run to the contract's exit codes.
func runExitCode(run *gen.Run) int {
	if run == nil || run.Status == nil {
		return ExitError
	}
	switch model.RunStatus(*run.Status) {
	case model.StatusSucceeded:
		if run.ExitCode != nil {
			switch *run.ExitCode {
			case model.ExitNoChanges:
				return ExitNoChanges
			case model.ExitChanges:
				return ExitChanges
			}
		}
		return ExitError
	case model.StatusDenied, model.StatusRejected:
		check := ""
		if run.Denial != nil {
			check = deref(run.Denial.Check)
		}
		if code, ok := exitForCheck(check); ok && code != ExitError {
			return code
		}
		return ExitDenied
	}
	return ExitError
}

// combineExit picks the most serious exit code across several runs.
func combineExit(codes []int) int {
	rank := map[int]int{ExitAuth: 5, ExitDenied: 4, ExitError: 3, ExitChanges: 2, ExitNoChanges: 1}
	best := ExitNoChanges
	for _, c := range codes {
		if rank[c] > rank[best] {
			best = c
		}
	}
	return best
}

// describeRun is a one-line human description of a run.
func describeRun(run gen.Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "run %s", sanitize(deref(run.Id)))
	if w := deref(run.Workspace); w != "" {
		fmt.Fprintf(&b, " (workspace %s)", sanitize(w))
	}
	if run.Status != nil {
		fmt.Fprintf(&b, ": %s", *run.Status)
	}
	if model.RunStatus(derefStatus(run.Status)) == model.StatusSucceeded && run.ExitCode != nil {
		switch *run.ExitCode {
		case model.ExitNoChanges:
			b.WriteString(", no changes")
		case model.ExitChanges:
			b.WriteString(", changes present")
		}
	}
	if run.Denial != nil {
		fmt.Fprintf(&b, ", denied by check %q: %s", sanitize(deref(run.Denial.Check)), sanitize(deref(run.Denial.Message)))
	}
	return b.String()
}

func derefStatus(s *gen.RunStatus) gen.RunStatus {
	if s == nil {
		return ""
	}
	return *s
}

// printResult writes a full result in human form (used by `iac result`).
func printResult(w io.Writer, res gen.RunResult) {
	if res.Units != nil {
		for _, u := range *res.Units {
			name := sanitize(deref(u.Unit))
			if u.PlanText != nil {
				fmt.Fprintf(w, "\n=== plan%s ===\n%s", unitSuffix(name), sanitize(*u.PlanText))
				if !strings.HasSuffix(*u.PlanText, "\n") {
					fmt.Fprintln(w)
				}
			} else if u.Summary != nil && u.Summary.Counts != nil {
				c := u.Summary.Counts
				fmt.Fprintf(w, "\n=== plan%s ===\n%d to add, %d to change, %d to destroy, %d to import\n",
					unitSuffix(name), derefInt(c.Add), derefInt(c.Change), derefInt(c.Destroy), derefInt(c.Import))
			}
			if u.Generated != nil {
				fmt.Fprintf(w, "\n=== generated configuration%s ===\n%s\n", unitSuffix(name), sanitize(*u.Generated))
			}
			if u.Policy != nil && u.Policy.Result != nil {
				fmt.Fprintf(w, "\n=== policy%s ===\nresult: %s\n", unitSuffix(name), *u.Policy.Result)
				if u.Policy.Messages != nil {
					for _, m := range *u.Policy.Messages {
						fmt.Fprintf(w, "  - %s\n", sanitize(m))
					}
				}
			}
		}
	}
	if res.Run != nil {
		fmt.Fprintf(w, "\n%s\n", describeRun(*res.Run))
	}
	if res.DriftCode != nil {
		fmt.Fprintln(w, describeDriftCode(*res.DriftCode))
	}
}

// describeDriftCode says which commit a drift check ran on: "commit <sha>
// uploaded by <principal> at <time>", and the API's note. Every part is data.
func describeDriftCode(dc gen.DriftCode) string {
	var b strings.Builder
	fmt.Fprintf(&b, "drift check of commit %s", sanitize(deref(dc.Revision)))
	if r := deref(dc.Remote); r != "" {
		fmt.Fprintf(&b, " of %s", sanitize(r))
	}
	fmt.Fprintf(&b, " uploaded by %s", sanitize(deref(dc.UploadedBy)))
	if dc.UploadedAt != nil {
		fmt.Fprintf(&b, " at %s", dc.UploadedAt.UTC().Format(time.RFC3339))
	}
	switch {
	case dc.Selected != nil && *dc.Selected == gen.DriftCodeSelected("uploaded") && dc.Latest != nil && *dc.Latest:
		b.WriteString("; recorded as the workspace's latest default-branch commit")
	case dc.Selected != nil && *dc.Selected == gen.DriftCodeSelected("latest"):
		b.WriteString("; the workspace's latest recorded default-branch commit")
	}
	if n := deref(dc.Note); n != "" {
		fmt.Fprintf(&b, "\n  %s", sanitize(n))
	}
	return b.String()
}

// withOmitted is a result as --json prints it: the RunResult, plus
// omitted_files when the CLI uploaded the bundle.
func withOmitted(res gen.RunResult, omitted *int) any {
	if omitted == nil {
		return res
	}
	return struct {
		gen.RunResult
		OmittedFiles int `json:"omitted_files"`
	}{res, *omitted}
}

// writeJSON prints v as indented JSON.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
