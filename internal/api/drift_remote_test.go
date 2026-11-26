package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// The GCP validation's drift results showed the uploader's local bare
// repository as the commit's remote (a path in their home directory) to every
// caller who checked the commit. A remote that is a local path or a file: URL is
// never recorded, whatever a client sends, and a commit recorded before that is
// shown without it. Credentials in a URL are stripped.
func TestDriftCodeNeverShowsALocalRemote(t *testing.T) {
	h := newHarness(t)
	for i, remote := range []string{"/Users/someone/work/origin.git", "file:///home/someone/origin.git", `C:\Users\someone\origin.git`, "../origin.git"} {
		rev := strings.Repeat(string("abcd"[i]), 40)
		src := map[string]any{"revision": rev, "dirty": false, "remote": remote}
		digest := h.uploadFrom(dev, filesOf(rev), src)
		run := h.startRun(dev, upstream("drift_refresh", digest, at(h, time.Duration(i)*time.Minute)))
		if c, ok := h.recordedCommit("payments", rev); !ok || c.Remote != "" {
			t.Errorf("%s: recorded commit %+v, want no remote", remote, c)
		}
		h.finish("payments", run.ID)
		if dc := h.result(dev, run.ID).DriftCode; dc == nil || dc.Remote != "" {
			t.Errorf("%s: drift_code %+v, want no remote", remote, dc)
		}
	}

	// Credentials in a network remote never reach the record.
	rev := strings.Repeat("e", 40)
	digest := h.uploadFrom(dev, filesOf(rev), map[string]any{"revision": rev, "dirty": false, "remote": "https://user:secret@example.invalid/repo.git?x=1"}) // #nosec G101 -- fake
	run := h.startRun(dev, upstream("drift_refresh", digest, at(h, time.Hour)))
	if c, _ := h.recordedCommit("payments", rev); c.Remote != "https://example.invalid/repo.git" {
		t.Errorf("recorded remote %q", c.Remote)
	}
	h.finish("payments", run.ID)

	// A commit recorded with a local path before the API refused them.
	c, ok := h.latest("payments")
	if !ok {
		t.Fatal("no latest commit")
	}
	c.Remote = "/Users/someone/origin.git"
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindRevision, latestKey("payments"), c, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	run = h.startRun(service, recorded("drift_refresh", ""))
	h.finish("payments", run.ID)
	if dc := h.result(service, run.ID).DriftCode; dc == nil || dc.Remote != "" {
		t.Errorf("old record's drift_code %+v, want no remote", dc)
	}
}
