package gcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"cloud.google.com/go/storage"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// ErrCrossCloudNotConfigured is returned for Azure state when the runner's job has
// no Azure federation settings: the workspace has no azurerm state location, or
// deploy/crosscloud/gcp-host-azure-state has not been applied for it yet.
var ErrCrossCloudNotConfigured = errors.New("gcp host: Azure state is not configured for this workspace (" + EnvAzureFederation + " is not set; see deploy/crosscloud/gcp-host-azure-state)")

// EnvAzureFederation names the runner job variable that holds the workspace's
// Azure federation settings, as JSON (AzureFederation). modules/gcp-workspace
// sets it for a workspace with azurerm state. Nothing in it is a secret.
const EnvAzureFederation = "SPECPLAN_AZURE_FEDERATION"

// AzureTokenExchangeAudience is the audience of the Google ID token the runner
// presents to Entra. The workspace identity's federated credential accepts only
// this audience (Entra's recommended value), together with the issuer
// https://accounts.google.com and the service account's unique ID as subject
// (docs/spikes/gcp-to-azure.md).
const AzureTokenExchangeAudience = "api://AzureADTokenExchange" // #nosec G101 -- an audience name, not a credential

// azureTokenFile is the file PrepareAzure writes the Google ID token to, in the
// directory the runner gives it. Its content is a secret: the runner scrubs it.
const azureTokenFile = "azure-oidc-token" // #nosec G101 -- a file name

// AzureFederation is the workspace's Azure plan identity: a user-assigned managed
// identity in the state's tenant whose federated credential trusts this
// workspace's service account.
type AzureFederation struct {
	TenantID       string `json:"tenant_id"`
	ClientID       string `json:"client_id"`
	SubscriptionID string `json:"subscription_id,omitempty"`
}

var (
	guidPattern      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	accountPattern   = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	containerPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$`)
)

// Validate checks the settings' form.
func (f AzureFederation) Validate() error {
	var errs []error
	if !guidPattern.MatchString(f.TenantID) {
		errs = append(errs, fmt.Errorf("tenant_id must be a GUID"))
	}
	if !guidPattern.MatchString(f.ClientID) {
		errs = append(errs, fmt.Errorf("client_id must be a GUID"))
	}
	if f.SubscriptionID != "" && !guidPattern.MatchString(f.SubscriptionID) {
		errs = append(errs, fmt.Errorf("subscription_id must be a GUID when set"))
	}
	return errors.Join(errs...)
}

// IDTokenSource returns a Google ID token for an audience.
type IDTokenSource func(ctx context.Context, audience string) (string, error)

// RunnerIdentity is an iface.RunnerIdentity for a runner whose ambient identity is
// its workspace's service account.
type RunnerIdentity struct {
	storage *storage.Client
	getenv  func(string) string
	idToken IDTokenSource
	// blobURL builds the URL of an Azure container; tests point it elsewhere.
	blobURL func(account, container string) string
	// azureOptions are the Entra credential's options; tests replace its
	// transport and authority.
	azureOptions azidentity.ClientAssertionCredentialOptions
	// now is the clock PrepareAzure checks the token's expiry against.
	now func() time.Time
}

// NewRunnerIdentity wraps a Cloud Storage client used to look up state objects.
func NewRunnerIdentity(client *storage.Client) *RunnerIdentity {
	return &RunnerIdentity{
		storage: client,
		getenv:  os.Getenv,
		idToken: metadataIDToken,
		blobURL: func(account, container string) string {
			return fmt.Sprintf("https://%s.blob.core.windows.net/%s", account, container)
		},
		now: time.Now,
	}
}

// metadataIDToken asks the metadata server for an ID token of the instance's
// service account, which on Cloud Run is the job's service account.
func metadataIDToken(ctx context.Context, audience string) (string, error) {
	tok, err := metadata.GetWithContext(ctx, "instance/service-accounts/default/identity?audience="+url.QueryEscape(audience)+"&format=standard")
	if err != nil {
		return "", fmt.Errorf("metadata server ID token: %w", err)
	}
	return strings.TrimSpace(tok), nil
}

// PrepareGCP needs no files or variables: the gcs backend and the google provider
// find the workspace's service account through the metadata server.
func (*RunnerIdentity) PrepareGCP(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

// azureFederation reads the workspace's Azure settings, or returns
// ErrCrossCloudNotConfigured.
func (id *RunnerIdentity) azureFederation() (AzureFederation, error) {
	raw := strings.TrimSpace(id.getenv(EnvAzureFederation))
	if raw == "" {
		return AzureFederation{}, ErrCrossCloudNotConfigured
	}
	var f AzureFederation
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return AzureFederation{}, fmt.Errorf("gcp host: %s is not valid JSON: %w", EnvAzureFederation, err)
	}
	if err := f.Validate(); err != nil {
		return AzureFederation{}, fmt.Errorf("gcp host: %s: %w", EnvAzureFederation, err)
	}
	return f, nil
}

// PrepareAzure gives the tools the workspace's Azure plan identity through
// workload identity federation (research.md R26, docs/spikes/gcp-to-azure.md).
// No stored credential is involved:
//
//   - The runner asks the metadata server for a Google ID token of its own
//     service account with the audience api://AzureADTokenExchange, and writes
//     it to dir. The runner calls PrepareAzure after the run's time limit has
//     started (ctx carries it) and before the tools start.
//   - The azurerm backend and provider exchange it at Entra for a token of the
//     workspace's managed identity (ARM_USE_OIDC with ARM_OIDC_TOKEN_FILE_PATH).
//     The identity's federated credential accepts only this service account.
//   - Entra auth for blobs, never account keys; provider registration off,
//     because a read-only identity can't register resource providers.
//
// The token is valid for one hour and is not refreshed: the azurerm provider
// reads ARM_OIDC_TOKEN_FILE_PATH once, when it is configured, and keeps the
// assertion for every later exchange in that process, so rewriting the file
// would not reach a running plan. deploy/gcp therefore limits a workspace with
// azurerm state to runs of 60 minutes, and PrepareAzure refuses a token that
// expires before ctx's deadline, rather than let the plan fail part way.
func (id *RunnerIdentity) PrepareAzure(ctx context.Context, dir string) (map[string]string, error) {
	f, err := id.azureFederation()
	if err != nil {
		return nil, err
	}
	tok, err := id.idToken(ctx, AzureTokenExchangeAudience)
	if err != nil {
		return nil, fmt.Errorf("gcp host: Azure federation token: %w", err)
	}
	exp, err := idTokenExpiry(tok)
	if err != nil {
		return nil, fmt.Errorf("gcp host: Azure federation token: the metadata server returned no ID token: %w", err)
	}
	if now := id.now(); !exp.After(now) {
		return nil, fmt.Errorf("gcp host: Azure federation token: the ID token expired at %s", exp.UTC().Format(time.RFC3339))
	}
	if deadline, ok := ctx.Deadline(); ok && exp.Before(deadline.Add(-azureTokenSkew)) {
		return nil, fmt.Errorf("gcp host: Azure federation token: the ID token expires at %s, before the run's time limit at %s, and the Azure tools read it only once; "+
			"a workspace with azurerm state may run for 60 minutes at most", exp.UTC().Format(time.RFC3339), deadline.UTC().Format(time.RFC3339))
	}
	file := filepath.Join(dir, azureTokenFile)
	if err := os.WriteFile(file, []byte(tok), 0o600); err != nil {
		return nil, fmt.Errorf("gcp host: writing the Azure federation token: %w", err)
	}
	env := map[string]string{
		"ARM_USE_OIDC":                        "true",
		"ARM_OIDC_TOKEN_FILE_PATH":            file,
		"ARM_CLIENT_ID":                       f.ClientID,
		"ARM_TENANT_ID":                       f.TenantID,
		"ARM_USE_CLI":                         "false",
		"ARM_USE_MSI":                         "false",
		"ARM_USE_AZUREAD":                     "true", // azurerm backend: Entra auth, never account keys
		"ARM_STORAGE_USE_AZUREAD":             "true", // azurerm provider data plane
		"ARM_RESOURCE_PROVIDER_REGISTRATIONS": "none", // azurerm provider v4 and later
		"ARM_SKIP_PROVIDER_REGISTRATION":      "true", // azurerm provider v3
	}
	if f.SubscriptionID != "" {
		env["ARM_SUBSCRIPTION_ID"] = f.SubscriptionID
	}
	return env, nil
}

// azureTokenSkew allows for a difference between Google's clock, which sets a
// token's expiry, and the runner's, which sets the run's deadline.
const azureTokenSkew = 2 * time.Minute

// idTokenExpiry reads the exp claim of a JWT. The signature is not checked:
// the token comes from the metadata server, and Entra verifies it.
func idTokenExpiry(tok string) (time.Time, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return time.Time{}, errors.New("not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, errors.New("the JWT payload is not base64url")
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}, errors.New("the JWT has no expiry")
	}
	return time.Unix(claims.Exp, 0), nil
}

// azureCredential is the workspace's Azure plan identity for the runner itself
// (StateExists): the same federation as PrepareAzure, with a fresh ID token for
// every exchange.
func (id *RunnerIdentity) azureCredential() (azcore.TokenCredential, error) {
	f, err := id.azureFederation()
	if err != nil {
		return nil, err
	}
	return azidentity.NewClientAssertionCredential(f.TenantID, f.ClientID,
		func(ctx context.Context) (string, error) { return id.idToken(ctx, AzureTokenExchangeAudience) },
		&id.azureOptions)
}

// StateExists reports whether the unit's default-workspace state object exists.
// The plan identity holds roles/storage.objectViewer on its gcs state locations,
// and Storage Blob Data Reader on its azurerm ones, which is enough to read
// object metadata.
func (id *RunnerIdentity) StateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	switch ref.Backend {
	case model.BackendGCS:
		return id.gcsStateExists(ctx, ref)
	case model.BackendAzureRM:
		return id.azureStateExists(ctx, ref)
	default:
		return false, fmt.Errorf("state exists: unsupported backend %q", ref.Backend)
	}
}

func (id *RunnerIdentity) gcsStateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	if ref.Bucket == "" {
		return false, errors.New("state exists: gcs ref has no bucket")
	}
	obj := StateObject(ref.Key)
	_, err := id.storage.Bucket(ref.Bucket).Object(obj).Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("state exists gs://%s/%s: %w", ref.Bucket, obj, err)
	}
	return true, nil
}

func (id *RunnerIdentity) azureStateExists(ctx context.Context, ref model.StateRef) (bool, error) {
	if !accountPattern.MatchString(ref.Account) || !containerPattern.MatchString(ref.Container) || ref.Key == "" {
		return false, fmt.Errorf("state exists: malformed azurerm state reference %+v", ref)
	}
	cred, err := id.azureCredential()
	if err != nil {
		return false, err
	}
	c, err := container.NewClient(id.blobURL(ref.Account, ref.Container), cred, &container.ClientOptions{ClientOptions: id.azureOptions.ClientOptions})
	if err != nil {
		return false, err
	}
	_, err = c.NewBlobClient(ref.Key).GetProperties(ctx, nil)
	if err == nil {
		return true, nil
	}
	var re *azcore.ResponseError
	if bloberror.HasCode(err, bloberror.BlobNotFound, bloberror.ContainerNotFound) || (errors.As(err, &re) && re.StatusCode == http.StatusNotFound) {
		return false, nil
	}
	return false, fmt.Errorf("state exists azurerm %s/%s/%s: %w", ref.Account, ref.Container, ref.Key, err)
}

// StateObject returns the object name the gcs backend uses for the default
// workspace under prefix.
func StateObject(prefix string) string {
	// The backend trims leading slashes from the prefix before joining.
	return path.Join(strings.TrimLeft(prefix, "/"), stateObjectSuffix)
}

// Aliases keep the error mapping in this package short.
var (
	errNotFound = iface.ErrNotFound
	errExists   = iface.ErrExists
)

// stateObjectSuffix is what the gcs backend appends to the prefix for the default
// workspace: <prefix>/default.tfstate (OpenTofu internal/backend/remote-state/gcs).
const stateObjectSuffix = "default.tfstate"
