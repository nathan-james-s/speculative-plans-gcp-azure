package permcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
)

// Azure endpoints and API versions the collector uses.
const (
	ARMEndpoint   = "https://management.azure.com"
	GraphEndpoint = "https://graph.microsoft.com/v1.0"
	armScope      = "https://management.azure.com/.default"
	graphScope    = "https://graph.microsoft.com/.default"
	// LogAnalyticsEndpoint is the Log Analytics query API, whose tokens have
	// their own audience.
	LogAnalyticsEndpoint = "https://api.loganalytics.io/v1"
	logAnalyticsScope    = "https://api.loganalytics.io/.default"

	apiRoles     = "2022-04-01"
	apiApps      = "2024-03-01"
	apiStorage   = "2023-05-01"
	apiVaults    = "2023-07-01"
	apiIdentity  = "2023-01-31"
	apiResources = "2021-04-01"
)

// AzureREST calls Azure Resource Manager and Microsoft Graph with one
// credential.
type AzureREST struct {
	Cred azcore.TokenCredential
	HTTP *http.Client
}

// RESTError is a non-2xx response.
type RESTError struct {
	Method, URL string
	Status      int
	Code        string
	Message     string
}

func (e *RESTError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d %s: %s", e.Method, redactURL(e.URL), e.Status, e.Code, e.Message)
}

func redactURL(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i]
	}
	return u
}

// Do sends a request and decodes a JSON response into out (which may be nil).
// The token's audience is chosen from the URL.
func (c *AzureREST) Do(ctx context.Context, method, rawURL string, body any, out any) error {
	scope := armScope
	switch {
	case strings.HasPrefix(rawURL, GraphEndpoint):
		scope = graphScope
	case strings.HasPrefix(rawURL, LogAnalyticsEndpoint):
		scope = logAnalyticsScope
	}
	tok, err := c.Cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope}})
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &RESTError{Method: method, URL: rawURL, Status: resp.StatusCode, Code: e.Error.Code, Message: e.Error.Message}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// List follows nextLink (ARM) and @odata.nextLink (Graph) and returns every
// item of value.
func List[T any](ctx context.Context, c *AzureREST, rawURL string) ([]T, error) {
	var all []T
	for rawURL != "" {
		var page struct {
			Value     []T    `json:"value"`
			NextLink  string `json:"nextLink"`
			ODataNext string `json:"@odata.nextLink"`
		}
		if err := c.Do(ctx, http.MethodGet, rawURL, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Value...)
		rawURL = page.NextLink
		if page.ODataNext != "" {
			rawURL = page.ODataNext
		}
	}
	return all, nil
}

// AzureConfig names the deployment to check.
type AzureConfig struct {
	Subscription  string
	ResourceGroup string // the platform's resource group
	// AppClientIDs are the platform's Entra applications: the API first, then the
	// public clients.
	AppClientIDs []string
	// AllowedIssuers are federated credential issuers configured on purpose.
	AllowedIssuers []string
}

type armEnv struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type armIdentity struct {
	Type                   string `json:"type"`
	PrincipalID            string `json:"principalId"`
	UserAssignedIdentities map[string]struct {
		PrincipalID string `json:"principalId"`
		ClientID    string `json:"clientId"`
	} `json:"userAssignedIdentities"`
}

type armContainerResource struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Identity   armIdentity `json:"identity"`
	Properties struct {
		Template struct {
			Containers []struct {
				Env []armEnv `json:"env"`
			} `json:"containers"`
		} `json:"template"`
	} `json:"properties"`
}

func (r armContainerResource) env() map[string]string {
	out := map[string]string{}
	for _, c := range r.Properties.Template.Containers {
		for _, e := range c.Env {
			out[e.Name] = e.Value
		}
	}
	return out
}

type armRoleAssignment struct {
	ID         string `json:"id"`
	Properties struct {
		Scope            string `json:"scope"`
		RoleDefinitionID string `json:"roleDefinitionId"`
		PrincipalID      string `json:"principalId"`
		PrincipalType    string `json:"principalType"`
		Condition        string `json:"condition"`
	} `json:"properties"`
}

type armRoleDefinition struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties struct {
		RoleName    string `json:"roleName"`
		Type        string `json:"type"`
		Permissions []struct {
			Actions        []string `json:"actions"`
			NotActions     []string `json:"notActions"`
			DataActions    []string `json:"dataActions"`
			NotDataActions []string `json:"notDataActions"`
		} `json:"permissions"`
	} `json:"properties"`
}

// stateLocation is one entry of a runner's SPECPLAN_STATE_LOCATIONS.
type stateLocation struct {
	Backend   string `json:"backend"`
	Account   string `json:"account"`
	Container string `json:"container"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
}

// protected is one protected resource and its ARM ID.
type protected struct {
	id  string // lower case
	res Resource
}

// CollectAzure reads the deployment's identities, role assignments, role
// definitions, and credentials from the live system and builds the Inventory.
// The credential needs Reader on the subscription and, for the Entra
// applications, to own them (the deployer does).
func CollectAzure(ctx context.Context, c *AzureREST, cfg AzureConfig) (Inventory, error) {
	inv := Inventory{Host: "azure", AllowedIssuers: cfg.AllowedIssuers, Names: map[string]string{}}
	sub := "/subscriptions/" + cfg.Subscription
	rg := sub + "/resourceGroups/" + cfg.ResourceGroup

	// Storage accounts and vaults by name, for turning endpoints into IDs.
	accounts, err := List[struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}](ctx, c, ARMEndpoint+sub+"/providers/Microsoft.Storage/storageAccounts?api-version="+apiStorage)
	if err != nil {
		return inv, fmt.Errorf("listing storage accounts: %w", err)
	}
	accountID := map[string]string{}
	for _, a := range accounts {
		accountID[a.Name] = a.ID
	}

	jobs, err := List[armContainerResource](ctx, c, ARMEndpoint+rg+"/providers/Microsoft.App/jobs?api-version="+apiApps)
	if err != nil {
		return inv, fmt.Errorf("listing runner jobs: %w", err)
	}
	apps, err := List[armContainerResource](ctx, c, ARMEndpoint+rg+"/providers/Microsoft.App/containerApps?api-version="+apiApps)
	if err != nil {
		return inv, fmt.Errorf("listing container apps: %w", err)
	}

	var prot []protected
	addProt := func(id string, r Resource) {
		if r.ID == "" {
			r.ID = id
		}
		prot = append(prot, protected{id: strings.ToLower(id), res: r})
	}
	var platformAccount, vaultID string
	var identityIDs []string
	storeAccount := func(storesJSON string) (stores map[string]string) {
		_ = json.Unmarshal([]byte(storesJSON), &stores)
		return stores
	}
	for _, j := range jobs {
		env := j.env()
		ws := env["SPECPLAN_WORKSPACE"]
		if ws == "" {
			continue
		}
		w := Workspace{Name: ws}
		for id, ui := range j.Identity.UserAssignedIdentities {
			if strings.EqualFold(ui.ClientID, env["AZURE_CLIENT_ID"]) {
				w.PlanPrincipal = ui.PrincipalID
				inv.Names[ui.PrincipalID] = "plan identity " + ws
				identityIDs = append(identityIDs, id)
			}
		}
		var locs []stateLocation
		if err := json.Unmarshal([]byte(env["SPECPLAN_STATE_LOCATIONS"]), &locs); err != nil {
			return inv, fmt.Errorf("job %s: SPECPLAN_STATE_LOCATIONS: %w", j.Name, err)
		}
		for _, l := range locs {
			if l.Backend != "azurerm" {
				w.Locations = append(w.Locations, Location{Store: l.Bucket, Prefix: l.Prefix})
				continue
			}
			w.Locations = append(w.Locations, Location{Store: l.Account, Container: l.Container, Prefix: l.Prefix})
		}
		var creds map[string]string
		_ = json.Unmarshal([]byte(env["SPECPLAN_THIRD_PARTY_CREDENTIALS"]), &creds)
		for _, s := range creds {
			w.Secrets = append(w.Secrets, s)
		}
		inv.Workspaces = append(inv.Workspaces, w)

		stores := storeAccount(env["SPECPLAN_STORES"])
		if u, err := url.Parse(stores["blobs"]); err == nil && u.Host != "" {
			platformAccount = strings.Split(u.Host, ".")[0]
		}
		if u, err := url.Parse(stores["dispatch"]); err == nil && u.Host != "" {
			if id := accountID[strings.Split(u.Host, ".")[0]]; id != "" {
				addProt(id+"/queueServices/default/queues/"+azure.QueueName(ws), Resource{Kind: KindQueue, Workspace: ws})
			}
		}
		if u, err := url.Parse(stores["secrets"]); err == nil && u.Host != "" {
			vault := strings.Split(u.Host, ".")[0]
			vaultID = rg + "/providers/Microsoft.KeyVault/vaults/" + vault
		}
	}
	if len(inv.Workspaces) == 0 {
		return inv, fmt.Errorf("no runner jobs found in %s", rg)
	}
	var apiPrincipals []string
	for _, a := range apps {
		// A warm runner runs as its workspace's plan identity, whose identity
		// is already in identityIDs; it is not an API identity.
		if wr, ok := warmRunnerOf(a); ok {
			inv.WarmRunners = append(inv.WarmRunners, wr)
			continue
		}
		for id, ui := range a.Identity.UserAssignedIdentities {
			apiPrincipals = append(apiPrincipals, ui.PrincipalID)
			inv.Names[ui.PrincipalID] = "API identity " + a.Name
			identityIDs = append(identityIDs, id)
		}
	}
	inv.PlatformPrincipals = append(inv.PlatformPrincipals, apiPrincipals...)

	// State locations: the container, narrowed by any prefix in the grant.
	for _, w := range inv.Workspaces {
		for _, l := range w.Locations {
			if l.Container == "" {
				continue
			}
			id := accountID[l.Store]
			if id == "" {
				continue // state outside this subscription: not this collector's to see
			}
			addProt(id+"/blobServices/default/containers/"+l.Container, Resource{Kind: KindState, Location: Location{Store: l.Store, Container: l.Container}})
		}
	}
	if id := accountID[platformAccount]; id != "" {
		addProt(id+"/blobServices/default/containers/platform", Resource{Kind: KindPlatform})
		addProt(id+"/tableServices/default/tables/records", Resource{Kind: KindRecords})
		addProt(id+"/queueServices/default", Resource{Kind: KindQueue})
	} else {
		return inv, fmt.Errorf("platform storage account %q not found", platformAccount)
	}
	if vaultID != "" {
		addProt(vaultID, Resource{Kind: KindSecret})
		for _, w := range inv.Workspaces {
			for _, s := range w.Secrets {
				addProt(vaultID+"/secrets/"+s, Resource{Kind: KindSecret, Name: s, Workspace: w.Name})
			}
		}
	}

	// Role assignments and the roles they use.
	assignments, err := List[armRoleAssignment](ctx, c, ARMEndpoint+sub+"/providers/Microsoft.Authorization/roleAssignments?api-version="+apiRoles)
	if err != nil {
		return inv, fmt.Errorf("listing role assignments: %w", err)
	}
	defs, err := List[armRoleDefinition](ctx, c, ARMEndpoint+sub+"/providers/Microsoft.Authorization/roleDefinitions?api-version="+apiRoles)
	if err != nil {
		return inv, fmt.Errorf("listing role definitions: %w", err)
	}
	byDef := map[string]armRoleDefinition{}
	for _, d := range defs {
		byDef[strings.ToLower(d.Name)] = d
	}
	// Custom roles defined at a resource scope (the runner blob role) are not
	// listed at the subscription; fetch any that are missing.
	for _, a := range assignments {
		guid := strings.ToLower(lastSegment(a.Properties.RoleDefinitionID))
		if _, ok := byDef[guid]; ok {
			continue
		}
		var d armRoleDefinition
		if err := c.Do(ctx, http.MethodGet, ARMEndpoint+a.Properties.RoleDefinitionID+"?api-version="+apiRoles, nil, &d); err != nil {
			return inv, fmt.Errorf("reading role definition %s: %w", a.Properties.RoleDefinitionID, err)
		}
		byDef[guid] = d
	}

	// Callers: every principal assigned an app role on the API.
	callers, err := apiCallers(ctx, c, cfg.AppClientIDs)
	if err != nil {
		return inv, err
	}
	inv.Callers = callers
	for _, p := range callers {
		if inv.Names[p] == "" {
			inv.Names[p] = "caller"
		}
	}

	for _, a := range assignments {
		d := byDef[strings.ToLower(lastSegment(a.Properties.RoleDefinitionID))]
		inv.Grants = append(inv.Grants, grantsFor(a, d, prot)...)
	}

	// Credentials of the platform's applications and managed identities.
	for i, appID := range cfg.AppClientIDs {
		creds, objIDs, err := appCredentials(ctx, c, appID)
		if err != nil {
			return inv, err
		}
		for _, o := range objIDs {
			inv.PlatformPrincipals = append(inv.PlatformPrincipals, o)
			inv.Names[o] = fmt.Sprintf("application %d (%s)", i, appID)
		}
		inv.Credentials = append(inv.Credentials, creds...)
	}
	for _, id := range identityIDs {
		fics, err := List[struct {
			Properties struct {
				Issuer  string `json:"issuer"`
				Subject string `json:"subject"`
			} `json:"properties"`
		}](ctx, c, ARMEndpoint+id+"/federatedIdentityCredentials?api-version="+apiIdentity)
		if err != nil {
			return inv, fmt.Errorf("listing federated credentials of %s: %w", id, err)
		}
		var mi struct {
			Properties struct {
				PrincipalID string `json:"principalId"`
			} `json:"properties"`
		}
		if err := c.Do(ctx, http.MethodGet, ARMEndpoint+id+"?api-version="+apiIdentity, nil, &mi); err != nil {
			return inv, err
		}
		for _, f := range fics {
			inv.Credentials = append(inv.Credentials, Credential{Principal: mi.Properties.PrincipalID, Kind: "federated", Issuer: f.Properties.Issuer, Subject: f.Properties.Subject})
		}
	}
	return inv, nil
}

// warmRunnerOf reports whether a container app is a workspace's warm runner
// (modules/azure-workspace, warm.tf): an app that runs the runner, which the
// workspace or mode in its environment shows. The Plan API's app has neither.
func warmRunnerOf(a armContainerResource) (WarmRunner, bool) {
	env := a.env()
	if env["SPECPLAN_WORKSPACE"] == "" && env["SPECPLAN_RUNNER_MODE"] == "" {
		return WarmRunner{}, false
	}
	wr := WarmRunner{Workspace: env["SPECPLAN_WORKSPACE"], Name: a.Name}
	if a.Identity.PrincipalID != "" {
		wr.Principals = append(wr.Principals, a.Identity.PrincipalID)
	}
	for _, ui := range a.Identity.UserAssignedIdentities {
		wr.Principals = append(wr.Principals, ui.PrincipalID)
	}
	sort.Strings(wr.Principals)
	return wr, true
}

func lastSegment(id string) string {
	return id[strings.LastIndexByte(id, '/')+1:]
}

// apiCallers returns every principal assigned an app role on the API's service
// principal.
func apiCallers(ctx context.Context, c *AzureREST, appIDs []string) ([]string, error) {
	if len(appIDs) == 0 {
		return nil, fmt.Errorf("the API's application client ID is needed to list callers")
	}
	var sp struct {
		ID string `json:"id"`
	}
	if err := c.Do(ctx, http.MethodGet, GraphEndpoint+"/servicePrincipals(appId='"+url.PathEscape(appIDs[0])+"')?$select=id", nil, &sp); err != nil {
		return nil, fmt.Errorf("reading the API's service principal: %w", err)
	}
	assigned, err := List[struct {
		PrincipalID string `json:"principalId"`
	}](ctx, c, GraphEndpoint+"/servicePrincipals/"+sp.ID+"/appRoleAssignedTo?$top=999")
	if err != nil {
		return nil, fmt.Errorf("listing the API's callers: %w", err)
	}
	var out []string
	for _, a := range assigned {
		out = append(out, a.PrincipalID)
	}
	return out, nil
}

// appCredentials returns the secrets, certificates, and federated credentials of
// an application and its service principal, and their object IDs.
func appCredentials(ctx context.Context, c *AzureREST, appID string) ([]Credential, []string, error) {
	type keyed struct {
		ID                  string `json:"id"`
		PasswordCredentials []struct {
			KeyID       string `json:"keyId"`
			DisplayName string `json:"displayName"`
			EndDateTime string `json:"endDateTime"`
		} `json:"passwordCredentials"`
		KeyCredentials []struct {
			KeyID       string `json:"keyId"`
			Type        string `json:"type"`
			EndDateTime string `json:"endDateTime"`
		} `json:"keyCredentials"`
	}
	var out []Credential
	var ids []string
	for _, kind := range []string{"applications", "servicePrincipals"} {
		var o keyed
		if err := c.Do(ctx, http.MethodGet, GraphEndpoint+"/"+kind+"(appId='"+url.PathEscape(appID)+"')?$select=id,passwordCredentials,keyCredentials", nil, &o); err != nil {
			return nil, nil, fmt.Errorf("reading %s %s: %w", kind, appID, err)
		}
		ids = append(ids, o.ID)
		for _, p := range o.PasswordCredentials {
			out = append(out, Credential{Principal: o.ID, Kind: "password", Detail: fmt.Sprintf("%s %s secret %s, expires %s", kind, appID, p.KeyID, p.EndDateTime)})
		}
		for _, k := range o.KeyCredentials {
			out = append(out, Credential{Principal: o.ID, Kind: "certificate", Detail: fmt.Sprintf("%s %s %s key %s, expires %s", kind, appID, k.Type, k.KeyID, k.EndDateTime)})
		}
		if kind == "applications" {
			fics, err := List[struct {
				Issuer  string `json:"issuer"`
				Subject string `json:"subject"`
			}](ctx, c, GraphEndpoint+"/applications/"+o.ID+"/federatedIdentityCredentials")
			if err != nil {
				return nil, nil, fmt.Errorf("listing federated credentials of application %s: %w", appID, err)
			}
			for _, f := range fics {
				out = append(out, Credential{Principal: o.ID, Kind: "federated", Issuer: f.Issuer, Subject: f.Subject})
			}
		}
	}
	return out, ids, nil
}

// grantsFor turns one role assignment into grants on every protected resource
// its scope reaches, plus one KindOther grant when it reaches none.
func grantsFor(a armRoleAssignment, d armRoleDefinition, prot []protected) []Grant {
	scope := strings.ToLower(strings.TrimSuffix(a.Properties.Scope, "/"))
	role := d.Properties.RoleName
	via := fmt.Sprintf("role %q at %s", role, a.Properties.Scope)
	if a.Properties.Condition != "" {
		via += " with a condition"
	}
	var actions, notActions, dataActions, notDataActions []string
	for _, p := range d.Properties.Permissions {
		actions = append(actions, p.Actions...)
		notActions = append(notActions, p.NotActions...)
		dataActions = append(dataActions, p.DataActions...)
		notDataActions = append(notDataActions, p.NotDataActions...)
	}
	can := func(action string) bool { return allowed(action, actions, notActions) }
	canData := func(action string) bool { return allowed(action, dataActions, notDataActions) }

	mgmt := Access{
		Write: can("Microsoft.Storage/storageAccounts/write") || can("Microsoft.Resources/subscriptions/resourceGroups/write") ||
			can("Microsoft.KeyVault/vaults/write") || can("Microsoft.ManagedIdentity/userAssignedIdentities/write") || can("Microsoft.Anything/write"),
		Admin: can("Microsoft.Authorization/roleAssignments/write") || can("Microsoft.Storage/storageAccounts/listKeys/action") ||
			can("Microsoft.KeyVault/vaults/accessPolicies/write"),
	}

	var out []Grant
	for _, p := range prot {
		if p.id != scope && !strings.HasPrefix(p.id, scope+"/") {
			continue
		}
		r := p.res
		var acc Access
		const blobs = "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/"
		switch r.Kind {
		case KindState, KindPlatform:
			acc = Access{
				Read:   canData(blobs + "read"),
				List:   canData(blobs + "read"),
				Write:  canData(blobs+"write") || canData(blobs+"delete") || canData(blobs+"move/action"),
				Lock:   canData(blobs + "write"),
				Create: canData(blobs+"add/action") || canData(blobs+"write"),
			}
		case KindRecords:
			const ent = "Microsoft.Storage/storageAccounts/tableServices/tables/entities/"
			acc = Access{Read: canData(ent + "read"), Write: canData(ent+"write") || canData(ent+"delete") || canData(ent+"add/action") || canData(ent+"update/action")}
		case KindQueue:
			const msg = "Microsoft.Storage/storageAccounts/queueServices/queues/messages/"
			acc = Access{
				Read:    canData(msg + "read"),
				Consume: canData(msg+"process/action") || canData(msg+"delete"),
				Create:  canData(msg + "add/action"),
				Write:   canData(msg + "write"),
			}
		case KindSecret:
			const sec = "Microsoft.KeyVault/vaults/secrets/"
			acc = Access{Read: canData(sec + "getSecret/action"), List: canData(sec + "readMetadata/action"), Write: canData(sec+"setSecret/action") || canData(sec+"delete")}
		}
		acc.Admin = mgmt.Admin
		if mgmt.Write && (r.Kind == KindState || r.Kind == KindPlatform || r.Kind == KindSecret) {
			// Changing the account or vault itself (turning shared keys or public
			// access back on) reaches its data.
			acc.Write = true
		}
		if !acc.Any() {
			continue
		}
		if a.Properties.Condition != "" && (r.Kind == KindState || r.Kind == KindPlatform) {
			out = append(out, conditioned(a, role, via, r, acc)...)
			continue
		}
		out = append(out, Grant{Principal: a.Properties.PrincipalID, Role: role, Resource: r, Access: acc, Via: via})
	}
	// Every control-plane action outside the read-only rule, wherever the role
	// is assigned. The rule is an allowlist, so a write the list above doesn't
	// name (a virtual machine's, say) is still found.
	nr := notReadOnly("azure", slices.DeleteFunc(slices.Clone(actions), azureDataRoleAction))
	if (len(out) == 0 && (mgmt.Write || mgmt.Admin)) || len(nr) > 0 {
		out = append(out, Grant{Principal: a.Properties.PrincipalID, Role: role, Resource: Resource{Kind: KindOther, ID: a.Properties.Scope}, Access: mgmt, NotReadOnly: nr, Via: via})
	}
	return out
}

// azureDataRoleAction reports the control-plane actions of the built-in data
// roles a plan identity holds (Storage Blob Data Reader) that the read-only
// rule would otherwise refuse. generateUserDelegationKey signs user delegation
// SAS tokens, which are authorized by the holder's own role assignments,
// conditions included, so it adds no access. It is never accepted in
// extra_read_actions.
func azureDataRoleAction(action string) bool {
	return strings.EqualFold(action, "Microsoft.Storage/storageAccounts/blobServices/generateUserDelegationKey/action")
}

var (
	startsWith = regexp.MustCompile(`StringStartsWith\s+'([^']*)'`)
	like       = regexp.MustCompile(`StringLike\s+'([^']*)'`)
	pathEquals = regexp.MustCompile(`blobs:path\]\s+StringEquals\s+'([^']*)'`)
)

// conditioned narrows a blob grant by its ABAC condition. Only the forms the
// platform's modules write are understood: StringStartsWith on the blob path or
// list prefix (reads), StringLike on the blob path (creates), and StringEquals
// on the blob path alone (a read of exactly one object, the plan policy
// archive). Anything else leaves the grant unnarrowed, so an unfamiliar
// condition is reported, not trusted.
func conditioned(a armRoleAssignment, role, via string, r Resource, acc Access) []Grant {
	cond := a.Properties.Condition
	if exact := pathEquals.FindAllStringSubmatch(cond, -1); len(exact) > 0 && r.Kind != KindState &&
		!startsWith.MatchString(cond) && !like.MatchString(cond) && !acc.Create && !acc.Write && !acc.Lock && !acc.Admin {
		// Only named objects: a list request names no blob path, so the
		// condition refuses it. The paths are exact names, not prefixes.
		rr := r
		rr.Paths, rr.Exact = nil, true
		for _, m := range exact {
			if !slices.Contains(rr.Paths, m[1]) {
				rr.Paths = append(rr.Paths, m[1])
			}
		}
		return []Grant{{Principal: a.Properties.PrincipalID, Role: role, Resource: rr, Access: Access{Read: acc.Read}, Via: via}}
	}
	var prefixes, patterns []string
	for _, m := range startsWith.FindAllStringSubmatch(cond, -1) {
		if !slices.Contains(prefixes, m[1]) {
			prefixes = append(prefixes, m[1])
		}
	}
	for _, m := range like.FindAllStringSubmatch(cond, -1) {
		patterns = append(patterns, m[1])
	}
	p := a.Properties.PrincipalID
	if r.Kind == KindState {
		if len(prefixes) == 1 {
			r.Location.Prefix = prefixes[0]
		}
		return []Grant{{Principal: p, Role: role, Resource: r, Access: acc, Via: via}}
	}
	var out []Grant
	read := Access{Read: acc.Read, List: acc.List, Admin: acc.Admin}
	if read.Any() {
		rr := r
		rr.Paths = prefixes
		out = append(out, Grant{Principal: p, Role: role, Resource: rr, Access: read, Via: via})
	}
	write := Access{Create: acc.Create, Write: acc.Write, Lock: acc.Lock}
	if write.Any() {
		rw := r
		rw.Paths = patterns
		if len(patterns) == 0 {
			rw.Paths = prefixes
		}
		out = append(out, Grant{Principal: p, Role: role, Resource: rw, Access: write, Via: via})
	}
	return out
}

// allowed evaluates Azure RBAC action patterns: an action is allowed when it
// matches an allowed pattern and no excluded one. Patterns use "*" wildcards and
// are case-insensitive.
func allowed(action string, allow, deny []string) bool {
	match := func(pats []string) bool {
		for _, p := range pats {
			if wildcard(strings.ToLower(p), strings.ToLower(action)) {
				return true
			}
		}
		return false
	}
	return match(allow) && !match(deny)
}

func wildcard(pattern, s string) bool {
	if !strings.Contains(pattern, "*") {
		return pattern == s
	}
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i, part := range parts[1:] {
		if i == len(parts)-2 {
			return strings.HasSuffix(s, part)
		}
		j := strings.Index(s, part)
		if j < 0 {
			return false
		}
		s = s[j+len(part):]
	}
	return true
}

// AzurePrincipalsWithAction returns the principals whose role assignments at
// resourceID or any scope above it allow at least one of actions.
func AzurePrincipalsWithAction(ctx context.Context, c *AzureREST, subscription, resourceID string, actions []string) (map[string]string, error) {
	sub := "/subscriptions/" + subscription
	assignments, err := List[armRoleAssignment](ctx, c, ARMEndpoint+sub+"/providers/Microsoft.Authorization/roleAssignments?api-version="+apiRoles)
	if err != nil {
		return nil, err
	}
	target := strings.ToLower(resourceID)
	out := map[string]string{}
	defs := map[string]armRoleDefinition{}
	for _, a := range assignments {
		scope := strings.ToLower(strings.TrimSuffix(a.Properties.Scope, "/"))
		if target != scope && !strings.HasPrefix(target, scope+"/") {
			continue
		}
		d, ok := defs[a.Properties.RoleDefinitionID]
		if !ok {
			if err := c.Do(ctx, http.MethodGet, ARMEndpoint+a.Properties.RoleDefinitionID+"?api-version="+apiRoles, nil, &d); err != nil {
				return nil, err
			}
			defs[a.Properties.RoleDefinitionID] = d
		}
		var allow, deny []string
		for _, p := range d.Properties.Permissions {
			allow = append(allow, p.Actions...)
			deny = append(deny, p.NotActions...)
		}
		for _, act := range actions {
			if allowed(act, allow, deny) {
				out[a.Properties.PrincipalID] = fmt.Sprintf("role %q at %s allows %s", d.Properties.RoleName, a.Properties.Scope, act)
				break
			}
		}
	}
	return out, nil
}
