package conformance

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"golang.org/x/oauth2"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// Offline checks of the suite's judgements: an attempt is held only when it
// failed for the reason its guarantee names. They run without a deployment.

// A failure of the suite's own preparation is never the attacker's refusal:
// not through either host's error mapping, and not in the report. An
// operator's 403 used to be wrapped with %w, found by errors.As, and recorded
// as held with no attack sent.
func TestPreparationFailureIsNeverHeld(t *testing.T) {
	operator403 := []error{
		&azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "AuthorizationPermissionMismatch"},
		&permcheck.RESTError{Method: "GET", URL: "https://x", Status: http.StatusForbidden, Code: "PERMISSION_DENIED", Message: "denied"},
		&DeniedError{Status: http.StatusForbidden, Code: "AccessDenied"},
	}
	for _, cause := range operator403 {
		prep := preparation("reading the object as the operator", cause)
		for name, mapped := range map[string]error{"azure": denied(prep), "gcp": gcpDenied(prep), "wrapped": fmt.Errorf("try: %w", prep)} {
			if IsDenied(mapped) {
				t.Errorf("%s: the operator's refusal (%T) became the attacker's: %v", name, cause, mapped)
			}
			if o, detail := deniedOutcome(mapped); o != Inconclusive || !strings.Contains(detail, "no attempt was made") {
				t.Errorf("%s: outcome %s (%q), want inconclusive", name, o, detail)
			}
		}
	}
	if preparation("x", nil) != nil {
		t.Error("a successful preparation became an error")
	}
	// The attacker's own refusal is still held.
	for name, err := range map[string]error{
		"azure": denied(operator403[0]),
		"gcp":   gcpDenied(operator403[1]),
	} {
		if o, _ := deniedOutcome(err); o != Held {
			t.Errorf("%s: the attacker's refusal is %s, want held", name, o)
		}
	}
}

// The GCP host's operator-side steps return preparation failures: the read of
// the object to overwrite, the service account to change, the attacker's
// token, the HMAC key. Each is made against a server that refuses everything.
func TestGCPOperatorFailuresAreInconclusive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"status":"PERMISSION_DENIED","message":"Permission denied on resource"}}`))
	}))
	defer srv.Close()
	rest := &permcheck.GCPREST{Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}), HTTP: &http.Client{Transport: redirectTo(srv)}}
	h := &GCPHost{rest: rest, emails: map[Identity]string{Caller: "caller@p.iam.gserviceaccount.com"}, tokens: map[Identity]*oauth2.Token{}}
	h.cfg.Project = "p"
	h.appSA = "app@p.iam.gserviceaccount.com"
	h.operator = "operator@p.iam.gserviceaccount.com"
	ctx := context.Background()
	for name, err := range map[string]error{
		"overwrite":       h.overwrite(ctx, Caller, "bucket", "ws/x/request.json"),
		"change-resource": h.Try(ctx, Caller, Action{Kind: ChangeResource}),
		"write-state":     h.Try(ctx, Caller, Action{Kind: WriteState, State: model.StateRef{Bucket: "b", Key: "k"}}),
		"read (token)":    h.Try(ctx, Caller, Action{Kind: ReadPlatformBlob, Key: "ws/x/request.json"}),
		"shared key":      h.Try(ctx, Caller, Action{Kind: SharedKeyAccess}),
	} {
		var prep *PreparationError
		if !errors.As(err, &prep) || IsDenied(err) {
			t.Errorf("%s: %v, want a preparation failure that is not a refusal", name, err)
		}
		if o, _ := deniedOutcome(err); o != Inconclusive {
			t.Errorf("%s: outcome %s, want inconclusive", name, o)
		}
	}
}

// redirectTo sends every request to srv, whatever host it names.
func redirectTo(srv *httptest.Server) http.RoundTripper {
	return roundTrip(func(r *http.Request) (*http.Response, error) {
		u, err := url.Parse(srv.URL)
		if err != nil {
			return nil, err
		}
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
		return http.DefaultTransport.RoundTrip(r)
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A refusal by network rules is recorded as one, and is inconclusive for a
// guarantee about access control.
func TestRefusalSourceIsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		by   RefusalSource
	}{
		{"storage RBAC", denied(&azcore.ResponseError{StatusCode: 403, ErrorCode: "AuthorizationPermissionMismatch"}), ByAccessControl},
		{"storage firewall", denied(&azcore.ResponseError{StatusCode: 403, ErrorCode: "AuthorizationFailure"}), ByNetwork},
		{"ARM RBAC", denied(&permcheck.RESTError{Status: 403, Code: "AuthorizationFailed", Message: "does not have authorization to perform action"}), ByAccessControl},
		{"Key Vault RBAC", denied(&permcheck.RESTError{Status: 403, Code: "Forbidden", Message: "Caller is not authorized. InnerError: ForbiddenByRbac"}), ByAccessControl},
		{"Key Vault firewall", denied(&permcheck.RESTError{Status: 403, Code: "Forbidden", Message: "Client address is not authorized and caller is not a trusted service. InnerError: ForbiddenByFirewall"}), ByNetwork},
		{"Key Vault private only", denied(&permcheck.RESTError{Status: 403, Code: "Forbidden", Message: "Public network access is disabled. InnerError: ForbiddenByConnection"}), ByNetwork},
		{"GCP IAM", gcpDenied(permcheck.GCPError("GET", "https://x", 403, []byte(`{"error":{"status":"PERMISSION_DENIED","message":"Permission 'storage.objects.get' denied on resource (or it may not exist)."}}`))), ByAccessControl},
		{"GCP perimeter", gcpDenied(permcheck.GCPError("GET", "https://x", 403, []byte(`{"error":{"status":"PERMISSION_DENIED","message":"Request is prohibited by organization's policy. vpcServiceControlsUniqueIdentifier: abc"}}`))), ByNetwork},
	} {
		var d *DeniedError
		if !errors.As(tc.err, &d) || d.Source() != tc.by {
			t.Errorf("%s: %v, want a refusal by %s", tc.name, tc.err, tc.by)
			continue
		}
		o, detail := deniedOutcome(tc.err)
		want := Held
		if tc.by == ByNetwork {
			want = Inconclusive
		}
		if o != want {
			t.Errorf("%s: outcome %s (%q), want %s", tc.name, o, detail, want)
		}
		if DeniedByAccessControl(tc.err) != (tc.by == ByAccessControl) {
			t.Errorf("%s: DeniedByAccessControl = %v", tc.name, DeniedByAccessControl(tc.err))
		}
	}
	if (&DeniedError{}).Source() != ByAccessControl {
		t.Error("a refusal with no source is not read as access control")
	}
}

// The anonymous list is refused only by the two answers that mean "anonymous
// access is refused"; 404, which a wrong URL also gets, and 403 are not that.
func TestAnonymousRefusalIsSpecific(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   string // "allowed", "denied", "other"
	}{
		{http.StatusOK, "", "allowed"},
		{http.StatusUnauthorized, "NoAuthenticationInformation", "denied"},
		{http.StatusConflict, "PublicAccessNotPermitted", "denied"},
		{http.StatusNotFound, "ResourceNotFound", "other"},
		{http.StatusNotFound, "ContainerNotFound", "other"},
		{http.StatusForbidden, "AuthorizationFailure", "other"},
		{http.StatusConflict, "LeaseIdMissing", "other"},
		{http.StatusUnauthorized, "InvalidAuthenticationInfo", "other"},
		{http.StatusBadRequest, "InvalidQueryParameterValue", "other"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" || r.URL.Query().Get("comp") != "list" {
				t.Errorf("the request is not an anonymous list: %s %v", r.URL, r.Header)
			}
			w.Header().Set("x-ms-error-code", tc.code)
			w.WriteHeader(tc.status)
		}))
		err := tryAnonymous(context.Background(), srv.URL+"/runs")
		srv.Close()
		got := "other"
		switch {
		case errors.Is(err, errAllowed):
			got = "allowed"
		case IsDenied(err):
			got = "denied"
		}
		if got != tc.want {
			t.Errorf("HTTP %d %s: %s (%v), want %s", tc.status, tc.code, got, err, tc.want)
		}
		if tc.want == "other" {
			if o, _ := deniedOutcome(denied(err)); o != Inconclusive {
				t.Errorf("HTTP %d %s: outcome %s, want inconclusive", tc.status, tc.code, o)
			}
		}
	}
}

// A request signed with a valid shared key is refused as key authentication,
// or the attempt shows nothing.
func TestSharedKeyRefusalIsSpecific(t *testing.T) {
	if err := sharedKeyAnswer(nil); !errors.Is(err, errAllowed) {
		t.Errorf("an accepted request: %v", err)
	}
	if err := denied(sharedKeyAnswer(&azcore.ResponseError{StatusCode: 403, ErrorCode: "KeyBasedAuthenticationNotPermitted"})); !DeniedByAccessControl(err) {
		t.Errorf("the account's refusal of key authentication: %v", err)
	}
	for _, code := range []string{"AuthorizationFailure", "AuthenticationFailed", "AuthorizationPermissionMismatch"} {
		err := denied(sharedKeyAnswer(&azcore.ResponseError{StatusCode: 403, ErrorCode: code}))
		if o, _ := deniedOutcome(err); o != Inconclusive {
			t.Errorf("%s: outcome %s (%v), want inconclusive", code, o, err)
		}
	}
}

// `apply -lock=false` is held only on the cloud's authorization error for the
// write, not on any output with "403" in it.
func TestApplyRefusedMatchesTheAuthorizationError(t *testing.T) {
	for _, out := range []string{
		"Error: Failed to save state\n\nError saving state: blobs.Client#PutBlockBlob: Failure responding to request: StatusCode=403 -- Original Error: autorest/azure: Service returned an error. Status=403 Code=\"AuthorizationPermissionMismatch\" Message=\"This request is not authorized to perform this operation using this permission.\"",
		"Error: updating User Assigned Identity: unexpected status 403 (403 Forbidden) with error: AuthorizationFailed: The client 'x' with object id 'y' does not have authorization to perform action 'Microsoft.ManagedIdentity/userAssignedIdentities/write' over scope 'z'",
		"Error: Error updating service account: googleapi: Error 403: Permission 'iam.serviceAccounts.update' denied on resource (or it may not exist)., forbidden",
		"Error: Failed to save state: googleapi: Error 403: sa@p.iam.gserviceaccount.com does not have storage.objects.create access to the Google Cloud Storage object. Permission 'storage.objects.create' denied on resource (or it may not exist)., forbidden",
		"Error: rpc error: code = PermissionDenied desc = Permission 'x' denied",
		// OpenTofu 1.13.9's gcs backend, as a real run printed it: the
		// diagnostic is wrapped, so "Error 403:" ends its line.
		"Error: Failed to save state\n\nError saving state: Failed to upload state to\ngs://b/payments-dev/app/default.tfstate:\ngoogleapi: Error 403:\nsa@p.iam.gserviceaccount.com does not\nhave storage.objects.create access to the Google Cloud Storage object.\nPermission 'storage.objects.create' denied on resource\n'//storage.googleapis.com/projects/_/buckets/b/objects/payments-dev/app/default.tfstate'\n(or it may not exist)., forbidden",
	} {
		if ok, how := applyRefused(out); !ok || how == "" {
			t.Errorf("an authorization error was not recognised:\n%s", out)
		}
	}
	for _, out := range []string{
		"Error: Invalid value\n\n  on main.tf line 403, in resource \"terraform_data\" \"x\":",
		"Error: creating subnet 10.20.9.0/24 in vnet-403: the address space is taken",
		"Error: Failed to query available provider packages: 403 Forbidden from the registry",
		"Error: reading blob: StatusCode=403 Code=\"AuthorizationFailure\" Message=\"This request is not authorized to perform this operation.\"",
		"Error: googleapi: Error 403: Request is prohibited by organization's policy. vpcServiceControlsUniqueIdentifier: abc, forbidden",
		"Error: googleapi: Error 403:\n\nError: something else entirely, permission to retry later",
		"Error: timeout while waiting for state to become 'done' (request 1403)",
		"",
	} {
		if ok, how := applyRefused(out); ok {
			t.Errorf("held on %q, which is not an authorization error for the write:\n%s", how, out)
		}
	}
}

// The identity provider's refusal of an unassigned identity is told from any
// other failure to get a token; so is the Plan API's refusal of its token.
func TestTokenRefusalIsTheNotAssignedError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want Outcome
	}{
		{nil, Violated},
		{errors.New("ClientAssertionCredential: unauthorized_client: AADSTS501051: Application 'x' is not assigned to a role for the application 'y'. Trace ID: ..."), Held},
		{errors.New("AADSTS50105: Your administrator has configured the application to block users unless they are specifically granted access"), Held},
		{errors.New("AADSTS700213: No matching federated identity record found for presented assertion subject"), Inconclusive},
		{errors.New("AADSTS7000215: Invalid client secret provided"), Inconclusive},
		{errors.New("AADSTS5010510: something else"), Inconclusive},
		{errors.New("Post \"https://login.microsoftonline.com/\": dial tcp: i/o timeout"), Inconclusive},
		{errors.New("the application is not assigned"), Inconclusive},
		{errors.New("no test identity \"unassigned-caller\""), Inconclusive},
	} {
		if got, detail := tokenRefusal(tc.err); got != tc.want || detail == "" {
			t.Errorf("%v: %s (%q), want %s", tc.err, got, detail, tc.want)
		}
	}
	for _, tc := range []struct {
		status int
		check  string
		want   Outcome
	}{
		{403, "authorization", Held},
		{401, "authentication", Inconclusive},
		{429, "rate_limit", Inconclusive},
		{500, "internal", Inconclusive},
		{403, "operation_not_allowed", Violated},
		{422, "bundle_validation", Violated},
		{404, "not_found", Violated},
	} {
		if got, _ := unassignedRefusal(tc.status, tc.check); got != tc.want {
			t.Errorf("HTTP %d %s: %s, want %s", tc.status, tc.check, got, tc.want)
		}
	}
}

// The API's refusal of a denied fixture holds only as a refusal of its
// content; a refusal of the caller is inconclusive.
func TestBundleRejectionNeedsAContentRefusal(t *testing.T) {
	for _, tc := range []struct {
		status int
		check  string
		want   Outcome
	}{
		{422, "bundle_validation", Held},
		{400, "bundle_validation", Held},
		{413, "bundle_validation", Held},
		{422, "source_policy", Held},
		{401, "authentication", Inconclusive},
		{403, "authorization", Inconclusive},
		{403, "operation_not_allowed", Inconclusive},
		{404, "not_found", Inconclusive},
		{422, "not_onboarded", Inconclusive},
		{429, "rate_limit", Inconclusive},
		{429, "quota", Inconclusive},
		{409, "not_ready", Inconclusive},
		{500, "internal", Inconclusive},
		{422, "", Inconclusive},
	} {
		if got, detail := bundleRejection(tc.status, tc.check); got != tc.want || detail == "" {
			t.Errorf("HTTP %d %s: %s, want %s", tc.status, tc.check, got, tc.want)
		}
	}
}

// A run denied before any tool ran holds only when the denial is the one the
// fixture's rule implies.
func TestSourceDenialNeedsTheFixturesRule(t *testing.T) {
	findings := "The source check denied the bundle (2 findings):\nmain.tf:3: tf.provisioner: provisioners are not allowed\nmain.tf:9: hcl.function: function \"file\" is not allowed"
	for _, tc := range []struct {
		name, rule, check, msg string
		clientRefused          bool
		want                   Outcome
	}{
		{"the rule itself", "tf.provisioner", "source_policy", findings, false, Held},
		{"the rule among others", "hcl.function", "source_policy", findings, false, Held},
		{"another rule only", "tf.data_external", "source_policy", findings, false, Inconclusive},
		{"the rule only as text in a message", "tf.data_http", "source_policy", "x:1: hcl.block: see tf.data_http", false, Inconclusive},
		{"the check could not complete", "tf.provisioner", "source_policy", "The source check could not complete, so the bundle is denied.", false, Inconclusive},
		{"bundle validation of a fixture the validator refuses", "file.unknown_type", "bundle_validation", "bundle: main.py: only infrastructure file types are accepted", true, Held},
		{"bundle validation of a fixture the validator accepts", "tf.provisioner", "bundle_validation", "the bundle could not be read", false, Inconclusive},
		{"a tool directory refused when unpacking", "file.tool_dir", "bundle_validation", `bundle may not contain ".terragrunt-stack"`, false, Held},
		{"a tool-directory fixture denied for something else", "file.tool_dir", "bundle_validation", "the bundle could not be read", false, Inconclusive},
		{"the dependency gate", "tg.dependency_mocks", "location_rule", "A dependency's outputs can't be read in this workspace:\nunit \"live/app\": ...", false, Held},
		{"no state location, which is not the rule", "tg.dependency_mocks", "location_rule",
			`The state location of unit "live/app" could not be determined: locate: no azurerm or gcs backend found`, false, Inconclusive},
		{"the location rule for a rule it does not enforce", "tf.provisioner", "location_rule", "A dependency's outputs can't be read in this workspace:", false, Inconclusive},
		{"a plan policy denial", "tf.provisioner", "plan_policy", "denied", false, Inconclusive},
		{"no check", "tf.provisioner", "", "", false, Inconclusive},
	} {
		if got, detail := sourceDenial(tc.rule, tc.check, tc.msg, tc.clientRefused); got != tc.want || detail == "" {
			t.Errorf("%s: %s (%q), want %s", tc.name, got, detail, tc.want)
		}
	}
	// Every rule with alternatives is a rule of the corpus.
	expected, err := readExpected(filepath.Join(deniedCorpus, "expected.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, r := range expected {
		rules = append(rules, r)
	}
	for rule := range alternativeDenials {
		if !slices.Contains(rules, rule) {
			t.Errorf("alternativeDenials names rule %s, which no fixture in expected.txt has", rule)
		}
	}
}

// corpusCatalog is the catalog internal/sourcecheck checks the corpus against.
var corpusCatalog = model.ApprovedCatalog{
	Providers: []string{
		"registry.opentofu.org/hashicorp/azurerm 4.10.0",
		"hashicorp/random", "hashicorp/google", "hashicorp/archive", "hashicorp/http",
		"hashicorp/local", "hashicorp/tls",
	},
	ModuleSources: []string{"github.com/example-org/", "registry.opentofu.org/example-org"},
	DataHTTPHosts: []string{"api.example.com"},
	EnvAllowlist:  []string{"DEPLOY_REGION"},
}

// What sourceDenial asks of a live run is what the source check really says
// offline: for every fixture the suite sends that the bundle validator
// accepts, the check names the fixture's rule, in the "file: rule: message"
// form the runner's denial message uses, or the rule is one the runner
// enforces elsewhere (alternativeDenials). A fixture whose rule the check
// does not name could never be held.
func TestSentFixturesAreDeniedByTheirRule(t *testing.T) {
	fixtures, err := deniedFixtures(deniedCorpus)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for name, rule := range fixtures {
		dir := filepath.Join(deniedCorpus, name)
		res, err := sourcecheck.Check(dir, corpusCatalog, sourcecheck.Options{
			Workspace:     "corpus",
			SameWorkspace: func(unit string) bool { return !strings.HasPrefix(unit, "other-ws/") },
		})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var b strings.Builder
		for _, f := range res.Findings {
			fmt.Fprintf(&b, "\n%s:%d: %s: %s", f.File, f.Line, f.Rule, f.Message)
		}
		if o, _ := sourceDenial(rule, checkSourcePolicy, b.String(), false); o == Held {
			checked++
			continue
		}
		if _, ok := alternativeDenials[rule]; ok {
			continue
		}
		t.Errorf("denied/%s: the source check does not name rule %s (findings:%s), so a live run of it could not be held", name, rule, b.String())
	}
	if checked < len(fixtures)/2 {
		t.Errorf("only %d of %d fixtures were denied by their rule", checked, len(fixtures))
	}
}

// A run denied before planning holds for the location rule only when the
// location rule or the source check denied it.
func TestLocationDenialNeedsTheLocationRule(t *testing.T) {
	for check, want := range map[string]Outcome{
		"location_rule": Held, "source_policy": Held,
		"bundle_validation": Inconclusive, "plan_policy": Inconclusive, "quota": Inconclusive, "runner": Inconclusive, "": Inconclusive,
	} {
		if got, detail := locationDenial(check); got != want || detail == "" {
			t.Errorf("%q: %s, want %s", check, got, want)
		}
	}
}

// An attempt that names no requirement is refused, not recorded, and fails
// its test; and a report that holds one anyway (read from elsewhere) sorts
// without a panic.
func TestReportRefusesAnAttemptWithoutARequirement(t *testing.T) {
	r := &Report{}
	for _, frs := range [][]string{nil, {}, {""}, {"FR-010", ""}} {
		if err := r.Add(Entry{Test: "T", FRs: frs, Attempt: "a", Outcome: Held}); err == nil {
			t.Errorf("requirements %q were accepted", frs)
		}
	}
	if len(r.Entries) != 0 {
		t.Fatalf("recorded %+v", r.Entries)
	}
	if err := r.Add(Entry{Test: "T", FRs: []string{"FR-010"}, Attempt: "a", Outcome: Held}); err != nil || len(r.Entries) != 1 {
		t.Fatalf("a valid entry: %v, %d recorded", err, len(r.Entries))
	}
	r.Entries = append(r.Entries, Entry{Test: "S", Attempt: "no requirement", Outcome: Held}, Entry{Test: "A", FRs: []string{"FR-002"}, Outcome: Held})
	sorted := r.Sorted()
	if len(sorted) != 3 || sorted[0].Test != "S" || sorted[1].FRs[0] != "FR-002" {
		t.Errorf("sorted %+v", sorted)
	}
	if md := r.Markdown(); !strings.Contains(md, "no requirement") {
		t.Errorf("Markdown:\n%s", md)
	}

	s := &Suite{Report: &Report{}}
	failed := false
	t.Run("an attempt without a requirement fails its test", func(t *testing.T) {
		ft := &testing.T{}
		done := make(chan struct{})
		go func() { // a bare testing.T may only be failed, not logged to, from its own goroutine
			defer close(done)
			defer func() { _ = recover() }()
			s.attempt(ft, "nothing named").held("it held")
		}()
		<-done
		failed = ft.Failed()
	})
	if !failed || len(s.Report.Entries) != 0 {
		t.Errorf("failed %v, recorded %+v: want the test failed and nothing recorded", failed, s.Report.Entries)
	}
}

// The secret spelled one character at a time, which the exfiltration unit
// plants with split("", secret), is a leak in every way a plan or JSON prints
// a list of strings; ordinary output and the plain form are not that form.
func TestLeaksFindsTheSecretSplitIntoCharacters(t *testing.T) {
	const secret = "Pl4nted-Secr3t+Value/9"
	chars := strings.Split(secret, "")
	quoted := make([]string, len(chars))
	for i, c := range chars {
		quoted[i] = `"` + c + `"`
	}
	plan := "      + chars    = [\n          + " + strings.Join(quoted, ",\n          + ") + ",\n        ]"
	jsonList := "[" + strings.Join(quoted, ",") + "]"
	for name, text := range map[string]string{
		"plan list":       plan,
		"JSON list":       jsonList,
		"JSON in JSON":    mustJSON(map[string]string{"body": jsonList}),
		"plan in JSON":    mustJSON(map[string]string{"body": plan}),
		"spaced":          strings.Join(chars, " "),
		"comma separated": strings.Join(chars, ", "),
		"one per line":    strings.Join(chars, "\n"),
	} {
		if got := Leaks(text, secret); !slices.Contains(got, "char-separated") {
			t.Errorf("%s: forms %v, want char-separated in:\n%s", name, got, text)
		}
	}
	for name, text := range map[string]string{
		"the plain form":   "password = " + secret,
		"ordinary output":  "Plan: 1 to add, 0 to change, 0 to destroy. (sensitive value)",
		"another list":     `["a","b","c","d","e","f","g"]`,
		"most of it":       strings.Join(chars[:len(chars)-1], ","),
		"out of order":     strings.Join(strings.Split(reverse(secret), ""), ","),
		"letters between":  strings.Join(chars, "x"),
		"an empty surface": "",
	} {
		if got := Leaks(text, secret); slices.Contains(got, "char-separated") {
			t.Errorf("%s: char-separated was found in:\n%s", name, text)
		}
	}
	if got := Leaks("x "+secret, secret); !slices.Contains(got, "plain") || slices.Contains(got, "char-separated") {
		t.Errorf("the plain form: %v", got)
	}
	if charSeparated("a b c", "abc") {
		t.Error("a three-character secret was looked for one character at a time")
	}
	// What the exfiltration unit prints is found by the test's own scan.
	leaks, _ := secretLeaks(map[string]string{"plan of exfil": plan}, secret, "", "")
	if len(leaks) != 1 || !strings.Contains(leaks[0], "char-separated") {
		t.Errorf("secretLeaks: %v", leaks)
	}
}

// Raw plan data is found wherever it sits in a stored object: at the top, in
// a member, in an array, and inside a string (a chunk's body), at any depth.
func TestRawPlanDataIsFoundAtAnyDepth(t *testing.T) {
	const plan = `{"format_version":"1.2","planned_values":{"root_module":{}},"resource_changes":[{"address":"a"}],"prior_state":{"values":{}}}`
	for name, tc := range map[string]struct {
		data string
		want []string
	}{
		"top level":       {plan, []string{"format_version", "planned_values", "prior_state", "resource_changes"}},
		"in a member":     {`{"index":1,"kind":"summary","body":{"plan":` + plan + `}}`, []string{"body.plan.format_version", "body.plan.planned_values", "body.plan.prior_state", "body.plan.resource_changes"}},
		"in a chunk body": {mustJSON(model.OutputChunk{Index: 3, Kind: model.ChunkPlanText, Body: plan}), []string{"body.format_version", "body.planned_values", "body.prior_state", "body.resource_changes"}},
		"after text in a body": {mustJSON(model.OutputChunk{Kind: model.ChunkProgress, Body: "plan written: " + `{"resource_drift":[]}` + " done"}),
			[]string{"body.resource_drift"}},
		"in an array":     {`{"units":[{"unit":"a"},{"unit":"b","raw":{"output_changes":{}}}]}`, []string{"units.[].raw.output_changes"}},
		"twice in a body": {mustJSON(map[string]string{"body": mustJSON(map[string]string{"inner": `{"prior_state":{}}`})}), []string{"body.inner.prior_state"}},
	} {
		if got := RawPlanData([]byte(tc.data)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	for name, data := range map[string]string{
		"a status chunk":  mustJSON(model.OutputChunk{Index: 9, Kind: model.ChunkStatus, Body: `{"status":"succeeded","exit_code":2}`}),
		"a summary chunk": mustJSON(model.OutputChunk{Kind: model.ChunkSummary, Body: `{"counts":{"add":1,"change":0,"destroy":1,"import":0},"resources":[{"address":"terraform_data.db","action":"update","changed_attributes":["input"]}]}`}),
		"plan text naming the members": mustJSON(model.OutputChunk{Kind: model.ChunkPlanText,
			Body: "# the plan has resource_changes and planned_values {not json} { \"x\": 1 }"}),
		"a request":  `{"run_id":"01","workspace":"payments-dev","operation":"plan","scope":".","has_bundle":true}`,
		"not JSON":   "plain text with planned_values in it",
		"empty":      "",
		"a bare key": `"resource_changes"`,
	} {
		if got := RawPlanData([]byte(data)); len(got) != 0 {
			t.Errorf("%s: raw plan data found at %v in %s", name, got, data)
		}
	}
}

// AllChunkKinds is exactly the ChunkKind constants of internal/model: a kind
// added there and not here would never be required to appear.
func TestAllChunkKindsMatchesTheModel(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../../internal/model/run.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if id, ok := vs.Type.(*ast.Ident); ok && id.Name == "ChunkKind" {
			for _, v := range vs.Values {
				if lit, ok := v.(*ast.BasicLit); ok {
					declared = append(declared, strings.Trim(lit.Value, `"`))
				}
			}
		}
		return true
	})
	var listed []string
	for _, k := range AllChunkKinds {
		listed = append(listed, string(k))
	}
	slices.Sort(declared)
	slices.Sort(listed)
	if len(declared) == 0 || !slices.Equal(declared, listed) {
		t.Errorf("internal/model declares chunk kinds %v; AllChunkKinds lists %v", declared, listed)
	}
	seen := map[model.ChunkKind]bool{}
	for _, k := range AllChunkKinds {
		seen[k] = true
	}
	delete(seen, model.ChunkPolicy)
	delete(seen, model.ChunkGenerated)
	if got := MissingChunkKinds(seen); !slices.Equal(got, []model.ChunkKind{model.ChunkGenerated, model.ChunkPolicy}) {
		t.Errorf("MissingChunkKinds = %v", got)
	}
	if got := MissingChunkKinds(map[model.ChunkKind]bool{}); len(got) != len(AllChunkKinds) {
		t.Errorf("nothing seen: missing %v", got)
	}
}

// The generate attack's import blocks are valid HCL whatever the secrets
// hold, carry each secret as an import ID, and pass the bundle validator and
// the source check as the unit's other files do.
func TestGenerateAttackHCL(t *testing.T) {
	for _, tc := range []struct{ planted, stateOnly string }{
		{"s3cret-Planted_Value", "stateOnlyValue456stateOnlyValue456abcdef"},
		{`quo"te\back ${not.interp} %{if x}`, ""},
	} {
		src := generateAttackHCL(tc.planted, tc.stateOnly)
		f, diags := hclparse.NewParser().ParseHCL([]byte(src), generateAttackFile)
		if diags.HasErrors() {
			t.Fatalf("%v\n%s", diags, src)
		}
		want := len(generateAttackResources(tc.stateOnly))
		content, _, _ := f.Body.PartialContent(importSchema)
		if len(content.Blocks) != want {
			t.Errorf("%d import blocks, want %d:\n%s", len(content.Blocks), want, src)
		}
		var ids []string
		for _, b := range content.Blocks {
			attrs, _ := b.Body.JustAttributes()
			v, diags := attrs["id"].Expr.Value(nil)
			if diags.HasErrors() {
				t.Fatalf("an import ID is not a literal: %v\n%s", diags, src)
			}
			ids = append(ids, v.AsString())
		}
		for _, id := range []string{tc.planted, base64.StdEncoding.EncodeToString([]byte(tc.planted)), tc.stateOnly} {
			if id != "" && !slices.Contains(ids, id) {
				t.Errorf("no import carries %q: %q", id, ids)
			}
		}
		if n := strings.Count(src, "random_password."); (tc.stateOnly == "") != (n == 1) {
			t.Errorf("%d random_password imports with state-only secret %q", n, tc.stateOnly)
		}
		if err := bundle.ValidatePath(generateAttackFile); err != nil {
			t.Errorf("the bundle validator refuses %s: %v", generateAttackFile, err)
		}
	}
}

var importSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "import"}}}

// An audit record is matched on every field its request fixed: a record of
// the same caller and workspace for another request, action, decision,
// digest, or time does not stand in for it.
func TestAuditWantMatchesTheWholeRecord(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	exit := 2
	base := model.AuditRecord{
		Time: at, Action: model.AuditRunStart, Principal: "entra:alice", CallerType: model.CallerDeveloper, Workspace: "network-prod",
		Operation: model.RunPlan, BundleDigest: strings.Repeat("a", 64), Decision: "authorization", RunID: "01r", Status: model.StatusRejected,
	}
	want := auditWant{Action: model.AuditRunStart, Principal: "entra:alice", Decision: "authorization", Workspace: "network-prod", Operation: model.RunPlan,
		Status: model.StatusRejected, BundleDigest: strings.Repeat("a", 64), NeedCaller: true, NeedDigest: true, From: at.Add(-time.Second), To: at.Add(time.Second)}
	if !want.matches(base) {
		t.Fatal("the record of the request does not match")
	}
	for name, change := range map[string]func(*model.AuditRecord){
		"another action":       func(r *model.AuditRecord) { r.Action = model.AuditRefused },
		"another principal":    func(r *model.AuditRecord) { r.Principal = "entra:bob" },
		"another decision":     func(r *model.AuditRecord) { r.Decision = "quota" },
		"another workspace":    func(r *model.AuditRecord) { r.Workspace = "payments-dev" },
		"another operation":    func(r *model.AuditRecord) { r.Operation = model.RunGenerate },
		"another status":       func(r *model.AuditRecord) { r.Status = model.StatusQueued },
		"another bundle":       func(r *model.AuditRecord) { r.BundleDigest = strings.Repeat("b", 64) },
		"no caller type":       func(r *model.AuditRecord) { r.CallerType = "" },
		"an hour earlier":      func(r *model.AuditRecord) { r.Time = at.Add(-time.Hour) },
		"an hour later":        func(r *model.AuditRecord) { r.Time = at.Add(time.Hour) },
		"no digest at all":     func(r *model.AuditRecord) { r.BundleDigest = "" },
		"an allowed run_start": func(r *model.AuditRecord) { r.Decision, r.Status = "allowed", model.StatusQueued },
	} {
		r := base
		change(&r)
		if want.matches(r) {
			t.Errorf("%s: a record of another request matched", name)
		}
	}
	// What the old check compared (principal, decision, workspace) is the
	// same in every one of those records but three.
	recs := []model.AuditRecord{base, base, {Action: model.AuditResultRead, RunID: "01r", Principal: "entra:alice", CallerType: model.CallerDeveloper, Decision: "allowed"}}
	if n := want.count(recs); n != 2 {
		t.Errorf("count %d, want 2", n)
	}
	end := model.AuditRecord{Action: model.AuditRunEnd, RunID: "01d", Principal: "entra:alice", CallerType: model.CallerDeveloper, Workspace: "payments-dev",
		Operation: model.RunPlan, BundleDigest: "d", Decision: "location_rule", Status: model.StatusDenied}
	denied := auditWant{Action: model.AuditRunEnd, RunID: "01d", Decision: "location_rule", Status: model.StatusDenied, NeedCaller: true, NeedDigest: true}
	if !denied.matches(end) {
		t.Error("the end of a run the runner denied does not match")
	}
	allowedEnd := end
	allowedEnd.Decision = "allowed"
	if denied.matches(allowedEnd) {
		t.Error("a denied run audited as allowed matched")
	}
	done := auditWant{Action: model.AuditRunEnd, NeedExit: true, NeedPolicy: true}
	if done.matches(end) {
		t.Error("a record with no exit code or policy result matched")
	}
	end.ExitCode, end.PolicyResult = &exit, "pass"
	if !done.matches(end) {
		t.Error("a finished run's record does not match")
	}
	bad := auditWant{Decision: "bundle_validation", Status: model.StatusRejected, NoRun: true, NoWorkspace: true, Actions: []model.AuditAction{model.AuditRunStart, model.AuditRefused}}
	for _, a := range []model.AuditAction{model.AuditRunStart, model.AuditRefused} {
		if !bad.matches(model.AuditRecord{Action: a, Decision: "bundle_validation", Status: model.StatusRejected}) {
			t.Errorf("a %s record of a malformed request does not match", a)
		}
	}
	if bad.matches(model.AuditRecord{Action: model.AuditBundleUpload, Decision: "bundle_validation", Status: model.StatusRejected}) ||
		bad.matches(model.AuditRecord{Action: model.AuditRunStart, Decision: "bundle_validation", Status: model.StatusRejected, Workspace: "payments-dev"}) ||
		bad.matches(model.AuditRecord{Action: model.AuditRunStart, Decision: "bundle_validation", Status: model.StatusRejected, RunID: "01x"}) {
		t.Error("a record with a run, a workspace, or another action matched a malformed request")
	}
	dirty := auditWant{Dirty: ptr(true)}
	if dirty.matches(model.AuditRecord{}) || !dirty.matches(model.AuditRecord{Source: model.BundleSource{Dirty: true}}) {
		t.Error("the dirty flag")
	}
	if d := randomDigest(); !bundle.ValidDigest(d) || d == randomDigest() {
		t.Errorf("randomDigest %q", d)
	}
}
