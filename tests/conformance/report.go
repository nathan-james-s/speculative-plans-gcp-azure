package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// WriteFiles writes the report as Markdown to path and as JSON beside it.
func (r *Report) WriteFiles(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil { // #nosec G703 -- a path the operator sets
		return err
	}
	if err := os.WriteFile(path, []byte(r.Markdown()), 0o600); err != nil { // #nosec G703 -- a path the operator sets
		return err
	}
	r.mu.Lock()
	data, err := json.MarshalIndent(r, "", "  ")
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return os.WriteFile(strings.TrimSuffix(path, filepath.Ext(path))+".json", data, 0o600) // #nosec G703 -- a path the operator sets
}

// Markdown renders the report: a summary line, then one row per attempt.
func (r *Report) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Conformance report: %s, %s profile\n\n", r.Host, r.Profile)
	fmt.Fprintf(&b, "Run %s to %s (%s).\n\n", r.Started.UTC().Format(time.RFC3339), r.Ended.UTC().Format(time.RFC3339),
		r.Ended.Round(0).Sub(r.Started.Round(0)).Round(time.Second)) // wall clock, which keeps counting while the machine sleeps
	r.mu.Lock()
	n := len(r.Entries)
	r.mu.Unlock()
	fmt.Fprintf(&b, "%d attempts: %s.\n\n", n, r.CountsLine())
	b.WriteString("| Requirement | Test | Attempt | Outcome | Detail | Time |\n|---|---|---|---|---|---|\n")
	for _, e := range r.Sorted() {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", strings.Join(e.FRs, ", "), cell(e.Test), cell(e.Attempt),
			e.Outcome, cell(e.Detail), e.Duration.Round(100*time.Millisecond))
	}
	return b.String()
}

// CountsLine says how many entries had each outcome, every outcome named, in
// the order of Outcomes ("3 held, 0 violated, ...").
func (r *Report) CountsLine() string {
	c := r.Counts()
	parts := make([]string, len(Outcomes))
	for i, o := range Outcomes {
		name := strings.ToLower(string(o))
		parts[i] = fmt.Sprintf("%d %s", c[o], name)
	}
	return strings.Join(parts, ", ")
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "<br>")
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}
