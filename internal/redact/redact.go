package redact

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"
)

// Redactor applies exact-value scrubbing and then the secret scanner.
type Redactor struct {
	Scrub   *Scrubber
	Scanner Scanner
}

// Texts returns docs with every known secret scrubbed, then scans the scrubbed
// docs, adds whatever the scanner found to the scrub set, and scrubs again. It
// fails closed: on any error it returns no text at all.
func (r Redactor) Texts(ctx context.Context, docs []string) ([]string, error) {
	if r.Scrub == nil {
		return nil, errors.New("redact: no scrubber")
	}
	if r.Scanner == nil {
		return nil, errors.New("redact: no secret scanner")
	}
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = r.Scrub.String(d)
	}
	found, err := r.Scanner.Scan(ctx, out)
	if err != nil {
		return nil, fmt.Errorf("redact: %w", err)
	}
	if len(found) == 0 {
		return out, nil
	}
	for _, s := range found {
		r.Scrub.AddSecret(s)
	}
	for i := range out {
		out[i] = r.Scrub.String(out[i])
	}
	return out, nil
}

// Truncate cuts s to at most n bytes on a rune boundary and marks the cut. Always
// truncate after redacting, never before, so a cut can't leave part of a secret
// that the scrubber would no longer recognise.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "\n... (truncated)"
	cut := n - len(mark)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}
