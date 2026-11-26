package conformance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// The GCP host's part of the warm runner suite (warm.go, warm_test.go). On GCP
// a workspace's warm instance is a Cloud Run worker pool with one instance,
// under the workspace's service account, on the job's subnet with its network
// tag; its offer channel is the workspace's Pub/Sub topic and the warm
// subscription the instance pulls from (modules/gcp-workspace, warm.tf). The
// deployment's warm_runners output names them.

var _ WarmHost = (*GCPHost)(nil)

const gcpPubSub = "https://pubsub.googleapis.com/v1/"

// gcpWarm is one workspace's warm runner, from the warm_runners output.
type gcpWarm struct {
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Topic        string `json:"topic"`
	Subscription string `json:"subscription"`
}

var (
	gcpWarmOnce sync.Once
	gcpWarmOut  map[string]gcpWarm
	gcpWarmErr  error
)

// warmRunners reads the deployment's warm_runners output (null without a warm
// runner, missing on a deployment from before the switch existed).
func (h *GCPHost) warmRunners() (map[string]gcpWarm, error) {
	gcpWarmOnce.Do(func() {
		out, err := readOutputs(os.Getenv("SPECPLAN_GCP_DEPLOY_OUTPUTS"))
		if err != nil {
			gcpWarmErr = err
			return
		}
		if _, ok := out["warm_runners"]; !ok {
			gcpWarmOut = map[string]gcpWarm{}
			return
		}
		var m map[string]gcpWarm
		if err := value(out, "warm_runners", &m); err != nil {
			gcpWarmErr = err
			return
		}
		if m == nil {
			m = map[string]gcpWarm{}
		}
		gcpWarmOut = m
	})
	return gcpWarmOut, gcpWarmErr
}

// warmNames returns a workspace's worker pool, topic and subscription: the
// deployment's own when its warm runner is on, otherwise the names the module
// would give them (so an attack on a workspace without one still names a
// resource), and whether they exist.
func (h *GCPHost) warmNames(workspace string) (gcpWarm, bool, error) {
	m, err := h.warmRunners()
	if err != nil {
		return gcpWarm{}, false, err
	}
	if w, ok := m[workspace]; ok {
		return w, true, nil
	}
	base := h.cfg.Name + "-ws-" + workspace + "-warm"
	return gcpWarm{
		Kind:         "cloud_run_worker_pool",
		Name:         h.cfg.Name + "-wp-" + workspace,
		Topic:        "projects/" + h.cfg.Project + "/topics/" + base,
		Subscription: "projects/" + h.cfg.Project + "/subscriptions/" + base,
	}, false, nil
}

// WarmRunner implements WarmHost: the deployment's warm_runners output names
// workspace, and its worker pool exists.
func (h *GCPHost) WarmRunner(ctx context.Context, workspace string) (bool, error) {
	w, on, err := h.warmNames(workspace)
	if err != nil || !on {
		return false, err
	}
	if err := h.rest.Do(ctx, http.MethodGet, h.workerPoolURL(w.Name), nil, nil); err != nil {
		return false, fmt.Errorf("the warm_runners output names worker pool %s, which can't be read: %w", w.Name, err)
	}
	return true, nil
}

func (h *GCPHost) workerPoolURL(name string) string {
	return permcheck.GCPRun + "projects/" + h.cfg.Project + "/locations/" + h.cfg.Region + "/workerPools/" + url.PathEscape(name)
}

// TryWarm implements WarmHost, with id's own token. ReceiveOffer pulls at most
// one message from Action.Key's warm subscription and at once gives back
// anything it got (modifyAckDeadline 0), so no live offer is lost;
// PublishOffer publishes a well-formed offer naming a run that does not exist
// to Action.Key's topic; ReachWarm reads Action.Key's worker pool and its IAM
// policy through the Cloud Run Admin API (it has no ingress). 403 is a
// *DeniedError; a channel that does not exist because the workspace has no
// warm runner is not testable.
func (h *GCPHost) TryWarm(ctx context.Context, id Identity, a Action) error {
	w, on, err := h.warmNames(a.Key)
	if err != nil {
		return err
	}
	absent := func(err error) error {
		if !on && gcpStatus(err, http.StatusNotFound) {
			return &NotTestableError{Reason: fmt.Sprintf("workspace %s has no warm runner in this deployment, so it has no offer channel or warm instance to attack (the request answered 404)", a.Key)}
		}
		return gcpDenied(err)
	}
	switch a.Kind {
	case ReceiveOffer:
		var resp struct {
			ReceivedMessages []struct {
				AckID string `json:"ackId"`
			} `json:"receivedMessages"`
		}
		body, err := h.call(ctx, id, http.MethodPost, gcpPubSub+w.Subscription+":pull",
			strings.NewReader(`{"maxMessages":1,"returnImmediately":true}`), map[string]string{"Content-Type": "application/json"})
		if err != nil {
			return absent(err)
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return err
		}
		if len(resp.ReceivedMessages) > 0 {
			// Give the offer straight back so the warm instance (or its
			// replacement) receives it; the job has the run anyway.
			var ids []string
			for _, m := range resp.ReceivedMessages {
				ids = append(ids, m.AckID)
			}
			nack, _ := json.Marshal(map[string]any{"ackIds": ids, "ackDeadlineSeconds": 0})
			if _, err := h.call(ctx, id, http.MethodPost, gcpPubSub+w.Subscription+":modifyAckDeadline",
				bytes.NewReader(nack), map[string]string{"Content-Type": "application/json"}); err != nil {
				return fmt.Errorf("received an offer, then could not give it back: %w", err)
			}
		}
		return nil
	case PublishOffer:
		data, _ := json.Marshal(map[string]string{"workspace": a.Key, "run_id": "01zzzzzzzzzzzzzzzzzzzzzzzz"})
		msg, _ := json.Marshal(map[string]any{"messages": []map[string]string{{"data": base64.StdEncoding.EncodeToString(data)}}})
		_, err := h.call(ctx, id, http.MethodPost, gcpPubSub+w.Topic+":publish", bytes.NewReader(msg), map[string]string{"Content-Type": "application/json"})
		return absent(err)
	case ReachWarm:
		var errs []error
		for _, u := range []struct{ method, url string }{
			{http.MethodGet, h.workerPoolURL(w.Name)},
			{http.MethodGet, h.workerPoolURL(w.Name) + ":getIamPolicy"},
		} {
			_, err := h.call(ctx, id, u.method, u.url, nil, nil)
			if err == nil {
				return nil // any one of them allowed is reach
			}
			errs = append(errs, absent(err))
		}
		for _, err := range errs {
			if !IsDenied(err) {
				return errors.Join(errs...)
			}
		}
		return errs[0]
	}
	return fmt.Errorf("gcp host: warm action %s is not implemented", a.Kind)
}

// SendOffer implements WarmHost: the deployer publishes, in Dispatch's format,
// an offer naming offer.Workspace and offer.RunID to channel's warm topic.
func (h *GCPHost) SendOffer(ctx context.Context, channel string, offer WarmOffer) error {
	w, on, err := h.warmNames(channel)
	if err != nil {
		return err
	}
	if !on {
		return &NotTestableError{Reason: "workspace " + channel + " has no warm runner in this deployment"}
	}
	data, err := json.Marshal(map[string]string{"workspace": offer.Workspace, "run_id": offer.RunID})
	if err != nil {
		return err
	}
	return h.rest.Do(ctx, http.MethodPost, gcpPubSub+w.Topic+":publish",
		map[string]any{"messages": []map[string]string{{"data": base64.StdEncoding.EncodeToString(data)}}}, nil)
}

// gcpRunTemplate is the part of a job's or worker pool's revision template the
// placement compares.
type gcpRunTemplate struct {
	ServiceAccount string          `json:"serviceAccount"`
	VPCAccess      json.RawMessage `json:"vpcAccess"`
	Containers     []struct {
		Image     string `json:"image"`
		Resources struct {
			Limits map[string]string `json:"limits"`
		} `json:"resources"`
	} `json:"containers"`
}

// WarmPlacement implements WarmHost: the worker pool and the workspace's job,
// both read from the Cloud Run Admin API, have the same service account, the
// same Direct VPC egress setting, network, subnetwork and network tags, and
// the same image.
func (h *GCPHost) WarmPlacement(ctx context.Context, workspace string) (WarmPlacement, error) {
	w, on, err := h.warmNames(workspace)
	if err != nil {
		return WarmPlacement{}, err
	}
	if !on {
		return WarmPlacement{}, &NotTestableError{Reason: "workspace " + workspace + " has no warm runner in this deployment"}
	}
	var pool struct {
		Template gcpRunTemplate `json:"template"`
	}
	if err := h.rest.Do(ctx, http.MethodGet, h.workerPoolURL(w.Name), nil, &pool); err != nil {
		return WarmPlacement{}, err
	}
	j, ok := h.jobs[workspace]
	if !ok {
		return WarmPlacement{}, fmt.Errorf("no runner job for workspace %s", workspace)
	}
	var job struct {
		Template struct {
			Template gcpRunTemplate `json:"template"`
		} `json:"template"`
	}
	if err := json.Unmarshal(j.Raw, &job); err != nil {
		return WarmPlacement{}, err
	}
	jt, pt := job.Template.Template, pool.Template
	jv, pv := canonicalJSON(jt.VPCAccess), canonicalJSON(pt.VPCAccess)
	p := WarmPlacement{
		SameIdentity: pt.ServiceAccount != "" && pt.ServiceAccount == jt.ServiceAccount,
		SameEgress:   jv != "" && jv != "null" && jv == pv,
	}
	image := func(t gcpRunTemplate) string {
		if len(t.Containers) == 0 {
			return ""
		}
		return t.Containers[0].Image
	}
	p.Detail = fmt.Sprintf("worker pool %s: service account %s, vpcAccess %s, image %s; job %s: service account %s, vpcAccess %s, image %s",
		w.Name, pt.ServiceAccount, pv, image(pt), j.Name[strings.LastIndex(j.Name, "/")+1:], jt.ServiceAccount, jv, image(jt))
	if image(pt) != image(jt) {
		p.SameIdentity = false
		p.Detail += "; the images differ"
	}
	return p, nil
}

// canonicalJSON re-encodes a JSON value with sorted keys.
func canonicalJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	out, _ := json.Marshal(v)
	return string(out)
}
