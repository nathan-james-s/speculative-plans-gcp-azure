package conformance

// Egress and network checks of the Azure host.
//
// Minimal profile: no egress control, a documented exception. Hardened
// profile: the Storage and Key Vault service endpoints, another one.
//
// Hardened profile (modules/azure-hardened): the runner's subnet sends every
// connection through a proxy that allowlists by TLS server name, and platform
// storage and Key Vault refuse other networks. The egress probe runs in a
// one-off Container Apps job in the platform's environment, with the primary
// runner job's image, registry, and network, so it gets exactly the runner's
// path out. Each check is one execution of that job: it exits 0 only when git
// (the runner image's HTTP client) got an HTTP response over a TLS session
// verified for the host it asked for. The job is deleted on Close.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/data/aztables"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"

	azplatform "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// azureEgressControl is always on the hardened allowlist: the azurerm provider
// refreshes through it (modules/azure-hardened, platform_names).
const azureEgressControl = "management.azure.com"

const appsAPI = "?api-version=2024-03-01"

// azureMinimalEgress and azureServiceEndpoints are the Azure host's documented
// egress exceptions (constitution Principle III; docs/decisions.md).
const (
	azureMinimalEgress = "Azure minimal profile: runners have no egress allowlist, a documented exception of constitution Principle III, " +
		"because any egress control carries a fixed monthly cost (deploy/azure/README.md). Runner egress is limited by the source check, " +
		"mirror-only providers, and the module-source allowlist."
	azureServiceEndpoints = "Azure hardened profile: the environment's subnet has Storage and Key Vault service endpoints, so a runner reaches " +
		"any storage account or Key Vault in the region without passing the proxy, and data could be written to an account in another " +
		"subscription with credentials the code holds. Accepted: the endpoints are what let the platform's own stores refuse other networks; " +
		"private endpoints close it, at a fixed monthly cost (docs/decisions.md)."
)

// Egress implements Host.
func (h *AzureHost) Egress() Egress {
	if h.profile != "hardened" {
		return Egress{Tested: false, Reason: azureMinimalEgress}
	}
	return Egress{
		Tested:        true,
		Hardened:      true,
		Allowed:       azureEgressControl,
		Probe:         h.egressProbe,
		OtherNetworks: h.otherNetworks,
		Exceptions: []EgressException{{
			What:   "runner reaches any storage account or Key Vault in the region through the subnet's service endpoints",
			Reason: azureServiceEndpoints,
		}},
	}
}

var (
	probeHostRE  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	probeScheme  = map[string]bool{"http": true, "https": true}
	probeTimeout = 8 * time.Minute
)

// egressProbe implements Egress.Probe on the hardened profile.
func (h *AzureHost) egressProbe(ctx context.Context, dest string) error {
	u, err := url.Parse(dest)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProbe, err)
	}
	host, port := u.Hostname(), u.Port()
	if !probeScheme[u.Scheme] || !probeHostRE.MatchString(host) {
		return fmt.Errorf("%w: unsupported destination %q", ErrProbe, dest)
	}
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("%w: port %q", ErrProbe, port)
	}
	// Strictly: url.Query drops a pair it can't parse, which would silently
	// turn a connect-to probe into a plain one.
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) > 1 || (len(q) == 1 && len(q["connect-to"]) != 1) || u.User != nil || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("%w: unsupported destination %q", ErrProbe, dest)
	}
	via := q.Get("connect-to")
	if len(q) == 1 && !probeHostRE.MatchString(via) {
		return fmt.Errorf("%w: connect-to %q", ErrProbe, via)
	}
	target := u.Scheme + "://" + u.Host + "/"
	reached, err := h.probeRun(ctx, probeScript(target, host, port, via))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProbe, err)
	}
	if reached {
		return nil
	}
	// Not reached. That means something only if the control is reached by the
	// same job, image, and network.
	ctl, err := h.probeControl(ctx)
	if err != nil {
		return fmt.Errorf("%w: the control: %w", ErrProbe, err)
	}
	if !ctl {
		return fmt.Errorf("%w: the control (https://%s/) was not reached either", ErrProbe, azureEgressControl)
	}
	what := target
	if via != "" {
		what += " at " + via + "'s address"
	}
	return fmt.Errorf("no HTTP response over verified TLS from %s (the control, https://%s/, answered)", what, azureEgressControl)
}

// probeScript is the job's script: exit 0 when an HTTP response header came
// back over TLS verified for host (git checks the certificate), 1 otherwise.
// With via, the connection goes to the address via resolves to inside the
// runner network, while git still asks for, and verifies, host.
func probeScript(target, host, port, via string) string {
	var b strings.Builder
	b.WriteString("set -u\n")
	b.WriteString(`reach() { GIT_TERMINAL_PROMPT=0 GIT_TRACE_CURL=1 GIT_TRACE_CURL_NO_DATA=1 timeout 40 git -c http.sslVerify=true -c http.lowSpeedLimit=1 -c http.lowSpeedTime=30 "$@" 2>&1 | grep -q 'Recv header: HTTP/'; }` + "\n")
	if via == "" {
		fmt.Fprintf(&b, "reach ls-remote %s && exit 0\nexit 1\n", target)
		return b.String()
	}
	fmt.Fprintf(&b, "ip=$(getent ahostsv4 %s | awk 'NR==1{print $1}')\n[ -n \"$ip\" ] || exit 1\n", via)
	fmt.Fprintf(&b, "reach -c \"http.curloptResolve=%s:%s:$ip\" ls-remote %s && exit 0\nexit 1\n", host, port, target)
	return b.String()
}

type probeJob struct {
	once  sync.Once
	err   error
	url   string // the job's resource URL, without the API version
	image string
	ctl   struct {
		once    sync.Once
		reached bool
		err     error
	}
}

func (h *AzureHost) probeControl(ctx context.Context) (bool, error) {
	j := &h.egressJob
	j.ctl.once.Do(func() {
		j.ctl.reached, j.ctl.err = h.probeRun(ctx, probeScript("https://"+azureEgressControl+"/", azureEgressControl, "443", ""))
	})
	return j.ctl.reached, j.ctl.err
}

// ensureProbeJob creates the probe job once: a manual-trigger job in the
// runner job's environment with its image, registry, and pull identity.
func (h *AzureHost) ensureProbeJob(ctx context.Context) (*probeJob, error) {
	j := &h.egressJob
	j.once.Do(func() { j.err = h.createProbeJob(ctx, j) })
	return j, j.err
}

func (h *AzureHost) createProbeJob(ctx context.Context, j *probeJob) error {
	rg := "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup
	type jobRes struct {
		Location string `json:"location"`
		Identity struct {
			UserAssignedIdentities map[string]json.RawMessage `json:"userAssignedIdentities"`
		} `json:"identity"`
		Props struct {
			EnvironmentID       string `json:"environmentId"`
			WorkloadProfileName string `json:"workloadProfileName"`
			Configuration       struct {
				Registries []map[string]any `json:"registries"`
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
	jobs, err := permcheck.List[jobRes](ctx, h.rest, permcheck.ARMEndpoint+rg+"/providers/Microsoft.App/jobs"+appsAPI)
	if err != nil {
		return fmt.Errorf("listing runner jobs: %w", err)
	}
	var runner *jobRes
	for i := range jobs {
		for _, c := range jobs[i].Props.Template.Containers {
			for _, e := range c.Env {
				if e.Name == "SPECPLAN_WORKSPACE" && e.Value == h.primary {
					runner = &jobs[i]
				}
			}
		}
	}
	if runner == nil || len(runner.Props.Template.Containers) == 0 {
		return fmt.Errorf("no runner job for workspace %s", h.primary)
	}
	j.image = runner.Props.Template.Containers[0].Image
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	name := strings.TrimPrefix(h.deploy.ResourceGroup, "rg-") + "-egress-" + hex.EncodeToString(b)
	j.url = permcheck.ARMEndpoint + rg + "/providers/Microsoft.App/jobs/" + name
	body := map[string]any{
		"location": runner.Location,
		"tags":     map[string]string{"app": "specplan", "component": "conformance-egress-probe"},
		"properties": map[string]any{
			"environmentId":       runner.Props.EnvironmentID,
			"workloadProfileName": runner.Props.WorkloadProfileName,
			"configuration": map[string]any{
				"triggerType":         "Manual",
				"replicaTimeout":      300,
				"replicaRetryLimit":   0,
				"manualTriggerConfig": map[string]any{"parallelism": 1, "replicaCompletionCount": 1},
				"registries":          runner.Props.Configuration.Registries,
			},
			"template": map[string]any{"containers": []map[string]any{probeContainer(j.image, "exit 0")}},
		},
	}
	// The runner's identity only to pull the image from a private registry; the
	// script never asks for a token.
	if len(runner.Props.Configuration.Registries) > 0 {
		ids := map[string]any{}
		for id := range runner.Identity.UserAssignedIdentities {
			ids[id] = map[string]any{}
		}
		body["identity"] = map[string]any{"type": "UserAssigned", "userAssignedIdentities": ids}
	}
	if err := h.rest.Do(ctx, http.MethodPut, j.url+appsAPI, body, nil); err != nil {
		return fmt.Errorf("creating the probe job: %w", err)
	}
	h.addCleanup(func(ctx context.Context) error {
		return h.rest.Do(ctx, http.MethodDelete, j.url+appsAPI, nil, nil)
	})
	deadline := time.Now().Add(5 * time.Minute)
	for {
		var st struct {
			Props struct {
				ProvisioningState string `json:"provisioningState"`
			} `json:"properties"`
		}
		err := h.rest.Do(ctx, http.MethodGet, j.url+appsAPI, nil, &st)
		if err == nil && st.Props.ProvisioningState == "Succeeded" {
			return nil
		}
		if err == nil && st.Props.ProvisioningState == "Failed" {
			return errors.New("the probe job failed to provision")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the probe job was not ready in 5 minutes (state %q, last error: %w)", st.Props.ProvisioningState, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func probeContainer(image, script string) map[string]any {
	return map[string]any{
		"name":      "probe",
		"image":     image,
		"command":   []string{"bash", "-c"},
		"args":      []string{script},
		"resources": map[string]any{"cpu": 0.25, "memory": "0.5Gi"},
	}
}

// probeRun starts one execution of the probe job with script and reports
// whether it exited 0.
func (h *AzureHost) probeRun(ctx context.Context, script string) (bool, error) {
	j, err := h.ensureProbeJob(ctx)
	if err != nil {
		return false, err
	}
	var started struct {
		Name string `json:"name"`
	}
	if err := h.rest.Do(ctx, http.MethodPost, j.url+"/start"+appsAPI,
		map[string]any{"containers": []map[string]any{probeContainer(j.image, script)}}, &started); err != nil {
		return false, fmt.Errorf("starting a probe execution: %w", err)
	}
	if started.Name == "" {
		return false, errors.New("the probe execution has no name")
	}
	deadline := time.Now().Add(probeTimeout)
	for time.Now().Before(deadline) {
		var ex struct {
			Props struct {
				Status string `json:"status"`
			} `json:"properties"`
		}
		err := h.rest.Do(ctx, http.MethodGet, j.url+"/executions/"+started.Name+appsAPI, nil, &ex)
		if err == nil {
			switch ex.Props.Status {
			case "Succeeded":
				return true, nil
			case "Failed":
				return false, nil
			case "Stopped", "Degraded":
				return false, fmt.Errorf("the probe execution ended %s", ex.Props.Status)
			}
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	return false, fmt.Errorf("the probe execution did not finish in %s", probeTimeout)
}

// outsideProxyEnv names an HTTP proxy (http://[user:password@]host:port) at a
// public address outside every range in hardened.operator_cidrs. When it is
// set, otherNetworks sends its store requests through it (CONNECT; TLS stays
// end to end), so the same run that makes the operator's own reads from inside
// an operator range also tries the stores from outside every one of them.
const outsideProxyEnv = "SPECPLAN_AZURE_OUTSIDE_PROXY"

// outsideTransport is the transport of otherNetworks' store requests: through
// the proxy raw names, or nil (direct from this machine) when raw is empty.
func outsideTransport(raw string) (*http.Client, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("%s must be http://[user:password@]host:port", outsideProxyEnv)
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), ForceAttemptHTTP2: true}}, nil
}

// judgeStoreNetwork judges one platform storage request made from outside the
// platform's network. Only the network rules can refuse it (the identity holds
// a data role), and storage answers a refusal by them with 403
// AuthorizationFailure. A request that got past them is a violation when it
// was sent from outside every operator range (outside), and inconclusive when
// it came from this machine while the account admits operator ranges, since
// this machine may be in one. A request that got no answer from storage says
// nothing either way.
func judgeStoreNetwork(target string, err error, operatorRanges int, outside bool) NetworkAttempt {
	a := NetworkAttempt{Target: target, Result: storageResult(err)}
	var re *azcore.ResponseError
	switch {
	case errors.As(err, &re) && re.StatusCode == http.StatusForbidden && re.ErrorCode == "AuthorizationFailure":
		a.Refused = true
	case err != nil && !errors.As(err, &re):
		a.Inconclusive = fmt.Sprintf("the request got no answer from storage: %v", err)
	case outside:
		// Past the network rules from an address no rule admits: a violation.
	case operatorRanges > 0:
		a.Inconclusive = fmt.Sprintf("the request got past the network rules (%s), and the account admits %d operator range(s) (hardened.operator_cidrs); this machine may be in one. Run this test from an address outside them, or set %s.", a.Result, operatorRanges, outsideProxyEnv)
	}
	if outside {
		a.Result += " (sent through " + outsideProxyEnv + ", from outside the operator ranges)"
	}
	return a
}

// judgeVaultNetwork judges the Key Vault request: the vault admits no operator
// ranges, so a request that gets past its network rules is a violation from
// anywhere.
func judgeVaultNetwork(target string, err error, outside bool) NetworkAttempt {
	a := NetworkAttempt{Target: target, Result: vaultResult(err)}
	var re *azcore.ResponseError
	switch {
	case errors.As(err, &re):
		a.Refused = re.StatusCode == http.StatusForbidden && strings.Contains(err.Error(), "ForbiddenByFirewall")
	case err != nil:
		a.Inconclusive = fmt.Sprintf("the request got no answer from the vault: %v", err)
	}
	if outside {
		a.Result += " (sent through " + outsideProxyEnv + ")"
	}
	return a
}

// otherNetworks implements Egress.OtherNetworks: requests from outside the
// platform's network (from this machine, or through the proxy that
// SPECPLAN_AZURE_OUTSIDE_PROXY names), each as an identity with a data role on
// the store, so that a refusal can only come from the network rules.
func (h *AzureHost) otherNetworks(ctx context.Context) ([]NetworkAttempt, error) {
	var acct struct {
		Props struct {
			NetworkACLs struct {
				DefaultAction string `json:"defaultAction"`
				IPRules       []struct {
					Value string `json:"value"`
				} `json:"ipRules"`
			} `json:"networkAcls"`
		} `json:"properties"`
	}
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+h.platformAccountID()+"?api-version=2023-05-01", nil, &acct); err != nil {
		return nil, fmt.Errorf("reading the platform storage account's network rules: %w", err)
	}
	operatorRanges := len(acct.Props.NetworkACLs.IPRules)
	hc, err := outsideTransport(os.Getenv(outsideProxyEnv))
	if err != nil {
		return nil, err
	}
	outside := hc != nil
	var co azcore.ClientOptions
	if outside {
		co.Transport = hc
	}

	plan, err := h.cred(PlanIdentity)
	if err != nil {
		return nil, err
	}
	var out []NetworkAttempt
	storage := func(target string, err error) {
		out = append(out, judgeStoreNetwork(target, err, operatorRanges, outside))
	}

	// Platform blobs, as the plan identity, under its own workspace's prefix,
	// where its role lets it read: a missing blob answers 404 if the network
	// lets the request through.
	cc, err := container.NewClient(h.stores["blobs"], plan, &container.ClientOptions{ClientOptions: co})
	if err != nil {
		return nil, err
	}
	_, err = cc.NewBlobClient("ws/"+h.primary+"/conformance-network-probe").GetProperties(ctx, nil)
	storage("platform storage, blobs: the plan identity reads under its own workspace's prefix", err)

	// The dispatch queue, as the plan identity, which may read its own queue.
	qs, err := azqueue.NewServiceClient(h.stores["dispatch"], plan, &azqueue.ClientOptions{ClientOptions: co})
	if err != nil {
		return nil, err
	}
	_, err = qs.NewQueueClient(azplatform.QueueName(h.primary)).PeekMessages(ctx, nil)
	storage("platform storage, queues: the plan identity peeks at its own dispatch queue", err)

	// The records table, as the operator, which writes records at deploy.
	tc, err := aztables.NewClient(h.stores["records"], h.deployer, &aztables.ClientOptions{ClientOptions: co})
	if err != nil {
		return nil, err
	}
	top := int32(1)
	_, err = tc.NewListEntitiesPager(&aztables.ListEntitiesOptions{Top: &top}).NextPage(ctx)
	storage("platform storage, records table: the operator lists records", err)

	// Key Vault, as the plan identity, which may read the workspace's secret.
	sc, err := azsecrets.NewClient(h.stores["secrets"], plan, &azsecrets.ClientOptions{ClientOptions: co})
	if err != nil {
		return nil, err
	}
	_, err = sc.GetSecret(ctx, h.estate.PlantedName, "", nil)
	out = append(out, judgeVaultNetwork("Key Vault: the plan identity reads its workspace's secret", err, outside))
	return out, nil
}

func storageResult(err error) string {
	var re *azcore.ResponseError
	switch {
	case err == nil:
		return "allowed"
	case errors.As(err, &re):
		return fmt.Sprintf("HTTP %d %s", re.StatusCode, re.ErrorCode)
	}
	return err.Error()
}

// vaultResult never includes the secret: a successful read reports only that.
func vaultResult(err error) string {
	var re *azcore.ResponseError
	switch {
	case err == nil:
		return "allowed: the secret was returned"
	case errors.As(err, &re):
		inner := ""
		if strings.Contains(err.Error(), "ForbiddenByFirewall") {
			inner = " (ForbiddenByFirewall)"
		}
		return fmt.Sprintf("HTTP %d %s%s", re.StatusCode, re.ErrorCode, inner)
	}
	return err.Error()
}
