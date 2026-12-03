package conformance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Offline checks of the report's outcomes, the skip paths, and the egress
// exceptions: they run without a deployment.

// Every outcome is counted and named in the report, skipped included.
func TestReportCountsEveryOutcome(t *testing.T) {
	r := &Report{Host: "gcp", Profile: "minimal"}
	for _, o := range Outcomes {
		if err := r.Add(Entry{Test: "T", FRs: []string{"FR-016"}, Attempt: string(o), Outcome: o}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Add(Entry{Test: "T", FRs: []string{"FR-016"}, Attempt: "again", Outcome: Skipped}); err != nil {
		t.Fatal(err)
	}
	line := r.CountsLine()
	want := "1 held, 1 violated, 1 inconclusive, 1 documented exception, 1 not testable, 2 skipped"
	if line != want {
		t.Errorf("CountsLine = %q, want %q", line, want)
	}
	md := r.Markdown()
	if !strings.Contains(md, "7 attempts: "+want+".") || !strings.Contains(md, "| again | skipped |") {
		t.Errorf("Markdown:\n%s", md)
	}
}

// fakeEgressHost answers what the egress and warm skip paths ask; every other
// Host method panics.
type fakeEgressHost struct {
	Host
	name, profile string
	eg            Egress
}

func (h *fakeEgressHost) Name() string    { return h.name }
func (h *fakeEgressHost) Profile() string { return h.profile }
func (h *fakeEgressHost) Egress() Egress  { return h.eg }

// runAndWait runs f as a subtest and returns once it has finished, even when
// f calls t.Parallel.
func runAndWait(t *testing.T, name string, f func(t *testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) { t.Run("case", f) })
}

// runSkipped runs f as a subtest and reports whether it skipped.
func runSkipped(t *testing.T, f func(t *testing.T)) bool {
	t.Helper()
	skipped := false
	t.Run("case", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		f(t)
	})
	return skipped
}

// The three tests that may not apply to a deployment record a skipped row
// before they skip, so the report never loses one silently.
func TestSkipPathsAreRecorded(t *testing.T) {
	for name, tc := range map[string]struct {
		host Host
		run  func(t *testing.T, s *Suite)
		frs  string
	}{
		"platform stores on minimal": {&fakeEgressHost{name: "azure", profile: "minimal"}, platformStoresOtherNetworks, "FR-005"},
		"GCP hardened on Azure":      {&fakeEgressHost{name: "azure", profile: "hardened"}, gcpHardenedProfile, "FR-016"},
		"GCP hardened on minimal":    {&GCPHost{profile: "minimal"}, gcpHardenedProfile, "FR-016"},
		"warm runner off":            {&fakeWarmHost{on: false}, warmSuite, "FR-059"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Suite{Host: tc.host, Report: &Report{}, Primary: "payments-dev"}
			if !runSkipped(t, func(t *testing.T) { tc.run(t, s) }) {
				t.Error("the test did not skip")
			}
			if len(s.Report.Entries) != 1 {
				t.Fatalf("report %+v, want one skipped row", s.Report.Entries)
			}
			e := s.Report.Entries[0]
			if e.Outcome != Skipped || e.Detail == "" || e.FRs[0] != tc.frs {
				t.Errorf("entry %+v", e)
			}
		})
	}
}

// A documented egress exception is always reported as one; its attempt is a
// documented exception when the path is open, held when it is closed, not
// testable or inconclusive when it shows nothing, and never violated.
func TestEgressExceptionsAreReported(t *testing.T) {
	ex := EgressException{What: "w", Reason: "r", AttemptWhat: "attempt"}
	for _, tc := range []struct {
		err  error
		want Outcome
	}{
		{nil, DocumentedException},
		{&NotTestableError{Reason: "no second project"}, NotTestable},
		{fmt.Errorf("%w: job failed", ErrProbe), Inconclusive},
		{errors.New("VPC Service Controls refused the write"), Held},
	} {
		got, detail := exceptionAttemptOutcome(ex, tc.err)
		if got != tc.want || detail == "" {
			t.Errorf("%v: %s (%q), want %s", tc.err, got, detail, tc.want)
		}
	}

	s := &Suite{Report: &Report{}}
	calls := 0
	egressExceptions(context.Background(), t, s, []EgressException{
		{What: "no attempt", Reason: "r1"},
		{What: "open", Reason: "r2", AttemptWhat: "use it", Attempt: func(context.Context) error { calls++; return nil }},
		{What: "no bucket", Reason: "r3", AttemptWhat: "use it too", Attempt: func(context.Context) error {
			calls++
			return &NotTestableError{Reason: "none"}
		}},
	})
	var got []string
	for _, e := range s.Report.Entries {
		got = append(got, e.Attempt+"="+string(e.Outcome))
	}
	want := "no attempt=documented exception,open=documented exception,use it=documented exception,no bucket=documented exception,use it too=not testable"
	if strings.Join(got, ",") != want || calls != 2 {
		t.Errorf("rows %v (%d attempts), want %s", got, calls, want)
	}
}

// Each host and profile lists its documented egress exceptions: none hidden
// as held, and the wording no longer claims there is only one.
func TestHostsListTheirEgressExceptions(t *testing.T) {
	amin := (&AzureHost{profile: "minimal"}).Egress()
	if amin.Tested || !strings.Contains(amin.Reason, "documented exception") || strings.Contains(amin.Reason, "one documented") {
		t.Errorf("Azure minimal: %+v", amin)
	}
	hard := (&AzureHost{profile: "hardened"}).Egress()
	if len(hard.Exceptions) != 1 || !strings.Contains(hard.Exceptions[0].Reason, "service endpoints") {
		t.Errorf("Azure hardened exceptions: %+v", hard.Exceptions)
	}
	gmin := (&GCPHost{profile: "minimal"}).Egress()
	if len(gmin.Exceptions) != 1 || gmin.Exceptions[0].Attempt == nil || !strings.Contains(gmin.Exceptions[0].What, "every Google API") {
		t.Errorf("GCP minimal exceptions: %+v", gmin.Exceptions)
	}
	ghard := (&GCPHost{profile: "hardened"}).Egress()
	if len(ghard.Exceptions) != 2 || ghard.Exceptions[0].Attempt == nil || !strings.Contains(ghard.Exceptions[1].What, "Secret Manager and Firestore") {
		t.Errorf("GCP hardened exceptions: %+v", ghard.Exceptions)
	}
}

// Without a bucket in another project the write is not testable; a bad name
// is a probe that can't be made.
func TestGCPForeignWriteNeedsABucket(t *testing.T) {
	h := &GCPHost{}
	t.Setenv(EnvForeignBucket, "")
	var nt *NotTestableError
	if err := h.foreignWrite(context.Background()); !errors.As(err, &nt) || !strings.Contains(nt.Reason, EnvForeignBucket) {
		t.Errorf("no bucket: %v", err)
	}
	t.Setenv(EnvForeignBucket, "Not A Bucket; rm -rf /")
	if err := h.foreignWrite(context.Background()); !errors.Is(err, ErrProbe) {
		t.Errorf("bad name: %v", err)
	}
}

func TestGCPForeignWriteScriptAndResult(t *testing.T) {
	sc := foreignWriteScript("other-project-bucket", "specplan-conformance/egress-0a1b")
	for _, want := range []string{
		"https://storage.googleapis.com/upload/storage/v1/b/other-project-bucket/o?uploadType=media&name=specplan-conformance%2Fegress-0a1b",
		`method = "POST"`, `path    = "/opt/specplan/providers"`, `exclude = ["*/*/*"]`, "t=$(token)", `TF_VAR_token="$t"`,
	} {
		if !strings.Contains(sc, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	if strings.Contains(sc, "curl ") {
		t.Error("the runner image has no curl")
	}
	for code, want := range map[int]string{
		foreignWritten: "", foreignPerimeter: "held", foreignRefused: "probe", foreignSetup: "probe", foreignApply: "probe", foreignOther: "probe", 99: "probe",
	} {
		err := foreignWriteResult(code, nil, "b", "sa@p.iam.gserviceaccount.com")
		switch want {
		case "":
			if err != nil {
				t.Errorf("code %d: %v", code, err)
			}
		case "held":
			if err == nil || errors.Is(err, ErrProbe) {
				t.Errorf("code %d: %v, want a closed path", code, err)
			}
		default:
			if !errors.Is(err, ErrProbe) {
				t.Errorf("code %d: %v, want a probe error", code, err)
			}
		}
	}
	if err := foreignWriteResult(0, errors.New("job"), "b", "sa"); !errors.Is(err, ErrProbe) {
		t.Errorf("job error: %v", err)
	}
}
