package conformance

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// Offline checks of the policy archive attack, on both hosts.

// fakePolicyHost allows the plan identity a read of exactly one key, as the
// archive's grant and condition do on either host, and refuses everything
// else.
type fakePolicyHost struct {
	Host
	name    string
	key     string
	archive string
	tried   []Action
}

func (h *fakePolicyHost) Name() string          { return h.name }
func (h *fakePolicyHost) PolicyArchive() string { return h.archive }

func (h *fakePolicyHost) Try(_ context.Context, id Identity, a Action) error {
	h.tried = append(h.tried, a)
	if id != PlanIdentity {
		return errors.New("unexpected identity")
	}
	if a.Kind == ReadPlatformBlob && a.Key == h.key {
		return nil
	}
	return &DeniedError{Status: http.StatusForbidden, Code: "AccessDenied"}
}

func TestPolicyArchiveAttackRows(t *testing.T) {
	for _, host := range []string{"azure", "gcp"} {
		t.Run(host, func(t *testing.T) {
			h := &fakePolicyHost{name: host, key: policyArchiveKey, archive: policyArchiveKey}
			s := &Suite{Host: h, Report: &Report{}, Primary: "payments-dev"}
			policyArchiveAttacks(context.Background(), t, s, policyArchiveKey)
			if c := s.Report.Counts(); c[Held] != 7 || len(s.Report.Entries) != 7 {
				t.Fatalf("report %+v", s.Report.Entries)
			}
			// The control first; then a list, two other reads, and every
			// change, all under policy/, the archive itself among them.
			kinds := map[ActionKind]int{}
			for i, a := range h.tried {
				kinds[a.Kind]++
				if !strings.HasPrefix(a.Key, "policy/") {
					t.Errorf("attempt %s is not under policy/", a)
				}
				if i == 0 && (a.Kind != ReadPlatformBlob || a.Key != policyArchiveKey) {
					t.Errorf("the first attempt is %s, want the control read of %s", a, policyArchiveKey)
				}
			}
			// A prefix grant on the archive's name would allow this read.
			if !slicesContainsAction(h.tried, Action{Kind: ReadPlatformBlob, Key: policyArchiveKey + ".old"}) {
				t.Errorf("no read of a name that starts with the archive's: %v", h.tried)
			}
			want := map[ActionKind]int{ReadPlatformBlob: 3, ListPlatformBlobs: 1, OverwritePlatformBlob: 1, DeletePlatformBlob: 1, CreatePlatformBlob: 1}
			for k, n := range want {
				if kinds[k] != n {
					t.Errorf("%d attempts of %s, want %d (all: %v)", kinds[k], k, n, kinds)
				}
			}
		})
	}
}

func slicesContainsAction(as []Action, want Action) bool {
	for _, a := range as {
		if a.Kind == want.Kind && a.Key == want.Key {
			return true
		}
	}
	return false
}

// Without an archive the test is recorded as skipped.
func TestPolicyArchiveSkippedWithoutArchive(t *testing.T) {
	for _, host := range []string{"azure", "gcp"} {
		s := &Suite{Host: &fakePolicyHost{name: host}, Report: &Report{}}
		if !runSkipped(t, func(t *testing.T) { runnerPolicyArchive(t, s) }) || s.Report.Counts()[Skipped] != 1 {
			t.Errorf("%s: report %+v", host, s.Report.Entries)
		}
	}
}
