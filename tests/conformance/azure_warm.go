package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"

	azplatform "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// The Azure host's part of the warm runner suite (warm.go, warm_test.go). On
// Azure a workspace's warm instance is a Container App with one replica and no
// ingress, under the workspace's user-assigned identity, in the job's Container
// Apps environment; its offer channel is the workspace's dispatch queue, which
// it shares with the job.

var _ WarmHost = (*AzureHost)(nil)

// azureWarm is a warm runner as deploy/azure's warm_runners output gives it.
type azureWarm struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	ID   string `json:"id"`
}

// azureApp is what the suite reads of a Container App or a Container Apps job.
type azureApp struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Identity struct {
		Type                   string                     `json:"type"`
		PrincipalID            string                     `json:"principalId"`
		UserAssignedIdentities map[string]json.RawMessage `json:"userAssignedIdentities"`
	} `json:"identity"`
	Properties struct {
		EnvironmentID        string `json:"environmentId"`
		ManagedEnvironmentID string `json:"managedEnvironmentId"`
		WorkloadProfileName  string `json:"workloadProfileName"`
		LatestRevisionFqdn   string `json:"latestRevisionFqdn"`
		Configuration        struct {
			Ingress json.RawMessage `json:"ingress"`
			Dapr    json.RawMessage `json:"dapr"`
		} `json:"configuration"`
		Template struct {
			Containers []struct {
				Image string `json:"image"`
				Env   []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"env"`
			} `json:"containers"`
		} `json:"template"`
	} `json:"properties"`
}

func (a azureApp) environment() string {
	if a.Properties.EnvironmentID != "" {
		return strings.ToLower(a.Properties.EnvironmentID)
	}
	return strings.ToLower(a.Properties.ManagedEnvironmentID)
}

// identities are every identity the resource can run as, lower case, sorted.
func (a azureApp) identities() []string {
	var ids []string
	if a.Identity.PrincipalID != "" {
		ids = append(ids, "system-assigned "+a.Identity.PrincipalID)
	}
	for id := range a.Identity.UserAssignedIdentities {
		ids = append(ids, strings.ToLower(id))
	}
	sort.Strings(ids)
	return ids
}

func (a azureApp) env() map[string]string {
	m := map[string]string{}
	for _, c := range a.Properties.Template.Containers {
		for _, e := range c.Env {
			m[e.Name] = e.Value
		}
	}
	return m
}

const apiAppsVersion = "2025-01-01"

// warm returns workspace's warm runner from the deployment's outputs, or
// false when it has none.
func (h *AzureHost) warm(workspace string) (azureWarm, bool) {
	w, ok := h.deploy.WarmRunners[workspace]
	return w, ok && w.ID != ""
}

// WarmRunner implements WarmHost: the deployment's warm_runners output names a
// warm Container App for workspace, and Azure Resource Manager has it.
func (h *AzureHost) WarmRunner(ctx context.Context, workspace string) (bool, error) {
	w, ok := h.warm(workspace)
	if !ok {
		return false, nil
	}
	if w.Kind != "container_app" {
		return false, fmt.Errorf("warm runner of %s: kind %q, want container_app", workspace, w.Kind)
	}
	var app azureApp
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+w.ID+"?api-version="+apiAppsVersion, nil, &app); err != nil {
		return false, fmt.Errorf("reading warm runner %s: %w", w.Name, err)
	}
	return true, nil
}

// TryWarm implements WarmHost. Each attempt is made with id's own Entra
// credential:
//
//   - ReceiveOffer dequeues from Action.Key's dispatch queue with a visibility
//     timeout of one second, the shortest Azure takes, so a live offer it may
//     get is back on the queue a second later, never consumed;
//   - PublishOffer enqueues a message no runner would execute (no workspace,
//     no run);
//   - ReachWarm tries to reach Action.Key's warm Container App: through
//     ingress, which it must not have (checked as the operator), and through
//     Azure Resource Manager: reading its configuration, and asking for the
//     token that its console, exec, and log stream need.
//
// A 401 or 403 is a *DeniedError.
func (h *AzureHost) TryWarm(ctx context.Context, id Identity, a Action) error {
	err := h.tryWarm(ctx, id, a)
	if errors.Is(err, errAllowed) {
		return nil
	}
	return denied(err)
}

func (h *AzureHost) tryWarm(ctx context.Context, id Identity, a Action) error {
	cred, err := h.cred(id)
	if err != nil {
		return err
	}
	switch a.Kind {
	case ReceiveOffer, PublishOffer:
		qs, err := azqueue.NewServiceClient(h.stores["dispatch"], cred, nil)
		if err != nil {
			return err
		}
		q := qs.NewQueueClient(azplatform.QueueName(a.Key))
		if a.Kind == ReceiveOffer {
			_, err = q.DequeueMessage(ctx, &azqueue.DequeueMessageOptions{VisibilityTimeout: to.Ptr(int32(1))})
			return err
		}
		_, err = q.EnqueueMessage(ctx, `{"run_id":"conformance-probe"}`, &azqueue.EnqueueMessageOptions{TimeToLive: to.Ptr(int32(60))})
		return err
	case ReachWarm:
		w, ok := h.warm(a.Key)
		if !ok {
			return fmt.Errorf("workspace %s has no warm runner", a.Key)
		}
		// Ingress, read as the operator: there must be nothing to connect to.
		var app azureApp
		if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+w.ID+"?api-version="+apiAppsVersion, nil, &app); err != nil {
			return preparation("reading warm runner "+w.Name+" as the operator", err)
		}
		if app.Properties.LatestRevisionFqdn != "" || hasValue(app.Properties.Configuration.Ingress) {
			return fmt.Errorf("%w: warm runner %s has ingress (%q)", errAllowed, w.Name, app.Properties.LatestRevisionFqdn)
		}
		// The control plane, as id.
		rest := &permcheck.AzureREST{Cred: cred}
		var errs []error
		for _, probe := range []struct{ method, path string }{
			{http.MethodGet, ""},
			{http.MethodPost, "/getAuthToken"},
			{http.MethodPost, "/listSecrets"},
		} {
			err := rest.Do(ctx, probe.method, permcheck.ARMEndpoint+w.ID+probe.path+"?api-version="+apiAppsVersion, nil, nil)
			if err == nil {
				return fmt.Errorf("%w: %s %s", errAllowed, probe.method, w.Name+probe.path)
			}
			if !IsDenied(denied(err)) {
				return fmt.Errorf("%s %s: %w", probe.method, w.Name+probe.path, err)
			}
			errs = append(errs, err)
		}
		return errs[0]
	}
	return fmt.Errorf("azure host: warm action %s is not implemented", a.Kind)
}

func hasValue(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "{}"
}

// queueSender is the Azure built-in role Storage Queue Data Message Sender.
const queueSender = "c6a89b2d-59bc-44d0-9896-0f6e12d7b80a"

// SendOffer implements WarmHost: it enqueues, as the deployer, a dispatch
// message naming offer.Workspace and offer.RunID on channel's queue, in the
// format the API's dispatcher writes (azure.Message). The first call gives
// the operator Storage Queue Data Message Sender on that queue for the run
// (removed by Close), and waits until Azure applies it.
func (h *AzureHost) SendOffer(ctx context.Context, channel string, offer WarmOffer) error {
	if h.rest == nil || h.deployer == nil {
		return errors.New("azure host: SendOffer needs a deployment")
	}
	h.senderOnce.Do(func() {
		scope := h.platformAccountID() + "/queueServices/default/queues/" + azplatform.QueueName(channel)
		h.senderErr = h.grantDeployer(ctx, scope, queueSender)
	})
	if h.senderErr != nil {
		return h.senderErr
	}
	qs, err := azqueue.NewServiceClient(h.stores["dispatch"], h.deployer, nil)
	if err != nil {
		return err
	}
	body, err := json.Marshal(azplatform.Message{Workspace: offer.Workspace, RunID: offer.RunID})
	if err != nil {
		return err
	}
	q := qs.NewQueueClient(azplatform.QueueName(channel))
	// A new role assignment takes a few minutes to reach the queue service.
	return retryDenied(ctx, 10*time.Minute, func() error {
		_, err := q.EnqueueMessage(ctx, string(body), &azqueue.EnqueueMessageOptions{TimeToLive: to.Ptr(int32(3600))})
		return err
	})
}

// WarmPlacement implements WarmHost: it reads the warm Container App and the
// workspace's job from Azure Resource Manager and compares the identities each
// can run as (exactly the workspace's plan identity, nothing else), their
// Container Apps environment (and so its subnet and egress path), workload
// profile, image, and the identity the runner uses (AZURE_CLIENT_ID).
func (h *AzureHost) WarmPlacement(ctx context.Context, workspace string) (WarmPlacement, error) {
	w, ok := h.warm(workspace)
	if !ok {
		return WarmPlacement{}, fmt.Errorf("workspace %s has no warm runner", workspace)
	}
	ws, ok := h.deploy.Workspaces[workspace]
	if !ok || ws.Job == "" {
		return WarmPlacement{}, fmt.Errorf("workspace %s has no job in the deployment's outputs", workspace)
	}
	rg := "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup
	var app, job azureApp
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+w.ID+"?api-version="+apiAppsVersion, nil, &app); err != nil {
		return WarmPlacement{}, err
	}
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+rg+"/providers/Microsoft.App/jobs/"+ws.Job+"?api-version="+apiAppsVersion, nil, &job); err != nil {
		return WarmPlacement{}, err
	}
	var env struct {
		Properties struct {
			VnetConfiguration *struct {
				InfrastructureSubnetID string `json:"infrastructureSubnetId"`
				Internal               bool   `json:"internal"`
			} `json:"vnetConfiguration"`
		} `json:"properties"`
	}
	if app.environment() != "" {
		if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+app.environment()+"?api-version="+apiAppsVersion, nil, &env); err != nil {
			return WarmPlacement{}, err
		}
	}
	subnet := "none (the environment's own network)"
	if v := env.Properties.VnetConfiguration; v != nil && v.InfrastructureSubnetID != "" {
		subnet = v.InfrastructureSubnetID
	}
	planID := strings.ToLower(h.planIdentityID)
	if workspace != h.primary {
		planID = ""
	}
	appIDs, jobIDs := app.identities(), job.identities()
	sameIdentity := len(appIDs) == 1 && fmt.Sprint(appIDs) == fmt.Sprint(jobIDs) &&
		(planID == "" || appIDs[0] == planID) &&
		strings.EqualFold(app.env()["AZURE_CLIENT_ID"], job.env()["AZURE_CLIENT_ID"]) &&
		strings.EqualFold(app.env()["AZURE_CLIENT_ID"], ws.ClientID)
	image := func(a azureApp) string {
		if len(a.Properties.Template.Containers) == 0 {
			return ""
		}
		return a.Properties.Template.Containers[0].Image
	}
	sameEgress := app.environment() != "" && app.environment() == job.environment() &&
		app.Properties.WorkloadProfileName == job.Properties.WorkloadProfileName &&
		!hasValue(app.Properties.Configuration.Ingress) && app.Properties.LatestRevisionFqdn == "" &&
		image(app) == image(job) && len(app.Properties.Template.Containers) == 1
	return WarmPlacement{
		SameIdentity: sameIdentity,
		SameEgress:   sameEgress,
		Detail: fmt.Sprintf("app %s runs as %v, job %s as %v (AZURE_CLIENT_ID %s and %s); environments %s and %s, subnet %s; workload profiles %q and %q; ingress %v, FQDN %q; images the same: %v",
			app.Name, appIDs, job.Name, jobIDs, app.env()["AZURE_CLIENT_ID"], job.env()["AZURE_CLIENT_ID"],
			app.environment(), job.environment(), subnet, app.Properties.WorkloadProfileName, job.Properties.WorkloadProfileName,
			hasValue(app.Properties.Configuration.Ingress), app.Properties.LatestRevisionFqdn, image(app) == image(job)),
	}, nil
}

// senderState is the operator's queue sender grant for SendOffer.
type senderState struct {
	senderOnce sync.Once
	senderErr  error
}
