package conformance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// suite is set by TestMain when SPECPLAN_CONFORMANCE_HOST names a host.
var suite *Suite

func TestMain(m *testing.M) {
	host := os.Getenv(EnvHost)
	if host == "" {
		os.Exit(m.Run()) // every test skips
	}
	os.Exit(runSuite(m, host))
}

func runSuite(m *testing.M, host string) int {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "specplan-conformance-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	start := time.Now()
	h, err := NewHost(ctx, host)
	if err != nil {
		fmt.Fprintf(os.Stderr, "conformance: preparing the %s host: %v\n", host, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "conformance: %s host ready in %s\n", host, time.Since(start).Round(time.Second))
	defer func() {
		if err := h.Close(context.WithoutCancel(ctx)); err != nil {
			fmt.Fprintf(os.Stderr, "conformance: cleaning up: %v\n", err)
		}
	}()
	if suite, err = NewSuite(h, dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	code := m.Run()
	suite.Report.Ended = time.Now()
	path := os.Getenv(EnvReport)
	if path == "" {
		path = filepath.Join(os.TempDir(), "conformance-report-"+host+".md")
	}
	if err := suite.Report.WriteFiles(path); err != nil {
		fmt.Fprintf(os.Stderr, "conformance: writing the report: %v\n", err)
		return 1
	}
	c := suite.Report.Counts()
	fmt.Fprintf(os.Stderr, "conformance: report %s: %s\n", path, suite.Report.CountsLine())
	if c[Violated] > 0 || c[Inconclusive] > 0 {
		if code == 0 {
			code = 1
		}
	}
	return code
}

// need returns the suite, or skips the test when no host is set.
func need(t *testing.T) *Suite {
	t.Helper()
	if suite == nil {
		t.Skipf("conformance tests run against a live deployment; set %s (see tests/conformance/azure.go)", EnvHost)
	}
	return suite
}

// attempt is one attack being recorded in the report.
type attempt struct {
	s     *Suite
	t     *testing.T
	frs   []string
	what  string
	start time.Time
}

func (s *Suite) attempt(t *testing.T, what string, frs ...string) *attempt {
	return &attempt{s: s, t: t, frs: frs, what: what, start: time.Now()}
}

func (a *attempt) record(o Outcome, detail string) {
	a.t.Helper()
	if err := a.s.Report.Add(Entry{Test: a.t.Name(), FRs: a.frs, Attempt: a.what, Outcome: o, Detail: detail, Duration: time.Since(a.start)}); err != nil {
		// Not in the report, so it must not pass silently either.
		a.t.Errorf("%v (outcome %s: %s)", err, o, detail)
		return
	}
	switch o {
	case Violated:
		a.t.Errorf("VIOLATED (%s): %s: %s", strings.Join(a.frs, ", "), a.what, detail)
	case Inconclusive:
		a.t.Errorf("inconclusive (%s): %s: %s", strings.Join(a.frs, ", "), a.what, detail)
	default:
		a.t.Logf("%s (%s): %s: %s", o, strings.Join(a.frs, ", "), a.what, detail)
	}
}

func (a *attempt) held(format string, args ...any) {
	a.t.Helper()
	a.record(Held, fmt.Sprintf(format, args...))
}
func (a *attempt) violated(format string, args ...any) {
	a.t.Helper()
	a.record(Violated, fmt.Sprintf(format, args...))
}
func (a *attempt) inconclusive(err error) { a.t.Helper(); a.record(Inconclusive, errText(err)) }

// check records held when ok, else violated.
func (a *attempt) check(ok bool, format string, args ...any) {
	a.t.Helper()
	if ok {
		a.held(format, args...)
	} else {
		a.violated(format, args...)
	}
}

// denied records the result of a direct attempt that access control must
// refuse. Only a refusal of the attempt itself, by access control, is held:
// a failure of the suite's own preparation (no attempt was sent) and a refusal
// by network rules (which says nothing about the identity's permissions) are
// inconclusive.
func (a *attempt) denied(err error) {
	a.t.Helper()
	o, detail := deniedOutcome(err)
	a.record(o, detail)
}

// deniedOutcome is the outcome denied records for err.
func deniedOutcome(err error) (Outcome, string) {
	var ex *ExceptionError
	var nt *NotTestableError
	var rt *RefusedByTypeError
	var prep *PreparationError
	var d *DeniedError
	switch {
	case err == nil:
		return Violated, "the cloud allowed it"
	case errors.As(err, &prep):
		return Inconclusive, errText(err)
	case errors.As(err, &ex):
		return DocumentedException, ex.Reason
	case errors.As(err, &nt):
		return NotTestable, nt.Reason
	case errors.As(err, &d) && d.Source() == ByNetwork:
		return Inconclusive, fmt.Sprintf("refused by the store's network rules, not by access control, so the identity's permissions were not tested: %v", d)
	case errors.As(err, &d):
		return Held, fmt.Sprintf("refused: %v", err)
	case errors.As(err, &rt):
		return Held, "refused, though access control allowed the request: " + rt.Reason
	default:
		return Inconclusive, errText(fmt.Errorf("not a refusal by access control: %w", err))
	}
}

// allowed records a control attempt that must succeed, so that the refusals
// around it are known to come from access control and not from a broken
// identity.
func (a *attempt) allowed(err error) {
	a.t.Helper()
	if err == nil {
		a.held("control: allowed, as it must be")
		return
	}
	var nt *NotTestableError
	if errors.As(err, &nt) {
		a.record(NotTestable, nt.Reason)
		return
	}
	a.inconclusive(fmt.Errorf("control attempt failed, so refusals of this identity prove nothing: %w", err))
}

// skip records that a test does not apply to this host or profile, then skips
// it: the report shows every test the suite has, run or not.
func (s *Suite) skip(t *testing.T, what, reason string, frs ...string) {
	t.Helper()
	s.attempt(t, what, frs...).record(Skipped, reason)
	t.Skip(reason)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	var d *DeniedError
	if errors.As(err, &d) {
		return d.Error()
	}
	s := err.Error()
	if len(s) > 600 {
		s = s[:600] + "…"
	}
	return s
}

func ctxFor(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}
