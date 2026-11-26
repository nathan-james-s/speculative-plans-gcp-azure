package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	gcs "cloud.google.com/go/storage"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"golang.org/x/oauth2/google/externalaccount"
	"google.golang.org/api/option"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// ErrCrossCloudNotConfigured is returned for GCP state when the runner's job has
// no GCP federation settings: the workspace has no gcs state location, or the
// deployment has no gcp_state.
var ErrCrossCloudNotConfigured = errors.New("azure host: GCP state is not configured for this workspace (" + EnvGCPFederation + " is not set; see deploy/crosscloud/azure-host-gcp-state)")

// EnvGCPFederation names the runner job variable that holds the workspace's GCP
// federation settings, as JSON (GCPFederation). modules/azure-workspace sets it
// for a workspace with gcs state when the deployment has gcp_state. Nothing in it
// is a secret.
const EnvGCPFederation = "SPECPLAN_GCP_FEDERATION"

// gcpCredentialFile is the external_account credential configuration PrepareGCP
// writes. It holds no secret: the subject token comes from a URL.
const gcpCredentialFile = "gcp-credentials.json"

// subjectTokenPath is the loopback path that serves the Entra token Google's STS
// exchanges.
const subjectTokenPath = "/specplan/gcp-subject-token" // #nosec G101 -- a URL path

var (
	accountPattern   = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	containerPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$`)

	// The Entra resource the runner gets a token for: an application ID URI.
	audiencePattern = regexp.MustCompile(`^api://[A-Za-z0-9._~/-]{1,200}$`)
	// A workload identity pool provider's full resource name.
	providerPattern = regexp.MustCompile(`^//iam\.googleapis\.com/projects/[0-9]{1,20}/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}/providers/[a-z0-9-]{4,32}$`)
	// A user-managed service account.
	serviceAccountPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)
)

// GCPFederation is the workspace's GCP plan identity: a service account the
// workspace's managed identity may impersonate through a workload identity pool
// that trusts the Entra tenant (research.md R25, docs/spikes/azure-to-gcp.md).
type GCPFederation struct {
	// Audience is the application ID URI of the audience application. Entra
	// issues tokens for it only to identities assigned its runner role.
	Audience string `json:"audience"`
	// Provider is the pool provider's full resource name, the audience of the STS
	// exchange.
	Provider string `json:"provider"`
	// ServiceAccount is the workspace's read-only service account.
	ServiceAccount string `json:"service_account"`
}

// Validate checks the settings' form.
func (f GCPFederation) Validate() error {
	var errs []error
	if !audiencePattern.MatchString(f.Audience) || strings.Contains(f.Audience, "..") {
		errs = append(errs, errors.New("audience must be an api:// application ID URI"))
	}
	if !providerPattern.MatchString(f.Provider) {
		errs = append(errs, errors.New("provider must be //iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>"))
	}
	if !serviceAccountPattern.MatchString(f.ServiceAccount) {
		errs = append(errs, errors.New("service_account must be a user-managed service account email"))
	}
	return errors.Join(errs...)
}

// googleEndpoints are the Google APIs the federation uses; tests replace them.
type googleEndpoints struct {
	sts           string // token exchange
	impersonation string // generateAccessToken, without the service account
	storage       string // Cloud Storage JSON API, or "" for the default
}

var defaultGoogleEndpoints = googleEndpoints{
	sts:           "https://sts.googleapis.com/v1/token",
	impersonation: "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/",
}

// RunnerIdentity is iface.RunnerIdentity for a runner whose ambient identity is
// a user-assigned managed identity.
type RunnerIdentity struct {
	cred         azcore.TokenCredential
	clientID     string
	tenant       string
	subscription string
	blobSuffix   string
	getenv       func(string) string
	google       googleEndpoints

	gcsMu sync.Mutex
	gcs   *gcs.Client
}

// NewRunnerIdentity returns the runner identity. clientID is the managed
// identity's client ID; tenant and subscription are passed to the tools.
func NewRunnerIdentity(cred azcore.TokenCredential, clientID, tenant, subscription string) *RunnerIdentity {
	return &RunnerIdentity{cred: cred, clientID: clientID, tenant: tenant, subscription: subscription, blobSuffix: "blob.core.windows.net", getenv: os.Getenv, google: defaultGoogleEndpoints}
}

// PrepareAzure implements iface.RunnerIdentity. On the Azure host the tools use
// the same managed identity as the runner. No credential file is written: there
// is no secret to write.
//
//   - The OpenTofu azurerm backend reaches the identity through the container's
//     managed identity endpoint (IDENTITY_ENDPOINT and IDENTITY_HEADER).
//   - The azurerm provider can't use that endpoint, so PrepareAzure starts a
//     loopback token endpoint in the IMDS protocol (startTokenEndpoint) and
//     points ARM_MSI_ENDPOINT at it. It runs until ctx ends, so the caller must
//     keep ctx alive until the tools have exited.
//   - Provider registration is turned off: a read-only identity can't register
//     resource providers, and the attempt fails the plan.
func (r *RunnerIdentity) PrepareAzure(ctx context.Context, _ string) (map[string]string, error) {
	if r.clientID == "" || r.tenant == "" {
		return nil, errors.New("azure runner identity: the identity client ID and tenant must be configured")
	}
	env := map[string]string{
		"ARM_USE_MSI":                         "true",
		"ARM_CLIENT_ID":                       r.clientID,
		"ARM_TENANT_ID":                       r.tenant,
		"ARM_USE_AZUREAD":                     "true", // azurerm backend: Entra auth, never account keys
		"ARM_STORAGE_USE_AZUREAD":             "true", // azurerm provider data plane
		"ARM_RESOURCE_PROVIDER_REGISTRATIONS": "none", // azurerm provider v4 and later
		"ARM_SKIP_PROVIDER_REGISTRATION":      "true", // azurerm provider v3
	}
	if r.subscription != "" {
		env["ARM_SUBSCRIPTION_ID"] = r.subscription
	}
	// The tools run with a clean environment, so the managed identity endpoint
	// must be passed on. IDENTITY_HEADER guards the endpoint against forged
	// requests; the runner adds every returned value to its scrub set.
	for _, k := range []string{"IDENTITY_ENDPOINT", "IDENTITY_HEADER"} {
		v := r.getenv(k)
		if v == "" {
			return nil, fmt.Errorf("azure runner identity: %s is not set; is a managed identity assigned to the job?", k)
		}
		env[k] = v
	}
	endpoint, err := startTokenEndpoint(ctx, r.cred, r.clientID)
	if err != nil {
		return nil, fmt.Errorf("azure runner identity: token endpoint: %w", err)
	}
	env["ARM_MSI_ENDPOINT"] = endpoint
	return env, nil
}

// gcpFederation reads the workspace's GCP settings, or returns
// ErrCrossCloudNotConfigured.
func (r *RunnerIdentity) gcpFederation() (GCPFederation, error) {
	raw := strings.TrimSpace(r.getenv(EnvGCPFederation))
	if raw == "" {
		return GCPFederation{}, ErrCrossCloudNotConfigured
	}
	var f GCPFederation
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return GCPFederation{}, fmt.Errorf("azure host: %s is not valid JSON: %w", EnvGCPFederation, err)
	}
	if err := f.Validate(); err != nil {
		return GCPFederation{}, fmt.Errorf("azure host: %s: %w", EnvGCPFederation, err)
	}
	return f, nil
}

// PrepareGCP gives the tools the workspace's GCP plan identity through workload
// identity federation (research.md R25, docs/spikes/azure-to-gcp.md). No stored
// credential is involved:
//
//   - The runner serves its managed identity's Entra token for the audience
//     application on a loopback address, until ctx ends. Entra issues that
//     token only to identities assigned the application's runner role.
//   - It writes a URL-sourced external_account credential configuration that
//     points at that address, and sets GOOGLE_APPLICATION_CREDENTIALS. The gcs
//     backend and the google provider exchange the Entra token at Google's STS
//     for a federated token, and that for an access token of the workspace's
//     service account, which only this managed identity may impersonate.
//
// The file holds no secret: the identity header that guards the container's
// identity endpoint stays in the runner, and tokens are fetched when needed and
// refreshed by the tools themselves.
func (r *RunnerIdentity) PrepareGCP(ctx context.Context, dir string) (map[string]string, error) {
	f, err := r.gcpFederation()
	if err != nil {
		return nil, err
	}
	if r.cred == nil {
		return nil, errors.New("azure runner identity: no managed identity credential")
	}
	endpoint, err := startSubjectTokenEndpoint(ctx, r.cred, f.Audience)
	if err != nil {
		return nil, fmt.Errorf("azure runner identity: GCP subject token endpoint: %w", err)
	}
	b, err := json.MarshalIndent(r.externalAccountConfig(f, endpoint), "", "  ")
	if err != nil {
		return nil, err
	}
	file := filepath.Join(dir, gcpCredentialFile)
	if err := os.WriteFile(file, b, 0o600); err != nil { // #nosec G703 -- dir is the runner's own credential directory
		return nil, fmt.Errorf("azure runner identity: writing the GCP credential configuration: %w", err)
	}
	return map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": file}, nil
}

// externalAccountConfig is Google's external_account credential configuration
// for a URL-sourced subject token, with service account impersonation.
func (r *RunnerIdentity) externalAccountConfig(f GCPFederation, subjectTokenURL string) map[string]any {
	return map[string]any{ // #nosec G101 -- a credential configuration that holds no secret
		"type":                              "external_account",
		"audience":                          f.Provider,
		"subject_token_type":                "urn:ietf:params:oauth:token-type:jwt",
		"token_url":                         r.google.sts,
		"service_account_impersonation_url": r.google.impersonation + f.ServiceAccount + ":generateAccessToken",
		"credential_source": map[string]any{
			"url":     subjectTokenURL,
			"headers": map[string]string{"Metadata": "true"},
			"format":  map[string]string{"type": "json", "subject_token_field_name": "access_token"},
		},
	}
}

// startSubjectTokenEndpoint serves the managed identity's Entra token for
// audience on a loopback address, and returns its URL. It stops when ctx ends.
// It serves that one audience only, so it gives out nothing beyond what the
// container's identity endpoint already would.
func startSubjectTokenEndpoint(ctx context.Context, cred azcore.TokenCredential, audience string) (string, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	srv := &http.Server{
		Handler:           subjectTokenHandler(cred, audience),
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() { _ = srv.Serve(ln) }()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	return "http://" + ln.Addr().String() + subjectTokenPath, nil
}

func subjectTokenHandler(cred azcore.TokenCredential, audience string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Like IMDS, require the Metadata header, so a browser or a redirect
		// can't make the request.
		if r.Method != http.MethodGet || r.URL.Path != subjectTokenPath || r.Header.Get("Metadata") != "true" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		tok, err := cred.GetToken(r.Context(), policy.TokenRequestOptions{Scopes: []string{audience + "/.default"}})
		if err != nil {
			http.Error(w, "token request failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// Returning the token is this endpoint's purpose; it listens on loopback only.
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": tok.Token}) //nolint:gosec // G117: see above
	})
}

// entraSubjectToken supplies the Entra token to Google's external account
// library inside the runner (StateExists).
type entraSubjectToken struct {
	cred     azcore.TokenCredential
	audience string
}

func (s entraSubjectToken) SubjectToken(ctx context.Context, _ externalaccount.SupplierOptions) (string, error) {
	tok, err := s.cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{s.audience + "/.default"}})
	if err != nil {
		return "", err
	}
	return tok.Token, nil
}

// gcsClient returns a Cloud Storage client authenticated as the workspace's GCP
// plan identity, through the same federation as PrepareGCP.
func (r *RunnerIdentity) gcsClient(ctx context.Context) (*gcs.Client, error) {
	r.gcsMu.Lock()
	defer r.gcsMu.Unlock()
	if r.gcs != nil {
		return r.gcs, nil
	}
	f, err := r.gcpFederation()
	if err != nil {
		return nil, err
	}
	if r.cred == nil {
		return nil, errors.New("azure runner identity: no managed identity credential")
	}
	ts, err := externalaccount.NewTokenSource(context.WithoutCancel(ctx), externalaccount.Config{ // #nosec G101 -- names and URLs, no secret
		Audience:                       f.Provider,
		SubjectTokenType:               "urn:ietf:params:oauth:token-type:jwt",
		TokenURL:                       r.google.sts,
		ServiceAccountImpersonationURL: r.google.impersonation + f.ServiceAccount + ":generateAccessToken",
		Scopes:                         []string{"https://www.googleapis.com/auth/devstorage.read_only"},
		SubjectTokenSupplier:           entraSubjectToken{cred: r.cred, audience: f.Audience},
	})
	if err != nil {
		return nil, fmt.Errorf("azure runner identity: GCP token source: %w", err)
	}
	opts := []option.ClientOption{option.WithTokenSource(ts)}
	if r.google.storage != "" {
		opts = append(opts, option.WithEndpoint(r.google.storage))
	}
	c, err := gcs.NewClient(context.WithoutCancel(ctx), opts...)
	if err != nil {
		return nil, fmt.Errorf("azure runner identity: GCS client: %w", err)
	}
	r.gcs = c
	return c, nil
}

// StateExists implements iface.RunnerIdentity. azurerm state needs only read
// access to the blob (Storage Blob Data Reader); gcs state needs only object
// read on the workspace's prefix, through the GCP federation. Both are all a plan
// identity has.
func (r *RunnerIdentity) StateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	switch ref.Backend {
	case model.BackendAzureRM:
	case model.BackendGCS:
		return r.gcsStateExists(ctx, ref)
	default:
		return false, fmt.Errorf("azure runner identity: unknown backend %q", ref.Backend)
	}
	if !accountPattern.MatchString(ref.Account) || !containerPattern.MatchString(ref.Container) || ref.Key == "" {
		return false, fmt.Errorf("azure runner identity: malformed azurerm state reference %+v", ref)
	}
	c, err := container.NewClient(fmt.Sprintf("https://%s.%s/%s", ref.Account, r.blobSuffix, ref.Container), r.cred, nil)
	if err != nil {
		return false, err
	}
	return blobExists(ctx, c.NewBlobClient(ref.Key))
}

// gcsStateObject is the object the gcs backend uses for the default workspace
// under prefix: <prefix>/default.tfstate.
func gcsStateObject(prefix string) string {
	return path.Join(strings.TrimLeft(prefix, "/"), "default.tfstate")
}

func (r *RunnerIdentity) gcsStateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	if ref.Bucket == "" || strings.ContainsAny(ref.Bucket, "/ ") {
		return false, fmt.Errorf("azure runner identity: malformed gcs state reference %+v", ref)
	}
	c, err := r.gcsClient(ctx)
	if err != nil {
		return false, err
	}
	obj := gcsStateObject(ref.Key)
	_, err = c.Bucket(ref.Bucket).Object(obj).Attrs(ctx)
	if errors.Is(err, gcs.ErrObjectNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("state exists gs://%s/%s: %w", ref.Bucket, obj, err)
	}
	return true, nil
}
