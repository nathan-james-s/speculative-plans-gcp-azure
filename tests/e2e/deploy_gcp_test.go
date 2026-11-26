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
// README, "Limits on GCP"). The test accepts exactly that network, subnet, and
// address as left behind, and logs the command that finishes the destroy.
// Run with a long timeout: go test -run TestDeployGCP -timeout 120m ./tests/e2e/

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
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

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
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

	// 2. The platform, with one workspace on the estate's payments-dev/ prefix.
	vars := map[string]any{
		"project_id":           cfg.project,
		"region":               cfg.region,
		"name":                 name,
		"images":               cfg.images,
		"deploy_sample_estate": false,
		"workspaces": map[string]any{"smoke": map[string]any{
			"state_locations":     estateOut.StateLocations.Value["payments-dev"],
			"read_scopes":         []string{cfg.project},
			"developers":          []string{"google:" + strings.ToLower(cfg.deployer)},
			"run_timeout_minutes": 10,
		}},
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
	smokePlanGCP(t, cfg, tool, root, dir, estateOut.Substitutions.Value)

	// 5. Destroy. The platform's network may have to wait for Google.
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

	// 6. What is left in the project.
	left := gcpLeftovers(t, cfg.project, cfg.region, name)
	if len(left.unexpected) > 0 {
		t.Errorf("left after destroy: %s", strings.Join(left.unexpected, "; "))
	}
	if held {
		if !left.addressHeld {
			t.Errorf("destroy failed on the network, but no serverless-ipv4 address holds it")
		}
		t.Logf("held by Google until it releases the serverless address (about two hours): %s; finish with: %s",
			strings.Join(left.held, ", "), finish)
	}
}

// smokePlanGCP signs in with `iac login --from <login_config>` (gcloud identity
// token, no IAC_TOKEN) and plans the estate's unit with no state.
func smokePlanGCP(t *testing.T, cfg gcpDeployConfig, tool, root, dir string, subst map[string]string) {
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

type leftovers struct {
	unexpected  []string
	held        []string
	addressHeld bool
}

// gcpLeftovers lists what is left in the project of the deployment called name.
// The runner network, its subnet, and Cloud Run's serverless-ipv4 address are
// "held" (Google releases the address about two hours after a job ran);
// anything else is unexpected.
func gcpLeftovers(t *testing.T, project, region, name string) leftovers {
	t.Helper()
	var l leftovers
	pre := name + "-"
	list := func(field string, args ...string) []string {
		args = append(args, "--project="+project, "--format=json")
		var items []map[string]any
		mustJSON(t, mustRun(t, "", nil, "gcloud", args...), &items)
		var names []string
		for _, it := range items {
			v, _ := it[field].(string)
			names = append(names, v[strings.LastIndex(v, "/")+1:])
		}
		return names
	}
	ours := func(kind string, names []string) {
		for _, n := range names {
			if strings.HasPrefix(n, pre) {
				l.unexpected = append(l.unexpected, kind+" "+n)
			}
		}
	}
	ours("Cloud Run service", list("metadata.name", "run", "services", "list", "--region="+region))
	ours("Cloud Run job", list("metadata.name", "run", "jobs", "list", "--region="+region))
	ours("bucket", list("name", "storage", "buckets", "list"))
	ours("Firestore database", list("name", "firestore", "databases", "list"))
	ours("secret", list("name", "secrets", "list"))
	ours("DNS zone", list("name", "dns", "managed-zones", "list"))
	ours("firewall rule", list("name", "compute", "firewall-rules", "list"))
	ours("router", list("name", "compute", "routers", "list"))
	for _, e := range list("email", "iam", "service-accounts", "list") {
		if strings.HasPrefix(e, pre) {
			l.unexpected = append(l.unexpected, "service account "+e)
		}
	}
	for _, r := range list("name", "iam", "roles", "list") {
		if strings.HasPrefix(r, strings.ReplaceAll(name, "-", "_")+"_") {
			l.unexpected = append(l.unexpected, "custom role "+r)
		}
	}
	// Project IAM bindings that still name a deleted identity of this deployment.
	var policy struct {
		Bindings []struct {
			Role    string   `json:"role"`
			Members []string `json:"members"`
		} `json:"bindings"`
	}
	mustJSON(t, mustRun(t, "", nil, "gcloud", "projects", "get-iam-policy", project, "--format=json"), &policy)
	for _, b := range policy.Bindings {
		for _, m := range b.Members {
			if strings.Contains(m, ":"+pre) && !strings.HasPrefix(m, "deleted:") {
				l.unexpected = append(l.unexpected, "project binding "+b.Role+" "+m)
			}
		}
	}
	// The network, subnet, and address Google holds.
	for _, n := range list("name", "compute", "networks", "list") {
		if strings.HasPrefix(n, pre) {
			l.held = append(l.held, "network "+n)
		}
	}
	for _, s := range list("name", "compute", "networks", "subnets", "list", "--regions="+region) {
		if strings.HasPrefix(s, pre) {
			l.held = append(l.held, "subnet "+s)
		}
	}
	var addrs []map[string]any
	mustJSON(t, mustRun(t, "", nil, "gcloud", "compute", "addresses", "list", "--project="+project, "--format=json"), &addrs)
	for _, a := range addrs {
		n, _ := a["name"].(string)
		sub, _ := a["subnetwork"].(string)
		switch {
		case strings.HasPrefix(n, "serverless-ipv4-") && strings.Contains(sub, "/subnetworks/"+pre):
			l.held = append(l.held, "address "+n)
			l.addressHeld = true
		case strings.HasPrefix(n, pre) || strings.Contains(sub, "/subnetworks/"+pre):
			l.unexpected = append(l.unexpected, "address "+n)
		}
	}
	if len(l.held) > 0 && !l.addressHeld {
		l.unexpected = append(l.unexpected, l.held...)
		l.held = nil
	}
	return l
}

// run runs a command with the test's environment plus extra, and returns its
// combined output.
func run(dir string, extra []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed tools and arguments chosen by the test
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extra...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}

func mustRun(t *testing.T, dir string, extra []string, name string, args ...string) string {
	t.Helper()
	out, err := run(dir, extra, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, tail(out))
	}
	return out
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func mustJSON(t *testing.T, s string, v any) {
	t.Helper()
	// gcloud and the tools may print warnings first; JSON starts at the first
	// line that opens an object or array.
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "{") || strings.HasPrefix(l, "[") {
			s = strings.Join(lines[i:], "\n")
			break
		}
	}
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("parsing JSON: %v\n%s", err, tail(s))
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// copyClean copies a directory without tool caches, lock files, or state.
func copyClean(t *testing.T, src, dst string) {
	t.Helper()
	skip := []string{".terraform", ".terragrunt-cache", ".terraform.lock.hcl"}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if slices.Contains(skip, d.Name()) || strings.HasSuffix(d.Name(), ".tfstate") || strings.Contains(d.Name(), ".tfstate.") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		b, err := os.ReadFile(p) // #nosec G304 G122 -- repository files
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600) // #nosec G703 -- the test's work directory
	})
	if err != nil {
		t.Fatal(err)
	}
}

func tail(s string) string {
	const max = 4000
	if len(s) > max {
		return "..." + s[len(s)-max:]
	}
	return s
}
