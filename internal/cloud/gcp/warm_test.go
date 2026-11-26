package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/run/apiv2/runpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	warmTemplate = "projects/p1-proj/topics/specplan-ws-{workspace}-warm"
	runID        = "01jd3k8v2m4n6p8q0r2s4t6v8a"
)

func warmStores(topics, list string) map[string]string {
	return map[string]string{ //nolint:gosec // store names and resource names, no secret
		StoreRecords:        "projects/p1-proj/databases/specplan",
		StoreBlobs:          "specplan-platform-abc",
		StoreSecrets:        "projects/p1-proj",
		StoreDispatch:       "projects/p1-proj/locations/us-central1/jobs/specplan-ws-{workspace}",
		StoreWarmTopics:     topics,
		StoreWarmWorkspaces: list,
	}
}

func TestParseStoresWarm(t *testing.T) {
	e, err := ParseStores(warmStores("", ""), false)
	if err != nil || len(e.Warm.Workspaces) != 0 || e.Warm.TopicTemplate != "" {
		t.Fatalf("no warm settings: %+v, %v", e.Warm, err)
	}
	e, err = ParseStores(warmStores(warmTemplate, "payments-dev, network-prod"), false)
	if err != nil {
		t.Fatal(err)
	}
	if !e.Warm.On("payments-dev") || !e.Warm.On("network-prod") || e.Warm.On("other-ws") {
		t.Fatalf("workspaces %v", e.Warm.Workspaces)
	}
	if got := e.Warm.Topic("payments-dev"); got != "projects/p1-proj/topics/specplan-ws-payments-dev-warm" {
		t.Fatalf("topic %q", got)
	}
	for name, c := range map[string]struct{ topics, list string }{
		"topic without list":     {warmTemplate, ""},
		"list without topic":     {"", "payments-dev"},
		"no placeholder":         {"projects/p1-proj/topics/specplan-warm", "payments-dev"},
		"two placeholders":       {"projects/p1-proj/topics/{workspace}-{workspace}", "payments-dev"},
		"not a topic":            {"projects/p1-proj/subscriptions/x-{workspace}", "payments-dev"},
		"another project":        {"projects/other-proj/topics/x-{workspace}", "payments-dev"},
		"bad workspace":          {warmTemplate, "Payments"},
		"empty workspace":        {warmTemplate, "payments-dev,,network-prod"},
		"duplicate workspace":    {warmTemplate, "payments-dev,payments-dev"},
		"path in workspace name": {warmTemplate, "ws/../x"},
	} {
		if _, err := ParseStores(warmStores(c.topics, c.list), false); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A runner never reads the warm settings.
	if _, err := ParseStores(warmStores("garbage", ""), true); err != nil {
		t.Fatalf("runner: %v", err)
	}
}

// fakePublisher records publishes and answers with err after delay.
type fakePublisher struct {
	mu    sync.Mutex
	reqs  []*pubsubpb.PublishRequest
	err   error
	block bool // wait until the context ends
}

func (f *fakePublisher) Publish(ctx context.Context, req *pubsubpb.PublishRequest) (*pubsubpb.PublishResponse, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if f.block {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	return &pubsubpb.PublishResponse{MessageIds: []string{"1"}}, nil
}

// order records the order of RunJob and Publish calls.
type orderJobs struct {
	log *[]string
	err error
}

func (o orderJobs) RunJob(_ context.Context, req *runpb.RunJobRequest) (string, error) {
	*o.log = append(*o.log, "run "+req.GetName())
	return "op", o.err
}

type orderPublisher struct {
	log *[]string
	err error
}

func (o orderPublisher) Publish(_ context.Context, req *pubsubpb.PublishRequest) (*pubsubpb.PublishResponse, error) {
	*o.log = append(*o.log, "publish "+req.GetTopic()+" "+string(req.GetMessages()[0].GetData()))
	return &pubsubpb.PublishResponse{}, o.err
}

func warmDispatcher(t *testing.T, jobs jobRunner, pub offerPublisher, log *slog.Logger) *Dispatcher {
	t.Helper()
	d, err := newDispatcher(jobs, "projects/p1-proj/locations/r/jobs/specplan-ws-{workspace}")
	if err != nil {
		t.Fatal(err)
	}
	e, err := ParseStores(warmStores(warmTemplate, "payments-dev"), false)
	if err != nil {
		t.Fatal(err)
	}
	d.withWarm(e.Warm, pub, log)
	return d
}

func TestDispatchOffersAWarmRunAfterRunJob(t *testing.T) {
	var calls []string
	d := warmDispatcher(t, orderJobs{log: &calls}, orderPublisher{log: &calls}, nil)
	if err := d.Dispatch(context.Background(), "payments-dev", runID); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"run projects/p1-proj/locations/r/jobs/specplan-ws-payments-dev",
		`publish projects/p1-proj/topics/specplan-ws-payments-dev-warm {"workspace":"payments-dev","run_id":"` + runID + `"}`,
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestDispatchOffersOnlyWarmWorkspaces(t *testing.T) {
	var calls []string
	d := warmDispatcher(t, orderJobs{log: &calls}, orderPublisher{log: &calls}, nil)
	if err := d.Dispatch(context.Background(), "network-prod", runID); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "run ") {
		t.Fatalf("a workspace without a warm runner was offered its run: %v", calls)
	}
}

func TestDispatchOffersNothingWhenRunJobFails(t *testing.T) {
	for _, err := range []error{status.Error(codes.PermissionDenied, "no"), status.Error(codes.InvalidArgument, "bad")} {
		var calls []string
		d := warmDispatcher(t, orderJobs{log: &calls, err: err}, orderPublisher{log: &calls}, nil)
		if derr := d.Dispatch(context.Background(), "payments-dev", runID); derr == nil {
			t.Fatal("Dispatch succeeded")
		}
		for _, c := range calls {
			if strings.HasPrefix(c, "publish") {
				t.Fatalf("published after RunJob failed with %v: %v", err, calls)
			}
		}
	}
}

func TestDispatchOffersOnceAfterQuotaRetries(t *testing.T) {
	f := &seqJobs{errs: []error{quotaErr(), quotaErr()}}
	pub := &fakePublisher{}
	d := warmDispatcher(t, f, pub, nil)
	d.sleep = func(context.Context, time.Duration) error { return nil }
	if err := d.Dispatch(context.Background(), "payments-dev", runID); err != nil {
		t.Fatal(err)
	}
	if f.calls != 3 || len(pub.reqs) != 1 {
		t.Fatalf("RunJob %d times, published %d times; want 3 and 1", f.calls, len(pub.reqs))
	}
	// Quota refusals until the bound: no execution, so no offer.
	f = &seqJobs{errs: []error{quotaErr(), quotaErr(), quotaErr(), quotaErr(), quotaErr(), quotaErr(), quotaErr(), quotaErr()}}
	pub = &fakePublisher{}
	d = warmDispatcher(t, f, pub, nil)
	d.sleep = func(context.Context, time.Duration) error { return nil }
	if err := d.Dispatch(context.Background(), "payments-dev", runID); err == nil {
		t.Fatal("Dispatch succeeded")
	}
	if len(pub.reqs) != 0 {
		t.Fatalf("published %d times after the quota bound", len(pub.reqs))
	}
}

func TestDispatchSucceedsWhenTheOfferFails(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	pub := &fakePublisher{err: status.Error(codes.PermissionDenied, "no publisher role")}
	d := warmDispatcher(t, &fakeJobs{}, pub, log)
	if err := d.Dispatch(context.Background(), "payments-dev", runID); err != nil {
		t.Fatalf("a failed offer failed the dispatch: %v", err)
	}
	if len(pub.reqs) != 1 || !strings.Contains(buf.String(), "warm offer not sent") || !strings.Contains(buf.String(), runID) {
		t.Fatalf("the failure was not logged: %q", buf.String())
	}
}

func TestDispatchWaitsAtMostThePublishBound(t *testing.T) {
	var buf bytes.Buffer
	pub := &fakePublisher{block: true}
	d := warmDispatcher(t, &fakeJobs{}, pub, slog.New(slog.NewJSONHandler(&buf, nil)))
	d.publishTimeout = 100 * time.Millisecond
	start := time.Now()
	// A publish that never answers: the dispatch ends after the bound and
	// still succeeds.
	if err := d.Dispatch(context.Background(), "payments-dev", runID); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Dispatch took %s", took)
	}
	if !strings.Contains(buf.String(), "warm offer not sent") {
		t.Fatalf("the timeout was not logged: %q", buf.String())
	}
	if OfferPublishTimeout != 2*time.Second {
		t.Fatalf("OfferPublishTimeout = %s, the design says 2 s", OfferPublishTimeout)
	}
}

func TestDispatchWithoutWarmRunnersPublishesNothing(t *testing.T) {
	f := &fakeJobs{}
	d, _ := newDispatcher(f, "projects/p/locations/r/jobs/x-{workspace}")
	if err := d.Dispatch(context.Background(), "payments-dev", runID); err != nil || len(f.reqs) != 1 {
		t.Fatalf("err %v, %d RunJob calls", err, len(f.reqs))
	}
}

// ---------------------------------------------------------------- the warm source

type pullResult struct {
	resp *pubsubpb.PullResponse
	err  error
}

// fakeSubscriber answers pulls in turn, then blocks until the context ends.
type fakeSubscriber struct {
	mu      sync.Mutex
	pulls   []pullResult
	ackErrs []error
	acked   [][]string
	nPull   int
	order   []string
}

func (f *fakeSubscriber) Pull(ctx context.Context, req *pubsubpb.PullRequest) (*pubsubpb.PullResponse, error) {
	f.mu.Lock()
	f.nPull++
	if req.GetMaxMessages() != 1 {
		f.mu.Unlock()
		return nil, status.Error(codes.InvalidArgument, "want max 1")
	}
	if len(f.pulls) == 0 {
		f.mu.Unlock()
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	r := f.pulls[0]
	f.pulls = f.pulls[1:]
	f.order = append(f.order, "pull")
	f.mu.Unlock()
	return r.resp, r.err
}

func (f *fakeSubscriber) Acknowledge(_ context.Context, req *pubsubpb.AcknowledgeRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "ack")
	if len(f.ackErrs) > 0 {
		err := f.ackErrs[0]
		f.ackErrs = f.ackErrs[1:]
		if err != nil {
			return err
		}
	}
	f.acked = append(f.acked, req.GetAckIds())
	return nil
}

func msg(id string, data string, sent time.Time) *pubsubpb.ReceivedMessage {
	return &pubsubpb.ReceivedMessage{AckId: id, Message: &pubsubpb.PubsubMessage{Data: []byte(data), PublishTime: timestamppb.New(sent)}}
}

func offerJSON(ws, id string) string {
	b, _ := json.Marshal(Offer{Workspace: ws, RunID: id})
	return string(b)
}

func testSource(sub *fakeSubscriber) *WarmSource {
	s := newWarmSource(sub, nil, "projects/p1-proj/subscriptions/specplan-ws-payments-dev-warm", "payments-dev", nil)
	s.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	s.pullTimeout = 50 * time.Millisecond
	return s
}

func TestWarmSourceAcknowledgesBeforeReturning(t *testing.T) {
	sent := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	sub := &fakeSubscriber{pulls: []pullResult{{resp: &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{
		msg("a1", offerJSON("payments-dev", runID), sent)}}}}}
	o, err := testSource(sub).Next(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.Workspace != "payments-dev" || o.RunID != runID || !o.Sent.Equal(sent) {
		t.Fatalf("offer %+v", o)
	}
	if len(sub.acked) != 1 || sub.acked[0][0] != "a1" || strings.Join(sub.order, ",") != "pull,ack" {
		t.Fatalf("acked %v, order %v", sub.acked, sub.order)
	}
}

func TestWarmSourceDropsWhatIsNotItsOffer(t *testing.T) {
	sent := time.Now()
	bad := []string{
		offerJSON("network-prod", runID),                                  // another workspace
		offerJSON("payments-dev", "../x"),                                 // malformed run ID
		offerJSON("payments-dev", ""),                                     // no run ID
		`{"workspace":"payments-dev"`,                                     // not JSON
		`{"workspace":"payments-dev","run_id":"` + runID + `","extra":1}`, // unknown field
		`{"workspace":"payments-dev","run_id":"` + runID + `"} {}`,        // trailing data
		`{"workspace":"payments-dev","run_id":"` + runID + `","pad":"` + strings.Repeat("x", 2000) + `"}`,
	}
	var pulls []pullResult
	for i, b := range bad {
		pulls = append(pulls, pullResult{resp: &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{msg(string(rune('a'+i)), b, sent)}}})
	}
	pulls = append(pulls, pullResult{resp: &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{msg("good", offerJSON("payments-dev", runID), sent)}}})
	sub := &fakeSubscriber{pulls: pulls}
	o, err := testSource(sub).Next(context.Background())
	if err != nil || o.RunID != runID || o.Workspace != "payments-dev" {
		t.Fatalf("offer %+v, %v", o, err)
	}
	// Every message, dropped or not, was acknowledged: none comes back.
	if len(sub.acked) != len(bad)+1 {
		t.Fatalf("acknowledged %d of %d messages", len(sub.acked), len(bad)+1)
	}
}

func TestWarmSourceKeepsPullingWhenEmpty(t *testing.T) {
	sub := &fakeSubscriber{pulls: []pullResult{
		{resp: &pubsubpb.PullResponse{}},
		{err: status.Error(codes.DeadlineExceeded, "no message")},
		{err: status.Error(codes.Unavailable, "try again")},
		{resp: &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{msg("x", offerJSON("payments-dev", runID), time.Now())}}},
	}}
	if o, err := testSource(sub).Next(context.Background()); err != nil || o.RunID != runID {
		t.Fatalf("offer %+v, %v", o, err)
	}
	if sub.nPull != 4 {
		t.Fatalf("%d pulls", sub.nPull)
	}
}

func TestWarmSourceRetriesAnAcknowledgement(t *testing.T) {
	sub := &fakeSubscriber{
		pulls:   []pullResult{{resp: &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{msg("x", offerJSON("payments-dev", runID), time.Now())}}}},
		ackErrs: []error{status.Error(codes.Unavailable, "later"), nil},
	}
	if o, err := testSource(sub).Next(context.Background()); err != nil || o.RunID != runID {
		t.Fatalf("offer %+v, %v", o, err)
	}
	// An acknowledgement that never succeeds returns no offer.
	sub = &fakeSubscriber{
		pulls:   []pullResult{{resp: &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{msg("x", offerJSON("payments-dev", runID), time.Now())}}}},
		ackErrs: []error{status.Error(codes.InvalidArgument, "bad ack id")},
	}
	if _, err := testSource(sub).Next(context.Background()); err == nil {
		t.Fatal("an offer was returned without its acknowledgement")
	}
}

func TestWarmSourceGrantErrorsAreRetriedOnlyAtFirst(t *testing.T) {
	denied := status.Error(codes.PermissionDenied, "not yet")
	sub := &fakeSubscriber{pulls: []pullResult{
		{err: denied},
		{resp: &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{msg("x", offerJSON("payments-dev", runID), time.Now())}}},
	}}
	if _, err := testSource(sub).Next(context.Background()); err != nil {
		t.Fatalf("a grant still propagating stopped the source: %v", err)
	}
	s := testSource(&fakeSubscriber{pulls: []pullResult{{err: denied}}})
	s.started = time.Now().Add(-time.Hour)
	if _, err := s.Next(context.Background()); status.Code(errors.Unwrap(err)) != codes.PermissionDenied {
		t.Fatalf("err %v, want PermissionDenied once the grant wait is over", err)
	}
	s = testSource(&fakeSubscriber{pulls: []pullResult{{err: status.Error(codes.InvalidArgument, "bad")}}})
	if _, err := s.Next(context.Background()); err == nil {
		t.Fatal("a permanent error was retried")
	}
}

func TestWarmSourceEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	sub := &fakeSubscriber{}
	if _, err := testSource(sub).Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
	if len(sub.acked) != 0 {
		t.Fatal("acknowledged without a message")
	}
}

func TestParseSubscription(t *testing.T) {
	if err := ParseSubscription("projects/p1-proj/subscriptions/specplan-ws-a-warm", "p1-proj"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "specplan-ws-a-warm", "projects/p1-proj/topics/x", "projects/other-proj/subscriptions/x-warm",
		"projects/p1-proj/subscriptions/x/y", "projects/p1-proj/subscriptions/"} {
		if err := ParseSubscription(bad, "p1-proj"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
