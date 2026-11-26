package e2e

// The Azure half of T056 (user story 1): apply the sample estate and
// deploy/azure into a real subscription, run a smoke plan, destroy both, and
// check that nothing is left and nothing was created above subscription scope.
//
// It runs only with SPECPLAN_E2E_AZURE=1 and the deployer's credentials
// (ARM_TENANT_ID, ARM_SUBSCRIPTION_ID, ARM_CLIENT_ID, ARM_CLIENT_SECRET). A cycle
// takes about 45 minutes, most of it creating and deleting the Container Apps
// environment.
//
//	SPECPLAN_E2E_AZURE_TOOL      tofu (default) or terraform
//	SPECPLAN_E2E_AZURE_IMAGES    {"planapi": "<server>/planapi@sha256:…", "runner": "…"}
//	SPECPLAN_E2E_AZURE_REGISTRY  {"server": "<name>.azurecr.io", "id": "<resource ID>"} when the images are private
//	SPECPLAN_E2E_AZURE_LOCATION  default eastus
//	SPECPLAN_E2E_AZURE_WORKDIR   keep state and outputs here between invocations
//	SPECPLAN_E2E_AZURE_PHASES    any of apply,smoke,offboard,destroy (default all four)
//	SPECPLAN_E2E_AZURE_NAME      the name of both roots (default specplan), so that two
//	                             deployments can be up in one subscription
//	SPECPLAN_E2E_AZURE_AGENT_SPONSOR  entra:<object id> of a user or a supported group: deploy
//	                             with enable_agent_id, this sponsor for every workspace, and
//	                             check after destroy that no blueprint or agent identity of
//	                             the deployment is left (the tenant needs Agent ID, and the
//	                             deployer its Graph permissions)
//
// With a work directory and phases, one deployment can be applied, used by the
// conformance suite (whose environment variables the apply phase prints), and
// destroyed later. The offboard phase removes the primary workspace (US5
// scenario 5), so run the conformance suite before it, or leave it out. State stays in the work directory, never in the repository.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

type azureDeploy struct {
	t        *testing.T
	tool     string
	work     string
	tree     string
	sub      string
	tenant   string
	location string
	name     string // both roots' name
	rest     *permcheck.AzureREST
}

func TestAzureDeployApplySmokeDestroy(t *testing.T) {
	if os.Getenv("SPECPLAN_E2E_AZURE") != "1" {
		t.Skip("set SPECPLAN_E2E_AZURE=1 and the deployer's ARM_* variables to deploy to Azure")
	}
	d := newAzureDeploy(t)
	phases := strings.Split(envOr("SPECPLAN_E2E_AZURE_PHASES", "apply,smoke,offboard,destroy"), ",")
	if slices.Contains(phases, "apply") {
		d.apply()
	}
	if slices.Contains(phases, "smoke") {
		d.smoke()
	}
	if slices.Contains(phases, "offboard") {
		d.offboard()
	}
	if slices.Contains(phases, "destroy") {
		d.destroy()
	}
}

func newAzureDeploy(t *testing.T) *azureDeploy {
	d := &azureDeploy{
		t:        t,
		tool:     envOr("SPECPLAN_E2E_AZURE_TOOL", "tofu"),
		sub:      os.Getenv("ARM_SUBSCRIPTION_ID"),
		tenant:   os.Getenv("ARM_TENANT_ID"),
		location: envOr("SPECPLAN_E2E_AZURE_LOCATION", "eastus"),
		name:     envOr("SPECPLAN_E2E_AZURE_NAME", "specplan"),
	}
	if d.sub == "" || d.tenant == "" || os.Getenv("ARM_CLIENT_ID") == "" || os.Getenv("ARM_CLIENT_SECRET") == "" {
		t.Fatal("ARM_TENANT_ID, ARM_SUBSCRIPTION_ID, ARM_CLIENT_ID, and ARM_CLIENT_SECRET (the deployer) are required")
	}
	testtools.Require(t, d.tool)
	cred, err := azidentity.NewClientSecretCredential(d.tenant, os.Getenv("ARM_CLIENT_ID"), os.Getenv("ARM_CLIENT_SECRET"), nil)
	if err != nil {
		t.Fatal(err)
	}
	d.rest = &permcheck.AzureREST{Cred: cred}
	d.work = os.Getenv("SPECPLAN_E2E_AZURE_WORKDIR")
	if d.work == "" {
		d.work = t.TempDir()
	}
	d.tree = filepath.Join(d.work, "tree")
	if _, err := os.Stat(d.tree); err != nil { // #nosec G703 -- the test's work directory
		// The roots and modules, copied so that init writes nothing into the
		// repository. Their relative module paths still resolve.
		for _, dir := range []string{"deploy/azure", "modules", "examples/sample-estate/azure"} {
			copyTreeFiltered(t, filepath.Join("..", "..", dir), filepath.Join(d.tree, dir))
		}
	}
	return d
}

func copyTreeFiltered(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if e.IsDir() {
			if e.Name() == ".terraform" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(to, rel), 0o750) // #nosec G703 -- the test's work directory
		}
		if strings.HasSuffix(p, ".tfstate") || strings.HasSuffix(p, ".terraform.lock.hcl") || strings.HasSuffix(p, ".tfvars") {
			return nil
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- the repository's own files
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), data, 0o600) // #nosec G703 -- the test's work directory
	})
	if err != nil {
		t.Fatal(err)
	}
}

// run runs the infrastructure tool in a root of the copied tree. The tool
// inherits the deployer's ARM_* variables and nothing that points at a
// personal sign-in.
func (d *azureDeploy) run(root string, args ...string) string {
	d.t.Helper()
	cmd := exec.Command(d.tool, args...) // #nosec G204 -- fixed arguments
	cmd.Dir = filepath.Join(d.tree, root)
	cmd.Env = append(os.Environ(), "TF_IN_AUTOMATION=1", "TF_INPUT=0")
	start := time.Now()
	out, err := cmd.CombinedOutput()
	d.t.Logf("%s %s in %s: %s", d.tool, strings.Join(args, " "), root, time.Since(start).Round(time.Second))
	if err != nil {
		d.t.Fatalf("%s %v in %s: %v\n%s", d.tool, args, root, err, tailText(string(out), 6000))
	}
	return string(out)
}

func tailText(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

func (d *azureDeploy) writeJSON(name string, v any) string {
	d.t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		d.t.Fatal(err)
	}
	p := filepath.Join(d.work, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		d.t.Fatal(err)
	}
	return p
}

func (d *azureDeploy) outputs(root, name string) string {
	d.t.Helper()
	out := d.run(root, "output", "-json")
	p := filepath.Join(d.work, name)
	if err := os.WriteFile(p, []byte(out), 0o600); err != nil {
		d.t.Fatal(err)
	}
	return p
}

const (
	estateRoot   = "examples/sample-estate/azure"
	platformRoot = "deploy/azure"
)

// baseline is what the subscription held before the apply, so destroy can be
// checked against it.
type baseline struct {
	ResourceGroups  []string `json:"resource_groups"`
	RoleAssignments []string `json:"role_assignments"`
	CustomRoles     []string `json:"custom_roles"`
	OwnedApps       []string `json:"owned_apps"`
	CreatedApps     []string `json:"created_apps"`
	// Subscription-wide lists that outlive a deployment or belong to another
	// one: soft-deleted vaults and Log Analytics workspaces (a hardened
	// deployment's are kept 14 days), and other deployments' environments. Only
	// what is new since the baseline is this test's.
	DeletedVaults     []string `json:"deleted_vaults"`
	DeletedWorkspaces []string `json:"deleted_workspaces"`
	Environments      []string `json:"environments"`
}

// leftoverLists are the subscription-wide lists compared with the baseline
// after destroy, by what the baseline field holds.
func (d *azureDeploy) leftoverLists() map[string]string {
	sub := permcheck.ARMEndpoint + "/subscriptions/" + d.sub
	return map[string]string{
		"soft-deleted Key Vaults":               sub + "/providers/Microsoft.KeyVault/deletedVaults?api-version=2023-07-01",
		"soft-deleted Log Analytics workspaces": sub + "/providers/Microsoft.OperationalInsights/deletedWorkspaces?api-version=2023-09-01",
		"Container Apps environments":           sub + "/providers/Microsoft.App/managedEnvironments?api-version=2024-03-01",
	}
}

func (b *baseline) list(what string) *[]string {
	switch what {
	case "soft-deleted Key Vaults":
		return &b.DeletedVaults
	case "soft-deleted Log Analytics workspaces":
		return &b.DeletedWorkspaces
	}
	return &b.Environments
}

func (d *azureDeploy) snapshot(ctx context.Context) baseline {
	d.t.Helper()
	var b baseline
	sub := "/subscriptions/" + d.sub
	rgs, err := permcheck.List[struct {
		ID string `json:"id"`
	}](ctx, d.rest, permcheck.ARMEndpoint+sub+"/resourcegroups?api-version=2021-04-01")
	if err != nil {
		d.t.Fatal(err)
	}
	for _, r := range rgs {
		b.ResourceGroups = append(b.ResourceGroups, strings.ToLower(r.ID))
	}
	ras, err := permcheck.List[struct {
		ID string `json:"id"`
	}](ctx, d.rest, permcheck.ARMEndpoint+sub+"/providers/Microsoft.Authorization/roleAssignments?api-version=2022-04-01")
	if err != nil {
		d.t.Fatal(err)
	}
	for _, r := range ras {
		b.RoleAssignments = append(b.RoleAssignments, strings.ToLower(r.ID))
	}
	roles, err := permcheck.List[struct {
		ID string `json:"id"`
	}](ctx, d.rest, permcheck.ARMEndpoint+sub+"/providers/Microsoft.Authorization/roleDefinitions?api-version=2022-04-01&$filter=type%20eq%20'CustomRole'")
	if err != nil {
		d.t.Fatal(err)
	}
	for _, r := range roles {
		b.CustomRoles = append(b.CustomRoles, strings.ToLower(r.ID))
	}
	b.OwnedApps = d.ownedApps(ctx)
	for what, u := range d.leftoverLists() {
		items, err := permcheck.List[struct {
			ID string `json:"id"`
		}](ctx, d.rest, u)
		if err != nil {
			d.t.Fatalf("listing %s: %v", what, err)
		}
		for _, it := range items {
			*b.list(what) = append(*b.list(what), strings.ToLower(it.ID))
		}
	}
	return b
}

func (d *azureDeploy) ownedApps(ctx context.Context) []string {
	d.t.Helper()
	var sp struct {
		ID string `json:"id"`
	}
	if err := d.rest.Do(ctx, http.MethodGet, permcheck.GraphEndpoint+"/servicePrincipals(appId='"+os.Getenv("ARM_CLIENT_ID")+"')?$select=id", nil, &sp); err != nil {
		d.t.Fatal(err)
	}
	owned, err := permcheck.List[struct {
		ID   string `json:"id"`
		Type string `json:"@odata.type"`
	}](ctx, d.rest, permcheck.GraphEndpoint+"/servicePrincipals/"+sp.ID+"/ownedObjects")
	if err != nil {
		d.t.Fatal(err)
	}
	var out []string
	for _, o := range owned {
		if o.Type == "#microsoft.graph.application" {
			out = append(out, o.ID)
		}
	}
	return out
}

func (d *azureDeploy) apply() {
	t := d.t
	ctx := context.Background()
	if _, err := os.Stat(filepath.Join(d.work, "baseline.json")); err != nil {
		d.writeJSON("baseline.json", d.snapshot(ctx))
	}

	estateVars := map[string]any{
		"subscription_id": d.sub, "tenant_id": d.tenant, "location": d.location, "conformance": true,
	}
	if d.name != "specplan" {
		estateVars["name"] = d.name
	}
	d.writeJSON("estate.auto.tfvars.json", estateVars)
	d.run(estateRoot, "init", "-input=false", "-no-color")
	start := time.Now()
	d.run(estateRoot, "apply", "-input=false", "-no-color", "-auto-approve", "-var-file="+filepath.Join(d.work, "estate.auto.tfvars.json"))
	t.Logf("estate applied in %s", time.Since(start).Round(time.Second))
	estateOut := d.outputs(estateRoot, "estate-outputs.json")
	var eo map[string]struct {
		Value json.RawMessage `json:"value"`
	}
	data, _ := os.ReadFile(estateOut) // #nosec G304 -- the test's work directory
	if err := json.Unmarshal(data, &eo); err != nil {
		t.Fatal(err)
	}

	vars := map[string]any{
		"subscription_id":      d.sub,
		"tenant_id":            d.tenant,
		"location":             d.location,
		"workspaces":           eo["workspaces"].Value,
		"deploy_sample_estate": false,
		// The conformance suite starts 200 runs at once (SC-005).
		"rate_limits": map[string]int{"requests_per_minute": 6000, "max_concurrent_runs": 400},
	}
	if d.name != "specplan" {
		vars["name"] = d.name
	}
	if v := os.Getenv("SPECPLAN_E2E_AZURE_IMAGES"); v != "" {
		vars["images"] = json.RawMessage(v)
	}
	if v := os.Getenv("SPECPLAN_E2E_AZURE_REGISTRY"); v != "" {
		vars["image_registry"] = json.RawMessage(v)
	}
	if sponsor := os.Getenv("SPECPLAN_E2E_AZURE_AGENT_SPONSOR"); sponsor != "" {
		var ws map[string]json.RawMessage
		if err := json.Unmarshal(eo["workspaces"].Value, &ws); err != nil {
			t.Fatal(err)
		}
		sponsors := map[string]string{}
		for name := range ws {
			sponsors[name] = sponsor
		}
		vars["enable_agent_id"] = true
		vars["agent_sponsors"] = sponsors
	}
	d.writeJSON("platform.tfvars.json", vars)
	d.run(platformRoot, "init", "-input=false", "-no-color")
	start = time.Now()
	d.run(platformRoot, "apply", "-input=false", "-no-color", "-auto-approve", "-var-file="+filepath.Join(d.work, "platform.tfvars.json"))
	t.Logf("platform applied in %s", time.Since(start).Round(time.Second))
	deployOut := d.outputs(platformRoot, "deploy-outputs.json")

	// Nothing above subscription scope: every Azure resource ID and every scope
	// in either root's state is inside this subscription. Entra applications are
	// directory objects, which the deployment may create (FR-002).
	var apps []string
	for _, root := range []string{estateRoot, platformRoot} {
		apps = append(apps, d.checkScopes(root)...)
	}

	// Applications the apply created, so destroy can check they are gone and
	// purge them for good. They are taken from state, not from what the
	// deployer owns, which another deployment by the same deployer changes too.
	var b baseline
	data, _ = os.ReadFile(filepath.Join(d.work, "baseline.json")) // #nosec G304 -- the test's work directory
	_ = json.Unmarshal(data, &b)
	for _, a := range apps {
		if !slices.Contains(b.CreatedApps, a) {
			b.CreatedApps = append(b.CreatedApps, a)
		}
	}
	d.writeJSON("baseline.json", b)
	t.Logf("conformance environment:\n  SPECPLAN_AZURE_DEPLOY_OUTPUTS=%s\n  SPECPLAN_AZURE_ESTATE_OUTPUTS=%s", deployOut, estateOut)
}

// checkScopes fails the test on anything in root's state outside the
// subscription, and returns the object IDs of the Entra applications in it.
func (d *azureDeploy) checkScopes(root string) []string {
	t := d.t
	var apps []string
	out := d.run(root, "show", "-json")
	var st struct {
		Values struct {
			RootModule module `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatal(err)
	}
	prefix := "/subscriptions/" + strings.ToLower(d.sub)
	n, entra := 0, 0
	var walk func(m module)
	walk = func(m module) {
		for _, r := range m.Resources {
			if r.Mode != "managed" {
				continue
			}
			if t := r.Type; strings.HasPrefix(t, "azuread_") || strings.HasPrefix(t, "msgraph_") {
				// Directory objects (the sign-in applications), which FR-002 allows.
				entra++
				if id, ok := r.Values["object_id"].(string); ok && t == "azuread_application" {
					apps = append(apps, id)
				}
				continue
			}
			for _, attr := range []string{"id", "scope", "resource_id", "target_resource_id", "parent_id"} {
				v, ok := r.Values[attr].(string)
				if !ok || !strings.HasPrefix(v, "/") {
					continue
				}
				n++
				if !strings.HasPrefix(strings.ToLower(v), prefix) {
					t.Errorf("%s: %s.%s = %s is outside the subscription", root, r.Address, attr, v)
				}
			}
			if scopes, ok := r.Values["assignable_scopes"].([]any); ok {
				for _, s := range scopes {
					if v, _ := s.(string); !strings.HasPrefix(strings.ToLower(v), prefix) {
						t.Errorf("%s: %s assignable scope %s is outside the subscription", root, r.Address, v)
					}
				}
			}
		}
		for _, c := range m.ChildModules {
			walk(c)
		}
	}
	walk(st.Values.RootModule)
	t.Logf("%s: %d resource IDs and scopes checked, all inside the subscription; %d directory objects", root, n, entra)
	return apps
}

type module struct {
	Resources []struct {
		Address string         `json:"address"`
		Type    string         `json:"type"`
		Mode    string         `json:"mode"`
		Values  map[string]any `json:"values"`
	} `json:"resources"`
	ChildModules []module `json:"child_modules"`
}

func (d *azureDeploy) smoke() {
	t := d.t
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	t.Setenv("SPECPLAN_AZURE_DEPLOY_OUTPUTS", filepath.Join(d.work, "deploy-outputs.json"))
	t.Setenv("SPECPLAN_AZURE_ESTATE_OUTPUTS", filepath.Join(d.work, "estate-outputs.json"))
	t.Setenv("SPECPLAN_AZURE_ESTATE_LIVE", filepath.Join("..", "..", "examples", "sample-estate", "azure", "live"))
	start := time.Now()
	h, err := conformance.NewAzureHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Close(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("cleaning up the smoke test: %v", err)
		}
	}()
	t.Logf("test identities and the estate's units ready in %s", time.Since(start).Round(time.Second))
	resp, err := http.Get(h.APIURL() + "/healthz") // #nosec G107 -- the deployment's own URL
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz: HTTP %d", resp.StatusCode)
	}
	s, err := conformance.NewSuite(h, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, err := s.CLIRepo("smoke")
	if err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	r, err := s.CLI(ctx, conformance.Caller, nil, "plan", repo+"/"+conformance.UnitFresh)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("smoke plan of %s: exit %d in %s", conformance.UnitFresh, r.Code, time.Since(start).Round(time.Second))
	if r.Code != 2 || !strings.Contains(r.Stdout, "terraform_data.queue will be created") {
		t.Fatalf("smoke plan: exit %d\n%s\n%s", r.Code, r.Stdout, r.Stderr)
	}
}

// offboardedAzure is the workspace the offboard phase removes: the estate's
// primary workspace, whose developer is the conformance suite's Caller.
const offboardedAzure = "payments-dev"

// offboard removes the primary workspace with an apply, as an admin would, and
// checks US5 scenario 5 on this host: its developer's plan of one of its units
// is refused, and its plan identity no longer exists. A plan of the same unit
// just before is the control.
func (d *azureDeploy) offboard() {
	t := d.t
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	t.Setenv("SPECPLAN_AZURE_DEPLOY_OUTPUTS", filepath.Join(d.work, "deploy-outputs.json"))
	t.Setenv("SPECPLAN_AZURE_ESTATE_OUTPUTS", filepath.Join(d.work, "estate-outputs.json"))
	t.Setenv("SPECPLAN_AZURE_ESTATE_LIVE", filepath.Join("..", "..", "examples", "sample-estate", "azure", "live"))
	h, err := conformance.NewAzureHost(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Close(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("cleaning up the offboard test: %v", err)
		}
	}()
	s, err := conformance.NewSuite(h, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, err := s.CLIRepo("offboard")
	if err != nil {
		t.Fatal(err)
	}
	unit := repo + "/" + conformance.UnitFresh
	if r, err := s.CLI(ctx, conformance.Caller, nil, "plan", unit); err != nil || r.Code != 2 {
		t.Fatalf("control: plan of %s while %s is onboarded: exit %d, %v\n%s\n%s", conformance.UnitFresh, offboardedAzure, r.Code, err, r.Stdout, r.Stderr)
	}

	var outs struct {
		WorkspaceIdentities struct {
			Value map[string]struct {
				PrincipalID string `json:"principal_id"`
			} `json:"value"`
		} `json:"workspace_identities"`
	}
	data, err := os.ReadFile(filepath.Join(d.work, "deploy-outputs.json")) // #nosec G304 -- the test's work directory
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &outs); err != nil {
		t.Fatal(err)
	}
	principal := outs.WorkspaceIdentities.Value[offboardedAzure].PrincipalID
	if principal == "" {
		t.Fatalf("workspace_identities has no principal for %s", offboardedAzure)
	}

	// The platform's variables without the workspace.
	var vars map[string]json.RawMessage
	data, err = os.ReadFile(filepath.Join(d.work, "platform.tfvars.json")) // #nosec G304 -- the test's work directory
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &vars); err != nil {
		t.Fatal(err)
	}
	var workspaces map[string]json.RawMessage
	if err := json.Unmarshal(vars["workspaces"], &workspaces); err != nil {
		t.Fatal(err)
	}
	if _, ok := workspaces[offboardedAzure]; !ok {
		t.Fatalf("the platform has no workspace %s to offboard", offboardedAzure)
	}
	delete(workspaces, offboardedAzure)
	vars["workspaces"], _ = json.Marshal(workspaces)
	if raw, ok := vars["agent_sponsors"]; ok {
		// Every sponsor must name a workspace.
		var sponsors map[string]string
		if err := json.Unmarshal(raw, &sponsors); err != nil {
			t.Fatal(err)
		}
		delete(sponsors, offboardedAzure)
		vars["agent_sponsors"], _ = json.Marshal(sponsors)
	}
	offVars := d.writeJSON("platform-offboarded.tfvars.json", vars)
	start := time.Now()
	d.run(platformRoot, "apply", "-input=false", "-no-color", "-auto-approve", "-var-file="+offVars)
	t.Logf("%s offboarded in %s", offboardedAzure, time.Since(start).Round(time.Second))

	// The API sees an apply within its registry cache's lifetime.
	var r conformance.CLIResult
	for deadline := time.Now().Add(3 * time.Minute); ; {
		r, err = s.CLI(ctx, conformance.Caller, nil, "plan", unit)
		if err != nil || (r.Code != 0 && r.Code != 2) || time.Now().After(deadline) {
			break
		}
		time.Sleep(15 * time.Second)
	}
	switch {
	case err != nil && regexp.MustCompile(`AADSTS501051\b|AADSTS50105\b`).MatchString(err.Error()):
		t.Logf("after offboarding, the identity provider refuses the developer a token: %v", err)
	case err != nil:
		t.Errorf("plan after offboarding could not be made: %v", err)
	case !offboardedRefusal(r.Code, r.Stdout+r.Stderr):
		t.Errorf("plan of %s after %s was removed: exit %d, want a refusal\n%s\n%s", conformance.UnitFresh, offboardedAzure, r.Code, r.Stdout, r.Stderr)
	default:
		t.Logf("after offboarding, the developer's plan of %s is refused: exit %d: %s", conformance.UnitFresh, r.Code, firstLine(r.Stderr+r.Stdout))
	}

	// The plan identity is gone. Entra removes a managed identity's service
	// principal shortly after the identity itself.
	for deadline := time.Now().Add(10 * time.Minute); ; {
		var sp struct {
			ID string `json:"id"`
		}
		err := d.rest.Do(ctx, http.MethodGet, permcheck.GraphEndpoint+"/servicePrincipals/"+principal+"?$select=id", nil, &sp)
		var re *permcheck.RESTError
		if errors.As(err, &re) && re.Status == http.StatusNotFound {
			t.Logf("the plan identity of %s is gone from Entra (%s after the offboarding apply started)", offboardedAzure, time.Since(start).Round(time.Second))
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the plan identity of %s (principal %s) still exists after offboarding, or could not be looked up: %v", offboardedAzure, principal, err)
			break
		}
		time.Sleep(30 * time.Second)
	}
}

func (d *azureDeploy) destroy() {
	t := d.t
	ctx := context.Background()
	start := time.Now()
	d.run(platformRoot, "destroy", "-input=false", "-no-color", "-auto-approve", "-var-file="+filepath.Join(d.work, "platform.tfvars.json"))
	t.Logf("platform destroyed in %s", time.Since(start).Round(time.Second))

	// The units' own resources were created by the apply identity, not by
	// Terraform here: remove them as the adopter's CI/CD would before the
	// estate goes.
	var eo struct {
		Workload struct {
			Value struct {
				ID string `json:"id"`
			} `json:"value"`
		} `json:"workload_resource_group"`
	}
	data, err := os.ReadFile(filepath.Join(d.work, "estate-outputs.json")) // #nosec G304 -- the test's work directory
	if err == nil && json.Unmarshal(data, &eo) == nil && eo.Workload.Value.ID != "" {
		res, err := permcheck.List[struct {
			ID string `json:"id"`
		}](ctx, d.rest, permcheck.ARMEndpoint+eo.Workload.Value.ID+"/resources?api-version=2021-04-01")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res {
			if err := d.rest.Do(ctx, http.MethodDelete, permcheck.ARMEndpoint+r.ID+"?api-version=2023-01-31", nil, nil); err != nil {
				t.Fatalf("deleting the units' resource %s: %v", r.ID, err)
			}
		}
	}
	start = time.Now()
	d.run(estateRoot, "destroy", "-input=false", "-no-color", "-auto-approve", "-var-file="+filepath.Join(d.work, "estate.auto.tfvars.json"))
	t.Logf("estate destroyed in %s", time.Since(start).Round(time.Second))

	var b baseline
	data, err = os.ReadFile(filepath.Join(d.work, "baseline.json")) // #nosec G304 -- the test's work directory
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &b); err != nil {
		t.Fatal(err)
	}
	d.purgeCreatedApps(ctx, b)
	d.checkNothingLeft(ctx, b)
	if os.Getenv("SPECPLAN_E2E_AZURE_AGENT_SPONSOR") != "" {
		d.checkNoAgentObjects(ctx)
	}
}

// checkNoAgentObjects fails the test on any live Agent ID blueprint or agent
// identity of the deployment left after the one destroy above: on 2026-11-23
// and 2026-11-24 the blueprints outlived destroy. The deployment's objects are
// named <name>-<workspace>-blueprint and <name>-<workspace>.
func (d *azureDeploy) checkNoAgentObjects(ctx context.Context) {
	t := d.t
	prefix := d.name + "-"
	for what, u := range map[string]string{
		"blueprints":       permcheck.GraphEndpoint + "/applications/microsoft.graph.agentIdentityBlueprint?$select=id,displayName",
		"agent identities": permcheck.GraphEndpoint + "/servicePrincipals/microsoft.graph.agentIdentity?$select=id,displayName",
	} {
		live, err := permcheck.List[struct {
			ID          string `json:"id"`
			DisplayName string `json:"displayName"`
		}](ctx, d.rest, u)
		if err != nil {
			t.Errorf("listing %s: %v", what, err)
			continue
		}
		var left []string
		for _, o := range live {
			if strings.HasPrefix(o.DisplayName, prefix) {
				left = append(left, o.DisplayName)
			}
		}
		if len(left) > 0 {
			t.Errorf("%s left after one destroy: %v", what, left)
		} else {
			t.Logf("no live %s of the deployment after one destroy", what)
		}
	}
}

// purgeCreatedApps removes the applications the apply created from Entra's
// deleted items, where they would stay for 30 days. The directory is eventually
// consistent: a purged application can still be listed for a while (a recorded
// run listed one after its purge succeeded, and it was gone a minute later), so
// it purges and lists again until none is listed or five minutes have passed.
func (d *azureDeploy) purgeCreatedApps(ctx context.Context, b baseline) {
	t := d.t
	deadline := time.Now().Add(5 * time.Minute)
	for {
		deleted, err := permcheck.List[struct {
			ID string `json:"id"`
		}](ctx, d.rest, permcheck.GraphEndpoint+"/directory/deletedItems/microsoft.graph.application")
		if err != nil {
			t.Errorf("listing deleted applications: %v", err)
			return
		}
		var left []string
		for _, a := range deleted {
			if slices.Contains(b.CreatedApps, a.ID) {
				left = append(left, a.ID)
			}
		}
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("deleted applications not purged: %v", left)
			return
		}
		for _, id := range left {
			err := d.rest.Do(ctx, http.MethodDelete, permcheck.GraphEndpoint+"/directory/deletedItems/"+id, nil, nil)
			if err != nil && !strings.Contains(err.Error(), "404") {
				t.Errorf("purging deleted application %s: %v", id, err)
			}
		}
		time.Sleep(20 * time.Second)
	}
}

func (d *azureDeploy) checkNothingLeft(ctx context.Context, b baseline) {
	t := d.t
	// Role assignments of deleted principals can take a few minutes to go.
	deadline := time.Now().Add(10 * time.Minute)
	var now baseline
	for {
		now = d.snapshot(ctx)
		if (subset(now.RoleAssignments, b.RoleAssignments) && subset(now.ResourceGroups, b.ResourceGroups)) || time.Now().After(deadline) {
			break
		}
		time.Sleep(30 * time.Second)
	}
	for what, pair := range map[string][2][]string{
		"resource groups":         {now.ResourceGroups, b.ResourceGroups},
		"role assignments":        {now.RoleAssignments, b.RoleAssignments},
		"custom role definitions": {now.CustomRoles, b.CustomRoles},
	} {
		if extra := minus(pair[0], pair[1]); len(extra) > 0 {
			t.Errorf("%s left after destroy: %v", what, extra)
		}
	}
	for _, id := range b.CreatedApps {
		if slices.Contains(now.OwnedApps, id) {
			t.Errorf("application %s left after destroy", id)
		}
	}
	if other := minus(minus(now.OwnedApps, b.OwnedApps), b.CreatedApps); len(other) > 0 {
		t.Logf("the deployer also owns applications this test did not create (another deployment?): %v", other)
	}
	// Soft-deleted items and environments are compared with the baseline too:
	// those of an earlier deployment, or of another one still up, are not this
	// test's.
	for what := range d.leftoverLists() {
		if extra := minus(*now.list(what), *b.list(what)); len(extra) > 0 {
			t.Errorf("%s left after destroy: %v", what, extra)
		}
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func subset(a, b []string) bool { return len(minus(a, b)) == 0 }

func minus(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}
