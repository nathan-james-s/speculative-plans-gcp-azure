package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// topLevelKeys returns the keys of one JSON object line in order, duplicates
// included.
func topLevelKeys(t *testing.T, line string) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(line))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not a JSON object: %q", line)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dec.Token(); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return keys
}

// Every audit log line is a JSON object with each key once, and carries the
// record's time in a field of its own. The GCP validation found the audit
// lines' "time" written twice (the JSON handler's and the record's), which
// Cloud Logging turned into one unparseable value in the audit log copy.
func TestAuditLogLinesHaveNoDuplicateKeys(t *testing.T) {
	h := newHarness(t)
	h.problem(http.MethodGet, "/v1/units?bundle_digest=sha256:00", stranger, nil) // a refusal, audited
	h.upload(dev, sampleFiles)

	n := 0
	for _, line := range strings.Split(strings.TrimSpace(h.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil || m["audit"] != true {
			continue
		}
		n++
		seen := map[string]bool{}
		for _, k := range topLevelKeys(t, line) {
			if seen[k] {
				t.Errorf("audit line has key %q twice: %s", k, line)
			}
			seen[k] = true
		}
		if m["msg"] != "audit" {
			continue
		}
		s, _ := m["record_time"].(string)
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			t.Errorf("audit line's record_time %q: %v", s, err)
		}
	}
	if n == 0 {
		t.Fatalf("no audit lines in the log:\n%s", h.logs.String())
	}
}
