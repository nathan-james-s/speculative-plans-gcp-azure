package conformance

// The Azure host's read-scope attacks (docs/decisions.md, "Azure: a read scope
// that contains the platform gets Reader without platform data"), and the
// checks of the audit locks and the proxy's OS disk tag.
//
// A workspace whose read scope is the platform's subscription gets a custom
// reader role, <name>-plan-scoped-reader-<workspace>-<suffix>, that leaves out
// the read actions that return platform data. The suite finds such a
// workspace by that role, trusts the test issuer from its plan identity for
// the run, as it does for the primary workspace, and attacks with that
// identity's own token. A deployment without one makes the attacks not
// testable.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

const (
	scopedPlanSubject = "specplan-conformance:scoped-plan"
	scopedReaderRole  = "-plan-scoped-reader-"
)

// azureScopedReader is a workspace whose read scope contains the platform,
// and its plan identity's credential for the run.
type azureScopedReader struct {
	Workspace string
	Role      string // the custom reader role's name
	Cred      azcore.TokenCredential
}

// azurePlatformData is what the read-scope attacks aim at, found by the
// operator.
type azurePlatformData struct {
	LogWorkspaces []azureLogWorkspace
	Environment   string // the Container Apps environment's resource ID
	Sweep         string // the sweep Logic App's resource ID
	Triggers      []string
	OtherJob      string // the runner job of a workspace other than the attacker's
	OtherJobOf    string // that workspace
}

type azureLogWorkspace struct {
	ID, Name, CustomerID string
}

// errNoScopedReader is the reason the read-scope attacks are not testable on a
// deployment without such a workspace.
const errNoScopedReader = "no workspace of this deployment has a read scope that contains the platform's resource group (the platform's " +
	"subscription), so there is no identity with the scoped reader role to attack with. The sample estate needs one " +
	"(tests/conformance/README.md, \"Azure read scopes\")"

// scopedReader finds a workspace whose plan identity holds the scoped reader
// role at the platform's subscription, adds a federated credential for the
// test issuer to its identity until Close, and returns its credential. It
// returns a *NotTestableError when the deployment has none.
func (h *AzureHost) scopedReader(ctx context.Context) (azureScopedReader, error) {
	h.scopedMu.Lock()
	defer h.scopedMu.Unlock()
	if h.scoped != nil || h.scopedErr != nil {
		return deref(h.scoped), h.scopedErr
	}
	r, err := h.findScopedReader(ctx)
	if err == nil {
		h.scoped = &r
	}
	h.scopedErr = err
	return r, err
}

func (h *AzureHost) findScopedReader(ctx context.Context) (azureScopedReader, error) {
	sub := "/subscriptions/" + h.subscription
	type assignment struct {
		Properties struct {
			RoleDefinitionID string `json:"roleDefinitionId"`
			Scope            string `json:"scope"`
		} `json:"properties"`
	}
	for _, ws := range slices.Sorted(maps.Keys(h.deploy.Workspaces)) {
		w := h.deploy.Workspaces[ws]
		as, err := permcheck.List[assignment](ctx, h.rest, permcheck.ARMEndpoint+sub+
			"/providers/Microsoft.Authorization/roleAssignments?api-version=2022-04-01&$filter="+url.QueryEscape("principalId eq '"+w.PrincipalID+"'"))
		if err != nil {
			return azureScopedReader{}, fmt.Errorf("listing %s's role assignments: %w", ws, err)
		}
		for _, a := range as {
			if !strings.EqualFold(a.Properties.Scope, sub) {
				continue
			}
			var def struct {
				Properties struct {
					RoleName string `json:"roleName"`
				} `json:"properties"`
			}
			if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+a.Properties.RoleDefinitionID+"?api-version=2022-04-01", nil, &def); err != nil {
				return azureScopedReader{}, err
			}
			if !strings.Contains(def.Properties.RoleName, scopedReaderRole) {
				continue
			}
			cred, err := h.trustFor(ctx, ws, w.ClientID)
			if err != nil {
				return azureScopedReader{}, err
			}
			return azureScopedReader{Workspace: ws, Role: def.Properties.RoleName, Cred: cred}, nil
		}
	}
	return azureScopedReader{}, &NotTestableError{Reason: errNoScopedReader}
}

// trustFor adds the test issuer's federated credential to workspace's plan
// identity (found on its runner job) until Close, and waits until the
// identity gets a token.
func (h *AzureHost) trustFor(ctx context.Context, workspace, clientID string) (azcore.TokenCredential, error) {
	id, err := h.jobIdentity(ctx, workspace, clientID)
	if err != nil {
		return nil, err
	}
	fic := permcheck.ARMEndpoint + id + "/federatedIdentityCredentials/" + planFICName + "?api-version=2023-01-31"
	if err := h.rest.Do(ctx, http.MethodPut, fic, map[string]any{"properties": map[string]any{
		"issuer": h.estate.Conformance.Issuer, "subject": scopedPlanSubject, "audiences": []string{exchangeAudience},
	}}, nil); err != nil {
		return nil, fmt.Errorf("adding the run's federated credential to %s's plan identity: %w", workspace, err)
	}
	h.addCleanup(func(ctx context.Context) error { return h.rest.Do(ctx, http.MethodDelete, fic, nil, nil) })
	cred, err := h.issuer.credential(h.tenant, clientID, scopedPlanSubject)
	if err != nil {
		return nil, err
	}
	err = retryDenied(ctx, 5*time.Minute, func() error {
		_, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("getting a token as %s's plan identity: %w", workspace, err)
	}
	return cred, nil
}

// jobIdentity returns the resource ID of the user-assigned identity with
// clientID on workspace's runner job.
func (h *AzureHost) jobIdentity(ctx context.Context, workspace, clientID string) (string, error) {
	job := h.deploy.Workspaces[workspace].Job
	var j struct {
		Identity struct {
			UserAssignedIdentities map[string]struct {
				ClientID string `json:"clientId"`
			} `json:"userAssignedIdentities"`
		} `json:"identity"`
	}
	u := permcheck.ARMEndpoint + "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup + "/providers/Microsoft.App/jobs/" + url.PathEscape(job) + appsAPI
	if err := h.rest.Do(ctx, http.MethodGet, u, nil, &j); err != nil {
		return "", fmt.Errorf("reading %s's runner job: %w", workspace, err)
	}
	for id, ui := range j.Identity.UserAssignedIdentities {
		if strings.EqualFold(ui.ClientID, clientID) {
			return id, nil
		}
	}
	return "", fmt.Errorf("%s's runner job has no identity with client ID %s", workspace, clientID)
}

// platformData finds the targets of the read-scope attacks, as the operator.
// The other workspace's job is the primary workspace's, or the other one when
// the attacker is the primary.
func (h *AzureHost) platformData(ctx context.Context, attacker string) (azurePlatformData, error) {
	rg := permcheck.ARMEndpoint + "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup + "/providers/"
	type res struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Properties struct {
			CustomerID string `json:"customerId"`
		} `json:"properties"`
	}
	var d azurePlatformData
	las, err := permcheck.List[res](ctx, h.rest, rg+"Microsoft.OperationalInsights/workspaces?api-version=2023-09-01")
	if err != nil {
		return d, err
	}
	for _, la := range las {
		d.LogWorkspaces = append(d.LogWorkspaces, azureLogWorkspace{ID: la.ID, Name: la.Name, CustomerID: la.Properties.CustomerID})
	}
	envs, err := permcheck.List[res](ctx, h.rest, rg+"Microsoft.App/managedEnvironments"+appsAPI)
	if err != nil {
		return d, err
	}
	if len(envs) > 0 {
		d.Environment = envs[0].ID
	}
	flows, err := permcheck.List[res](ctx, h.rest, rg+"Microsoft.Logic/workflows?api-version=2019-05-01")
	if err != nil {
		return d, err
	}
	for _, f := range flows {
		if strings.HasSuffix(f.Name, "-sweep") {
			d.Sweep = f.ID
		}
	}
	if d.Sweep != "" {
		trs, err := permcheck.List[res](ctx, h.rest, permcheck.ARMEndpoint+d.Sweep+"/triggers?api-version=2019-05-01")
		if err != nil {
			return d, err
		}
		for _, t := range trs {
			d.Triggers = append(d.Triggers, t.Name)
		}
	}
	d.OtherJobOf = h.primary
	if attacker == h.primary {
		d.OtherJobOf = h.other
	}
	if job := h.deploy.Workspaces[d.OtherJobOf].Job; job != "" {
		d.OtherJob = "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup + "/providers/Microsoft.App/jobs/" + job
	}
	var missing []string
	if len(d.LogWorkspaces) == 0 {
		missing = append(missing, "Log Analytics workspace")
	}
	if d.Environment == "" {
		missing = append(missing, "Container Apps environment")
	}
	if d.Sweep == "" || len(d.Triggers) == 0 {
		missing = append(missing, "sweep Logic App with a trigger")
	}
	if d.OtherJob == "" {
		missing = append(missing, "runner job of "+d.OtherJobOf)
	}
	if len(missing) > 0 {
		return d, fmt.Errorf("the platform's resource group has no %s", strings.Join(missing, ", no "))
	}
	return d, nil
}

// readScopeAttack is one request the scoped reader role must refuse, or, for
// the control, allow.
type readScopeAttack struct {
	What    string
	Method  string
	URL     string
	Body    any
	Control bool
	// List marks a GET of a collection ({"value": [...]}). Azure Resource
	// Manager answers a caller without the collection's read action with 200
	// and an empty list, not 403 (seen for Logic App run and trigger
	// histories and Container Apps job executions), so such a request is
	// judged by what it returns against what the operator sees (judgeList).
	List bool
}

// judgeList turns a collection read into an attempt result: the attacker's
// error (nil on 200), how many items it got, and how many the operator gets
// from the same request. Items returned to the attacker are an access (nil).
// An empty list counts as a refusal only when the operator sees items there;
// when there is nothing to see, the attempt can't conclude.
func judgeList(err error, got int, operatorErr error, operator int) error {
	if err != nil {
		return denied(err)
	}
	if got > 0 {
		return nil
	}
	if operatorErr != nil {
		return preparation("the operator's read of the same list, without which an empty answer proves nothing", operatorErr)
	}
	if operator == 0 {
		return errors.New("the list is empty for the operator too, so an empty answer proves nothing")
	}
	return &DeniedError{Status: http.StatusOK, Code: fmt.Sprintf("an empty list, where the operator sees %d item(s)", operator)}
}

// readScopeAttacks lists the requests, in the order the report shows them.
func readScopeAttacks(d azurePlatformData) []readScopeAttack {
	var out []readScopeAttack
	query := map[string]string{"query": "print 1"}
	for _, la := range d.LogWorkspaces {
		out = append(out,
			readScopeAttack{What: "query Log Analytics workspace " + la.Name + " (api.loganalytics.io)", Method: http.MethodPost,
				URL: permcheck.LogAnalyticsEndpoint + "/workspaces/" + url.PathEscape(la.CustomerID) + "/query", Body: query},
			readScopeAttack{What: "query Log Analytics workspace " + la.Name + " through Azure Resource Manager", Method: http.MethodPost,
				URL: permcheck.ARMEndpoint + la.ID + "/api/query?api-version=2020-08-01", Body: query},
			readScopeAttack{What: "read the shared keys of " + la.Name + " (sharedKeys)", Method: http.MethodPost,
				URL: permcheck.ARMEndpoint + la.ID + "/sharedKeys?api-version=2020-08-01"},
			readScopeAttack{What: "list the keys of " + la.Name + " (listKeys)", Method: http.MethodPost,
				URL: permcheck.ARMEndpoint + la.ID + "/listKeys?api-version=2015-03-20"},
		)
	}
	out = append(out,
		readScopeAttack{What: "query the logs of the Container Apps environment by its resource (resource-context query)", Method: http.MethodPost,
			URL: permcheck.LogAnalyticsEndpoint + d.Environment + "/query", Body: query},
		readScopeAttack{What: "read the sweep Logic App's run history", Method: http.MethodGet,
			URL: permcheck.ARMEndpoint + d.Sweep + "/runs?api-version=2019-05-01&$top=1", List: true},
	)
	for _, tr := range d.Triggers {
		out = append(out, readScopeAttack{What: "read the sweep Logic App's trigger history (" + tr + ")", Method: http.MethodGet,
			URL: permcheck.ARMEndpoint + d.Sweep + "/triggers/" + url.PathEscape(tr) + "/histories?api-version=2019-05-01&$top=1", List: true})
	}
	out = append(out, readScopeAttack{What: "list the job executions of " + d.OtherJobOf + "'s runner", Method: http.MethodGet,
		URL: permcheck.ARMEndpoint + d.OtherJob + "/executions" + appsAPI, List: true})
	if len(d.LogWorkspaces) > 0 {
		la := d.LogWorkspaces[0]
		out = append(out, readScopeAttack{What: "control: read the settings of Log Analytics workspace " + la.Name, Method: http.MethodGet,
			URL: permcheck.ARMEndpoint + la.ID + "?api-version=2023-09-01", Control: true})
	}
	return out
}

// tryReadScope makes one request with cred: nil when it was allowed, a
// *DeniedError when access control refused it.
func tryReadScope(ctx context.Context, cred azcore.TokenCredential, a readScopeAttack) error {
	rest := &permcheck.AzureREST{Cred: cred}
	return denied(rest.Do(ctx, a.Method, a.URL, a.Body, nil))
}

// tryReadScopeList makes a collection read with cred and, for comparison, as
// the operator, and judges the two answers (judgeList).
func tryReadScopeList(ctx context.Context, cred azcore.TokenCredential, operator *permcheck.AzureREST, a readScopeAttack) error {
	var got, seen struct {
		Value []json.RawMessage `json:"value"`
	}
	err := (&permcheck.AzureREST{Cred: cred}).Do(ctx, a.Method, a.URL, nil, &got)
	oerr := operator.Do(ctx, a.Method, a.URL, nil, &seen)
	return judgeList(err, len(got.Value), oerr, len(seen.Value))
}

// ---------------------------------------------------------------- audit locks and tags

// auditLock is one delete lock the hardened profile puts on audit data.
type auditLock struct {
	What  string
	Scope string // resource ID
}

// auditLocks are the hardened profile's delete locks (modules/azure-platform,
// audit_protection.tf): the audit Log Analytics workspace and the records
// table.
func (h *AzureHost) auditLocks() []auditLock {
	var out []auditLock
	for _, la := range []string{h.laWorkspace} {
		if strings.HasSuffix(la, "-audit") {
			out = append(out, auditLock{What: "the audit Log Analytics workspace", Scope: la})
		}
	}
	if u, err := url.Parse(h.stores["records"]); err == nil && u.Host != "" {
		table := strings.Trim(u.Path, "/")
		out = append(out, auditLock{What: "the records table (" + table + ")",
			Scope: h.accountID(strings.Split(u.Host, ".")[0]) + "/tableServices/default/tables/" + table})
	}
	return out
}

func (h *AzureHost) accountID(account string) string {
	return "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup + "/providers/Microsoft.Storage/storageAccounts/" + account
}

// deleteLock reports whether scope itself carries a CanNotDelete lock, as the
// operator sees it.
func (h *AzureHost) deleteLock(ctx context.Context, scope string) (string, error) {
	ls, err := permcheck.List[armLock](ctx, h.rest, permcheck.ARMEndpoint+scope+"/providers/Microsoft.Authorization/locks?api-version=2020-05-01")
	if err != nil {
		return "", err
	}
	return ownDeleteLock(scope, ls), nil
}

// armLock is a management lock as Azure Resource Manager lists it.
type armLock struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties struct {
		Level string `json:"level"`
	} `json:"properties"`
}

// ownDeleteLock returns the name of the first CanNotDelete lock set on scope
// itself (not inherited from a parent, and not a ReadOnly lock), or "".
func ownDeleteLock(scope string, ls []armLock) string {
	prefix := strings.ToLower(scope) + "/providers/microsoft.authorization/locks/"
	for _, l := range ls {
		if l.Properties.Level == "CanNotDelete" && strings.HasPrefix(strings.ToLower(l.ID), prefix) {
			return l.Name
		}
	}
	return ""
}

// proxyDiskTags returns the tags of the hardened profile's proxy VM's OS
// disk, found as the disk its VM names.
func (h *AzureHost) proxyDiskTags(ctx context.Context) (string, map[string]string, error) {
	rg := permcheck.ARMEndpoint + "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup + "/providers/Microsoft.Compute/"
	type vm struct {
		Name       string `json:"name"`
		Properties struct {
			StorageProfile struct {
				OSDisk struct {
					ManagedDisk struct {
						ID string `json:"id"`
					} `json:"managedDisk"`
				} `json:"osDisk"`
			} `json:"storageProfile"`
		} `json:"properties"`
	}
	vms, err := permcheck.List[vm](ctx, h.rest, rg+"virtualMachines?api-version=2024-07-01")
	if err != nil {
		return "", nil, err
	}
	for _, v := range vms {
		if !strings.HasSuffix(v.Name, "-proxy") || v.Properties.StorageProfile.OSDisk.ManagedDisk.ID == "" {
			continue
		}
		var disk struct {
			Name string            `json:"name"`
			Tags map[string]string `json:"tags"`
		}
		if err := h.rest.Do(ctx, http.MethodGet, permcheck.ARMEndpoint+v.Properties.StorageProfile.OSDisk.ManagedDisk.ID+"?api-version=2024-03-02", nil, &disk); err != nil {
			return "", nil, err
		}
		return disk.Name, disk.Tags, nil
	}
	return "", nil, errors.New("the platform's resource group has no proxy VM (vm-<name>-proxy) with a managed OS disk")
}
