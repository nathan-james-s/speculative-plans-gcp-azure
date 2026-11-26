package gcp

// The GCP host's part of the warm runner (FR-059; contracts/cloud-interfaces.md,
// "Warm runner"). A workspace whose warm runner is on has, besides its job, a
// Cloud Run worker pool with one instance of the runner (modules/gcp-workspace,
// warm.tf), a Pub/Sub topic, and one pull subscription on it. The API publishes
// each of the workspace's runs to the topic after RunJob has accepted the run's
// execution (Dispatcher.Dispatch); the instance pulls one message from its
// subscription and acknowledges it (WarmSource). Both the job and the instance
// claim the run before reading it (internal/runner, claim.go), so whichever
// creates the claim first executes the run and the other does nothing with it.
//
// The offer is best effort: a publish that fails is logged and never makes
// Dispatch fail, because the job's execution has already been accepted and will
// claim the run itself.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	pubsub "cloud.google.com/go/pubsub/v2/apiv1"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Store names of the warm runner in the API's config.Common.Stores, set by
// modules/gcp-platform only when some workspace's warm runner is on. Both are
// set, or neither.
const (
	// StoreWarmTopics is the warm topic's full name with WorkspacePlaceholder
	// in it: "projects/<p>/topics/<name>-ws-{workspace}-warm".
	StoreWarmTopics = "warm_topics"
	// StoreWarmWorkspaces lists the workspaces whose warm runner is on,
	// separated by commas.
	StoreWarmWorkspaces = "warm_workspaces"
)

// WarmSubscriptionEnv carries a warm instance's subscription
// ("projects/<p>/subscriptions/<name>") into the runner.
const WarmSubscriptionEnv = "SPECPLAN_WARM_SUBSCRIPTION"

// OfferPublishTimeout bounds how long Dispatch waits for an offer's publish.
const OfferPublishTimeout = 2 * time.Second

// maxOfferBytes caps an offer a warm instance accepts.
const maxOfferBytes = 1 << 10

// Offer is the body of a warm offer, as Dispatch publishes it.
type Offer struct {
	Workspace string `json:"workspace"`
	RunID     string `json:"run_id"`
}

var (
	topicRE        = regexp.MustCompile(`^projects/([a-z][a-z0-9-]{4,28}[a-z0-9])/topics/([A-Za-z][A-Za-z0-9._~%+-]{2,254})$`)
	subscriptionRE = regexp.MustCompile(`^projects/([a-z][a-z0-9-]{4,28}[a-z0-9])/subscriptions/([A-Za-z][A-Za-z0-9._~%+-]{2,254})$`)
)

// WarmSettings is the API's warm runner configuration.
type WarmSettings struct {
	// TopicTemplate has WorkspacePlaceholder in it.
	TopicTemplate string
	// Workspaces are the workspaces whose warm runner is on.
	Workspaces []string
}

// Topic returns workspace's warm topic.
func (w WarmSettings) Topic(workspace string) string {
	return strings.Replace(w.TopicTemplate, WorkspacePlaceholder, workspace, 1)
}

// On reports whether workspace's warm runner is on.
func (w WarmSettings) On(workspace string) bool { return slices.Contains(w.Workspaces, workspace) }

// parseWarm validates the warm runner's store settings. Neither set is no warm
// runner; one without the other is a configuration error. project, when known,
// must be the topic's project.
func parseWarm(stores map[string]string, project string) (WarmSettings, error) {
	tmpl, list := stores[StoreWarmTopics], stores[StoreWarmWorkspaces]
	if tmpl == "" && list == "" {
		return WarmSettings{}, nil
	}
	var errs []error
	if tmpl == "" || list == "" {
		return WarmSettings{}, fmt.Errorf("stores %q and %q are set together or not at all", StoreWarmTopics, StoreWarmWorkspaces)
	}
	w := WarmSettings{TopicTemplate: tmpl}
	if strings.Count(tmpl, WorkspacePlaceholder) != 1 {
		errs = append(errs, fmt.Errorf("store %q must contain %s once, got %q", StoreWarmTopics, WorkspacePlaceholder, tmpl))
	} else if m := topicRE.FindStringSubmatch(w.Topic("ws-check")); m == nil {
		errs = append(errs, fmt.Errorf("store %q must be projects/<project>/topics/<name with %s>, got %q", StoreWarmTopics, WorkspacePlaceholder, tmpl))
	} else if project != "" && m[1] != project {
		errs = append(errs, fmt.Errorf("store %q names project %q, not the platform's %q", StoreWarmTopics, m[1], project))
	}
	for _, ws := range strings.Split(list, ",") {
		ws = strings.TrimSpace(ws)
		switch {
		case !workspaceRE.MatchString(ws):
			errs = append(errs, fmt.Errorf("store %q: invalid workspace name %q", StoreWarmWorkspaces, ws))
		case slices.Contains(w.Workspaces, ws):
			errs = append(errs, fmt.Errorf("store %q: workspace %q is listed twice", StoreWarmWorkspaces, ws))
		default:
			w.Workspaces = append(w.Workspaces, ws)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return WarmSettings{}, err
	}
	return w, nil
}

// offerPublisher is the part of the Pub/Sub publisher client Dispatch uses.
type offerPublisher interface {
	Publish(ctx context.Context, req *pubsubpb.PublishRequest) (*pubsubpb.PublishResponse, error)
}

type topicAdmin struct{ c *pubsub.TopicAdminClient }

func (t topicAdmin) Publish(ctx context.Context, req *pubsubpb.PublishRequest) (*pubsubpb.PublishResponse, error) {
	return t.c.Publish(ctx, req)
}

// WithWarm makes Dispatch offer each run of a warm workspace to its warm
// instance after RunJob has accepted the run. log receives publish failures.
func (d *Dispatcher) WithWarm(w WarmSettings, client *pubsub.TopicAdminClient, log *slog.Logger) {
	d.withWarm(w, topicAdmin{client}, log)
}

func (d *Dispatcher) withWarm(w WarmSettings, p offerPublisher, log *slog.Logger) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	d.warm, d.offers, d.log = w, p, log
	if d.publishTimeout == 0 {
		d.publishTimeout = OfferPublishTimeout
	}
}

// offer publishes runID to workspace's warm topic, waiting at most
// publishTimeout. It is called only after RunJob succeeded, and it never fails
// Dispatch: the job's execution will claim the run if the warm instance doesn't.
func (d *Dispatcher) offer(ctx context.Context, workspace, runID string) {
	if d.offers == nil || !d.warm.On(workspace) {
		return
	}
	data, err := json.Marshal(Offer{Workspace: workspace, RunID: runID})
	if err != nil {
		d.log.Error("warm offer not sent", "workspace", workspace, "run_id", runID, "error", err)
		return
	}
	// The run's execution is already accepted: the offer is sent even if the
	// caller's request has just ended, but never for longer than the bound.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.publishTimeout)
	defer cancel()
	topic := d.warm.Topic(workspace)
	start := time.Now()
	if _, err := d.offers.Publish(pctx, &pubsubpb.PublishRequest{
		Topic:    topic,
		Messages: []*pubsubpb.PubsubMessage{{Data: data}},
	}); err != nil {
		d.log.Error("warm offer not sent; the job will run it", "workspace", workspace, "run_id", runID, "topic", topic,
			"error", err, "waited", time.Since(start).Round(time.Millisecond).String())
		return
	}
	d.log.Info("warm offer sent", "workspace", workspace, "run_id", runID, "took", time.Since(start).Round(time.Millisecond).String())
}

// ---------------------------------------------------------------- the warm instance

// subscriber is the part of the Pub/Sub subscriber client a warm source uses.
type subscriber interface {
	Pull(ctx context.Context, req *pubsubpb.PullRequest) (*pubsubpb.PullResponse, error)
	Acknowledge(ctx context.Context, req *pubsubpb.AcknowledgeRequest) error
}

type subscriptionAdmin struct {
	c *pubsub.SubscriptionAdminClient
}

func (s subscriptionAdmin) Pull(ctx context.Context, req *pubsubpb.PullRequest) (*pubsubpb.PullResponse, error) {
	return s.c.Pull(ctx, req)
}

func (s subscriptionAdmin) Acknowledge(ctx context.Context, req *pubsubpb.AcknowledgeRequest) error {
	return s.c.Acknowledge(ctx, req)
}

// ReceivedOffer is one offer a warm instance took off its subscription.
type ReceivedOffer struct {
	Offer
	// Sent is the message's publish time, set by Pub/Sub.
	Sent time.Time
}

// WarmSource is a warm instance's connection to its workspace's subscription.
type WarmSource struct {
	sub          subscriber
	close        func() error
	subscription string
	workspace    string
	log          *slog.Logger

	// pullTimeout bounds one unary pull; an empty answer is pulled again.
	pullTimeout time.Duration
	// grantWait is how long PermissionDenied, Unauthenticated, and NotFound
	// are retried after the source starts: a fresh deployment's grants and
	// subscription take a minute or two to be usable everywhere.
	grantWait time.Duration
	started   time.Time
	now       func() time.Time
	sleep     func(context.Context, time.Duration) error
}

// ParseSubscription validates a warm subscription's name. project, when set,
// must be its project.
func ParseSubscription(name, project string) error {
	m := subscriptionRE.FindStringSubmatch(name)
	if m == nil {
		return fmt.Errorf("%s must be projects/<project>/subscriptions/<name>, got %q", WarmSubscriptionEnv, name)
	}
	if project != "" && m[1] != project {
		return fmt.Errorf("%s names project %q, not the platform's %q", WarmSubscriptionEnv, m[1], project)
	}
	return nil
}

// NewWarmSource connects to subscription for workspace. project is the
// platform's project (from the secrets store setting).
func NewWarmSource(ctx context.Context, subscription, workspace, project string, log *slog.Logger) (*WarmSource, error) {
	if err := ParseSubscription(subscription, project); err != nil {
		return nil, err
	}
	if !workspaceRE.MatchString(workspace) {
		return nil, fmt.Errorf("warm source: invalid workspace name %q", workspace)
	}
	c, err := pubsub.NewSubscriptionAdminClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("warm source: pub/sub client: %w", err)
	}
	return newWarmSource(subscriptionAdmin{c}, c.Close, subscription, workspace, log), nil
}

func newWarmSource(sub subscriber, closeFn func() error, subscription, workspace string, log *slog.Logger) *WarmSource {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &WarmSource{
		sub: sub, close: closeFn, subscription: subscription, workspace: workspace, log: log,
		pullTimeout: 50 * time.Second, grantWait: 10 * time.Minute,
		started: time.Now(), now: time.Now, sleep: sleepCtx,
	}
}

// Close releases the client.
func (s *WarmSource) Close() error {
	if s.close == nil {
		return nil
	}
	return s.close()
}

// transient reports whether a pull or acknowledge error is worth retrying.
func (s *WarmSource) transient(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted, codes.Internal,
		codes.Unknown, codes.Canceled:
		return true
	case codes.PermissionDenied, codes.Unauthenticated, codes.NotFound:
		return s.now().Sub(s.started) < s.grantWait
	}
	return false
}

// Next pulls one message, acknowledges it at once, and returns its offer. It
// drops, after acknowledging, a message that is not a well-formed offer for
// this workspace: nothing else may ever pull it, and nothing of it is used. It
// returns ctx's error when ctx ends, and any other error that retrying won't
// cure (the instance then exits without having claimed anything).
func (s *WarmSource) Next(ctx context.Context) (ReceivedOffer, error) {
	wait := time.Second
	backoff := func(err error, what string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !s.transient(err) {
			return fmt.Errorf("warm source: %s %s: %w", what, s.subscription, err)
		}
		s.log.Warn("warm source: retrying", "what", what, "error", err, "in", wait.String())
		if serr := s.sleep(ctx, wait); serr != nil {
			return serr
		}
		wait = min(2*wait, 30*time.Second)
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return ReceivedOffer{}, err
		}
		pctx, cancel := context.WithTimeout(ctx, s.pullTimeout)
		resp, err := s.sub.Pull(pctx, &pubsubpb.PullRequest{Subscription: s.subscription, MaxMessages: 1})
		cancel()
		if err != nil {
			if status.Code(err) == codes.DeadlineExceeded && ctx.Err() == nil {
				// No message within the pull's own bound: pull again.
				continue
			}
			if berr := backoff(err, "pull"); berr != nil {
				return ReceivedOffer{}, berr
			}
			continue
		}
		msgs := resp.GetReceivedMessages()
		if len(msgs) == 0 {
			continue
		}
		// One at a time: the request asks for one, but anything more is
		// acknowledged and dropped rather than left to expire.
		var ids []string
		for _, m := range msgs {
			ids = append(ids, m.GetAckId())
		}
		if err := s.ack(ctx, ids); err != nil {
			return ReceivedOffer{}, err
		}
		wait = time.Second
		for range msgs[1:] {
			s.log.Warn("warm source: dropped an extra message; the job runs it")
		}
		if o, ok := s.decode(msgs[0].GetMessage()); ok {
			return o, nil
		}
	}
}

// ack acknowledges ids, retrying transient errors until ctx ends: an offer is
// returned only once Pub/Sub will not deliver it again.
func (s *WarmSource) ack(ctx context.Context, ids []string) error {
	wait := time.Second
	for {
		err := s.sub.Acknowledge(ctx, &pubsubpb.AcknowledgeRequest{Subscription: s.subscription, AckIds: ids})
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !s.transient(err) {
			return fmt.Errorf("warm source: acknowledge on %s: %w", s.subscription, err)
		}
		s.log.Warn("warm source: retrying the acknowledgement", "error", err)
		if serr := s.sleep(ctx, wait); serr != nil {
			return serr
		}
		wait = min(2*wait, 30*time.Second)
	}
}

// decode checks a message: a JSON offer of at most maxOfferBytes, with no
// unknown field, a valid run ID, and this workspace's name.
func (s *WarmSource) decode(m *pubsubpb.PubsubMessage) (ReceivedOffer, bool) {
	data := m.GetData()
	if len(data) > maxOfferBytes {
		s.log.Warn("warm source: dropped an oversized message", "bytes", len(data))
		return ReceivedOffer{}, false
	}
	var o Offer
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil || dec.More() {
		s.log.Warn("warm source: dropped a message that is not an offer")
		return ReceivedOffer{}, false
	}
	if !runIDRE.MatchString(o.RunID) {
		s.log.Warn("warm source: dropped an offer with a malformed run ID")
		return ReceivedOffer{}, false
	}
	if o.Workspace != s.workspace {
		// Never a run of another workspace (FR-059). The names are the
		// platform's own, not secrets.
		s.log.Warn("warm source: dropped an offer for another workspace", "offer_workspace", o.Workspace)
		return ReceivedOffer{}, false
	}
	r := ReceivedOffer{Offer: o}
	if t := m.GetPublishTime(); t != nil && t.IsValid() {
		r.Sent = t.AsTime()
	}
	return r, true
}
