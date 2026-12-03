package runner

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
)

// scannerOnly is a secret only a secret scanner can find: nothing loads it, so
// exact-value scrubbing never learns it. patternScanner plays gitleaks for it.
// #nosec G101 -- a fake key planted on purpose
const scannerOnly = "AKIAZZZZEXAMPLE98765"

// patternScanner reports every match of an AWS-access-key-shaped pattern, as
// gitleaks' default rules do.
type patternScanner struct{}

var accessKeyPattern = regexp.MustCompile(`AKIA[0-9A-Z]{16}`)

func (patternScanner) Scan(_ context.Context, docs []string) ([]string, error) {
	var out []string
	for _, d := range docs {
		out = append(out, accessKeyPattern.FindAllString(d, -1)...)
	}
	return out, nil
}

// assertAbsent fails if any chunk, in any field, contains one of the strings.
func assertAbsent(t *testing.T, chunks []model.OutputChunk, what ...string) {
	t.Helper()
	if len(chunks) == 0 {
		t.Fatal("no chunks")
	}
	for _, c := range chunks {
		b, _ := json.Marshal(c)
		for _, w := range what {
			if strings.Contains(string(b), w) {
				t.Errorf("chunk %d (%s) contains %q: %s", c.Index, c.Kind, w, b)
			}
		}
	}
}

func TestForbiddenCredential(t *testing.T) {
	refused := []string{
		// Everything Forbidden refuses.
		"TF_CLI_ARGS", "TG_TF_PATH", "HOME", "HTTPS_PROXY",
		// Stored cloud keys and cloud auth redirection, in either cloud.
		"ARM_CLIENT_SECRET", "ARM_ACCESS_KEY", "ARM_SAS_TOKEN", "ARM_CLIENT_CERTIFICATE", "ARM_USE_MSI", "ARM_MSI_ENDPOINT",
		"ARM_OIDC_TOKEN", "AZURE_CLIENT_SECRET", "MSI_ENDPOINT", "IDENTITY_ENDPOINT", "IDENTITY_HEADER", "IMDS_ENDPOINT",
		"GOOGLE_CREDENTIALS", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT",
		"GCLOUD_KEYFILE_JSON", "CLOUDSDK_AUTH_ACCESS_TOKEN", "GCE_METADATA_HOST",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"ACTIONS_ID_TOKEN_REQUEST_URL", "ACTIONS_ID_TOKEN_REQUEST_TOKEN", "SYSTEM_OIDCREQUESTURI", "SYSTEM_ACCESSTOKEN",
		// Case is ignored.
		"arm_client_secret", "Google_Credentials",
	}
	for _, n := range refused {
		if !ForbiddenCredential(n) {
			t.Errorf("%q allowed as a third-party credential", n)
		}
	}
	for _, n := range []string{"TF_VAR_api_key", "MONGODB_ATLAS_PUBLIC_KEY", "DATADOG_API_KEY", "GITHUB_TOKEN", "TF_VAR_arm_like_name"} {
		if ForbiddenCredential(n) {
			t.Errorf("%q refused as a third-party credential", n)
		}
	}
	// The cloud preparation itself still sets these; only Forbidden applies to it.
	for _, n := range []string{"ARM_CLIENT_ID", "ARM_USE_OIDC", "GOOGLE_APPLICATION_CREDENTIALS", "IDENTITY_ENDPOINT"} {
		if Forbidden(n) {
			t.Errorf("%q is forbidden for the cloud preparation", n)
		}
	}
}

func TestLoadSettingsRefusesCloudAuthCredentials(t *testing.T) {
	for _, n := range []string{"ARM_CLIENT_SECRET", "GOOGLE_CREDENTIALS", "AWS_SECRET_ACCESS_KEY", "IDENTITY_ENDPOINT"} {
		_, err := LoadSettings(envOf(map[string]string{
			"SPECPLAN_STATE_LOCATIONS":         `[{"cloud":"gcp","backend":"gcs","bucket":"b","prefix":"p/","workspace":"ws-one"}]`,
			"SPECPLAN_THIRD_PARTY_CREDENTIALS": `{"` + n + `":"stored-cloud-key"}`,
		}))
		if err == nil {
			t.Errorf("%s accepted as a third-party credential", n)
			continue
		}
		if !strings.Contains(err.Error(), n) || strings.Contains(err.Error(), "stored-cloud-key") {
			t.Errorf("%s: the error must name the variable and not the secret name: %v", n, err)
		}
	}
}

// A third-party credential that would hand the tools a stored cloud key or
// redirect cloud authentication fails the run before any secret is loaded or any
// plan runs. The denial names the variable, never the value. It holds whether or
// not the cloud preparation sets the same variable.
func TestCredentialMappingRefusesCloudAuthVariables(t *testing.T) {
	for _, name := range []string{"ARM_CLIENT_SECRET", "ARM_ACCESS_KEY", "GOOGLE_CREDENTIALS", "AWS_SECRET_ACCESS_KEY",
		"CLOUDSDK_AUTH_ACCESS_TOKEN", "GCE_METADATA_HOST", "IDENTITY_ENDPOINT"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			// The fixture's db-password secret holds the planted value.
			f.cfg.Credentials[name] = "db-password"
			delete(f.cfg.Credentials, "TF_VAR_db_password")
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusFailed {
				t.Fatalf("outcome = %+v, want failed", got)
			}
			for _, c := range f.proc.commands() {
				// The static tier (static.go) runs before any credential is
				// loaded, with none in its environment.
				if isStatic(c) {
					if envValue(c.Env, name) != "" {
						t.Fatalf("the static tier's %s had %s set", sub(c), name)
					}
					continue
				}
				if sub(c) == "init" || sub(c) == "plan" {
					t.Fatalf("%s ran although the credential mapping is refused", sub(c))
				}
			}
			notes := f.chunksOf(model.ChunkPlanText)
			if len(notes) != 1 || !strings.Contains(notes[0].Body, name) {
				t.Fatalf("the note must name the variable: %+v", notes)
			}
			assertNoSecretInChunks(t, f.chunks(), planted)
		})
	}
}

// prepIdentity is a cross-cloud identity: it sets the ARM_* federation
// variables and GOOGLE_APPLICATION_CREDENTIALS, as PrepareAzure and PrepareGCP
// do on the two hosts.
type prepIdentity struct{ iface.RunnerIdentity }

func (prepIdentity) PrepareAzure(_ context.Context, dir string) (map[string]string, error) {
	return map[string]string{
		"ARM_USE_OIDC": "true", "ARM_OIDC_TOKEN_FILE_PATH": filepath.Join(dir, "token"),
		"ARM_CLIENT_ID": "00000000-0000-0000-0000-000000000001", "ARM_TENANT_ID": "00000000-0000-0000-0000-000000000002",
	}, nil
}

func (prepIdentity) PrepareGCP(_ context.Context, dir string) (map[string]string, error) {
	return map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": filepath.Join(dir, "credentials.json")}, nil
}

// The runner's own cloud preparation keeps setting cloud authentication
// variables, alongside ordinary third-party credentials.
func TestCloudPreparationStillSetsCloudAuth(t *testing.T) {
	f := newFixture(t)
	f.identity = prepIdentity{memory.NewRunnerIdentity(testRef)}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v", got)
	}
	planned := false
	for _, c := range f.proc.commands() {
		if sub(c) != "plan" {
			continue
		}
		planned = true
		env := strings.Join(c.Env, "\n")
		for _, want := range []string{"ARM_USE_OIDC=true", "ARM_CLIENT_ID=", "GOOGLE_APPLICATION_CREDENTIALS=", "TF_VAR_api_token="} {
			if !strings.Contains(env, want) {
				t.Errorf("plan environment lacks %s", want)
			}
		}
	}
	if !planned {
		t.Fatal("no plan ran")
	}
}

// A discovered unit (found by `all` under a scope) whose state location can't be
// determined still fails the run closed, but neither it nor any other unit of
// another workspace is named, and the render error is not quoted: the units may
// belong to other workspaces.
func TestDiscoveredUnitLocationErrorNamesNothing(t *testing.T) {
	const (
		resolvable   = "teams/ledger-reconciler"
		unresolvable = "teams/payroll-exporter"
		renderErr    = "sentinel-render-error-text"
	)
	f := newFixture(t)
	f.scanner = patternScanner{}
	f.req.All, f.req.Scope = true, "."
	f.locator.units = []locate.Unit{{Dir: "app", Terragrunt: true}, {Dir: resolvable, Terragrunt: true}, {Dir: unresolvable, Terragrunt: true}}
	f.locator.refs = map[string]model.StateRef{resolvable: {Backend: model.BackendGCS, Bucket: "example-state", Key: "other-team/ledger"}}
	f.locator.refErrs = map[string]error{unresolvable: errors.New(renderErr + ": " + scannerOnly)}
	f.bundle[resolvable+"/terragrunt.hcl"] = "remote_state {}\n"
	f.bundle[unresolvable+"/terragrunt.hcl"] = "remote_state {}\n"
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusDenied || got.Denial == nil || got.Denial.Check != string(apierr.CheckLocationRule) {
		t.Fatalf("outcome = %+v, want denied location_rule", got)
	}
	assertAbsent(t, f.chunks(), resolvable, unresolvable, "ledger", "payroll", renderErr, scannerOnly)
	for _, c := range f.proc.commands() {
		if sub(c) == "plan" {
			t.Fatal("a unit was planned although a discovered unit's location is unknown")
		}
	}
}

// A unit the caller named may be named in the denial, and the error is quoted,
// but only after the full redactor ran: a secret only the scanner recognises
// never reaches a chunk (FR-018).
func TestNamedUnitLocationErrorIsRedacted(t *testing.T) {
	f := newFixture(t)
	f.scanner = patternScanner{}
	f.req.Units = []string{"app"}
	f.locator.refErr = errors.New("render failed: aws_access_key_id = " + scannerOnly)
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusDenied || got.Denial == nil {
		t.Fatalf("outcome = %+v", got)
	}
	if !strings.Contains(got.Denial.Message, `"app"`) || !strings.Contains(got.Denial.Message, redact.Placeholder) {
		t.Errorf("denial = %q, want the unit named and the secret redacted", got.Denial.Message)
	}
	assertAbsent(t, f.chunks(), scannerOnly)
}

// A denial that fails to redact is withheld, never written unredacted.
func TestDenialWithheldWhenRedactionFails(t *testing.T) {
	f := newFixture(t)
	f.scanner = failingScanner{}
	f.req.Units = []string{"app"}
	f.locator.refErr = errors.New("render failed: " + scannerOnly)
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Denial == nil || got.Denial.Message != withheldText {
		t.Fatalf("denial = %+v, want it withheld", got.Denial)
	}
	assertAbsent(t, f.chunks(), scannerOnly, "render failed")
}

// Notes pass the full redactor too, and are withheld if it fails.
func TestNotesAreRedacted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		scanner redact.Scanner
		want    string
	}{
		{"scanned", patternScanner{}, "could not be prepared: token " + redact.Placeholder},
		{"scan fails", failingScanner{}, withheldText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blobs := memory.NewBlobStore()
			scrub := redact.NewScrubber()
			p := &pipeline{
				deps:    Deps{Scanner: tc.scanner},
				scanner: tc.scanner,
				log:     slog.New(slog.DiscardHandler),
				scrub:   scrub,
				chunks:  &chunkWriter{blobs: blobs, workspace: testWS, runID: testRunID, scrub: scrub},
			}
			p.writeNote(context.Background(), "could not be prepared: token "+scannerOnly)
			f := &fixture{t: t, blobs: blobs}
			cs := f.chunks()
			if len(cs) != 1 || cs[0].Body != tc.want {
				t.Fatalf("chunks = %+v, want one note %q", cs, tc.want)
			}
		})
	}
}

// Progress chunks are written as the plan runs and are not scanned, so a
// for_each key, which can be any computed string, never reaches one.
func TestProgressDropsForEachKeys(t *testing.T) {
	f := newFixture(t)
	f.proc.planEvents = `{"type":"planned_change","change":{"resource":{"addr":"module.db[\"` + scannerOnly + `\"].terraform_data.x[\"` + planted + `\"]"},"action":"create"}}
{"type":"resource_drift","change":{"resource":{"addr":"terraform_data.y[\"` + scannerOnly + `\"]"},"action":"update"}}
{"type":"planned_change","change":{"resource":{"addr":"terraform_data.z[3]"},"action":"create"}}
`
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	var addrs []string
	for _, c := range f.chunksOf(model.ChunkProgress) {
		var p Progress
		if err := json.Unmarshal([]byte(c.Body), &p); err != nil {
			t.Fatal(err)
		}
		if p.Address != "" {
			addrs = append(addrs, p.Address)
		}
	}
	want := []string{`module.db["…"].terraform_data.x["…"]`, `terraform_data.y["…"]`, `terraform_data.z[3]`}
	if strings.Join(addrs, " ") != strings.Join(want, " ") {
		t.Errorf("progress addresses = %q, want %q", addrs, want)
	}
	assertAbsent(t, f.chunksOf(model.ChunkProgress), scannerOnly, planted)
}

func TestProgressAddress(t *testing.T) {
	// #nosec G101 -- resource addresses, not credentials
	for in, want := range map[string]string{
		"a.b":                    "a.b",
		"a.b[0]":                 "a.b[0]",
		`a.b["k"]`:               `a.b["…"]`,
		`a.b["k\"]x"]`:           `a.b["…"]`,
		`module.m["x"].a.b["y"]`: `module.m["…"].a.b["…"]`,
		`a.b["unterminated`:      `a.b["…"]`,
		`a.b["k"`:                `a.b["…"]`,
		`a.b["k"]["two keys"]x`:  `a.b["…"]["…"]x`,
	} {
		if got := progressAddress(in); got != want {
			t.Errorf("progressAddress(%q) = %q, want %q", in, got, want)
		}
	}
}

// A location prefix that doesn't end in "/" covers more than its folder
// ("payments-dev" covers "payments-dev-other/..."), so the runner refuses a
// configuration with one and writes nothing.
func TestRunnerRefusesPrefixWithoutTrailingSlash(t *testing.T) {
	f := newFixture(t)
	f.cfg.Locations = []model.StateLocation{{Cloud: model.CloudGCP, Backend: model.BackendGCS, Bucket: "example-state", Prefix: "payments-dev", Workspace: testWS}}
	if _, err := f.run(); err == nil {
		t.Fatal("a runner configured with a prefix that doesn't end in / ran")
	}
	if n := f.proc.count(); n != 0 {
		t.Fatalf("%d processes ran", n)
	}
}

// The runner refuses to start as root without a tool user; with one, or as an
// ordinary user (the dev harness), it starts.
func TestCheckPrivileges(t *testing.T) {
	tool := &ToolUser{UID: 10001, GID: 10001}
	for _, tc := range []struct {
		euid int
		user *ToolUser
		ok   bool
	}{
		{0, nil, false},
		{0, tool, true},
		{1000, nil, true},
		{1000, tool, true},
	} {
		err := Settings{ToolUser: tc.user}.CheckPrivileges(tc.euid)
		if (err == nil) != tc.ok {
			t.Errorf("euid %d, tool user %v: err = %v, want ok=%v", tc.euid, tc.user != nil, err, tc.ok)
		}
	}
}
