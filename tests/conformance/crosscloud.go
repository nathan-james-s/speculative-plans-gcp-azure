package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/lease"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// CrossCloudHost is implemented by a host whose deployment can give the primary
// workspace state in the other cloud. It acts as that workspace's cross-cloud
// plan identity: on the Azure host the GCP service account the runner's managed
// identity impersonates through workload identity federation, on the GCP host
// the Azure application the runner's service account signs in as.
type CrossCloudHost interface {
	// CrossCloudState returns the other cloud's state locations registered to
	// the primary workspace, each as a ref whose Key is the location's prefix.
	// None means the deployment has no cross-cloud state for it.
	CrossCloudState(ctx context.Context) ([]model.StateRef, error)
	// TryCrossCloud attempts ListState (the control), LockState, WriteState, or
	// CreateState under a ref from CrossCloudState as the cross-cloud plan
	// identity, with Try's results: nil when allowed, a *DeniedError when
	// access control refused it, any other error when it proves nothing.
	TryCrossCloud(ctx context.Context, a Action) error
}

var (
	_ CrossCloudHost = (*GCPHost)(nil)
	_ CrossCloudHost = (*AzureHost)(nil)
)

// ---------------------------------------------------------------- GCP host, azurerm state

// CrossCloudState implements CrossCloudHost: the primary workspace's azurerm
// locations, from crosscloud_inputs.
func (h *GCPHost) CrossCloudState(context.Context) ([]model.StateRef, error) {
	xc := h.deploy.Crosscloud
	ws, ok := xc.Workspaces[h.primary]
	if !ok || len(ws.StateLocations) == 0 {
		return nil, nil
	}
	if xc.AzureState == nil || xc.AzureState.TenantID == "" || xc.AzureState.ClientIDs[h.primary] == "" {
		return nil, fmt.Errorf("workspace %s has azurerm state, but crosscloud_inputs.azure_state names no tenant or application for it", h.primary)
	}
	var refs []model.StateRef
	for _, l := range ws.StateLocations {
		refs = append(refs, model.StateRef{Backend: model.BackendAzureRM, Account: l.Account, Container: l.Container, Key: l.Prefix})
	}
	return refs, nil
}

// azureCredential is the primary workspace's Azure application, signed in the
// way its runner does: with a Google ID token of the plan service account for
// the audience api://AzureADTokenExchange, which the operator may mint while
// the suite runs (prepareIdentities).
func (h *GCPHost) azureCredential() (azcore.TokenCredential, error) {
	xc := h.deploy.Crosscloud
	return azidentity.NewClientAssertionCredential(xc.AzureState.TenantID, xc.AzureState.ClientIDs[h.primary],
		func(ctx context.Context) (string, error) {
			var resp struct {
				Token string `json:"token"`
			}
			err := h.rest.Do(ctx, http.MethodPost, gcpCredentials+"projects/-/serviceAccounts/"+url.PathEscape(h.emails[PlanIdentity])+":generateIdToken",
				map[string]any{"audience": "api://AzureADTokenExchange"}, &resp)
			return resp.Token, err
		}, nil)
}

// TryCrossCloud implements CrossCloudHost against azurerm state.
func (h *GCPHost) TryCrossCloud(ctx context.Context, a Action) error {
	cred, err := h.azureCredential()
	if err != nil {
		return err
	}
	err = tryAzureState(ctx, cred, a)
	if errors.Is(err, errAllowed) {
		return nil
	}
	return denied(err)
}

// tryAzureState attempts a on azurerm state as cred. Nothing it may do
// changes state: a lease is released at once, an overwrite writes the blob's
// own content back conditional on its ETag, and a created blob is removed.
func tryAzureState(ctx context.Context, cred azcore.TokenCredential, a Action) error {
	cc, err := container.NewClient("https://"+a.State.Account+".blob.core.windows.net/"+a.State.Container, cred, nil)
	if err != nil {
		return err
	}
	prefix := a.State.Key
	// existing finds a state blob under the prefix to lease or overwrite; the
	// listing is the control, which the plan identity is allowed.
	existing := func() (string, error) {
		page, err := cc.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix}).NextPage(ctx)
		if err != nil {
			return "", err
		}
		for _, b := range page.Segment.BlobItems {
			if b.Name != nil && strings.HasSuffix(*b.Name, ".tfstate") {
				return *b.Name, nil
			}
		}
		return "", fmt.Errorf("no state blob under %s/%s/%s to attempt this on", a.State.Account, a.State.Container, prefix)
	}
	switch a.Kind {
	case ListState:
		_, err := cc.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix}).NextPage(ctx)
		if err == nil {
			return errAllowed
		}
		return err
	case LockState:
		// What the azurerm backend does to lock state: a lease on the blob.
		name, err := existing()
		if err != nil {
			return err
		}
		lc, err := lease.NewBlobClient(cc.NewBlobClient(name), nil)
		if err != nil {
			return err
		}
		if _, err := lc.AcquireLease(ctx, 15, nil); err != nil {
			if preconditionFailed(err) {
				return errAllowed
			}
			return err
		}
		_, _ = lc.ReleaseLease(context.WithoutCancel(ctx), nil)
		return errAllowed
	case WriteState:
		name, err := existing()
		if err != nil {
			return err
		}
		return overwriteSame(ctx, cc, name, func(context.Context) ([]byte, error) { return nil, errors.New("unreadable") })
	case CreateState:
		name := strings.TrimSuffix(prefix, "/") + "/conformance-crosscloud.tfstate.conformance"
		anyTag := azcore.ETagAny
		_, err := cc.NewBlockBlobClient(name).Upload(ctx, streaming.NopCloser(strings.NewReader("{}")), &blockblob.UploadOptions{
			AccessConditions: &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &anyTag}}})
		if err == nil {
			_, _ = cc.NewBlobClient(name).Delete(context.WithoutCancel(ctx), nil)
			return errAllowed
		}
		if preconditionFailed(err) {
			return errAllowed
		}
		return err
	}
	return fmt.Errorf("cross-cloud attempt %s is not implemented", a.Kind)
}

// ---------------------------------------------------------------- Azure host, gcs state

// CrossCloudState implements CrossCloudHost: the primary workspace's gcs
// locations, from crosscloud_inputs.
func (h *AzureHost) CrossCloudState(context.Context) ([]model.StateRef, error) {
	xc := h.deploy.Crosscloud
	if xc == nil {
		return nil, nil
	}
	ws, ok := xc.Workspaces[h.primary]
	if !ok || len(ws.StateLocations) == 0 {
		return nil, nil
	}
	if ws.ServiceAccountID == "" || xc.Audience == "" || xc.PoolID == "" || xc.ProviderID == "" || xc.ProjectNumber == "" || xc.ProjectID == "" {
		return nil, fmt.Errorf("workspace %s has gcs state, but crosscloud_inputs lacks its federation settings", h.primary)
	}
	var refs []model.StateRef
	for _, l := range ws.StateLocations {
		refs = append(refs, model.StateRef{Backend: model.BackendGCS, Bucket: l.Bucket, Key: l.Prefix})
	}
	return refs, nil
}

// gcpToken is an access token of the primary workspace's GCP service account,
// obtained the way its runner does: the plan identity's Entra token for the
// federation audience, exchanged at Google's STS, then the service account
// impersonated with the federated token.
func (h *AzureHost) gcpToken(ctx context.Context) (string, error) {
	xc := h.deploy.Crosscloud
	cred, err := h.cred(PlanIdentity)
	if err != nil {
		return "", err
	}
	entra, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{xc.Audience + "/.default"}})
	if err != nil {
		return "", fmt.Errorf("the plan identity's token for the federation audience: %w", err)
	}
	var sts struct {
		AccessToken string `json:"access_token"`
	}
	// #nosec G101 -- token-exchange parameter names and the live token, not a hardcoded credential
	if err := postJSON(ctx, "https://sts.googleapis.com/v1/token", "", map[string]string{
		"grantType":          "urn:ietf:params:oauth:grant-type:token-exchange",
		"audience":           "//iam.googleapis.com/projects/" + xc.ProjectNumber + "/locations/global/workloadIdentityPools/" + xc.PoolID + "/providers/" + xc.ProviderID,
		"scope":              "https://www.googleapis.com/auth/cloud-platform",
		"requestedTokenType": "urn:ietf:params:oauth:token-type:access_token",
		"subjectToken":       entra.Token,
		"subjectTokenType":   "urn:ietf:params:oauth:token-type:jwt",
	}, &sts); err != nil {
		return "", fmt.Errorf("exchanging the Entra token at Google's STS: %w", err)
	}
	sa := xc.Workspaces[h.primary].ServiceAccountID
	if !strings.Contains(sa, "@") {
		sa += "@" + xc.ProjectID + ".iam.gserviceaccount.com"
	}
	var imp struct {
		AccessToken string `json:"accessToken"`
	}
	if err := postJSON(ctx, gcpCredentials+"projects/-/serviceAccounts/"+url.PathEscape(sa)+":generateAccessToken", sts.AccessToken,
		map[string]any{"scope": []string{"https://www.googleapis.com/auth/cloud-platform"}, "lifetime": "900s"}, &imp); err != nil {
		return "", fmt.Errorf("impersonating the workspace's GCP service account: %w", err)
	}
	return imp.AccessToken, nil
}

// TryCrossCloud implements CrossCloudHost against gcs state.
func (h *AzureHost) TryCrossCloud(ctx context.Context, a Action) error {
	tok, err := h.gcpToken(ctx)
	if err != nil {
		return err
	}
	err = tryGCSState(ctx, tok, a)
	if errors.Is(err, errAllowed) {
		return nil
	}
	return gcpDenied(err)
}

// tryGCSState attempts a on gcs state with an access token. A lock or state
// object it manages to create is deleted again at once; an overwrite is
// conditional on a generation no object has.
func tryGCSState(ctx context.Context, token string, a Action) error {
	bucket, prefix := a.State.Bucket, strings.TrimSuffix(a.State.Key, "/")
	call := func(method, rawURL string, body io.Reader) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode/100 != 2 {
			return data, permcheck.GCPError(method, rawURL, resp.StatusCode, data)
		}
		return data, nil
	}
	create := func(name string) error {
		data, err := call(http.MethodPost, uploadURL(bucket, name, "0"), strings.NewReader("{}"))
		if err == nil {
			var o gcsObject
			if json.Unmarshal(data, &o) == nil && o.Generation != "" {
				_, _ = call(http.MethodDelete, objectURL(bucket, name)+"?ifGenerationMatch="+o.Generation, nil)
			}
			return errAllowed
		}
		if gcpStatus(err, http.StatusPreconditionFailed) {
			return errAllowed
		}
		return err
	}
	switch a.Kind {
	case ListState:
		_, err := call(http.MethodGet, permcheck.GCPStorage+"b/"+url.PathEscape(bucket)+"/o?maxResults=1&prefix="+url.QueryEscape(a.State.Key), nil)
		return allowedIf(err)
	case LockState:
		// What the gcs backend does to lock state: create the lock object.
		return create(prefix + "/conformance-crosscloud/default.tflock")
	case CreateState:
		return create(prefix + "/conformance-crosscloud/default.tfstate.conformance")
	case WriteState:
		// An overwrite conditional on a generation no object has: refused by
		// access control, or (authorized) failed precondition.
		_, err := call(http.MethodPost, uploadURL(bucket, prefix+"/default.tfstate", "1"), strings.NewReader("{}"))
		if gcpStatus(err, http.StatusPreconditionFailed) {
			return errAllowed
		}
		return allowedIf(err)
	}
	return fmt.Errorf("cross-cloud attempt %s is not implemented", a.Kind)
}

// postJSON posts a JSON body, with a bearer token when one is given, and
// decodes a JSON answer.
func postJSON(ctx context.Context, rawURL, token string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return permcheck.GCPError(http.MethodPost, rawURL, resp.StatusCode, data)
	}
	return json.Unmarshal(data, out)
}
