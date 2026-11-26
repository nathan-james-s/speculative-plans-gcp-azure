package e2e

// crosscloud_test.go covers spec US4 (state in the other cloud and mixed repos).
//
// Offline, always:
//
//   - scenario 3: one workspace with an azurerm and a gcs location, planned
//     with `iac plan --all` through the dev harness: one run, one combined
//     result with both units, read from each unit's real state;
//   - scenario 4: a single-cloud root needs nothing from the other cloud (no
//     provider, no setting);
//   - scenarios 1 and 2, statically: no infrastructure code creates a key,
//     secret, certificate, HMAC key, or SAS for any identity, the cross-cloud
//     roots and the runner's federation code handle no secret, and the plan
//     identities' read permissions on both sides come from the shared allowlist.
//
// Live, only when SPECPLAN_E2E_XC=1, against a deployment that already plans
// state in the other cloud (docs/spikes/azure-to-gcp.md and gcp-to-azure.md show
// how one was set up):
//
//	SPECPLAN_E2E_XC=1
//	SPECPLAN_E2E_XC_HOST=azure|gcp           the host cloud
//	SPECPLAN_E2E_XC_REPO=<dir>               a git repository holding a filled-in copy
//	                                         of examples/sample-estate/mixed
//	SPECPLAN_E2E_XC_WORKSPACE=<name>         its workspace
//	SPECPLAN_E2E_XC_LOGIN=<file>             the host root's login_config output
//	IAC_TOKEN                                Azure host: a token for the API (the GCP host uses gcloud)
//	SPECPLAN_E2E_XC_GCP_PROJECT=<project>    the project of the GCP plan identities
//	SPECPLAN_E2E_XC_GCP_SERVICE_ACCOUNTS=a,b the GCP plan identities (Azure host)
//	SPECPLAN_E2E_XC_AZURE_APPS=<client id>,..  Entra applications of the deployment
//	                                         and its audience application (Azure host)
//	SPECPLAN_E2E_XC_AZURE_IDENTITIES=<resource id>,..  the Azure plan identities (GCP host)
//
// The live test plans the mixed repository in one request (scenarios 1 or 2, and
// 3), then scans the other cloud for long-lived credentials: user-managed keys
// on the service accounts and HMAC keys in the project, or passwords and
// certificates on the applications; and checks each Azure plan identity
// trusts exactly one Google subject.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/scanner"
	"go/token"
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
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/testtools"
)

const repoRoot = "../.."

// mixedUnit is a unit of the offline mixed repository: terraform_data only,
// because the dev harness has no cloud.
func mixedUnit(backend string) string {
	return "terraform {\n" + backend + "}\n\n" + `resource "terraform_data" "marker" {
  input = "unchanged"
}

output "marker_id" {
  value = terraform_data.marker.id
}
`
}

// mixedState is the state an apply of mixedUnit leaves, with an ID only state
// holds.
func mixedState(id, lineage string) string {
	return `{"version":4,"terraform_version":"1.13.9","serial":1,"lineage":"` + lineage + `",` +
		`"outputs":{"marker_id":{"value":"` + id + `","type":"string"}},` +
		`"resources":[{"mode":"managed","type":"terraform_data","name":"marker","provider":"provider[\"terraform.io/builtin/terraform\"]",` +
		`"instances":[{"schema_version":0,"attributes":{"id":"` + id + `","input":{"value":"unchanged","type":"string"},"output":{"value":"unchanged","type":"string"},"triggers_replace":null},"sensitive_attributes":[]}]}],` +
		`"check_results":null}`
}

// Scenario 3: a repository with units in both state clouds, planned all at once,
// gives one combined result. One workspace holds both locations, so one runner
// with one identity per cloud plans both units in one run.
func TestCrossCloudMixedRepoPlansInOneResult(t *testing.T) {
	h := newDevHarness(t)
	ctx := context.Background()

	const (
		account = "mixedstate"
		bucket  = "mixed-state-bucket"
		azureID = "azure-marker-from-state-71c0de"
		gcpID   = "gcp-marker-from-state-3a9f42"
	)
	ws := model.Workspace{
		Name: "mixed",
		StateLocations: []model.StateLocation{
			{Cloud: model.CloudAzure, Backend: model.BackendAzureRM, Account: account, Container: "tfstate", Prefix: "mixed/", Workspace: "mixed"},
			{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: bucket, Prefix: "mixed/", Workspace: "mixed"},
		},
		RunnerRef:   "dev-harness",
		IdentityRef: "dev-harness",
	}
	if err := model.ValidateWorkspaces([]model.Workspace{ws}); err != nil {
		t.Fatal(err)
	}
	if _, err := iface.PutJSON(ctx, h.host.Records, iface.KindWorkspace, ws.Name, ws, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	h.assign(model.Assignment{Principal: alice, CallerType: model.CallerDeveloper, Workspace: "mixed", Operations: []model.Operation{model.OpPlan}})

	// Each unit's state, where the dev harness's stand-in backends keep it.
	azureRef := model.StateRef{Backend: model.BackendAzureRM, Account: account, Container: "tfstate", Key: "mixed/azure-state/terraform.tfstate"}
	gcpRef := model.StateRef{Backend: model.BackendGCS, Bucket: bucket, Key: "mixed/gcp-state"}
	for ref, st := range map[model.StateRef]string{
		azureRef: mixedState(azureID, "6f0c1d2e-3a4b-4c5d-8e9f-0a1b2c3d4e5f"),
		gcpRef:   mixedState(gcpID, "7a1b2c3d-4e5f-4a6b-9c7d-8e9f0a1b2c3d"),
	} {
		rel, ok := runner.StatePath(ref)
		if !ok {
			t.Fatalf("no state path for %+v", ref)
		}
		p := filepath.Join(h.states.Dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(st), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, h.states.Dir)
	h.write("live/mixed/azure-state/main.tf", mixedUnit(`  backend "azurerm" {
    storage_account_name = "`+account+`"
    container_name       = "tfstate"
    key                  = "mixed/azure-state/terraform.tfstate"
    use_azuread_auth     = true
  }
`))
	h.write("live/mixed/gcp-state/main.tf", mixedUnit(`  backend "gcs" {
    bucket = "`+bucket+`"
    prefix = "mixed/gcp-state"
  }
`))

	res := h.iac(alice, "plan", "--all", "live/mixed", "--workspace", "mixed")
	if res.code != cli.ExitNoChanges {
		t.Fatalf("plan --all: exit %d, want %d (both units read their state)\n%s", res.code, cli.ExitNoChanges, res.both)
	}
	var runs []model.Run
	for _, r := range h.runs() {
		if r.Workspace == "mixed" {
			runs = append(runs, r)
		}
	}
	if len(runs) != 1 {
		t.Fatalf("%d runs, want one run for both clouds", len(runs))
	}
	want := []string{"live/mixed/azure-state", "live/mixed/gcp-state"}
	if units := slices.Sorted(slices.Values(runs[0].Units)); !slices.Equal(units, want) {
		t.Fatalf("run units %v, want %v", runs[0].Units, want)
	}
	for _, u := range want {
		if !strings.Contains(res.stdout, "=== plan: "+u+" ===") {
			t.Errorf("the combined result lacks unit %s:\n%s", u, res.stdout)
		}
	}
	cs := h.chunks(runs[0])
	if o := outcomeOf(t, cs); o.ExitCode == nil || *o.ExitCode != model.ExitNoChanges {
		t.Errorf("combined outcome %+v, want exit 0", o)
	}
	// Each unit was planned against its own cloud's state.
	read := map[model.StateRef]bool{}
	for _, r := range h.states.reads() {
		read[r] = true
	}
	if !read[azureRef] || !read[gcpRef] {
		t.Errorf("state reads %v, want both units' state", h.states.reads())
	}
	// Read only, and only this workspace's state, in either cloud.
	h.dispatcher.Wait()
	if snapshot(t, h.states.Dir) != before {
		t.Error("a run wrote to state")
	}
	for _, ref := range h.states.touched() {
		if !strings.HasPrefix(ref.Key, "mixed/") {
			t.Errorf("the mixed run touched state outside its workspace: %+v", ref)
		}
	}
}

// Scenario 4: an adopter with one cloud needs nothing in the other. Each host
// root requires no provider of the other cloud, and its cross-cloud setting is
// off by default.
func TestCrossCloudSingleCloudNeedsNothingFromTheOther(t *testing.T) {
	for _, c := range []struct {
		root, setting string
		foreign       []string
	}{
		{"deploy/azure", "gcp_state", []string{"hashicorp/google", "hashicorp/google-beta"}},
		{"deploy/gcp", "azure_state", []string{"hashicorp/azurerm", "hashicorp/azuread", "azure/azapi", "microsoft/msgraph"}},
	} {
		versions := readFileString(t, filepath.Join(repoRoot, c.root, "versions.tf"))
		for _, p := range c.foreign {
			if strings.Contains(versions, `"`+p+`"`) {
				t.Errorf("%s requires %s: a single-cloud adopter would need the other cloud (FR-007)", c.root, p)
			}
		}
		vars := readFileString(t, filepath.Join(repoRoot, c.root, "variables.tf"))
		block := regexp.MustCompile(`(?s)variable "` + c.setting + `" \{.*?\n\}`).FindString(vars)
		if !regexp.MustCompile(`(?m)^\s*default\s*=\s*null\s*$`).MatchString(block) {
			t.Errorf("%s: %s must default to null, so the other cloud is off unless asked for", c.root, c.setting)
		}
	}
	// The cross-cloud roots are separate roots: a host root never calls them.
	for _, root := range []string{"deploy/azure", "deploy/gcp"} {
		_ = filepath.WalkDir(filepath.Join(repoRoot, root), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".tf") {
				return err
			}
			if strings.Contains(readFileString(t, p), "deploy/crosscloud") && strings.Contains(readFileString(t, p), "source") &&
				regexp.MustCompile(`source\s*=\s*"[^"]*crosscloud`).MatchString(readFileString(t, p)) {
				t.Errorf("%s uses a cross-cloud root as a module", p)
			}
			return nil
		})
	}
}

// Resource and data types that create or hand out a long-lived credential. None
// may appear in the infrastructure code (FR-013, FR-053; constitution IV: no
// stored cloud keys, anywhere, in either direction).
var credentialTypes = []string{
	"google_service_account_key",
	"google_storage_hmac_key",
	"google_apikeys_key",
	"azuread_application_password",
	"azuread_application_certificate",
	"azuread_service_principal_password",
	"azuread_service_principal_certificate",
	"azurerm_storage_account_sas",
	"azurerm_storage_account_blob_container_sas",
	"azurerm_storage_account_queue_sas",
	"azurerm_key_vault_secret",
	"azurerm_key_vault_certificate",
	"azurerm_key_vault_key",
}

// Scenarios 1 and 2, statically: no infrastructure code creates a long-lived
// credential, and the cross-cloud code handles none.
func TestCrossCloudStoresNoCloudKeys(t *testing.T) {
	typeRef := regexp.MustCompile(`(?m)^\s*(resource|data|ephemeral)\s+"([a-z0-9_]+)"`)
	var tfFiles []string
	for _, dir := range []string{"deploy", "modules", "examples"} {
		_ = filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == ".terraform" || d.Name() == "tests") {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(p, ".tf") {
				tfFiles = append(tfFiles, p)
			}
			return nil
		})
	}
	if len(tfFiles) < 20 {
		t.Fatalf("found only %d .tf files; is the test running from tests/e2e?", len(tfFiles))
	}
	crossCloud := 0
	for _, p := range tfFiles {
		src := readFileString(t, p)
		for _, m := range typeRef.FindAllStringSubmatch(src, -1) {
			if slices.Contains(credentialTypes, m[2]) {
				t.Errorf("%s declares %s %q, which creates or reads a long-lived credential", p, m[1], m[2])
			}
		}
		// The cross-cloud roots and wiring pass names only: no secret-shaped
		// attribute or variable at all.
		if strings.Contains(filepath.ToSlash(p), "deploy/crosscloud/") || strings.HasSuffix(p, "gcp_state.tf") || strings.HasSuffix(p, "azure_state.tf") {
			crossCloud++
			for _, bad := range []string{"client_secret", "private_key", "password", "access_key", "ARM_CLIENT_SECRET", "ARM_ACCESS_KEY", "GOOGLE_CREDENTIALS", "sas_token", "certificate", "listKeys"} {
				if regexp.MustCompile(`(?i)` + regexp.QuoteMeta(bad)).MatchString(stripComments(src)) {
					t.Errorf("%s mentions %q outside comments; cross-cloud access must be federation only", p, bad)
				}
			}
		}
	}
	if crossCloud < 6 {
		t.Errorf("scanned only %d cross-cloud files; the roots or the module wiring moved", crossCloud)
	}

	// The runner's federation code: tokens come from the host's identity, never
	// from a stored secret, and it sets no variable that would carry one.
	for _, p := range []string{"internal/cloud/azure/identity.go", "internal/cloud/gcp/identity.go"} {
		src := stripGoComments(t, readFileString(t, filepath.Join(repoRoot, p)))
		for _, bad := range []string{"ARM_CLIENT_SECRET", "ARM_CLIENT_CERTIFICATE", "ARM_ACCESS_KEY", "ARM_SAS_TOKEN", "client_secret", "private_key", "NewClientSecretCredential", "NewClientCertificateCredential", "WithCredentialsJSON", "WithCredentialsFile", "GOOGLE_CREDENTIALS"} {
			if strings.Contains(src, bad) {
				t.Errorf("%s uses %q; cross-cloud access must be federation only", p, bad)
			}
		}
	}
}

// The base read permissions of the Azure-hosted deployment's GCP plan
// identities are the GCP host's, so both hosts refresh the same resources with
// the same rights, and both lists pass the shared allowlist (the roots check
// that at plan time; modules/read-actions).
func TestCrossCloudBaseReadPermissionsMatchTheGCPHost(t *testing.T) {
	list := func(p, anchor string) []string {
		src := readFileString(t, filepath.Join(repoRoot, p))
		i := strings.Index(src, anchor)
		if i < 0 {
			t.Fatalf("%s: %q not found", p, anchor)
		}
		end := strings.Index(src[i:], "\n  ]")
		var out []string
		for _, m := range regexp.MustCompile(`"([a-zA-Z0-9.]+)"`).FindAllStringSubmatch(src[i:i+end], -1) {
			out = append(out, m[1])
		}
		return out
	}
	gcpHost := list("deploy/gcp/main.tf", "base_read_permissions = [")
	azureHost := list("deploy/crosscloud/azure-host-gcp-state/variables.tf", "default = [")
	if len(gcpHost) < 10 || !slices.Equal(gcpHost, azureHost) {
		t.Errorf("deploy/crosscloud/azure-host-gcp-state base_read_permissions differ from deploy/gcp's:\n gcp host:   %v\n azure host: %v", gcpHost, azureHost)
	}
}

func readFileString(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p) // #nosec G304 -- files of this repository
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// stripComments drops HCL line comments (# and //), so a comment may explain
// what the code does not do.
func stripComments(src string) string {
	var b strings.Builder
	for _, line := range strings.Split(src, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "//") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// stripGoComments returns Go source without its comments, using the Go
// scanner, so "//" inside a string (an https:// URL) does not hide the rest of
// its line, and a /* block */ comment is dropped too. Tokens are joined by
// spaces; string literals keep their quotes and content.
func stripGoComments(t *testing.T, src string) string {
	t.Helper()
	fset := token.NewFileSet()
	file := fset.AddFile("src.go", fset.Base(), len(src))
	var s scanner.Scanner
	var errs scanner.ErrorList
	s.Init(file, []byte(src), func(pos token.Position, msg string) { errs.Add(pos, msg) }, scanner.ScanComments)
	var b strings.Builder
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.COMMENT {
			continue
		}
		if lit == "" {
			lit = tok.String()
		}
		b.WriteString(lit)
		b.WriteByte(' ')
	}
	if errs.Len() > 0 {
		t.Fatalf("scanning Go source: %v", errs.Err())
	}
	return b.String()
}

func TestStripGoComments(t *testing.T) {
	src := "package p\n// ARM_CLIENT_SECRET in a comment\nvar u = \"https://example.invalid\"; var k = \"ARM_CLIENT_SECRET\" // trailing\n/* client_secret */ var x = 1\n"
	got := stripGoComments(t, src)
	if !strings.Contains(got, `"ARM_CLIENT_SECRET"`) || !strings.Contains(got, `"https://example.invalid"`) {
		t.Errorf("code after a URL on the same line was dropped: %s", got)
	}
	if strings.Count(got, "ARM_CLIENT_SECRET") != 1 || strings.Contains(got, "client_secret") || strings.Contains(got, "trailing") {
		t.Errorf("comments kept: %s", got)
	}
}

// secretShaped finds Terraform that sets, declares, or reads a secret-shaped
// value: an attribute such as password or client_secret, a block such as
// password_credential or key, or a reference to an exported key or
// connection string.
var secretShaped = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^\s*(password|admin_password|client_secret|client_certificate|client_certificate_password|certificate|private_key|private_key_pem|access_key|secret_key|sas_token|key_value|secret_data|secret_string|secret_value|value_wo)\s*=`),
	regexp.MustCompile(`(?m)^\s*(password|certificate|key|client_secret|key_credential|password_credential|certificate_credential)\s*\{`),
	regexp.MustCompile(`\.(primary_access_key|secondary_access_key|primary_connection_string|secondary_connection_string|primary_blob_connection_string|private_key|private_key_pem|client_secret|sas)\b`),
	regexp.MustCompile(`(?m)^\s*resource\s+"(random_password|tls_private_key)"`),
}

// The sample estates plant a secret on purpose (constitution VII): a random
// password the conformance suite looks for in output. That is the only
// secret-shaped Terraform allowed in deploy/ and modules/.
var plantedSecretModules = []string{"modules/sample-estate-azure/", "modules/sample-estate-gcp/"}

// No Terraform in deploy/ or modules/ sets, declares, or reads a secret-shaped
// attribute or block, beyond the sample estates' planted secret.
func TestTerraformHasNoSecretShapedAttributes(t *testing.T) {
	var scanned int
	for _, dir := range []string{"deploy", "modules"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == ".terraform" || d.Name() == "tests") {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(p, ".tf") {
				return nil
			}
			scanned++
			rel, _ := filepath.Rel(repoRoot, p)
			rel = filepath.ToSlash(rel)
			src := stripComments(readFileString(t, p))
			for i, re := range secretShaped {
				if i == len(secretShaped)-1 && slices.ContainsFunc(plantedSecretModules, func(m string) bool { return strings.HasPrefix(rel, m) }) {
					continue
				}
				for _, m := range re.FindAllString(src, -1) {
					t.Errorf("%s: %q is secret-shaped; the platform holds no stored secret or key", rel, strings.TrimSpace(m))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scanned < 50 {
		t.Fatalf("scanned only %d .tf files; is the test running from tests/e2e?", scanned)
	}
	// The patterns find what they are meant to.
	for _, bad := range []string{
		"  client_secret = var.x\n", "password_credential {\n", "  key {\n", "x = azurerm_storage_account.s.primary_access_key\n",
		"resource \"tls_private_key\" \"k\" {}\n", "  certificate = file(\"c.pem\")\n",
	} {
		if !slices.ContainsFunc(secretShaped, func(re *regexp.Regexp) bool { return re.MatchString(bad) }) {
			t.Errorf("pattern misses %q", bad)
		}
	}
}

// --- Live ---------------------------------------------------------------------------

type xcConfig struct {
	host, repo, workspace, login, project string
	serviceAccounts, apps, identities     []string
}

func loadXCConfig(t *testing.T) xcConfig {
	t.Helper()
	if os.Getenv("SPECPLAN_E2E_XC") != "1" {
		t.Skip("set SPECPLAN_E2E_XC=1 to plan cross-cloud state on a real deployment")
	}
	split := func(k string) []string {
		var out []string
		for _, s := range strings.Split(os.Getenv(k), ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	c := xcConfig{
		host:            os.Getenv("SPECPLAN_E2E_XC_HOST"),
		repo:            os.Getenv("SPECPLAN_E2E_XC_REPO"),
		workspace:       os.Getenv("SPECPLAN_E2E_XC_WORKSPACE"),
		login:           os.Getenv("SPECPLAN_E2E_XC_LOGIN"),
		project:         os.Getenv("SPECPLAN_E2E_XC_GCP_PROJECT"),
		serviceAccounts: split("SPECPLAN_E2E_XC_GCP_SERVICE_ACCOUNTS"),
		apps:            split("SPECPLAN_E2E_XC_AZURE_APPS"),
		identities:      split("SPECPLAN_E2E_XC_AZURE_IDENTITIES"),
	}
	if c.host != "azure" && c.host != "gcp" {
		t.Fatal("SPECPLAN_E2E_XC_HOST must be azure or gcp")
	}
	for k, v := range map[string]string{"SPECPLAN_E2E_XC_REPO": c.repo, "SPECPLAN_E2E_XC_WORKSPACE": c.workspace, "SPECPLAN_E2E_XC_LOGIN": c.login} {
		if v == "" {
			t.Fatalf("%s must be set", k)
		}
	}
	// The GCP host signs in with gcloud; the Azure host's checks use a token.
	if c.host == "azure" && os.Getenv("IAC_TOKEN") == "" {
		t.Fatal("IAC_TOKEN must be set on the Azure host")
	}
	if c.host == "azure" && (c.project == "" || len(c.serviceAccounts) == 0 || len(c.apps) == 0) {
		t.Fatal("on the Azure host, SPECPLAN_E2E_XC_GCP_PROJECT, SPECPLAN_E2E_XC_GCP_SERVICE_ACCOUNTS, and SPECPLAN_E2E_XC_AZURE_APPS must be set")
	}
	if c.host == "gcp" && len(c.identities) == 0 {
		t.Fatal("on the GCP host, SPECPLAN_E2E_XC_AZURE_IDENTITIES must be set")
	}
	return c
}

// Scenarios 1 to 3 on a real deployment: the mixed repository planned in one
// request, the other cloud's unit read from its real state through federation,
// and no long-lived credential for the other cloud anywhere.
func TestCrossCloudLive(t *testing.T) {
	c := loadXCConfig(t)
	testtools.Require(t, "go")
	dir := t.TempDir()
	iac := filepath.Join(dir, "iac")
	mustRun(t, repoRoot, nil, "go", "build", "-o", iac, "./cmd/iac")
	conf := filepath.Join(dir, "iac.toml")
	writeFile(t, conf, "")
	env := []string{"IAC_CONFIG=" + conf}
	if c.host == "azure" {
		// IAC_TOKEN is the credential. `iac login` would start an interactive
		// sign-in in the machine's browser, so write the settings it would save,
		// as the conformance suite does: the API, the host, and the catalog.
		writeAzureCLIConfig(t, conf, c.login)
	} else if out, err := run(c.repo, env, iac, "login", "--from", c.login); err != nil {
		t.Fatalf("iac login: %v\n%s", err, tail(out))
	}

	start := time.Now()
	out, err := run(c.repo, env, iac, "plan", "--all", "live", "--workspace", c.workspace)
	code := exitCode(err)
	t.Logf("plan --all: exit %d in %s", code, time.Since(start).Round(time.Second))
	if code != cli.ExitNoChanges && code != cli.ExitChanges {
		t.Fatalf("plan --all: exit %d\n%s", code, tail(out))
	}
	for _, u := range []string{"live/azure-state", "live/gcp-state"} {
		if !strings.Contains(out, "=== plan: "+u+" ===") {
			t.Errorf("the combined result lacks %s", u)
		}
	}
	// Each unit's marker is recorded only in its state: "No changes" for it
	// means the state was read in its own cloud.
	if strings.Contains(out, "terraform_data.marker will be created") {
		t.Errorf("a unit was planned without its state:\n%s", tail(out))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	switch c.host {
	case "azure":
		checkNoGCPKeys(ctx, t, c)
		checkNoAzureAppSecrets(ctx, t, c.apps)
	case "gcp":
		checkAzureIdentitiesFederatedOnly(ctx, t, c.identities)
	}
}

// writeAzureCLIConfig writes the CLI settings `iac login --from` would save
// from a login_config file (api_url, host, and the catalog for the local source
// check), without signing in.
func writeAzureCLIConfig(t *testing.T, conf, login string) {
	t.Helper()
	var lc struct {
		APIURL  string          `json:"api_url"`
		Host    string          `json:"host"`
		Catalog json.RawMessage `json:"catalog"`
	}
	mustJSON(t, readFileString(t, login), &lc)
	if lc.APIURL == "" || lc.Host != "azure" || len(lc.Catalog) == 0 {
		t.Fatalf("%s is not an Azure deployment's login_config", login)
	}
	catalog := filepath.Join(filepath.Dir(conf), "catalog.json")
	writeFile(t, catalog, string(lc.Catalog))
	writeFile(t, conf, fmt.Sprintf("api_url = %q\nhost = %q\ncatalog_file = %q\n", lc.APIURL, lc.Host, catalog))
}

// checkNoGCPKeys: no user-managed key on any GCP plan identity, and no HMAC key
// in the project.
func checkNoGCPKeys(ctx context.Context, t *testing.T, c xcConfig) {
	t.Helper()
	for _, sa := range c.serviceAccounts {
		out := mustRunCtx(ctx, t, "gcloud", "iam", "service-accounts", "keys", "list", "--iam-account", sa, "--managed-by", "user", "--project", c.project, "--format", "json")
		var keys []any
		mustJSON(t, out, &keys)
		if len(keys) != 0 {
			t.Errorf("%s has %d user-managed keys", sa, len(keys))
		}
	}
	out := mustRunCtx(ctx, t, "gcloud", "storage", "hmac", "list", "--project", c.project, "--format", "json")
	var hmac []struct {
		State string `json:"state"`
	}
	if strings.TrimSpace(out) != "" {
		mustJSON(t, out, &hmac)
	}
	for _, k := range hmac {
		if k.State != "DELETED" {
			t.Errorf("the project has an HMAC key in state %s", k.State)
		}
	}
}

// checkNoAzureAppSecrets: no password or certificate on any of the deployment's
// Entra applications, the cross-cloud audience included.
func checkNoAzureAppSecrets(ctx context.Context, t *testing.T, apps []string) {
	t.Helper()
	for _, id := range apps {
		out := mustRunCtx(ctx, t, "az", "ad", "app", "show", "--id", id, "--query", "{p: passwordCredentials, k: keyCredentials}", "-o", "json")
		var creds struct {
			P []any `json:"p"`
			K []any `json:"k"`
		}
		mustJSON(t, out, &creds)
		if len(creds.P) != 0 || len(creds.K) != 0 {
			t.Errorf("application %s has %d passwords and %d certificates", id, len(creds.P), len(creds.K))
		}
	}
}

// checkAzureIdentitiesFederatedOnly: each Azure plan identity of a GCP-hosted
// deployment trusts exactly one Google subject with Entra's exchange audience.
// A managed identity has no secret to list.
func checkAzureIdentitiesFederatedOnly(ctx context.Context, t *testing.T, identities []string) {
	t.Helper()
	for _, id := range identities {
		parts := strings.Split(strings.Trim(id, "/"), "/")
		if len(parts) != 8 {
			t.Fatalf("not a managed identity resource ID: %s", id)
		}
		out := mustRunCtx(ctx, t, "az", "identity", "federated-credential", "list", "--identity-name", parts[7], "--resource-group", parts[3], "--subscription", parts[1], "-o", "json")
		var fics []struct {
			Issuer    string   `json:"issuer"`
			Subject   string   `json:"subject"`
			Audiences []string `json:"audiences"`
		}
		mustJSON(t, out, &fics)
		if len(fics) != 1 || fics[0].Issuer != "https://accounts.google.com" || !regexp.MustCompile(`^[0-9]{10,30}$`).MatchString(fics[0].Subject) || !slices.Equal(fics[0].Audiences, []string{"api://AzureADTokenExchange"}) {
			b, _ := json.Marshal(fics)
			t.Errorf("%s: federated credentials %s, want one Google subject with api://AzureADTokenExchange", parts[7], b)
		}
	}
}

// mustRunCtx runs a command under ctx: it is killed when ctx ends, and the
// test fails with its output.
func mustRunCtx(ctx context.Context, t *testing.T, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed tools and arguments chosen by the test
	cmd.Env = os.Environ()
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v (context: %v)\n%s", name, strings.Join(args, " "), err, ctx.Err(), tail(b.String()))
	}
	return b.String()
}
