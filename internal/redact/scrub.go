// Package redact removes secrets from run output before it leaves the runner.
//
// It is the second and third of the three redaction layers in research.md R7. The
// first, structural layer lives in package summary, which never renders a value
// under a sensitivity mask. This package adds:
//
//  1. exact-value scrubbing of every secret the runner loaded and every value that
//     sat under a sensitivity mask, in plain, base64, hex, URL-encoded, and
//     JSON-escaped forms (Scrubber), and
//  2. gitleaks as a secondary net, run with the platform's own configuration,
//     outside the bundle, with in-file allow comments ignored (Gitleaks).
//
// Arbitrary transformations of a secret (hashing, reversing, splitting) defeat
// exact-value scrubbing. That residual risk is recorded in the spec.
package redact

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// Placeholder replaces every scrubbed value.
const Placeholder = "[REDACTED]"

const (
	// MinSecretLen is the shortest loaded secret that is scrubbed. Every loaded
	// secret is a secret, so the bound only stops a degenerate one-character
	// value from erasing the whole output.
	MinSecretLen = 4
	// MinMaskedLen is the shortest masked value that is scrubbed. Masked values
	// include short non-secrets that happen to sit under a mask ("true", "443"),
	// and scrubbing those everywhere would make plan text unreadable. Values this
	// short are still never rendered by the structural layer.
	MinMaskedLen = 6
	// minEncodedCore is the shortest base64 fragment scrubbed for a secret that
	// may be embedded at an unknown offset inside a larger encoded blob.
	minEncodedCore = 12
	// minLine is the shortest line of a multi-line secret that is scrubbed on
	// its own, so a re-wrapped PEM block is still caught.
	minLine = 16
)

// Scrubber replaces known secret values, and their common encodings, with
// Placeholder. It is safe for concurrent use.
type Scrubber struct {
	mu       sync.Mutex
	needles  map[string]struct{}
	replacer *strings.Replacer // rebuilt lazily after an Add
}

// NewScrubber returns an empty scrubber.
func NewScrubber() *Scrubber {
	return &Scrubber{needles: map[string]struct{}{}}
}

// AddSecret adds a secret the runner loaded, such as a third-party credential.
func (s *Scrubber) AddSecret(v string) {
	if len(v) < MinSecretLen {
		return
	}
	s.add(v)
}

// AddMasked adds a value found under a sensitivity mask in plan data.
func (s *Scrubber) AddMasked(v string) {
	if len(v) < MinMaskedLen {
		return
	}
	s.add(v)
}

func (s *Scrubber) add(v string) {
	vs := Variants(v)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range vs {
		if _, ok := s.needles[n]; !ok {
			s.needles[n] = struct{}{}
			s.replacer = nil
		}
	}
}

// Len reports how many distinct strings the scrubber replaces.
func (s *Scrubber) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.needles)
}

func (s *Scrubber) current() *strings.Replacer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replacer != nil {
		return s.replacer
	}
	ns := make([]string, 0, len(s.needles))
	for n := range s.needles {
		ns = append(ns, n)
	}
	// strings.Replacer tries its patterns in argument order at each position, so
	// longest first makes the widest match win: an encoding that contains the
	// plain value is replaced whole.
	sort.Slice(ns, func(i, j int) bool {
		if len(ns[i]) != len(ns[j]) {
			return len(ns[i]) > len(ns[j])
		}
		return ns[i] < ns[j]
	})
	pairs := make([]string, 0, 2*len(ns))
	for _, n := range ns {
		pairs = append(pairs, n, Placeholder)
	}
	s.replacer = strings.NewReplacer(pairs...)
	return s.replacer
}

// String returns in with every known value replaced.
func (s *Scrubber) String(in string) string {
	if in == "" {
		return in
	}
	return s.current().Replace(in)
}

// Value returns a copy of a decoded JSON value with every string scrubbed. Map
// keys are scrubbed too, because a key can be a secret.
func (s *Scrubber) Value(v any) any {
	r := s.current()
	var walk func(any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			return r.Replace(t)
		case map[string]any:
			out := make(map[string]any, len(t))
			for k, e := range t {
				out[r.Replace(k)] = walk(e)
			}
			return out
		case []any:
			out := make([]any, len(t))
			for i, e := range t {
				out[i] = walk(e)
			}
			return out
		case json.Number:
			return json.Number(r.Replace(string(t)))
		}
		return v
	}
	return walk(v)
}

// Variants returns the forms of v that are scrubbed: the value itself; its
// JSON-escaped form; standard and URL-safe base64, padded and unpadded, plus the
// fragments that appear when v sits at any offset inside a larger base64 blob;
// lower- and upper-case hex; query and path URL-encoding; and, for a multi-line
// value, each long line on its own.
func Variants(v string) []string {
	set := map[string]struct{}{}
	put := func(x string) {
		if x != "" {
			set[x] = struct{}{}
		}
	}
	put(v)
	if b, err := json.Marshal(v); err == nil {
		put(string(b[1 : len(b)-1]))
	}
	raw := []byte(v)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		put(enc.EncodeToString(raw))
	}
	for _, core := range base64Cores(raw, base64.StdEncoding) {
		put(core)
	}
	for _, core := range base64Cores(raw, base64.URLEncoding) {
		put(core)
	}
	h := hex.EncodeToString(raw)
	put(h)
	put(strings.ToUpper(h))
	put(url.QueryEscape(v))
	put(url.PathEscape(v))
	if strings.ContainsAny(v, "\r\n") {
		for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if line = strings.TrimSpace(line); len(line) >= minLine {
				put(line)
			}
		}
	}
	out := make([]string, 0, len(set))
	for x := range set {
		out = append(out, x)
	}
	sort.Strings(out)
	return out
}

// base64Cores returns, for each of the three byte alignments v can have inside a
// larger value, the run of base64 characters that depends only on v's bytes. A
// secret embedded anywhere in an encoded blob contains one of them.
func base64Cores(v []byte, enc *base64.Encoding) []string {
	var out []string
	for k := 0; k < 3; k++ {
		// k bytes of unknown prefix share the first group with 3-k bytes of v.
		consumed, start := 0, 0
		if k > 0 {
			consumed, start = 3-k, 4
		}
		if len(v) <= consumed {
			continue
		}
		groups := (len(v) - consumed) / 3
		if groups*4 < minEncodedCore {
			continue
		}
		padded := append(make([]byte, k), v...)
		s := enc.EncodeToString(padded)
		out = append(out, s[start:start+groups*4])
	}
	return out
}
