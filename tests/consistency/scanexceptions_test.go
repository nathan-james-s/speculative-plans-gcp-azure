package consistency

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The release workflow stops on any critical vulnerability except the ones
// .trivyignore.yaml lists. An entry with no file would let the vulnerability
// through everywhere in both images, and one with no expiry date would let it
// through for ever, so each entry must name its file, give its reason, carry an
// expiry date that is a real date and not more than a year away, and be
// recorded in docs/decisions.md. The workflow must use the file it is checked
// against.
func TestScanExceptionsAreScopedDatedAndRecorded(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot, ".trivyignore.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	decisions, err := os.ReadFile(filepath.Join(repoRoot, "docs", "decisions.md"))
	if err != nil {
		t.Fatal(err)
	}
	entries := scanExceptions(string(data))
	for _, e := range entries {
		switch {
		case e.id == "":
			t.Errorf("an entry has no id: %+v", e)
		case len(e.paths) == 0:
			t.Errorf("%s: no paths; an exception must name the file it is for", e.id)
		case strings.TrimSpace(e.statement) == "":
			t.Errorf("%s: no statement giving the reason", e.id)
		case e.expires == "":
			t.Errorf("%s: no expired_at", e.id)
		}
		for _, p := range e.paths {
			if p == "" || strings.ContainsAny(p, "*?") {
				t.Errorf("%s: path %q must be one file, with no wildcard", e.id, p)
			}
		}
		if e.expires != "" {
			when, err := time.Parse("2006-01-02", e.expires)
			if err != nil {
				t.Errorf("%s: expired_at %q is not a date (YYYY-MM-DD)", e.id, e.expires)
			} else if when.After(time.Now().AddDate(1, 0, 0)) {
				t.Errorf("%s: expired_at %s is more than a year away", e.id, e.expires)
			}
		}
		if e.id != "" && !strings.Contains(string(decisions), e.id) {
			t.Errorf("%s is not recorded in docs/decisions.md", e.id)
		}
	}

	wf, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*trivyignores:\s*\.trivyignore\.yaml\s*$`).Match(wf) {
		t.Error("release.yml does not pass .trivyignore.yaml to the image scan")
	}
}

type scanException struct {
	id, statement, expires string
	paths                  []string
}

// scanExceptions reads the entries under "vulnerabilities:" in the layout the
// file uses: one "- id:" line per entry, then its keys, with paths as a list.
func scanExceptions(text string) []scanException {
	var out []scanException
	var cur *scanException
	inPaths := false
	value := func(s string) string { return strings.Trim(strings.TrimSpace(s), `"'`) }
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "- id:"); ok {
			out = append(out, scanException{id: value(rest)})
			cur = &out[len(out)-1]
			inPaths = false
			continue
		}
		if cur == nil {
			continue
		}
		if inPaths {
			if item, ok := strings.CutPrefix(line, "- "); ok {
				cur.paths = append(cur.paths, value(item))
				continue
			}
			inPaths = false
		}
		key, val, _ := strings.Cut(line, ":")
		switch key {
		case "paths":
			inPaths = true
		case "statement":
			cur.statement = value(val)
		case "expired_at":
			cur.expires = value(val)
		}
	}
	return out
}

// The reader itself: an entry missing each field must be seen as missing it.
func TestScanExceptionsReader(t *testing.T) {
	got := scanExceptions("vulnerabilities:\n  - id: CVE-1\n    paths:\n      - \"usr/bin/a\"\n    statement: \"why\"\n    expired_at: 2027-01-02\n  - id: CVE-2\n    statement: why\n")
	if len(got) != 2 || got[0].id != "CVE-1" || len(got[0].paths) != 1 || got[0].paths[0] != "usr/bin/a" ||
		got[0].statement != "why" || got[0].expires != "2027-01-02" {
		t.Fatalf("first entry: %+v", got)
	}
	if got[1].id != "CVE-2" || len(got[1].paths) != 0 || got[1].expires != "" {
		t.Fatalf("second entry: %+v", got[1])
	}
}
