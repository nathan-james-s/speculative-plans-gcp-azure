package gcp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/run/apiv2/runpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

func TestEncodeDocID(t *testing.T) {
	cases := map[string]string{
		"payments-dev":       "payments-dev",
		"google:dev@x.y":     "google:dev@x.y",
		"00000000000000-abc": "00000000000000-abc",
		"ws-a/1":             "~d3MtYS8x",
		"github:1/2/ws-a":    "~Z2l0aHViOjEvMi93cy1h",
		"a%2Fb":              "~YSUyRmI",
		".":                  "~Lg",
		"..":                 "~Li4",
		"__name__":           "~X19uYW1lX18",
		"~x":                 "~fng",
		"_x_":                "~X3hf",
		"a b":                "~YSBi",
		"a?>?":               "~YT8-Pw", // base64 "+" becomes "-", as in modules/gcp-workspace
		"???":                "~Pz8_",   // base64 "/" becomes "_"
	}
	seen := map[string]string{}
	for in, want := range cases {
		got := EncodeDocID(in)
		if got != want {
			t.Errorf("EncodeDocID(%q) = %q, want %q", in, got, want)
		}
		if strings.Contains(got, "/") {
			t.Errorf("EncodeDocID(%q) = %q contains a slash", in, got)
		}
		if prev, ok := seen[got]; ok {
			t.Errorf("EncodeDocID collides for %q and %q", in, prev)
		}
		seen[got] = in
	}
	// A plain key can't look like an encoded one.
	if EncodeDocID("~d3MtYS8x") == EncodeDocID("ws-a/1") {
		t.Fatal("encoded and literal forms collide")
	}
}

func TestStateObject(t *testing.T) {
	for in, want := range map[string]string{
		"":              "default.tfstate",
		"ws-a/unit1":    "ws-a/unit1/default.tfstate",
		"ws-a/unit1/":   "ws-a/unit1/default.tfstate",
		"/ws-a/unit1":   "ws-a/unit1/default.tfstate",
		"payments-dev/": "payments-dev/default.tfstate",
	} {
		if got := StateObject(in); got != want {
			t.Errorf("StateObject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseStores(t *testing.T) {
	full := map[string]string{
		StoreRecords:  "projects/p1/databases/specplan",
		StoreBlobs:    "specplan-platform-abc",
		StoreSecrets:  "projects/p1",
		StoreDispatch: "projects/p1/locations/us-central1/jobs/specplan-ws-{workspace}",
	}
	e, err := ParseStores(full, false)
	if err != nil {
		t.Fatal(err)
	}
	if e.Project != "p1" || e.Database != "specplan" || e.Bucket != "specplan-platform-abc" {
		t.Fatalf("parsed %+v", e)
	}

	runner := map[string]string{StoreBlobs: "b", StoreSecrets: "projects/p1"}
	if _, err := ParseStores(runner, true); err != nil {
		t.Fatalf("runner config without records or dispatch: %v", err)
	}
	if _, err := ParseStores(runner, false); err == nil {
		t.Fatal("API config without records and dispatch must fail")
	}

	bad := []map[string]string{
		{StoreBlobs: "", StoreSecrets: "projects/p1"},
		{StoreBlobs: "b/x", StoreSecrets: "projects/p1"},
		{StoreBlobs: "b", StoreSecrets: "p1"},
		{StoreBlobs: "b", StoreSecrets: "projects/p1/locations/x"},
	}
	for _, m := range bad {
		if _, err := ParseStores(m, true); err == nil {
			t.Errorf("ParseStores(%v) succeeded", m)
		}
	}
	mismatch := maps(full, StoreRecords, "projects/other/databases/specplan")
	if _, err := ParseStores(mismatch, false); err == nil {
		t.Error("records and secrets in different projects must fail")
	}
	noPlaceholder := maps(full, StoreDispatch, "projects/p1/locations/r/jobs/fixed")
	if _, err := ParseStores(noPlaceholder, false); err == nil {
		t.Error("dispatch template without a placeholder must fail")
	}
}

func maps(m map[string]string, k, v string) map[string]string {
	out := map[string]string{}
	for a, b := range m {
		out[a] = b
	}
	out[k] = v
	return out
}

type fakeJobs struct {
	reqs []*runpb.RunJobRequest
	err  error
}

func (f *fakeJobs) RunJob(_ context.Context, req *runpb.RunJobRequest) (string, error) {
	f.reqs = append(f.reqs, req)
	return "op", f.err
}

func TestDispatcherSendsOnlyTheRunID(t *testing.T) {
	f := &fakeJobs{}
	d, err := newDispatcher(f, "projects/p/locations/r/jobs/specplan-ws-{workspace}")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Dispatch(context.Background(), "payments-dev", "01JABCDEF"); err != nil {
		t.Fatal(err)
	}
	if len(f.reqs) != 1 {
		t.Fatalf("%d RunJob calls, want 1", len(f.reqs))
	}
	req := f.reqs[0]
	if req.GetName() != "projects/p/locations/r/jobs/specplan-ws-payments-dev" {
		t.Fatalf("job name = %q", req.GetName())
	}
	o := req.GetOverrides()
	if o.GetTaskCount() != 0 || o.GetTimeout() != nil || len(o.GetContainerOverrides()) != 1 {
		t.Fatalf("overrides must carry only the run ID: %v", o)
	}
	c := o.GetContainerOverrides()[0]
	if len(c.GetArgs()) != 0 || c.GetClearArgs() || c.GetName() != "" {
		t.Fatalf("container override must not touch args or name: %v", c)
	}
	var env []string
	for _, e := range c.GetEnv() {
		env = append(env, e.GetName()+"="+e.GetValue())
	}
	if !slices.Equal(env, []string{RunIDEnv + "=01JABCDEF"}) {
		t.Fatalf("env overrides = %v", env)
	}
}

func TestDispatcherRejectsBadInput(t *testing.T) {
	f := &fakeJobs{}
	d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
	for _, c := range []struct{ ws, id string }{
		{"Payments", "r1"},
		{"a", "r1"},
		{"ws/../other", "r1"},
		{"payments-dev", ""},
		{"payments-dev", "r1;rm"},
		{"payments-dev", strings.Repeat("a", 129)},
	} {
		if err := d.Dispatch(context.Background(), c.ws, c.id); err == nil {
			t.Errorf("Dispatch(%q, %q) succeeded", c.ws, c.id)
		}
	}
	if len(f.reqs) != 0 {
		t.Fatalf("rejected input reached the API %d times", len(f.reqs))
	}
}

func TestDispatcherReturnsAPIErrors(t *testing.T) {
	boom := errors.New("permission denied")
	d, _ := newDispatcher(&fakeJobs{err: boom}, "projects/p/locations/r/jobs/x-{workspace}")
	if err := d.Dispatch(context.Background(), "payments-dev", "r1"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped API error", err)
	}
}

// seqJobs answers RunJob with errs in turn, then nil.
type seqJobs struct {
	errs  []error
	calls int
}

func (f *seqJobs) RunJob(context.Context, *runpb.RunJobRequest) (string, error) {
	f.calls++
	if f.calls <= len(f.errs) {
		return "", f.errs[f.calls-1]
	}
	return "op", nil
}

func quotaErr() error {
	return status.Error(codes.ResourceExhausted, "Quota exceeded for quota metric 'Job run requests'")
}

func TestDispatcherRetriesQuotaRefusals(t *testing.T) {
	f := &seqJobs{errs: []error{quotaErr(), quotaErr()}}
	d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
	var waits []time.Duration
	d.sleep = func(_ context.Context, w time.Duration) error { waits = append(waits, w); return nil }
	if err := d.Dispatch(context.Background(), "payments-dev", "r1"); err != nil {
		t.Fatal(err)
	}
	if f.calls != 3 || !slices.Equal(waits, []time.Duration{5 * time.Second, 10 * time.Second}) {
		t.Fatalf("calls %d, waits %v", f.calls, waits)
	}
}

func TestDispatcherGivesUpOnQuotaAfterItsBound(t *testing.T) {
	f := &seqJobs{errs: slices.Repeat([]error{quotaErr()}, 100)}
	d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
	d.retryFor = 30 * time.Second
	var waited time.Duration
	d.sleep = func(_ context.Context, w time.Duration) error { waited += w; return nil }
	err := d.Dispatch(context.Background(), "payments-dev", "r1")
	if status.Code(err) != codes.ResourceExhausted || !errors.Is(err, iface.ErrNotStarted) {
		t.Fatalf("err = %v, want the quota refusal, with nothing started", err)
	}
	// The fake sleep takes no time, so the bound is checked against the waits
	// the next attempt would add: 5 + 10 + 20 > 30 stops after two waits.
	if f.calls > 4 || waited > 30*time.Second {
		t.Fatalf("calls %d, waited %s", f.calls, waited)
	}
}

func TestDispatcherDoesNotRetryOtherErrors(t *testing.T) {
	f := &seqJobs{errs: []error{status.Error(codes.PermissionDenied, "no"), nil}}
	d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
	d.sleep = func(context.Context, time.Duration) error { t.Fatal("slept"); return nil }
	if err := d.Dispatch(context.Background(), "payments-dev", "r1"); err == nil || f.calls != 1 {
		t.Fatalf("err %v after %d calls", err, f.calls)
	}
}

func TestDispatcherStopsRetryingWhenTheRequestEnds(t *testing.T) {
	f := &seqJobs{errs: slices.Repeat([]error{quotaErr()}, 10)}
	d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.Dispatch(ctx, "payments-dev", "r1")
	if !errors.Is(err, context.Canceled) || f.calls != 1 {
		t.Fatalf("err %v after %d calls", err, f.calls)
	}
	// The one attempt was refused for quota, and none followed.
	if !errors.Is(err, iface.ErrNotStarted) {
		t.Fatalf("err %v, want ErrNotStarted", err)
	}
}

// Only an answer that refuses the request, or input never sent, says that no
// execution was started; anything that may have followed an accepted request
// does not.
func TestDispatcherNotStartedOnlyWhenCertain(t *testing.T) {
	for code, want := range map[codes.Code]bool{
		codes.InvalidArgument:    true,
		codes.NotFound:           true,
		codes.PermissionDenied:   true,
		codes.Unauthenticated:    true,
		codes.FailedPrecondition: true,
		codes.OutOfRange:         true,
		codes.Unimplemented:      true,
		codes.DeadlineExceeded:   false,
		codes.Unavailable:        false,
		codes.Unknown:            false,
		codes.Internal:           false,
		codes.Aborted:            false,
		codes.Canceled:           false,
		codes.AlreadyExists:      false,
		codes.DataLoss:           false,
	} {
		f := &seqJobs{errs: []error{status.Error(code, "x")}}
		d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
		d.sleep = func(context.Context, time.Duration) error { t.Fatal("slept"); return nil }
		err := d.Dispatch(context.Background(), "payments-dev", "r1")
		if err == nil || f.calls != 1 {
			t.Fatalf("%s: err %v after %d calls", code, err, f.calls)
		}
		if got := errors.Is(err, iface.ErrNotStarted); got != want {
			t.Errorf("%s: ErrNotStarted = %v, want %v (%v)", code, got, want, err)
		}
	}
	// An error with no status (a broken connection, a context error).
	for _, e := range []error{errors.New("connection reset by peer"), context.DeadlineExceeded} {
		d, _ := newDispatcher(&seqJobs{errs: []error{e}}, "projects/p/locations/r/jobs/x-{workspace}")
		if err := d.Dispatch(context.Background(), "payments-dev", "r1"); errors.Is(err, iface.ErrNotStarted) {
			t.Errorf("%v: ErrNotStarted", e)
		}
	}
	// Input that is never sent.
	f := &fakeJobs{}
	d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
	for _, c := range [][2]string{{"Payments", "r1"}, {"payments-dev", "../r1"}, {"payments-dev", ""}} {
		if err := d.Dispatch(context.Background(), c[0], c[1]); !errors.Is(err, iface.ErrNotStarted) {
			t.Errorf("Dispatch(%q, %q) = %v, want ErrNotStarted", c[0], c[1], err)
		}
	}
	if len(f.reqs) != 0 {
		t.Fatal("refused input reached the API")
	}
}

func TestValidSecretID(t *testing.T) {
	for _, ok := range []string{"atlas-readonly-public", "A_b-9"} {
		if !validSecretID(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "a/b", "../x", "x y", strings.Repeat("a", 256), "a/versions/1"} {
		if validSecretID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
