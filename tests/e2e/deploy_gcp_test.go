package e2e

// deploy_gcp_test.go is the GCP half of the end-to-end deploy test (T056, spec
// US1 scenarios 2-4): with each infrastructure tool, apply deploy/gcp into a
// real project, run a smoke plan through the real `iac` CLI, destroy, and check
// that nothing the deploy created remains and that nothing was created above
// project scope.
//
// It runs only when SPECPLAN_E2E_GCP=1, so `go test ./...` stays offline:
//
//	SPECPLAN_E2E_GCP=1                       required
//	SPECPLAN_E2E_GCP_PROJECT=<project id>    required
//	SPECPLAN_E2E_GCP_IMAGES='{"planapi":"<ref@sha256:...>","runner":"<ref@sha256:...>"}'
//	                                         required: images the project's Cloud Run can pull
//	SPECPLAN_E2E_GCP_TOOLS=terraform,tofu    default both, in that order
//	SPECPLAN_E2E_GCP_NAME=e2e                deployment name prefix; -tf or -tofu is added
//	SPECPLAN_E2E_GCP_REGION=us-central1
//	SPECPLAN_E2E_GCP_WORKDIR=<dir>           where copies and state go (default: a new temp dir, kept)
//	SPECPLAN_E2E_GCP_WAIT_RELEASE=<minutes>  retry the final destroy this long (default 0)
//
// GOOGLE_APPLICATION_CREDENTIALS and CLOUDSDK_CONFIG must both be set, so the
// test never falls back to a personal gcloud login. The deployer needs
// roles/owner on the project; it is also the smoke plan's developer, signed in
// with `iac login` through `gcloud auth print-identity-token`.
//
// Each tool gets its own deployment name, so the second cycle never waits for
// the first one's network: after a runner job has run, Cloud Run keeps a
// serverless-ipv4-* address in the runner subnet for about two hours, and the
// subnet and network can't be deleted until Google releases it (deploy/gcp
// README, "Limits on GCP"). That hold, and every other survivor of a first
// destroy the documentation lists, is reported as a named exception with what
// was seen; anything else of the deployment that is left fails the test
// (findGCPLeftovers).
// Run with a long timeout: go test -run TestDeployGCP -timeout 120m ./tests/e2e/

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

type gcpDeployConfig struct {
	project, region, prefix, workdir string
	images                           map[string]string
	tools                            []string
	waitRelease                      time.Duration
	repo                             string
	deployer                         string // email of the active gcloud account
}

func loadGCPDeployConfig(t *testing.T) gcpDeployConfig {
	t.Helper()
	if os.Getenv("SPECPLAN_E2E_GCP") != "1" {
		t.Skip("set SPECPLAN_E2E_GCP=1 to deploy to a real GCP project")
	}
	for _, v := range []string{"GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_CONFIG", "SPECPLAN_E2E_GCP_PROJECT", "SPECPLAN_E2E_GCP_IMAGES"} {
		if os.Getenv(v) == "" {
			t.Fatalf("%s must be set", v)
		}
	}
	for _, tool := range []string{"gcloud", "terragrunt", "git", "go"} {
		testtools.Require(t, tool)
	}
	cfg := gcpDeployConfig{
		project: os.Getenv("SPECPLAN_E2E_GCP_PROJECT"),
		region:  envOr("SPECPLAN_E2E_GCP_REGION", "us-central1"),
		prefix:  envOr("SPECPLAN_E2E_GCP_NAME", "e2e"),
		tools:   strings.Split(envOr("SPECPLAN_E2E_GCP_TOOLS", "terraform,tofu"), ","),
		workdir: os.Getenv("SPECPLAN_E2E_GCP_WORKDIR"),
	}
	if err := json.Unmarshal([]byte(os.Getenv("SPECPLAN_E2E_GCP_IMAGES")), &cfg.images); err != nil || cfg.images["planapi"] == "" || cfg.images["runner"] == "" {
		t.Fatalf("SPECPLAN_E2E_GCP_IMAGES must be JSON with planapi and runner: %v", err)
	}
	if m := os.Getenv("SPECPLAN_E2E_GCP_WAIT_RELEASE"); m != "" {
		d, err := time.ParseDuration(m + "m")
		if err != nil {
			t.Fatalf("SPECPLAN_E2E_GCP_WAIT_RELEASE: %v", err)
		}
		cfg.waitRelease = d
	}
	for _, tool := range cfg.tools {
		if tool != "terraform" && tool != "tofu" {
			t.Fatalf("SPECPLAN_E2E_GCP_TOOLS: unknown tool %q", tool)
		}
		testtools.Require(t, tool)
	}
	if cfg.workdir == "" {
		d, err := os.MkdirTemp("", "specplan-e2e-gcp-")
		if err != nil {
			t.Fatal(err)
		}
		cfg.workdir = d
	}
	t.Logf("work directory (state files kept here): %s", cfg.workdir)
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cfg.repo = repo
	out := mustRun(t, "", nil, "gcloud", "config", "get-value", "account")
	cfg.deployer = strings.TrimSpace(out)
	if !strings.Contains(cfg.deployer, "@") {
		t.Fatalf("no active gcloud account in CLOUDSDK_CONFIG")
	}
	return cfg
}

func TestDeployGCP(t *testing.T) {
	cfg := loadGCPDeployConfig(t)
	// One cycle at a time: deployments in one project share project-level
	// settings (Data Access audit configuration, the default compute account).
	for _, tool := range cfg.tools {
		t.Run(tool, func(t *testing.T) { deployCycleGCP(t, cfg, tool) })
	}
}

func deployCycleGCP(t *testing.T, cfg gcpDeployConfig, tool string) {
	// Distinct names, so the second cycle never needs the first one's network.
	name := cfg.prefix + map[string]string{"terraform": "-tf", "tofu": "-tofu"}[tool]
	dir := filepath.Join(cfg.workdir, tool)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	// Copies, so the tool's lock files and state never land in the repository.
	for _, d := range []string{"deploy/gcp", "modules"} {
		copyClean(t, filepath.Join(cfg.repo, d), filepath.Join(dir, d))
	}
	root := filepath.Join(dir, "deploy", "gcp")
	estate := filepath.Join(dir, "estate")
	tfEnv := []string{"TF_IN_AUTOMATION=1", "TF_INPUT=0"}
	finish := fmt.Sprintf("cd %s && %s destroy -auto-approve -var-file=e2e.tfvars.json", root, tool)

	// 1. The sample estate's bucket, in its own root (deploy_sample_estate is off below).
	writeFile(t, filepath.Join(estate, "main.tf"), fmt.Sprintf(`
provider "google" {
  project        = %q
  region         = %q
  default_labels = { app = "specplan" }
}
module "estate" {
  source     = "../modules/sample-estate-gcp"
  project_id = %q
  region     = %q
  name       = %q
}
output "state_locations" { value = module.estate.state_locations }
output "substitutions" { value = module.estate.substitutions }
`, cfg.project, cfg.region, cfg.project, cfg.region, name))
	mustRun(t, estate, tfEnv, tool, "init", "-no-color")
	start := time.Now()
	mustRun(t, estate, tfEnv, tool, "apply", "-auto-approve", "-no-color")
	var estateOut struct {
		StateLocations struct {
			Value map[string][]map[string]string
		} `json:"state_locations"`
		Substitutions struct{ Value map[string]string } `json:"substitutions"`
	}
	mustJSON(t, mustRun(t, estate, tfEnv, tool, "output", "-json"), &estateOut)
	estateDestroyed := false
	t.Cleanup(func() {
		if estateDestroyed {
			return
		}
		// After a failure: best effort, so a failed run leaves nothing behind.
		if out, err := run(estate, tfEnv, tool, "destroy", "-auto-approve", "-no-color"); err != nil {
			t.Logf("the estate was not destroyed (%v); finish with: cd %s && %s destroy -auto-approve\n%s", err, estate, tool, tail(out))
		}
	})

	// 2. The platform, with one workspace on the estate's payments-dev/ prefix,
	// and a second one, on a prefix of its own in the same bucket, that step 5
	// offboards (US5 scenario 5).
	smokeLocations := estateOut.StateLocations.Value["payments-dev"]
	if len(smokeLocations) == 0 || smokeLocations[0]["bucket"] == "" {
		t.Fatalf("the estate's payments-dev state locations: %v", smokeLocations)
	}
	bucket := smokeLocations[0]["bucket"]
	workspace := func(locs any) map[string]any {
		return map[string]any{
			"state_locations":     locs,
			"read_scopes":         []string{cfg.project},
			"developers":          []string{"google:" + strings.ToLower(cfg.deployer)},
			"run_timeout_minutes": 10,
		}
	}
	vars := map[string]any{
		"project_id":           cfg.project,
		"region":               cfg.region,
		"name":                 name,
		"images":               cfg.images,
		"deploy_sample_estate": false,
		"workspaces": map[string]any{
			"smoke":             workspace(smokeLocations),
			offboardedWorkspace: workspace([]map[string]string{{"backend": "gcs", "bucket": bucket, "prefix": offboardedPrefix + "/"}}),
		},
	}
	varsJSON, _ := json.Marshal(vars)
	writeFile(t, filepath.Join(root, "e2e.tfvars.json"), string(varsJSON))
	mustRun(t, root, tfEnv, tool, "init", "-no-color")
	platformDestroyed := false
	t.Cleanup(func() {
		if platformDestroyed {
			return
		}
		if out, err := run(root, tfEnv, tool, "destroy", "-auto-approve", "-no-color", "-var-file=e2e.tfvars.json"); err != nil {
			t.Logf("the platform was not destroyed (%v); finish with: %s\n%s", err, finish, tail(out))
		}
	})
	mustRun(t, root, tfEnv, tool, "apply", "-auto-approve", "-no-color", "-var-file=e2e.tfvars.json")
	t.Logf("%s: estate and platform applied in %s", tool, time.Since(start).Round(time.Second))

	// 3. Nothing above project scope, in either state.
	for _, d := range []string{estate, root} {
		checkProjectScope(t, cfg.project, mustRun(t, d, tfEnv, tool, "show", "-json", "-no-color"))
	}

	// 4. The smoke plan, through the real CLI and the deployment's sign-in.
	signedIn := smokePlanGCP(t, cfg, tool, root, dir, estateOut.Substitutions.Value)

	// 5. Offboard the second workspace: its units are refused and its identity
	// and runner are gone (US5 scenarios 1 and 5 on this host).
	delete(vars["workspaces"].(map[string]any), offboardedWorkspace)
	varsJSON, _ = json.Marshal(vars)
	offboardGCP(t, cfg, tool, root, signedIn, bucket, func() {
		writeFile(t, filepath.Join(root, "e2e.tfvars.json"), string(varsJSON))
		mustRun(t, root, tfEnv, tool, "apply", "-auto-approve", "-no-color", "-var-file=e2e.tfvars.json")
	})

	// 6. Destroy. The platform's network may have to wait for Google.
	start = time.Now()
	out, err := run(root, tfEnv, tool, "destroy", "-auto-approve", "-no-color", "-var-file=e2e.tfvars.json")
	if err != nil && !strings.Contains(out, "resourceInUseByAnotherResource") {
		t.Fatalf("%s destroy: %v\n%s", tool, err, tail(out))
	}
	held := err != nil
	if held && cfg.waitRelease > 0 {
		deadline := time.Now().Add(cfg.waitRelease)
		for held && time.Now().Before(deadline) {
			time.Sleep(3 * time.Minute)
			_, err = run(root, tfEnv, tool, "destroy", "-auto-approve", "-no-color", "-var-file=e2e.tfvars.json")
			held = err != nil
		}
	}
	platformDestroyed = true // a held network is reported below, not retried again
	mustRun(t, estate, tfEnv, tool, "destroy", "-auto-approve", "-no-color")
	estateDestroyed = true
	t.Logf("%s: destroyed in %s (network held by Google: %v)", tool, time.Since(start).Round(time.Second), held)

	// 7. What is left in the project.
	left := gcpLeftovers(t, cfg.project, cfg.region, name)
	if len(left.unexpected) > 0 {
		t.Errorf("left after destroy: %s", strings.Join(left.unexpected, "; "))
	}
	// The documented survivors, each reported by name with what was seen.
	for _, exc := range []string{gcpExcAddressHold, gcpExcLogBucket, gcpExcDeletedRole, gcpExcAPIs, gcpExcComputeEditor, gcpExcAuditConfig} {
		if seen := left.exceptions[exc]; len(seen) > 0 {
			t.Logf("documented exception (FR-003; docs/deploy-gcp.md, Destroy): %s: %s", exc, strings.Join(seen, "; "))
		}
	}
	switch hold := left.exceptions[gcpExcAddressHold]; {
	case held && len(hold) == 0:
		t.Errorf("destroy failed on the network, but no serverless-ipv4 address holds it")
	case held:
		t.Logf("finish the destroy once Google releases the address (about two hours): %s", finish)
	case len(hold) > 0:
		t.Errorf("destroy succeeded, yet the network is still held: %s", strings.Join(hold, "; "))
	}
}

// gcpCLI is the signed-in `iac` of a deploy cycle and the estate repository it
// plans.
type gcpCLI struct {
	iac, repo string
	env       []string
}

func (c gcpCLI) plan(unit string) (string, int) {
	out, err := run(c.repo, c.env, c.iac, "plan", unit)
	return out, exitCode(err)
}

// offboardedWorkspace is the workspace a deploy cycle onboards next to the
// smoke workspace and then removes; its state is under offboardedPrefix/ in
// the sample estate's bucket.
const (
	offboardedWorkspace = "offboarded"
	offboardedPrefix    = "e2e-offboard"
)

// offboardGCP plans a unit of the offboarded workspace while it is onboarded
// (an assigned caller plans it with nothing added to the repository), removes
// the workspace with reapply, and checks that a plan of the same unit is then
// refused and that the workspace's service account and runner job no longer
// exist.
func offboardGCP(t *testing.T, cfg gcpDeployConfig, tool, root string, c gcpCLI, bucket string, reapply func()) {
	t.Helper()
	unit := "live/" + offboardedPrefix + "/x"
	writeFile(t, filepath.Join(c.repo, unit, "main.tf"), fmt.Sprintf(`terraform {
  backend "gcs" {
    bucket = %q
    prefix = %q
  }
}

resource "terraform_data" "x" {
  input = "x"
}
`, bucket, offboardedPrefix+"/x"))
	gitEnv := []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	mustRun(t, c.repo, gitEnv, "git", "add", "-A")
	mustRun(t, c.repo, gitEnv, "git", "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "commit", "-qm", "offboarded unit")
	out, code := c.plan(unit)
	if code != cli.ExitChanges || !strings.Contains(out, "terraform_data.x will be created") || !strings.Contains(out, "workspace "+offboardedWorkspace) {
		t.Fatalf("plan of %s while %s is onboarded: exit %d, want %d\n%s", unit, offboardedWorkspace, code, cli.ExitChanges, tail(out))
	}

	gone, err := workspaceIdentity(mustRun(t, root, nil, tool, "output", "-json"), offboardedWorkspace)
	if err != nil {
		t.Fatal(err)
	}

	reapply()

	// The API sees an apply within its registry cache's lifetime.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		out, code = c.plan(unit)
		if code != cli.ExitChanges && code != cli.ExitNoChanges || time.Now().After(deadline) {
			break
		}
		time.Sleep(15 * time.Second)
	}
	if !offboardedRefusal(code, out) {
		t.Errorf("plan of %s after %s was removed: exit %d, want a refusal (%d or %d) that names the workspace or location\n%s",
			unit, offboardedWorkspace, code, cli.ExitDenied, cli.ExitAuth, tail(out))
	}
	job := gone.Job[strings.LastIndex(gone.Job, "/")+1:]
	// Looked up by listing, not by describing: for a deleted service account
	// IAM answers an owner PERMISSION_DENIED "(or it may not exist)", and Cloud
	// Run says "Cannot find job"; neither tells "gone" from "refused".
	for what, l := range map[string]struct {
		name string
		args []string
	}{
		"service account " + gone.ServiceAccount: {gone.ServiceAccount, []string{"iam", "service-accounts", "list", "--format=value(email)"}},
		"runner job " + job:                      {job, []string{"run", "jobs", "list", "--region=" + cfg.region, "--format=value(metadata.name)"}},
	} {
		out, err := run("", nil, "gcloud", append(l.args, "--project="+cfg.project)...)
		if err != nil {
			t.Errorf("listing to find the %s of the offboarded workspace: %v\n%s", what, err, tail(out))
		} else if listed(out, l.name) {
			t.Errorf("the %s of the offboarded workspace still exists", what)
		}
	}
}

// listed reports whether a gcloud listing of one name per line names name.
func listed(out, name string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.EqualFold(strings.TrimSpace(line), name) {
			return true
		}
	}
	return false
}

// gcpWorkspaceIdentity is one workspace of deploy/gcp's workspace_identities
// output.
type gcpWorkspaceIdentity struct {
	ServiceAccount string `json:"service_account"`
	Job            string `json:"job"`
}

// workspaceIdentity reads one workspace's service account and job from the
// root's whole `output -json`, whose other outputs have other shapes.
func workspaceIdentity(outputJSON, workspace string) (gcpWorkspaceIdentity, error) {
	var outputs map[string]struct {
		Value json.RawMessage `json:"value"`
	}
	if err := decodeFirstJSON(outputJSON, &outputs); err != nil {
		return gcpWorkspaceIdentity{}, fmt.Errorf("the root's outputs: %w", err)
	}
	var ids map[string]gcpWorkspaceIdentity
	if err := json.Unmarshal(outputs["workspace_identities"].Value, &ids); err != nil {
		return gcpWorkspaceIdentity{}, fmt.Errorf("workspace_identities: %w", err)
	}
	id := ids[workspace]
	if id.ServiceAccount == "" || id.Job == "" {
		return id, fmt.Errorf("workspace_identities has no service account or job for %s: %+v", workspace, ids)
	}
	return id, nil
}

// offboardedRefusal reports whether the CLI's answer to a plan of a unit
// whose workspace was removed is a refusal: the location is not onboarded
// (denied) or the caller has no assignment for it (authorization), and no plan
// was made.
func offboardedRefusal(code int, out string) bool {
	return (code == cli.ExitDenied || code == cli.ExitAuth) && !strings.Contains(out, "will be created")
}

// smokePlanGCP signs in with `iac login --from <login_config>` (gcloud identity
// token, no IAC_TOKEN) and plans the estate's unit with no state.
func smokePlanGCP(t *testing.T, cfg gcpDeployConfig, tool, root, dir string, subst map[string]string) gcpCLI {
	t.Helper()
	repo := filepath.Join(dir, "estate-repo")
	copyClean(t, filepath.Join(cfg.repo, "examples", "sample-estate", "gcp"), repo)
	_ = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasSuffix(p, ".tf") && !strings.HasSuffix(p, ".hcl")) {
			return err
		}
		b, err := os.ReadFile(p) // #nosec G304 G122 -- the test's own copy
		if err != nil {
			return err
		}
		s := string(b)
		for k, v := range subst {
			s = strings.ReplaceAll(s, k, v)
		}
		return os.WriteFile(p, []byte(s), 0o600) // #nosec G122 G703 -- the test's own copy
	})
	gitEnv := []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	mustRun(t, repo, gitEnv, "git", "init", "-q")
	mustRun(t, repo, gitEnv, "git", "add", "-A")
	mustRun(t, repo, gitEnv, "git", "-c", "user.name=e2e", "-c", "user.email=e2e@example.invalid", "commit", "-qm", "estate")

	iac := filepath.Join(dir, "iac")
	mustRun(t, cfg.repo, nil, "go", "build", "-o", iac, "./cmd/iac")
	catalog := filepath.Join(dir, "catalog.json")
	writeFile(t, catalog, `{"providers":["hashicorp/azurerm","hashicorp/azuread","hashicorp/google","hashicorp/random","hashicorp/null","hashicorp/time","hashicorp/http"],"module_sources":[],"data_http_hosts":[],"env_allowlist":[],"egress_destinations":[]}`)
	conf := filepath.Join(dir, "iac.toml")
	writeFile(t, conf, fmt.Sprintf("catalog_file = %q\n", catalog))
	login := filepath.Join(dir, "login.json")
	writeFile(t, login, mustRun(t, root, nil, tool, "output", "-json", "login_config"))
	env := []string{"IAC_CONFIG=" + conf, "IAC_TOKEN=", "IAC_API_URL="}

	// A new Cloud Run service can answer 503 for a short while.
	var out string
	var err error
	for i := 0; i < 6; i++ {
		if out, err = run(repo, env, iac, "login", "--from", login); err == nil {
			break
		}
		time.Sleep(20 * time.Second)
	}
	if err != nil {
		t.Fatalf("iac login: %v\n%s", err, tail(out))
	}
	if !strings.Contains(out, "signed in to") || !strings.Contains(out, "gcloud sign-in") {
		t.Errorf("iac login output:\n%s", out)
	}
	// Right after an apply, IAM grants are still propagating: the API's
	// Firestore role can answer PermissionDenied (a 500) for a minute or two,
	// and not on every instance at once. Nothing is dispatched then.
	start := time.Now()
	code := 0
	for i := 0; ; i++ {
		out, err = run(repo, env, iac, "plan", "live/payments-dev/fresh")
		code = exitCode(err)
		if code != cli.ExitError || !strings.Contains(out, "Internal error") || i == 9 {
			break
		}
		t.Logf("%s: smoke plan attempt %d: the API answered an internal error; retrying", tool, i+1)
		time.Sleep(30 * time.Second)
	}
	t.Logf("%s: smoke plan exit %d after %s", tool, code, time.Since(start).Round(time.Second))
	if code != cli.ExitChanges || !strings.Contains(out, "terraform_data.queue will be created") || !strings.Contains(out, "workspace smoke") {
		t.Fatalf("smoke plan: exit %d, want %d\n%s", code, cli.ExitChanges, tail(out))
	}
	return gcpCLI{iac: iac, repo: repo, env: env}
}

// checkProjectScope fails on any managed resource above project scope or in
// another project.
func checkProjectScope(t *testing.T, project, showJSON string) {
	t.Helper()
	var doc struct {
		Values struct {
			RootModule stateModule `json:"root_module"`
		} `json:"values"`
	}
	mustJSON(t, showJSON, &doc)
	above := regexp.MustCompile(`^google_(organization|folder|billing|access_context_manager|org_policy|tags_tag|logging_(organization|folder|billing_account)|iam_workforce|essential_contacts|scc_)`)
	n := 0
	var walk func(m stateModule)
	walk = func(m stateModule) {
		for _, r := range m.Resources {
			if r.Mode != "managed" {
				continue
			}
			n++
			if above.MatchString(r.Type) {
				t.Errorf("%s is above project scope", r.Address)
			}
			if p, ok := r.Values["project"].(string); ok && p != "" && p != project && p != "projects/"+project {
				t.Errorf("%s is in project %q", r.Address, p)
			}
			for _, k := range []string{"org_id", "folder_id", "billing_account", "parent", "organization"} {
				if v, ok := r.Values[k].(string); ok && (strings.HasPrefix(v, "organizations/") || strings.HasPrefix(v, "folders/") || k != "parent" && v != "") {
					t.Errorf("%s has %s = %q", r.Address, k, v)
				}
			}
		}
		for _, c := range m.ChildModules {
			walk(c)
		}
	}
	walk(doc.Values.RootModule)
	if n == 0 {
		t.Errorf("the state holds no resources")
	}
}

type stateModule struct {
	Resources []struct {
		Address string         `json:"address"`
		Mode    string         `json:"mode"`
		Type    string         `json:"type"`
		Values  map[string]any `json:"values"`
	} `json:"resources"`
	ChildModules []stateModule `json:"child_modules"`
}

// What is left of a GCP deployment after destroy.
//
// The deployment's resources are found by name: every one of them is named
// after the deployment (`<name>-...`, a custom role `<name_>_...`, the sample
// estate's bucket `<project>-<name>-...`). Labels can't tell deployments
// apart: app=specplan is on every deployment and sample estate in a project.
//
// gcpResourceCoverage says, for every resource type the GCP roots and modules
// declare, which listing would show one that destroy left (or why none is
// needed); TestGCPLeftoverChecksCoverEveryResourceType fails when a module
// gains a type this file does not account for. What the documentation says
// survives a first destroy is never allowed silently: it is a named
// exception (gcpDestroyExceptions), reported with what was seen.

// gcpListing is one gcloud listing of resources of one kind.
type gcpListing struct {
	kind string
	args []string // without --project and --format
	// regionFlag, when set, is how the listing takes the region.
	regionFlag string
	// fields are where an item's name is, tried in order; the last path
	// segment of the value is the name.
	fields []string
	// items, when set, is the field of the one object the command prints
	// that holds the list (a describe rather than a list).
	items string
}

var gcpListings = []gcpListing{
	{kind: "Cloud Run service", args: []string{"run", "services", "list"}, regionFlag: "--region"},
	{kind: "Cloud Run job", args: []string{"run", "jobs", "list"}, regionFlag: "--region"},
	{kind: "Cloud Run worker pool", args: []string{"run", "worker-pools", "list"}, regionFlag: "--region"},
	{kind: "Cloud Scheduler job", args: []string{"scheduler", "jobs", "list"}, regionFlag: "--location"},
	{kind: "Artifact Registry repository", args: []string{"artifacts", "repositories", "list"}, regionFlag: "--location"},
	{kind: "bucket", args: []string{"storage", "buckets", "list"}},
	{kind: "Firestore database", args: []string{"firestore", "databases", "list"}},
	{kind: "secret", args: []string{"secrets", "list"}},
	{kind: "Pub/Sub topic", args: []string{"pubsub", "topics", "list"}},
	{kind: "Pub/Sub subscription", args: []string{"pubsub", "subscriptions", "list"}},
	{kind: "log sink", args: []string{"logging", "sinks", "list"}},
	// gcloud has no listing of a project's exclusions; Cloud Logging keeps
	// them as the exclusions of the _Default sink, which it describes.
	{kind: "log exclusion", args: []string{"logging", "sinks", "describe", "_Default"}, items: "exclusions"},
	{kind: "log bucket", args: []string{"logging", "buckets", "list", "--location=global"}},
	{kind: "DNS zone", args: []string{"dns", "managed-zones", "list"}},
	{kind: "firewall rule", args: []string{"compute", "firewall-rules", "list"}},
	{kind: "route", args: []string{"compute", "routes", "list"}},
	{kind: "VM instance", args: []string{"compute", "instances", "list"}},
	{kind: "network", args: []string{"compute", "networks", "list"}},
	{kind: "subnet", args: []string{"compute", "networks", "subnets", "list"}, regionFlag: "--regions"},
	{kind: "address", args: []string{"compute", "addresses", "list"}},
	{kind: "service account", args: []string{"iam", "service-accounts", "list"}, fields: []string{"email"}},
	{kind: "custom role", args: []string{"iam", "roles", "list", "--show-deleted"}},
	{kind: "project IAM policy", args: []string{"projects", "get-iam-policy"}},
}

// gcpCovered is how a leftover of one resource type would be found: the kind
// of listing that shows it, or, when no listing of its own is needed, why.
type gcpCovered struct {
	listing string // a gcpListings kind
	why     string // when listing is empty, or to say more
}

// gcpResourceCoverage accounts for every resource type declared under
// deploy/gcp, modules/gcp-*, and modules/sample-estate-gcp.
var gcpResourceCoverage = map[string]gcpCovered{
	"google_cloud_run_v2_service":          {listing: "Cloud Run service"},
	"google_cloud_run_v2_job":              {listing: "Cloud Run job"},
	"google_cloud_run_v2_worker_pool":      {listing: "Cloud Run worker pool"},
	"google_cloud_scheduler_job":           {listing: "Cloud Scheduler job"},
	"google_artifact_registry_repository":  {listing: "Artifact Registry repository"},
	"google_storage_bucket":                {listing: "bucket"},
	"google_firestore_database":            {listing: "Firestore database"},
	"google_secret_manager_secret":         {listing: "secret"},
	"google_pubsub_topic":                  {listing: "Pub/Sub topic"},
	"google_pubsub_subscription":           {listing: "Pub/Sub subscription"},
	"google_logging_project_sink":          {listing: "log sink"},
	"google_logging_project_exclusion":     {listing: "log exclusion"},
	"google_logging_project_bucket_config": {listing: "log bucket"},
	"google_dns_managed_zone":              {listing: "DNS zone"},
	"google_compute_firewall":              {listing: "firewall rule"},
	"google_compute_route":                 {listing: "route"},
	"google_compute_instance":              {listing: "VM instance"},
	"google_compute_network":               {listing: "network"},
	"google_compute_subnetwork":            {listing: "subnet"},
	"google_service_account":               {listing: "service account"},
	"google_project_iam_custom_role":       {listing: "custom role"},
	"google_project_iam_member":            {listing: "project IAM policy"},

	"google_dns_record_set":                    {why: "a record of a DNS zone, which can't be deleted while it holds one"},
	"google_firestore_document":                {why: "a document of the Firestore database, deleted with it"},
	"google_storage_bucket_object":             {why: "an object of the platform bucket, which can't be deleted while it holds one"},
	"google_storage_managed_folder":            {why: "a folder of a bucket (the platform bucket, or the sample estate's), deleted with it"},
	"google_storage_bucket_iam_member":         {why: "part of a bucket's policy, deleted with it"},
	"google_storage_bucket_iam_binding":        {why: "part of a bucket's policy, deleted with it"},
	"google_storage_managed_folder_iam_member": {why: "part of a managed folder's policy, deleted with it"},
	"google_cloud_run_v2_job_iam_member":       {why: "part of a job's policy, deleted with it"},
	"google_pubsub_topic_iam_member":           {why: "part of a topic's policy, deleted with it"},
	"google_pubsub_subscription_iam_member":    {why: "part of a subscription's policy, deleted with it"},
	"google_secret_manager_secret_iam_member":  {why: "part of a secret's policy, deleted with it"},
	"google_service_account_iam_member":        {why: "part of a service account's policy, deleted with it"},
	"google_project_service": {listing: "project IAM policy",
		why: "an enabled API: destroy leaves it on by design (disable_on_destroy = false), a documented exception reported, not checked"},
	"google_project_iam_member_remove": {listing: "project IAM policy",
		why: "removes Editor from the default compute service account; destroy does not give it back, a documented exception reported with what the policy shows"},
	"google_project_iam_audit_config": {listing: "project IAM policy",
		why: "the project's Data Access audit logs; destroy turns them off, a documented exception reported with what the policy shows"},
	"random_id":      {why: "no cloud resource"},
	"terraform_data": {why: "no cloud resource"},
	"time_sleep":     {why: "no cloud resource"},
}

// The documented survivors of a first destroy (spec FR-003 and Accepted
// limits 5; docs/deploy-gcp.md, Destroy). Each is reported by name with what
// was seen, never counted as nothing left.
const (
	gcpExcAddressHold   = "the runner network, held by Cloud Run's address for about two hours (a second destroy removes it)"
	gcpExcLogBucket     = "the audit log bucket, deleted but restorable for 7 days"
	gcpExcDeletedRole   = "custom roles, deleted but kept by GCP for 7 days"
	gcpExcAPIs          = "the enabled APIs, left on"
	gcpExcComputeEditor = "the default compute service account, not given back the Editor role"
	gcpExcAuditConfig   = "the project's Data Access audit logs, turned off"
)

type leftovers struct {
	unexpected []string
	// exceptions are the documented survivors seen, by name (gcpExc*).
	exceptions map[string][]string
}

func (l *leftovers) except(name, what string) {
	if l.exceptions == nil {
		l.exceptions = map[string][]string{}
	}
	l.exceptions[name] = append(l.exceptions[name], what)
}

// gcpLister runs one gcloud listing (the arguments end with --project and
// --format=json) and returns its output.
type gcpLister func(args ...string) (string, error)

// apiDisabled is gcloud's answer to a listing of a service whose API is off:
// then nothing of that kind can exist.
var apiDisabled = regexp.MustCompile(`SERVICE_DISABLED|has not been used in project|API .* is not enabled|it is disabled`)

// gcpLeftovers lists what is left in the project of the deployment called
// name, failing the test if it can't look.
func gcpLeftovers(t *testing.T, project, region, name string) leftovers {
	t.Helper()
	l, err := findGCPLeftovers(project, region, name, func(args ...string) (string, error) {
		return run("", nil, "gcloud", args...)
	})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// findGCPLeftovers runs every listing of gcpListings and sorts what it finds
// of the deployment called name into unexpected leftovers and documented
// exceptions.
func findGCPLeftovers(project, region, name string, list gcpLister) (leftovers, error) {
	var l leftovers
	pre := name + "-"
	rolePre := strings.ReplaceAll(name, "-", "_") + "_"
	ours := func(n string) bool { return strings.HasPrefix(n, pre) || strings.HasPrefix(n, project+"-"+pre) }

	items := map[string][]map[string]any{}
	var policy gcpPolicy
	for _, g := range gcpListings {
		args := slices.Clone(g.args)
		if g.kind == "project IAM policy" {
			args = append(args, project)
		}
		if g.regionFlag != "" {
			args = append(args, g.regionFlag+"="+region)
		}
		args = append(args, "--project="+project, "--format=json")
		out, err := list(args...)
		if err != nil {
			if apiDisabled.MatchString(out) {
				continue
			}
			return l, fmt.Errorf("gcloud %s: %w\n%s", strings.Join(args, " "), err, tail(out))
		}
		var v any = &policy
		var got []map[string]any
		var one map[string]json.RawMessage
		switch {
		case g.items != "":
			v = &one
		case g.kind != "project IAM policy":
			v = &got
		}
		if err := decodeFirstJSON(out, v); err != nil {
			return l, fmt.Errorf("gcloud %s: %w\n%s", strings.Join(args, " "), err, tail(out))
		}
		if raw, ok := one[g.items]; ok && g.items != "" {
			if err := json.Unmarshal(raw, &got); err != nil {
				return l, fmt.Errorf("gcloud %s: %s: %w", strings.Join(args, " "), g.items, err)
			}
		}
		items[g.kind] = got
	}
	nameOf := func(kind string, it map[string]any) string {
		fields := []string{"metadata.name", "name"}
		for _, g := range gcpListings {
			if g.kind == kind && len(g.fields) > 0 {
				fields = g.fields
			}
		}
		for _, f := range fields {
			if v := fieldAt(it, f); v != "" {
				return v[strings.LastIndex(v, "/")+1:]
			}
		}
		return ""
	}

	// The network is held only while a Cloud Run address holds its subnet.
	heldSubnets := map[string]bool{}
	for _, a := range items["address"] {
		n := nameOf("address", a)
		sub := fieldAt(a, "subnetwork")
		sub = sub[strings.LastIndex(sub, "/")+1:]
		switch {
		case strings.HasPrefix(n, "serverless-ipv4-") && ours(sub):
			heldSubnets[sub] = true
			l.except(gcpExcAddressHold, "address "+n+" in subnet "+sub)
		case ours(n) || ours(sub):
			l.unexpected = append(l.unexpected, "address "+n)
		}
	}
	for _, g := range gcpListings {
		for _, it := range items[g.kind] {
			n := nameOf(g.kind, it)
			switch g.kind {
			case "address":
				continue // above
			case "custom role":
				if !strings.HasPrefix(n, rolePre) {
					continue
				}
				if deleted, _ := it["deleted"].(bool); deleted {
					l.except(gcpExcDeletedRole, "custom role "+n)
					continue
				}
			case "service account":
				if !ours(n) {
					continue
				}
			case "log bucket":
				if !ours(n) {
					continue
				}
				if fieldAt(it, "lifecycleState") == "DELETE_REQUESTED" {
					l.except(gcpExcLogBucket, "log bucket "+n)
					continue
				}
			case "subnet":
				if !ours(n) {
					continue
				}
				if heldSubnets[n] {
					l.except(gcpExcAddressHold, "subnet "+n)
					continue
				}
			case "network":
				if !ours(n) {
					continue
				}
				if len(heldSubnets) > 0 {
					l.except(gcpExcAddressHold, "network "+n)
					continue
				}
			default:
				if !ours(n) {
					continue
				}
			}
			l.unexpected = append(l.unexpected, g.kind+" "+n)
		}
	}

	// The project's policy: no binding of an identity or a role of the
	// deployment, and the two project-wide settings destroy leaves changed.
	for _, b := range policy.Bindings {
		if strings.Contains(b.Role, "/roles/"+rolePre) {
			l.unexpected = append(l.unexpected, "project binding of custom role "+b.Role)
		}
		for _, m := range b.Members {
			if strings.Contains(m, ":"+pre) && !strings.HasPrefix(m, "deleted:") {
				l.unexpected = append(l.unexpected, "project binding "+b.Role+" "+m)
			}
		}
	}
	editor := false
	for _, b := range policy.Bindings {
		for _, m := range b.Members {
			if b.Role == "roles/editor" && strings.HasSuffix(m, "-compute@developer.gserviceaccount.com") {
				editor = true
			}
		}
	}
	if !editor {
		l.except(gcpExcComputeEditor, "no roles/editor binding of a default compute service account")
	}
	var logged []string
	for _, c := range policy.AuditConfigs {
		logged = append(logged, c.Service)
	}
	slices.Sort(logged)
	l.except(gcpExcAuditConfig, fmt.Sprintf("Data Access audit configuration now covers %q", logged))
	l.except(gcpExcAPIs, "not checked: enabled APIs are left on by design (disable_on_destroy = false)")
	return l, nil
}

// gcpPolicy is the part of a project's IAM policy findGCPLeftovers reads.
type gcpPolicy struct {
	Bindings []struct {
		Role    string   `json:"role"`
		Members []string `json:"members"`
	} `json:"bindings"`
	AuditConfigs []struct {
		Service string `json:"service"`
	} `json:"auditConfigs"`
}

// fieldAt is the string at a dotted path of a JSON object, or "".
func fieldAt(it map[string]any, path string) string {
	var v any = it
	for _, k := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[k]
	}
	s, _ := v.(string)
	return s
}

// decodeFirstJSON decodes the first JSON value of out into v. gcloud may print
// warnings before or after it (the tool's output here is stdout and stderr).
func decodeFirstJSON(out string, v any) error {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "{") || strings.HasPrefix(l, "[") {
			return json.NewDecoder(strings.NewReader(strings.Join(lines[i:], "\n"))).Decode(v)
		}
	}
	return errors.New("no JSON in the output")
}
