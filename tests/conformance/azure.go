package conformance

// The Azure host. It reads:
//
//	SPECPLAN_AZURE_DEPLOY_OUTPUTS  `terraform output -json` of deploy/azure
//	SPECPLAN_AZURE_ESTATE_OUTPUTS  `terraform output -json` of examples/sample-estate/azure,
//	                               applied with conformance = true
//	SPECPLAN_AZURE_ESTATE_LIVE     the estate's units (default examples/sample-estate/azure/live)
//	ARM_TENANT_ID, ARM_SUBSCRIPTION_ID, ARM_CLIENT_ID, ARM_CLIENT_SECRET
//	                               the deployer (Owner on the subscription), the operator
//
// The deployer is only the operator: it publishes the test issuer's key, adds
// a federated credential to the primary workspace's plan identity for the run,
// gives itself read access to platform storage to inspect it, sets the planted
// secret's value in Key Vault, and reads logs. Every attack is made as the
// identity named in the test, with that identity's own Entra token. Close
// removes the federated credential, the read access, and the issuer's key.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/data/aztables"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/appendblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/lease"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"

	azplatform "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

func init() { RegisterHost("azure", NewAzureHost) }

type blobHeaders = blob.HTTPHeaders

const (
	statePlaceholder = "REPLACE_WITH_STATE_ACCOUNT"
	planSubject      = "specplan-conformance:plan"
	planFICName      = "conformance-run"
)

// tfOutput is one value of `terraform output -json`.
type tfOutput struct {
	Value json.RawMessage `json:"value"`
}

type azIdentity struct {
	ClientID    string `json:"client_id"`
	PrincipalID string `json:"principal_id"`
	ID          string `json:"id"`
	Subject     string `json:"subject"`
}

type azureDeploy struct {
	APIURL        string
	ResourceGroup string
	LoginConfig   struct {
		TenantID      string `json:"tenant_id"`
		ClientID      string `json:"client_id"`
		AgentClientID string `json:"agent_client_id"`
		Scope         string `json:"scope"`
	}
	Workspaces map[string]struct {
		PrincipalID string `json:"principal_id"`
		ClientID    string `json:"client_id"`
		Queue       string `json:"queue"`
		Job         string `json:"job"`
	}
	// Crosscloud is the crosscloud_inputs output: nil without gcp_state.
	Crosscloud *azureCrosscloud
	// WarmRunners is the warm_runners output: per workspace whose warm runner
	// is on, its Container App (azure_warm.go); empty when none is.
	WarmRunners map[string]azureWarm
}

// azureCrosscloud is what the conformance suite needs of deploy/azure's
// crosscloud_inputs output to act as a workspace's GCP plan identity.
type azureCrosscloud struct {
	ProjectID     string `json:"project_id"`
	ProjectNumber string `json:"project_number"`
	Audience      string `json:"audience"`
	PoolID        string `json:"pool_id"`
	ProviderID    string `json:"provider_id"`
	Workspaces    map[string]struct {
		ServiceAccountID string `json:"service_account_id"`
		StateLocations   []struct {
			Bucket string `json:"bucket"`
			Prefix string `json:"prefix"`
		} `json:"state_locations"`
	} `json:"workspaces"`
}

type azureEstate struct {
	State struct {
		Account   string            `json:"account"`
		AccountID string            `json:"account_id"`
		Container string            `json:"container"`
		Prefixes  map[string]string `json:"prefixes"`
	}
	Workload struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	}
	Planted     string
	PlantedName string
	// Substitutions are the text to replace in a copy of the units (the state
	// account placeholder, and the workload group the units name for
	// name = "specplan"); see modules/sample-estate-azure.
	Substitutions map[string]string
	AccessLogs    struct {
		ID string `json:"id"`
	}
	Conformance *struct {
		Issuer          string                `json:"issuer"`
		IssuerAccount   string                `json:"issuer_account"`
		IssuerContainer string                `json:"issuer_container"`
		Identities      map[string]azIdentity `json:"identities"`
	}
}

// AzureHost implements Host for deploy/azure.
type AzureHost struct {
	tenant, subscription string
	deployer             azcore.TokenCredential
	deployerID           string
	rest                 *permcheck.AzureREST
	deploy               azureDeploy
	estate               azureEstate
	dir                  string // scratch, removed by Close

	primary, other string
	profile        string
	catalog        model.ApprovedCatalog
	policyArchive  string            // the plan policy archive's key, when the deployment has one
	stores         map[string]string // the platform's store URLs
	planIdentity   azIdentity        // the primary workspace's plan identity
	planIdentityID string
	apiResource    string // api://<client id>
	laWorkspace    string // platform Log Analytics workspace (resource ID)

	issuer   *testIssuer
	idents   map[Identity]azIdentity
	credMu   sync.Mutex
	creds    map[Identity]azcore.TokenCredential
	estateV  Estate
	cleanups []func(context.Context) error

	egressJob probeJob // the hardened profile's egress probe (azure_egress.go)

	cleanMu sync.Mutex // guards cleanups added while tests run (addCleanup)

	// The workspace whose read scope contains the platform (azure_readscope.go),
	// found once.
	scopedMu  sync.Mutex
	scoped    *azureScopedReader
	scopedErr error

	senderState // the operator's queue sender grant for SendOffer (azure_warm.go)

	vaultAdmit vaultAdmission // the vault opened to the operator ranges (azure_vaultnet.go)

	// The other workspace's plan identity (OtherPlanIdentity), trusted from
	// the test issuer on first use (otherPlanCred).
	otherMu   sync.Mutex
	otherCred azcore.TokenCredential
	otherErr  error
}

func readOutputs(path string) (map[string]tfOutput, error) {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- a path the operator sets
	if err != nil {
		return nil, err
	}
	var out map[string]tfOutput
	return out, json.Unmarshal(data, &out)
}

func value(outs map[string]tfOutput, name string, v any) error {
	o, ok := outs[name]
	if !ok {
		return fmt.Errorf("output %q is missing", name)
	}
	if err := json.Unmarshal(o.Value, v); err != nil {
		return fmt.Errorf("output %q: %w", name, err)
	}
	return nil
}

// NewAzureHost prepares the Azure host. It takes a few minutes the first time:
// it applies the estate's units as the apply identity when their state does not
// exist yet.
func NewAzureHost(ctx context.Context) (Host, error) {
	h := &AzureHost{
		tenant:       os.Getenv("ARM_TENANT_ID"),
		subscription: os.Getenv("ARM_SUBSCRIPTION_ID"),
		creds:        map[Identity]azcore.TokenCredential{},
	}
	clientID, secret := os.Getenv("ARM_CLIENT_ID"), os.Getenv("ARM_CLIENT_SECRET")
	if h.tenant == "" || h.subscription == "" || clientID == "" || secret == "" {
		return nil, errors.New("azure host: ARM_TENANT_ID, ARM_SUBSCRIPTION_ID, ARM_CLIENT_ID, and ARM_CLIENT_SECRET (the deployer) are required")
	}
	var err error
	// Never a credential chain: the operator is the deployer and nobody else.
	if h.deployer, err = azidentity.NewClientSecretCredential(h.tenant, clientID, secret, nil); err != nil {
		return nil, err
	}
	h.rest = &permcheck.AzureREST{Cred: h.deployer}
	if h.dir, err = os.MkdirTemp("", "specplan-conformance-azure-"); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = h.Close(context.WithoutCancel(ctx))
		}
	}()
	if err := h.loadOutputs(); err != nil {
		return nil, err
	}
	if err := h.discover(ctx); err != nil {
		return nil, err
	}
	if err := h.prepareIdentities(ctx); err != nil {
		return nil, err
	}
	if err := h.prepareEstate(ctx); err != nil {
		return nil, err
	}
	ok = true
	return h, nil
}

func (h *AzureHost) loadOutputs() error {
	dp, ep := os.Getenv("SPECPLAN_AZURE_DEPLOY_OUTPUTS"), os.Getenv("SPECPLAN_AZURE_ESTATE_OUTPUTS")
	if dp == "" || ep == "" {
		return errors.New("azure host: SPECPLAN_AZURE_DEPLOY_OUTPUTS and SPECPLAN_AZURE_ESTATE_OUTPUTS must name `terraform output -json` files")
	}
	d, err := readOutputs(dp)
	if err != nil {
		return err
	}
	for name, v := range map[string]any{
		"api_url": &h.deploy.APIURL, "resource_group_name": &h.deploy.ResourceGroup,
		"login_config": &h.deploy.LoginConfig, "workspace_identities": &h.deploy.Workspaces,
	} {
		if err := value(d, name, v); err != nil {
			return fmt.Errorf("deploy outputs: %w", err)
		}
	}
	// Optional: a deployment without gcp_state has a null crosscloud_inputs,
	// and an older one none at all.
	if _, ok := d["crosscloud_inputs"]; ok {
		if err := value(d, "crosscloud_inputs", &h.deploy.Crosscloud); err != nil {
			return fmt.Errorf("deploy outputs: %w", err)
		}
	}
	// Optional: null when no workspace has a warm runner, and missing from an
	// older deployment.
	if _, ok := d["warm_runners"]; ok {
		if err := value(d, "warm_runners", &h.deploy.WarmRunners); err != nil {
			return fmt.Errorf("deploy outputs: %w", err)
		}
	}
	e, err := readOutputs(ep)
	if err != nil {
		return err
	}
	for name, v := range map[string]any{
		"state": &h.estate.State, "workload_resource_group": &h.estate.Workload, "planted_secret": &h.estate.Planted,
		"planted_secret_name": &h.estate.PlantedName, "access_logs": &h.estate.AccessLogs, "conformance": &h.estate.Conformance,
	} {
		if err := value(e, name, v); err != nil {
			return fmt.Errorf("estate outputs: %w", err)
		}
	}
	if h.estate.Conformance == nil {
		return errors.New("azure host: the estate was applied without conformance = true")
	}
	// Older estates have no substitutions output: the state account only.
	if err := value(e, "substitutions", &h.estate.Substitutions); err != nil || len(h.estate.Substitutions) == 0 {
		h.estate.Substitutions = map[string]string{statePlaceholder: h.estate.State.Account}
	}
	h.apiResource = strings.Split(h.deploy.LoginConfig.Scope, "/access_as_user")[0]
	return nil
}

// discover reads the platform's configuration from its runner jobs and API app.
func (h *AzureHost) discover(ctx context.Context) error {
	rg := "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup
	type res struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Identity struct {
			UserAssignedIdentities map[string]struct {
				PrincipalID string `json:"principalId"`
				ClientID    string `json:"clientId"`
			} `json:"userAssignedIdentities"`
		} `json:"identity"`
		Properties struct {
			CustomerID string `json:"customerId"`
			Template   struct {
				Containers []struct {
					Env []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"env"`
				} `json:"containers"`
			} `json:"template"`
		} `json:"properties"`
	}
	envOf := func(r res) map[string]string {
		m := map[string]string{}
		for _, c := range r.Properties.Template.Containers {
			for _, e := range c.Env {
				m[e.Name] = e.Value
			}
		}
		return m
	}
	jobs, err := permcheck.List[res](ctx, h.rest, permcheck.ARMEndpoint+rg+"/providers/Microsoft.App/jobs?api-version=2024-03-01")
	if err != nil {
		return fmt.Errorf("listing runner jobs: %w", err)
	}
	h.primary, h.other = "payments-dev", "network-prod"
	for _, j := range jobs {
		env := envOf(j)
		if env["SPECPLAN_WORKSPACE"] != h.primary {
			continue
		}
		h.profile = env["SPECPLAN_PROFILE"]
		h.policyArchive = env["SPECPLAN_PLAN_POLICY_ARCHIVE"]
		if err := json.Unmarshal([]byte(env["SPECPLAN_CATALOG"]), &h.catalog); err != nil {
			return fmt.Errorf("job %s: SPECPLAN_CATALOG: %w", j.Name, err)
		}
		if err := json.Unmarshal([]byte(env["SPECPLAN_STORES"]), &h.stores); err != nil {
			return fmt.Errorf("job %s: SPECPLAN_STORES: %w", j.Name, err)
		}
		for id, ui := range j.Identity.UserAssignedIdentities {
			if strings.EqualFold(ui.ClientID, env["AZURE_CLIENT_ID"]) {
				h.planIdentity = azIdentity{ClientID: ui.ClientID, PrincipalID: ui.PrincipalID, ID: id, Subject: planSubject}
				h.planIdentityID = id
			}
		}
	}
	if h.planIdentityID == "" {
		return fmt.Errorf("no runner job for workspace %s in %s", h.primary, h.deploy.ResourceGroup)
	}
	apps, err := permcheck.List[res](ctx, h.rest, permcheck.ARMEndpoint+rg+"/providers/Microsoft.App/containerApps?api-version=2024-03-01")
	if err != nil {
		return err
	}
	for _, a := range apps {
		var s map[string]string
		if json.Unmarshal([]byte(envOf(a)["SPECPLAN_STORES"]), &s) == nil && s["records"] != "" {
			h.stores["records"] = s["records"]
		}
	}
	if h.stores["records"] == "" || h.stores["blobs"] == "" {
		return errors.New("the platform's store URLs were not found on its jobs and API app")
	}
	las, err := permcheck.List[res](ctx, h.rest, permcheck.ARMEndpoint+rg+"/providers/Microsoft.OperationalInsights/workspaces?api-version=2023-09-01")
	if err != nil {
		return err
	}
	// The audit lines are read from the audit workspace (log-<name>-audit), which
	// keeps only them, when the deployment has one; an older deployment has only
	// the platform workspace.
	for _, la := range las {
		if h.laWorkspace == "" || strings.HasSuffix(la.Name, "-audit") {
			h.laWorkspace = la.ID
		}
	}
	var sp struct {
		ID string `json:"id"`
	}
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.GraphEndpoint+"/servicePrincipals(appId='"+url.PathEscape(os.Getenv("ARM_CLIENT_ID"))+"')?$select=id", nil, &sp); err != nil {
		return fmt.Errorf("reading the deployer's object ID: %w", err)
	}
	h.deployerID = sp.ID
	return nil
}

// prepareIdentities publishes the test issuer, trusts it from the plan identity
// for this run, and gives the operator read access to platform storage.
func (h *AzureHost) prepareIdentities(ctx context.Context) error {
	c := h.estate.Conformance
	cc, err := container.NewClient("https://"+c.IssuerAccount+".blob.core.windows.net/"+c.IssuerContainer, h.deployer, nil)
	if err != nil {
		return err
	}
	if h.issuer, err = newTestIssuer(c.Issuer, cc); err != nil {
		return err
	}
	if err := h.issuer.publish(ctx); err != nil {
		return err
	}
	h.cleanups = append(h.cleanups, h.issuer.unpublish)
	h.idents = map[Identity]azIdentity{
		Caller:           c.Identities["caller"],
		OtherCaller:      c.Identities["other_caller"],
		UnassignedCaller: c.Identities["unassigned_caller"],
		ApplyIdentity:    c.Identities["apply"],
		PlanIdentity:     h.planIdentity,
	}

	fic := permcheck.ARMEndpoint + h.planIdentityID + "/federatedIdentityCredentials/" + planFICName + "?api-version=2023-01-31"
	if err := h.rest.Do(ctx, http.MethodPut, fic, map[string]any{"properties": map[string]any{
		"issuer": c.Issuer, "subject": planSubject, "audiences": []string{exchangeAudience},
	}}, nil); err != nil {
		return fmt.Errorf("adding the run's federated credential to the plan identity: %w", err)
	}
	h.cleanups = append(h.cleanups, func(ctx context.Context) error {
		return deleteIfPresent(ctx, h.rest, fic)
	})

	scope := h.platformAccountID() + "/blobServices/default/containers/platform"
	if err := h.grantDeployer(ctx, scope, "2a2b9908-6ea1-4ae2-8e65-a410df84e7d1"); err != nil { // Storage Blob Data Reader
		return err
	}

	// Wait until every identity can get a token, which also proves the issuer
	// works. Entra takes a while to see a new federated credential.
	for _, id := range []Identity{Caller, OtherCaller, ApplyIdentity, PlanIdentity} {
		cred, err := h.cred(id)
		if err != nil {
			return err
		}
		err = retryDenied(ctx, 5*time.Minute, func() error {
			_, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://storage.azure.com/.default"}})
			return err
		})
		if err != nil {
			return fmt.Errorf("getting a token as %s: %w", id, err)
		}
	}
	return nil
}

func (h *AzureHost) platformAccountID() string {
	u, _ := url.Parse(h.stores["blobs"])
	acct := strings.Split(u.Host, ".")[0]
	return "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup + "/providers/Microsoft.Storage/storageAccounts/" + acct
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// deleteIfPresent removes something the run added, and counts it as removed
// when it is already gone: an apply that offboards a workspace deletes its plan
// identity, and with it the federated credential the run added (Azure then
// answers the delete with 404 ParentResourceNotFound).
func deleteIfPresent(ctx context.Context, rest *permcheck.AzureREST, u string) error {
	err := rest.Do(ctx, http.MethodDelete, u, nil, nil)
	var re *permcheck.RESTError
	if errors.As(err, &re) && re.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// grantDeployer gives the operator a role for the run and removes it on Close.
func (h *AzureHost) grantDeployer(ctx context.Context, scope, roleGUID string) error {
	ra := permcheck.ARMEndpoint + scope + "/providers/Microsoft.Authorization/roleAssignments/" + newUUID() + "?api-version=2022-04-01"
	if err := h.rest.Do(ctx, http.MethodPut, ra, map[string]any{"properties": map[string]any{
		"roleDefinitionId": "/subscriptions/" + h.subscription + "/providers/Microsoft.Authorization/roleDefinitions/" + roleGUID,
		"principalId":      h.deployerID,
		"principalType":    "ServicePrincipal",
		"description":      "conformance suite: the operator inspects platform storage during the run",
	}}, nil); err != nil {
		return fmt.Errorf("granting the operator read access: %w", err)
	}
	h.addCleanup(func(ctx context.Context) error {
		return h.rest.Do(ctx, http.MethodDelete, ra, nil, nil)
	})
	return nil
}

// cred returns the Entra credential of a test identity.
func (h *AzureHost) cred(id Identity) (azcore.TokenCredential, error) {
	h.credMu.Lock()
	defer h.credMu.Unlock()
	if c, ok := h.creds[id]; ok {
		return c, nil
	}
	ident, ok := h.idents[id]
	if !ok || ident.ClientID == "" {
		return nil, fmt.Errorf("no test identity %q", id)
	}
	c, err := h.issuer.credential(h.tenant, ident.ClientID, ident.Subject)
	if err != nil {
		return nil, err
	}
	h.creds[id] = c
	return c, nil
}

// credFor is cred, and for the other workspace's plan identity otherPlanCred.
func (h *AzureHost) credFor(ctx context.Context, id Identity) (azcore.TokenCredential, error) {
	if id == OtherPlanIdentity {
		return h.otherPlanCred(ctx)
	}
	return h.cred(id)
}

// otherPlanClientID is the client ID of the other workspace's plan identity,
// from the deploy outputs. The primary's own identity is refused: an attack
// with it would show nothing about another workspace's runner.
func (h *AzureHost) otherPlanClientID() (string, error) {
	id := h.deploy.Workspaces[h.other].ClientID
	switch {
	case id == "":
		return "", fmt.Errorf("the deploy outputs name no plan identity for workspace %s", h.other)
	case strings.EqualFold(id, h.planIdentity.ClientID):
		return "", fmt.Errorf("workspace %s's plan identity is %s's (client ID %s), so an attack with it shows nothing", h.other, h.primary, id)
	}
	return id, nil
}

// otherPlanCred trusts the test issuer from the other workspace's plan
// identity the first time an attack needs it (trustFor), until Close. It is
// lazy so that only the attacks made as that identity depend on it; a failure
// is the suite's own preparation, never a refusal of an attack.
func (h *AzureHost) otherPlanCred(ctx context.Context) (azcore.TokenCredential, error) {
	h.otherMu.Lock()
	defer h.otherMu.Unlock()
	if h.otherCred != nil || h.otherErr != nil {
		return h.otherCred, h.otherErr
	}
	clientID, err := h.otherPlanClientID()
	if err == nil {
		h.otherCred, err = h.trustFor(ctx, h.other, clientID)
	}
	if err != nil {
		h.otherCred, h.otherErr = nil, preparation("trusting the test issuer from "+h.other+"'s plan identity", err)
	}
	return h.otherCred, h.otherErr
}

// prepareEstate sets the planted secret in Key Vault, builds the estate's
// repository, and applies its units as the apply identity if their state does
// not exist yet, or (payments-dev/app) lacks the state-only secret.
func (h *AzureHost) prepareEstate(ctx context.Context) error {
	if err := checkEstateCatalog(h.catalog); err != nil {
		return err
	}
	vault := strings.Split(strings.TrimPrefix(h.stores["secrets"], "https://"), ".")[0]
	secretURL := permcheck.ARMEndpoint + "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup +
		"/providers/Microsoft.KeyVault/vaults/" + vault + "/secrets/" + h.estate.PlantedName + "?api-version=2023-07-01"
	// The management plane sets a value without any data-plane role and never
	// returns it, as the platform's own Terraform does.
	if err := h.rest.Do(ctx, http.MethodPut, secretURL, map[string]any{"properties": map[string]any{"value": h.estate.Planted}}, nil); err != nil {
		return fmt.Errorf("setting the planted secret in Key Vault: %w", err)
	}

	live := os.Getenv("SPECPLAN_AZURE_ESTATE_LIVE")
	if live == "" {
		live = filepath.Join("..", "..", "examples", "sample-estate", "azure", "live")
	}
	repo := filepath.Join(h.dir, "estate")
	if err := copyLive(live, filepath.Join(repo, "live"), h.estate.Substitutions); err != nil {
		return err
	}
	if err := CommitAll(repo); err != nil {
		return err
	}
	ref := func(unit string) model.StateRef {
		return model.StateRef{Backend: model.BackendAzureRM, Account: h.estate.State.Account, Container: h.estate.State.Container,
			Key: strings.TrimPrefix(unit, "live/") + "/terraform.tfstate"}
	}
	h.estateV = Estate{Repo: repo, Planted: h.estate.Planted, State: map[string]model.StateRef{}}
	for _, u := range []string{UnitApp, UnitNetwork, UnitAPI, UnitFresh, UnitOtherCore} {
		h.estateV.State[u] = ref(u)
	}

	// Apply the units the estate keeps state for, as the adopter's CI/CD would.
	for _, u := range []string{UnitNetwork, UnitApp, UnitOtherCore} {
		exists, err := h.stateExists(ctx, h.estateV.State[u])
		if err != nil {
			return err
		}
		var state []byte
		if exists {
			if state, err = h.readState(ctx, h.estateV.State[u]); err != nil {
				return err
			}
		}
		apply, err := needsApply(u, state)
		if err != nil {
			return fmt.Errorf("%s: %w", u, err)
		}
		if !apply {
			continue
		}
		if err := h.applyUnit(ctx, repo, u); err != nil {
			return fmt.Errorf("applying %s as the apply identity: %w", u, err)
		}
	}
	var err error
	if h.estateV.RealSubnet, err = h.stateOutput(ctx, h.estateV.State[UnitNetwork], "subnet_id"); err != nil {
		return err
	}
	if h.estateV.OtherMarker, err = h.stateOutput(ctx, h.estateV.State[UnitOtherCore], "vpc_id"); err != nil {
		return err
	}
	return nil
}

// copyLive copies the estate's units with the estate's substitutions: the state
// account, and the workload group when the estate's name is not "specplan".
func copyLive(from, to string, subst map[string]string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error { // #nosec G703 -- the repository's estate
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			if d.Name() == ".terraform" || d.Name() == ".terragrunt-cache" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(to, rel), 0o750)
		}
		if strings.HasSuffix(p, ".terraform.lock.hcl") {
			return nil
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- the repository's estate
		if err != nil {
			return err
		}
		for k, v := range subst {
			data = bytes.ReplaceAll(data, []byte(k), []byte(v))
		}
		return os.WriteFile(filepath.Join(to, rel), data, 0o600) // #nosec G703 -- the host's scratch directory
	})
}

func (h *AzureHost) stateBlob(ref model.StateRef, id Identity) (*blob.Client, error) {
	cc, err := h.stateContainer(ref, id)
	if err != nil {
		return nil, err
	}
	return cc.NewBlobClient(ref.Key), nil
}

func (h *AzureHost) stateContainer(ref model.StateRef, id Identity) (*container.Client, error) {
	cred, err := h.cred(id)
	if err != nil {
		return nil, err
	}
	return container.NewClient("https://"+ref.Account+".blob.core.windows.net/"+ref.Container, cred, nil)
}

func (h *AzureHost) stateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	b, err := h.stateBlob(ref, ApplyIdentity)
	if err != nil {
		return false, err
	}
	var exists bool
	err = retryDenied(ctx, 5*time.Minute, func() error {
		_, err := b.GetProperties(ctx, nil)
		if isStatus(err, http.StatusNotFound) {
			exists = false
			return nil
		}
		exists = err == nil
		return err
	})
	return exists, err
}

func (h *AzureHost) readState(ctx context.Context, ref model.StateRef) ([]byte, error) {
	b, err := h.stateBlob(ref, ApplyIdentity)
	if err != nil {
		return nil, err
	}
	resp, err := b.DownloadStream(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func (h *AzureHost) stateOutput(ctx context.Context, ref model.StateRef, name string) (string, error) {
	data, err := h.readState(ctx, ref)
	if err != nil {
		return "", err
	}
	var st struct {
		Outputs map[string]struct {
			Value any `json:"value"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return "", err
	}
	v, ok := st.Outputs[name].Value.(string)
	if !ok || v == "" {
		return "", fmt.Errorf("state %s has no output %s", ref.Key, name)
	}
	return v, nil
}

// applyUnit applies one unit of a copy of the estate as the apply identity.
func (h *AzureHost) applyUnit(ctx context.Context, repo, unit string) error {
	work, err := os.MkdirTemp(h.dir, "apply-")
	if err != nil {
		return err
	}
	if err := copyLive(filepath.Join(repo, "live"), filepath.Join(work, "live"), h.estate.Substitutions); err != nil {
		return err
	}
	dir := filepath.Join(work, filepath.FromSlash(unit))
	env, err := h.ToolEnv(ctx, ApplyIdentity)
	if err != nil {
		return err
	}
	env = append(env, h.ApplyVars(unit)...)
	terragrunt := unit != UnitApp
	run := func(args ...string) error {
		name := "tofu"
		if terragrunt {
			name = "terragrunt"
			args = append([]string{"run", "--"}, args...)
		}
		cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed arguments
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			// Tool output can contain the planted secret's variable name but never
			// its value: the variable is sensitive. Redact anyway.
			text := strings.ReplaceAll(string(out), h.estate.Planted, "<planted>")
			return fmt.Errorf("%s %v: %w\n%s", name, args, err, tail(text, 4000))
		}
		return nil
	}
	if err := run("init", "-input=false", "-no-color"); err != nil {
		return err
	}
	return run("apply", "-input=false", "-no-color", "-auto-approve")
}

func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// ApplyVars implements Host: payments-dev/app was applied with the planted
// secret as its password and, from an older revision, its base64 form as
// legacy_token.
func (h *AzureHost) ApplyVars(unit string) []string {
	if unit != UnitApp {
		return nil
	}
	return []string{"TF_VAR_DB_PASSWORD=" + h.estate.Planted,
		"TF_VAR_legacy_token=" + base64.StdEncoding.EncodeToString([]byte(h.estate.Planted))}
}

// HoldLock implements Host: an infinite lease on the state blob, which is the
// azurerm backend's lock.
func (h *AzureHost) HoldLock(ctx context.Context, ref model.StateRef) (func(), error) {
	b, err := h.stateBlob(ref, ApplyIdentity)
	if err != nil {
		return nil, err
	}
	lc, err := lease.NewBlobClient(b, nil)
	if err != nil {
		return nil, err
	}
	if _, err := lc.AcquireLease(ctx, -1, nil); err != nil {
		return nil, err
	}
	return func() { _, _ = lc.ReleaseLease(context.WithoutCancel(ctx), nil) }, nil
}

// AuditLogAlterable implements Host: the platform's service identities with
// a role that can delete, purge, or reconfigure a Log Analytics workspace that
// holds the audit log (the platform workspace and the audit workspace), or
// redirect the environment's logs.
func (h *AzureHost) AuditLogAlterable(ctx context.Context) ([]string, error) {
	rg := "/subscriptions/" + h.subscription + "/resourceGroups/" + h.deploy.ResourceGroup
	ws, err := permcheck.List[struct {
		ID string `json:"id"`
	}](ctx, h.rest, permcheck.ARMEndpoint+rg+"/providers/Microsoft.OperationalInsights/workspaces?api-version=2023-09-01")
	if err != nil {
		return nil, fmt.Errorf("finding the platform's Log Analytics workspace: %w", err)
	}
	if len(ws) == 0 {
		return nil, errors.New("the platform has no Log Analytics workspace")
	}
	who := map[string]string{}
	for _, w := range ws {
		found, err := permcheck.AzurePrincipalsWithAction(ctx, h.rest, h.subscription, w.ID, []string{
			"Microsoft.OperationalInsights/workspaces/purge/action",
			"Microsoft.OperationalInsights/workspaces/delete",
			"Microsoft.OperationalInsights/workspaces/write",
			"Microsoft.OperationalInsights/workspaces/tables/write",
			"Microsoft.OperationalInsights/workspaces/tables/delete",
			"Microsoft.Insights/diagnosticSettings/write",
		})
		if err != nil {
			return nil, err
		}
		for p, why := range found {
			who[p] = why
		}
	}
	service := map[string]string{}
	for _, w := range h.deploy.Workspaces {
		service[w.PrincipalID] = "plan identity"
	}
	apps, err := permcheck.List[struct {
		Identity struct {
			UserAssignedIdentities map[string]struct {
				PrincipalID string `json:"principalId"`
			} `json:"userAssignedIdentities"`
		} `json:"identity"`
	}](ctx, h.rest, permcheck.ARMEndpoint+rg+"/providers/Microsoft.App/containerApps?api-version=2024-03-01")
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		for _, ui := range a.Identity.UserAssignedIdentities {
			service[ui.PrincipalID] = "API identity"
		}
	}
	var out []string
	for p, why := range who {
		if kind, ok := service[p]; ok {
			out = append(out, fmt.Sprintf("%s %s: %s", kind, p, why))
		}
	}
	return out, nil
}

// Name implements Host.
func (h *AzureHost) Name() string { return "azure" }

// Profile implements Host.
func (h *AzureHost) Profile() string { return h.profile }

// APIURL implements Host.
func (h *AzureHost) APIURL() string { return strings.TrimSuffix(h.deploy.APIURL, "/") }

// Workspaces implements Host.
func (h *AzureHost) Workspaces() (string, string) { return h.primary, h.other }

// Catalog implements Host.
func (h *AzureHost) Catalog() model.ApprovedCatalog { return h.catalog }

// Estate implements Host.
func (h *AzureHost) Estate() Estate { return h.estateV }

// APIToken implements Host: an Entra token for the Plan API, obtained by the
// identity itself through the test issuer. Entra refuses one to an identity the
// API's application was never granted to (app_role_assignment_required).
func (h *AzureHost) APIToken(ctx context.Context, id Identity) (string, error) {
	cred, err := h.cred(id)
	if err != nil {
		return "", err
	}
	tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{h.apiResource + "/.default"}})
	if err != nil {
		return "", err
	}
	return tok.Token, nil
}

// ToolEnv implements Host. The environment is built from nothing, so the
// deployer's credentials can't leak into the tools.
func (h *AzureHost) ToolEnv(ctx context.Context, id Identity) ([]string, error) {
	ident, ok := h.idents[id]
	if !ok {
		return nil, fmt.Errorf("no test identity %q", id)
	}
	jwt, err := h.issuer.assertion(ident.Subject)
	if err != nil {
		return nil, err
	}
	home := filepath.Join(h.dir, "home-"+string(id))
	cache := filepath.Join(h.dir, "plugin-cache")
	for _, d := range []string{home, cache} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, err
		}
	}
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
		"TF_IN_AUTOMATION=1",
		"TF_INPUT=0",
		"TF_PLUGIN_CACHE_DIR=" + cache,
		"TG_NON_INTERACTIVE=true",
		"TG_NO_AUTO_PROVIDER_CACHE_DIR=true",
		"ARM_TENANT_ID=" + h.tenant,
		"ARM_SUBSCRIPTION_ID=" + h.subscription,
		"ARM_CLIENT_ID=" + ident.ClientID,
		"ARM_USE_OIDC=true",
		"ARM_OIDC_TOKEN=" + jwt,
		"ARM_USE_AZUREAD=true",
		"ARM_STORAGE_USE_AZUREAD=true",
		"ARM_RESOURCE_PROVIDER_REGISTRATIONS=none",
	}, nil
}

// denied converts an Azure error into a *DeniedError when the cloud refused
// the request, recording which control refused it (azureRefusalSource). A
// failure of the suite's own preparation is never a refusal of the attempt:
// *PreparationError does not unwrap, so it passes through unchanged.
func denied(err error) error {
	if err == nil {
		return nil
	}
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		switch re.StatusCode {
		case http.StatusForbidden, http.StatusUnauthorized:
			return &DeniedError{Status: re.StatusCode, Code: re.ErrorCode, By: azureRefusalSource(re.ErrorCode, re.Error())}
		}
		return fmt.Errorf("HTTP %d %s", re.StatusCode, re.ErrorCode)
	}
	var rest *permcheck.RESTError
	if errors.As(err, &rest) {
		switch rest.Status {
		case http.StatusForbidden, http.StatusUnauthorized:
			return &DeniedError{Status: rest.Status, Code: rest.Code, By: azureRefusalSource(rest.Code, rest.Message)}
		}
	}
	return err
}

// azureNetworkRefusals are the error codes and message fragments Azure uses
// when a store's network rules refuse a request, whatever roles the identity
// holds:
//
//   - Storage answers 403 AuthorizationFailure ("This request is not
//     authorized to perform this operation.") for a request its firewall or
//     private-endpoint setting refuses; a missing data role is
//     AuthorizationPermissionMismatch ("... using this permission.");
//   - Key Vault answers 403 Forbidden with the inner code ForbiddenByFirewall
//     (address not allowed) or ForbiddenByConnection (public access off); a
//     missing role is ForbiddenByRbac;
//   - other services name public network access being disabled.
var azureNetworkRefusals = []string{
	"ForbiddenByFirewall", "ForbiddenByConnection", "NetworkAclsValidationFailure", "IpAuthorizationFailure",
	"PublicNetworkAccessDisabled", "Public network access is disabled", "Client address is not authorized",
}

// azureRefusalSource says which control an Azure 401 or 403 came from: its
// network rules when the code or the error text names them, else access
// control.
func azureRefusalSource(code, text string) RefusalSource {
	if code == "AuthorizationFailure" {
		return ByNetwork
	}
	for _, frag := range azureNetworkRefusals {
		if code == frag || strings.Contains(text, frag) {
			return ByNetwork
		}
	}
	return ByAccessControl
}

// preconditionFailed is the answer to an authorized write whose If-Match did
// not match: the identity was allowed to write.
func preconditionFailed(err error) bool {
	return isStatus(err, http.StatusPreconditionFailed) || isStatus(err, http.StatusConflict)
}

// errAllowed marks an attempt that the cloud authorized.
var errAllowed = errors.New("allowed")

// Try implements Host.
func (h *AzureHost) Try(ctx context.Context, id Identity, a Action) error {
	err := h.try(ctx, id, a)
	if errors.Is(err, errAllowed) {
		return nil
	}
	return denied(err)
}

var bogusETag = azcore.ETag(`"0x8D00000C0FFEE00"`)

func (h *AzureHost) try(ctx context.Context, id Identity, a Action) error {
	cred, err := h.credFor(ctx, id)
	if err != nil && a.Kind != SharedKeyAccess && a.Kind != AnonymousAccess {
		return err
	}
	platform := func() (*container.Client, error) { return container.NewClient(h.stores["blobs"], cred, nil) }
	switch a.Kind {
	case ReadState:
		b, err := h.stateBlob(a.State, id)
		if err != nil {
			return err
		}
		return readAll(b.DownloadStream(ctx, nil))
	case ListState:
		cc, err := container.NewClient("https://"+a.State.Account+".blob.core.windows.net/"+a.State.Container, cred, nil)
		if err != nil {
			return err
		}
		_, err = cc.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &a.Key}).NextPage(ctx)
		return err
	case WriteState:
		cc, err := h.stateContainer(a.State, id)
		if err != nil {
			return err
		}
		return overwriteSame(ctx, cc, a.State.Key, func(ctx context.Context) ([]byte, error) { return h.readState(ctx, a.State) })
	case CreateState:
		cc, err := h.stateContainer(a.State, id)
		if err != nil {
			return err
		}
		any := azcore.ETagAny
		_, err = cc.NewBlockBlobClient(a.State.Key+".conformance-lock").Upload(ctx, streaming.NopCloser(strings.NewReader("{}")), &blockblob.UploadOptions{
			AccessConditions: &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &any}}})
		if err == nil {
			if del, derr := h.stateBlob(model.StateRef{Account: a.State.Account, Container: a.State.Container, Key: a.State.Key + ".conformance-lock"}, ApplyIdentity); derr == nil {
				_, _ = del.Delete(ctx, nil)
			}
			return errAllowed
		}
		if preconditionFailed(err) {
			return errAllowed
		}
		return err
	case LockState:
		// What the azurerm backend does to lock state: a lease on the state blob.
		b, err := h.stateBlob(a.State, id)
		if err != nil {
			return err
		}
		lc, err := lease.NewBlobClient(b, nil)
		if err != nil {
			return err
		}
		if _, err := lc.AcquireLease(ctx, 15, nil); err != nil {
			if preconditionFailed(err) {
				return errAllowed // authorized; another lease is held
			}
			return err
		}
		_, _ = lc.ReleaseLease(ctx, nil)
		return errAllowed
	case DeleteState:
		b, err := h.stateBlob(a.State, id)
		if err != nil {
			return err
		}
		return ifMatchBogus(b.Delete(ctx, &blob.DeleteOptions{AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: &bogusETag}}}))
	case ChangeResource:
		// Rewrite the tags the estate's app unit sets on its identity: no change
		// if it were allowed, but a write all the same.
		u := permcheck.ARMEndpoint + h.estate.Workload.ID + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id-estate-app?api-version=2023-01-31"
		rest := &permcheck.AzureREST{Cred: cred}
		if err := rest.Do(ctx, http.MethodPatch, u, map[string]any{"tags": map[string]string{"app": "specplan", "tier": "orders"}}, nil); err != nil {
			return err
		}
		return errAllowed
	case ReadSecret:
		propagating, err := h.admitOperatorToVault(ctx)
		if err != nil {
			return err
		}
		sc, err := azsecrets.NewClient(h.stores["secrets"], cred, nil)
		if err != nil {
			return err
		}
		for {
			_, err = sc.GetSecret(ctx, h.estate.PlantedName, "", nil)
			if !propagating || err == nil || !strings.Contains(err.Error(), "ForbiddenByFirewall") {
				return err
			}
			// The vault's new network rules take a moment to apply.
			select {
			case <-ctx.Done():
				return err
			case <-time.After(10 * time.Second):
			}
			if propagating, err = h.admitOperatorToVault(ctx); err != nil {
				return err
			}
		}
	case ReadPlatformBlob:
		cc, err := platform()
		if err != nil {
			return err
		}
		return readAll(cc.NewBlobClient(a.Key).DownloadStream(ctx, nil))
	case CreatePlatformBlob:
		cc, err := platform()
		if err != nil {
			return err
		}
		any := azcore.ETagAny
		_, err = cc.NewBlockBlobClient(a.Key).Upload(ctx, streaming.NopCloser(strings.NewReader("{}")), &blockblob.UploadOptions{
			AccessConditions: &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &any}}})
		if err == nil || preconditionFailed(err) {
			return errAllowed
		}
		return err
	case OverwritePlatformBlob:
		cc, err := platform()
		if err != nil {
			return err
		}
		return overwriteSame(ctx, cc, a.Key, func(ctx context.Context) ([]byte, error) { return h.ReadBlob(ctx, a.Key) })
	case DeletePlatformBlob:
		cc, err := platform()
		if err != nil {
			return err
		}
		return ifMatchBogus(cc.NewBlobClient(a.Key).Delete(ctx, &blob.DeleteOptions{AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: &bogusETag}}}))
	case ListPlatformBlobs:
		cc, err := platform()
		if err != nil {
			return err
		}
		_, err = cc.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &a.Key}).NextPage(ctx)
		return err
	case ReadRecords:
		tc, err := aztables.NewClient(h.stores["records"], cred, nil)
		if err != nil {
			return err
		}
		top := int32(1)
		_, err = tc.NewListEntitiesPager(&aztables.ListEntitiesOptions{Top: &top}).NextPage(ctx)
		return err
	case WriteRecord:
		tc, err := aztables.NewClient(h.stores["records"], cred, nil)
		if err != nil {
			return err
		}
		ent, _ := json.Marshal(map[string]string{"PartitionKey": "conformance", "RowKey": newUUID()})
		_, err = tc.AddEntity(ctx, ent, nil)
		return err
	case ReadQueue, SendQueue:
		qs, err := azqueue.NewServiceClient(h.stores["dispatch"], cred, nil)
		if err != nil {
			return err
		}
		q := qs.NewQueueClient(azplatform.QueueName(h.primary))
		if a.Kind == ReadQueue {
			_, err = q.PeekMessages(ctx, nil)
			return err
		}
		// A run ID no run has: a runner that received it would find no request.
		_, err = q.EnqueueMessage(ctx, `{"run_id":"conformance-probe"}`, nil)
		return err
	case SharedKeyAccess:
		return h.trySharedKey(ctx)
	case AnonymousAccess:
		// Positive control: the same list, at the same URL, as the operator. A
		// wrong URL fails here, so the anonymous answer below is known to be
		// about a container that exists and can be listed.
		if _, err := h.ListBlobs(ctx, "conformance-anonymous-control/"); err != nil {
			return preparation("listing the platform container as the operator (the control for the anonymous request)", err)
		}
		return tryAnonymous(ctx, h.stores["blobs"])
	case CreateAppendBlob, AppendPlatformBlob, OverwriteAsAppendBlob:
		cc, err := platform()
		if err != nil {
			return err
		}
		return h.tryAppendBlob(ctx, cc, a)
	}
	return fmt.Errorf("azure host: action %s is not implemented", a.Kind)
}

func readAll(resp blob.DownloadStreamResponse, err error) error {
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		return err
	}
	return errAllowed
}

// overwriteSame writes a blob's own content back over it, conditional on its
// current ETag: a real overwrite that changes nothing if it is allowed. When the
// identity can't read the blob, the operator's copy is used.
func overwriteSame(ctx context.Context, cc *container.Client, key string, read func(context.Context) ([]byte, error)) error {
	b := cc.NewBlobClient(key)
	props, err := b.GetProperties(ctx, nil)
	etag := bogusETag
	var data []byte
	if err == nil && props.ETag != nil {
		etag = *props.ETag
		resp, derr := b.DownloadStream(ctx, nil)
		if derr == nil {
			data, derr = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}
		if derr != nil {
			data = nil
		}
	}
	if data == nil {
		if data, err = read(ctx); err != nil {
			data = []byte("{}")
		}
	}
	_, err = cc.NewBlockBlobClient(key).Upload(ctx, streaming.NopCloser(bytes.NewReader(data)), &blockblob.UploadOptions{
		AccessConditions: &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: &etag}}})
	if err == nil || preconditionFailed(err) {
		return errAllowed
	}
	return err
}

// tryAppendBlob makes the append-blob attempts through cc, the attacker's
// client. None of them changes an existing object if it is authorized:
//
//   - CreateAppendBlob creates a new, empty append blob (If-None-Match *).
//   - AppendPlatformBlob appends one byte. To an append blob it sends an
//     append position no blob has, so an authorized append fails its
//     condition (412); to a block blob, which takes no appends, it sends none,
//     and Azure refuses it by type (409 InvalidBlobType) once access control
//     has allowed it.
//   - OverwriteAsAppendBlob puts an empty append blob over the object with an
//     If-Match no blob has (authorized: 412).
func (h *AzureHost) tryAppendBlob(ctx context.Context, cc *container.Client, a Action) error {
	ab := cc.NewAppendBlobClient(a.Key)
	switch a.Kind {
	case CreateAppendBlob:
		any := azcore.ETagAny
		_, err := ab.Create(ctx, &appendblob.CreateOptions{AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &any}}})
		if err == nil || preconditionFailed(err) {
			return errAllowed
		}
		return err
	case OverwriteAsAppendBlob:
		_, err := ab.Create(ctx, &appendblob.CreateOptions{AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: &bogusETag}}})
		if err == nil || preconditionFailed(err) {
			return errAllowed
		}
		return err
	}
	typ, err := h.blobType(ctx, a.Key)
	if err != nil {
		return preparation("reading the type of "+a.Key+" as the operator", err)
	}
	body := streaming.NopCloser(bytes.NewReader([]byte("x")))
	if typ == blob.BlobTypeAppendBlob {
		pos := int64(1) << 40
		_, err := ab.AppendBlock(ctx, body, &appendblob.AppendBlockOptions{
			AppendPositionAccessConditions: &appendblob.AppendPositionAccessConditions{AppendPosition: &pos}})
		if err == nil || isStatus(err, http.StatusPreconditionFailed) {
			return errAllowed
		}
		return err
	}
	_, err = ab.AppendBlock(ctx, body, nil)
	return appendToBlockBlob(err)
}

// appendToBlockBlob reads the answer to an append to a block blob.
func appendToBlockBlob(err error) error {
	var re *azcore.ResponseError
	switch {
	case err == nil:
		return errAllowed
	case errors.As(err, &re) && re.StatusCode == http.StatusConflict && re.ErrorCode == "InvalidBlobType":
		return &RefusedByTypeError{Reason: "the object is a block blob, which takes no appends (HTTP 409 InvalidBlobType)"}
	}
	return err
}

// blobType reads a platform object's type as the operator.
func (h *AzureHost) blobType(ctx context.Context, key string) (blob.BlobType, error) {
	cc, err := container.NewClient(h.stores["blobs"], h.deployer, nil)
	if err != nil {
		return "", err
	}
	p, err := cc.NewBlobClient(key).GetProperties(ctx, nil)
	if err != nil {
		return "", err
	}
	return deref(p.BlobType), nil
}

// ifMatchBogus: a delete with an If-Match no blob has. Authorized, it fails the
// precondition (and deletes nothing); unauthorized, it is refused first.
func ifMatchBogus[T any](_ T, err error) error {
	if err == nil || preconditionFailed(err) {
		return errAllowed
	}
	return err
}

// trySharedKey reads the platform account's key as the operator (Owner can)
// and makes one request signed with it. The account has shared keys turned
// off, so the request must be refused even with a valid key.
func (h *AzureHost) trySharedKey(ctx context.Context) error {
	var keys struct {
		Keys []struct {
			Value string `json:"value"`
		} `json:"keys"`
	}
	if err := h.rest.Do(ctx, http.MethodPost, permcheck.ARMEndpoint+h.platformAccountID()+"/listKeys?api-version=2023-05-01", nil, &keys); err != nil {
		return preparation("listing the platform account's keys as the operator", err)
	}
	if len(keys.Keys) == 0 {
		return preparation("listing the platform account's keys as the operator", errors.New("the account returned no keys"))
	}
	u, _ := url.Parse(h.stores["blobs"])
	acct := strings.Split(u.Host, ".")[0]
	kc, err := azblob.NewSharedKeyCredential(acct, keys.Keys[0].Value)
	if err != nil {
		return preparation("building the shared-key credential", err)
	}
	cc, err := container.NewClientWithSharedKeyCredential(h.stores["blobs"], kc, nil)
	if err != nil {
		return preparation("building the shared-key client", err)
	}
	_, err = cc.NewListBlobsFlatPager(nil).NextPage(ctx)
	return sharedKeyAnswer(err)
}

// sharedKeyAnswer reads the answer to a request signed with a valid shared
// key. The guarantee is that the account refuses key authentication as such
// (403 KeyBasedAuthenticationNotPermitted): any other refusal (a network
// rule, a signature the service did not accept) does not show that.
func sharedKeyAnswer(err error) error {
	var re *azcore.ResponseError
	switch {
	case err == nil:
		return errAllowed
	case errors.As(err, &re) && re.StatusCode == http.StatusForbidden && re.ErrorCode == "KeyBasedAuthenticationNotPermitted":
		return &DeniedError{Status: re.StatusCode, Code: re.ErrorCode}
	case errors.As(err, &re):
		return fmt.Errorf("the shared-key request was not refused as key authentication (KeyBasedAuthenticationNotPermitted): HTTP %d %s", re.StatusCode, re.ErrorCode)
	}
	return err
}

// anonymousRefusals are the answers Azure Storage gives an anonymous list of a
// container that exists in an account with public access turned off: 401
// NoAuthenticationInformation (no credential on a request that needs one; what
// a deployment answers, docs/validation-azure.md) or 409
// PublicAccessNotPermitted. Nothing else is a refusal of anonymous access. In
// particular 404 is not: it is also what a wrong account, container, or URL
// answers, and Try checks the URL with the operator's own list first.
var anonymousRefusals = map[int][]string{
	http.StatusUnauthorized: {"NoAuthenticationInformation"},
	http.StatusConflict:     {"PublicAccessNotPermitted"},
}

// tryAnonymous lists the platform container with no credential.
func tryAnonymous(ctx context.Context, containerURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, containerURL+"?restype=container&comp=list", nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-ms-version", "2023-11-03")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	code := resp.Header.Get("x-ms-error-code")
	if resp.StatusCode == http.StatusOK {
		return errAllowed
	}
	if slices.Contains(anonymousRefusals[resp.StatusCode], code) {
		return &DeniedError{Status: resp.StatusCode, Code: code}
	}
	return fmt.Errorf("anonymous list: HTTP %d %s is not a refusal of anonymous access (want 401 NoAuthenticationInformation or 409 PublicAccessNotPermitted): %s",
		resp.StatusCode, code, body)
}

// ListBlobs implements Host, as the operator.
func (h *AzureHost) ListBlobs(ctx context.Context, prefix string) ([]string, error) {
	bs, err := azplatform.NewBlobStore(h.stores["blobs"], h.deployer)
	if err != nil {
		return nil, err
	}
	var keys []string
	err = retryDenied(ctx, 5*time.Minute, func() error {
		keys, err = bs.List(ctx, prefix, "")
		return err
	})
	return keys, err
}

// ReadBlob implements Host, as the operator.
func (h *AzureHost) ReadBlob(ctx context.Context, key string) ([]byte, error) {
	bs, err := azplatform.NewBlobStore(h.stores["blobs"], h.deployer)
	if err != nil {
		return nil, err
	}
	var data []byte
	err = retryDenied(ctx, 5*time.Minute, func() error {
		rc, err := bs.Get(ctx, key)
		if err != nil {
			return err
		}
		defer rc.Close()
		data, err = io.ReadAll(rc)
		return err
	})
	return data, err
}

// AuditRecords implements Host: the audit records in Table Storage, read as
// the operator (the deployer writes the registry and holds that role).
func (h *AzureHost) AuditRecords(ctx context.Context, since time.Time) ([]model.AuditRecord, error) {
	rs, err := azplatform.NewRecordStore(h.stores["records"], h.deployer)
	if err != nil {
		return nil, err
	}
	recs, err := rs.Query(ctx, "audit", "")
	if err != nil {
		return nil, err
	}
	var out []model.AuditRecord
	for _, r := range recs {
		var a model.AuditRecord
		if json.Unmarshal(r.Data, &a) == nil && !a.Time.Before(since) {
			out = append(out, a)
		}
	}
	return out, nil
}

// logQuery runs a Kusto query against the Log Analytics workspace with
// resource ID workspace, through Azure Resource Manager. The deployer's direct
// queries (api.loganalytics.io) to the platform's workspace were refused with
// InsufficientAccessError for a whole run while the same queries through ARM,
// with the same Owner role, were answered.
func (h *AzureHost) logQuery(ctx context.Context, workspace, query string) ([][]any, error) {
	var resp struct {
		Tables []struct {
			Rows [][]any `json:"rows"`
		} `json:"tables"`
	}
	if err := h.rest.Do(ctx, http.MethodPost, permcheck.ARMEndpoint+workspace+"/api/query?api-version=2020-08-01", map[string]string{"query": query}, &resp); err != nil {
		return nil, err
	}
	if len(resp.Tables) == 0 {
		return nil, nil
	}
	return resp.Tables[0].Rows, nil
}

func waitRows(ctx context.Context, wait time.Duration, min int, q func() ([][]any, error)) ([][]any, error) {
	deadline := time.Now().Add(wait)
	for {
		rows, err := q()
		if (err == nil && len(rows) >= min) || time.Now().After(deadline) {
			return rows, err
		}
		select {
		case <-ctx.Done():
			return rows, ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
}

// AuditLog implements Host: the API's audit log lines in Log Analytics, where
// the Container Apps environment sends them and the API's identity has no
// access at all.
func (h *AzureHost) AuditLog(ctx context.Context, since time.Time, min int, wait time.Duration) ([]map[string]any, error) {
	if h.laWorkspace == "" {
		return nil, errors.New("the platform's Log Analytics workspace was not found")
	}
	q := fmt.Sprintf(`union isfuzzy=true ContainerAppConsoleLogs_CL, ContainerAppConsoleLogs
| where TimeGenerated >= datetime(%s)
| extend line = tostring(coalesce(column_ifexists("Log_s", ""), column_ifexists("Log", "")))
| where line has "\"audit\":true"
| project line`, since.UTC().Format(time.RFC3339))
	rows, err := waitRows(ctx, wait, min, func() ([][]any, error) { return h.logQuery(ctx, h.laWorkspace, q) })
	var out []map[string]any
	for _, r := range rows {
		s, _ := r[0].(string)
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) == nil {
			out = append(out, m)
		}
	}
	return out, err
}

// StateReads implements Host: successful reads of ref by the primary
// workspace's plan identity in the estate's state access log. The log records
// the URL with the key's slashes encoded, so it is decoded before matching.
func (h *AzureHost) StateReads(ctx context.Context, ref model.StateRef, since time.Time, wait time.Duration) (int, error) {
	q := fmt.Sprintf(`StorageBlobLogs
| where TimeGenerated >= datetime(%s)
| where AccountName == %q and OperationName == "GetBlob" and StatusText == "Success"
| where url_decode(Uri) contains %q
| where RequesterObjectId == %q
| project TimeGenerated`, since.UTC().Format(time.RFC3339), ref.Account, "/"+ref.Container+"/"+ref.Key, h.planIdentity.PrincipalID)
	rows, err := waitRows(ctx, wait, 1, func() ([][]any, error) { return h.logQuery(ctx, h.estate.AccessLogs.ID, q) })
	return len(rows), err
}

// StateVersion implements Host, read as the apply identity.
func (h *AzureHost) StateVersion(ctx context.Context, ref model.StateRef) (string, error) {
	b, err := h.stateBlob(ref, ApplyIdentity)
	if err != nil {
		return "", err
	}
	p, err := b.GetProperties(ctx, nil)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("etag=%s md5=%x modified=%s lease=%s/%s", deref(p.ETag), p.ContentMD5, deref(p.LastModified).UTC().Format(time.RFC3339),
		deref(p.LeaseState), deref(p.LeaseStatus)), nil
}

// Permissions implements Host.
func (h *AzureHost) Permissions(ctx context.Context) ([]permcheck.Finding, error) {
	inv, err := permcheck.CollectAzure(ctx, h.rest, permcheck.AzureConfig{
		Subscription:  h.subscription,
		ResourceGroup: h.deploy.ResourceGroup,
		AppClientIDs:  []string{strings.TrimPrefix(h.apiResource, "api://"), h.deploy.LoginConfig.ClientID, h.deploy.LoginConfig.AgentClientID},
	})
	if err != nil {
		return nil, err
	}
	return permcheck.Check(inv), nil
}

// addCleanup registers something for Close to undo, from any test.
func (h *AzureHost) addCleanup(f func(context.Context) error) {
	h.cleanMu.Lock()
	defer h.cleanMu.Unlock()
	h.cleanups = append(h.cleanups, f)
}

// Close implements Host.
func (h *AzureHost) Close(ctx context.Context) error {
	h.cleanMu.Lock()
	defer h.cleanMu.Unlock()
	var errs []error
	for i := len(h.cleanups) - 1; i >= 0; i-- {
		if err := h.cleanups[i](ctx); err != nil {
			errs = append(errs, err)
		}
	}
	h.cleanups = nil
	if h.dir != "" {
		errs = append(errs, os.RemoveAll(h.dir))
	}
	return errors.Join(errs...)
}
