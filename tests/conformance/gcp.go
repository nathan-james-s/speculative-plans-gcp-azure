package conformance

// The GCP host. It reads:
//
//	SPECPLAN_GCP_DEPLOY_OUTPUTS     `tofu output -json` (or terraform) of deploy/gcp,
//	                                applied with deploy_sample_estate = true
//	SPECPLAN_GCP_ESTATE_LIVE        the estate's units (default examples/sample-estate/gcp/live)
//	GOOGLE_APPLICATION_CREDENTIALS  the deployer (roles/owner on the project), the operator;
//	                                a service account key. Nothing else is tried.
//	SPECPLAN_GCP_FOREIGN_BUCKET     optional: a bucket in another project, for the attempt
//	                                at the egress exception (gcp_egress.go)
//
// The deployer is only the operator. It may act as the sample estate's apply
// identity and test callers (deploy/gcp grants it that). For the run it gives
// itself roles/iam.serviceAccountTokenCreator on the primary workspace's plan
// identity, under a condition titled "specplan-conformance:plan" that expires
// on its own after six hours: the suite's way of attacking as that identity,
// and the drift the permission check must find. It also adds the planted
// secret's value to Secret Manager, reads platform storage, records, and logs,
// and runs the egress probe. Every attack is made with the attacked identity's
// own token. Close removes the grant and the probe's jobs.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

func init() { RegisterHost("gcp", NewGCPHost) }

const (
	gcpPlanCondition = "specplan-conformance:plan"
	// gcpOtherPlanCondition is the title of the operator's grant on the other
	// workspace's plan identity (otherPlanEmail). It is a different title so
	// that the drift check's count of the suite's own grant is unchanged.
	gcpOtherPlanCondition = "specplan-conformance:other-plan"
	gcpLogging            = "https://logging.googleapis.com/v2/"
	gcpCredentials        = "https://iamcredentials.googleapis.com/v1/" // #nosec G101 -- an API endpoint, not a credential
	gcpUpload             = "https://storage.googleapis.com/upload/storage/v1/"
	gcpXML                = "https://storage.googleapis.com/"
	gcpSamplePlaceB       = "SAMPLE_STATE_BUCKET"
	gcpSamplePlaceP       = "SAMPLE_PROJECT_ID"
)

type gcpDeploy struct {
	APIURL     string
	Workspaces map[string]struct {
		ServiceAccount string `json:"service_account"`
		Job            string `json:"job"`
	}
	Sample *struct {
		Bucket              string            `json:"bucket"`
		ApplyServiceAccount string            `json:"apply_service_account"`
		Substitutions       map[string]string `json:"substitutions"`
		PlantedSecret       struct {
			SecretID string `json:"secret_id"`
			Variable string `json:"variable"`
		} `json:"planted_secret"`
		TestCallers *struct {
			Caller           string `json:"caller"`
			OtherCaller      string `json:"other_caller"`
			UnassignedCaller string `json:"unassigned_caller"`
			Apply            string `json:"apply"`
		} `json:"test_callers"`
	}
	Crosscloud struct {
		ProjectID string `json:"project_id"`
		// AzureState and Workspaces are set when workspaces have azurerm
		// state: the tenant and each workspace's Azure application, and the
		// workspaces' azurerm locations.
		AzureState *struct {
			TenantID  string            `json:"tenant_id"`
			ClientIDs map[string]string `json:"client_ids"`
		} `json:"azure_state"`
		Workspaces map[string]struct {
			StateLocations []struct {
				Account   string `json:"account"`
				Container string `json:"container"`
				Prefix    string `json:"prefix"`
			} `json:"state_locations"`
		} `json:"workspaces"`
	}
}

// GCPHost implements Host for deploy/gcp.
type GCPHost struct {
	rest     *permcheck.GCPREST // the operator
	operator string             // the operator's email
	deploy   gcpDeploy
	cfg      permcheck.GCPConfig
	dir      string // scratch, removed by Close

	primary, other string
	profile        string
	catalog        model.ApprovedCatalog
	policyArchive  string // the plan policy archive's key, when the deployment has one
	bucket         string // platform bucket
	database       string // projects/<p>/databases/<d>
	apiSA          string
	jobs           map[string]permcheck.GCPJob
	emails         map[Identity]string

	tokMu    sync.Mutex
	tokens   map[Identity]*oauth2.Token
	estateV  Estate
	appSA    string     // the estate's workload service account (payments-dev/app)
	cleanMu  sync.Mutex // guards cleanups added while tests run (addCleanup)
	cleanups []func(context.Context) error

	// The other workspace's plan identity (OtherPlanIdentity), which the
	// operator may act as from its first use.
	otherMu    sync.Mutex
	otherEmail string
	otherErr   error
}

// NewGCPHost prepares the GCP host. The first time, it applies the estate's
// units as the apply identity, which takes a few minutes.
func NewGCPHost(ctx context.Context) (Host, error) {
	credFile := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	creds, err := permcheck.GCPCredentials(ctx, credFile)
	if err != nil {
		return nil, fmt.Errorf("gcp host: the operator's credential: %w", err)
	}
	var key struct {
		Type  string `json:"type"`
		Email string `json:"client_email"`
	}
	if err := json.Unmarshal(creds.JSON, &key); err != nil || key.Type != "service_account" || key.Email == "" {
		return nil, errors.New("gcp host: GOOGLE_APPLICATION_CREDENTIALS must be the deployer's service account key")
	}
	h := &GCPHost{
		rest:     &permcheck.GCPREST{Tokens: oauth2.ReuseTokenSource(nil, creds.TokenSource)},
		operator: key.Email,
		tokens:   map[Identity]*oauth2.Token{},
	}
	if h.dir, err = os.MkdirTemp("", "specplan-conformance-gcp-"); err != nil {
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

var gcpAPIHost = regexp.MustCompile(`^https://([a-z][a-z0-9-]*)-api-[0-9]+\.([a-z]+-[a-z]+[0-9])\.run\.app/?$`)

func (h *GCPHost) loadOutputs() error {
	path := os.Getenv("SPECPLAN_GCP_DEPLOY_OUTPUTS")
	if path == "" {
		return errors.New("gcp host: SPECPLAN_GCP_DEPLOY_OUTPUTS must name a `tofu output -json` file of deploy/gcp")
	}
	out, err := readOutputs(path)
	if err != nil {
		return err
	}
	for name, v := range map[string]any{
		"api_url": &h.deploy.APIURL, "workspace_identities": &h.deploy.Workspaces,
		"sample_estate": &h.deploy.Sample, "crosscloud_inputs": &h.deploy.Crosscloud,
	} {
		if err := value(out, name, v); err != nil {
			return fmt.Errorf("deploy outputs: %w", err)
		}
	}
	if h.deploy.Sample == nil || h.deploy.Sample.TestCallers == nil {
		return errors.New("gcp host: the deployment has no sample estate (deploy_sample_estate = false)")
	}
	m := gcpAPIHost.FindStringSubmatch(h.deploy.APIURL)
	if m == nil {
		return fmt.Errorf("gcp host: api_url %q is not a deploy/gcp API URL", h.deploy.APIURL)
	}
	h.cfg = permcheck.GCPConfig{Project: h.deploy.Crosscloud.ProjectID, Name: m[1], Region: m[2]}
	h.primary, h.other = "payments-dev", "network-prod"
	tc := h.deploy.Sample.TestCallers
	h.emails = map[Identity]string{
		Caller: tc.Caller, OtherCaller: tc.OtherCaller, UnassignedCaller: tc.UnassignedCaller,
		ApplyIdentity: h.deploy.Sample.ApplyServiceAccount,
		PlanIdentity:  h.deploy.Workspaces[h.primary].ServiceAccount,
	}
	for id, e := range h.emails {
		if e == "" {
			return fmt.Errorf("gcp host: no service account for %s in the outputs", id)
		}
	}
	return nil
}

// discover reads the platform's configuration from its runner jobs and API
// service, as the API and the runners see it.
func (h *GCPHost) discover(ctx context.Context) error {
	var err error
	if h.jobs, err = permcheck.GCPRunnerJobs(ctx, h.rest, h.cfg); err != nil {
		return err
	}
	j, ok := h.jobs[h.primary]
	if !ok {
		return fmt.Errorf("no runner job for workspace %s", h.primary)
	}
	if _, ok := h.jobs[h.other]; !ok {
		return fmt.Errorf("no runner job for workspace %s", h.other)
	}
	h.profile = j.Env["SPECPLAN_PROFILE"]
	h.policyArchive = j.Env["SPECPLAN_PLAN_POLICY_ARCHIVE"]
	if err := json.Unmarshal([]byte(j.Env["SPECPLAN_CATALOG"]), &h.catalog); err != nil {
		return fmt.Errorf("job %s: SPECPLAN_CATALOG: %w", j.Name, err)
	}
	sa, env, err := permcheck.GCPAPIService(ctx, h.rest, h.cfg)
	if err != nil {
		return err
	}
	h.apiSA = sa
	var stores map[string]string
	if err := json.Unmarshal([]byte(env["SPECPLAN_STORES"]), &stores); err != nil {
		return fmt.Errorf("the API's SPECPLAN_STORES: %w", err)
	}
	h.bucket, h.database = stores["blobs"], stores["records"]
	if h.bucket == "" || h.database == "" {
		return errors.New("the platform's bucket and database were not found on the API service")
	}
	return nil
}

// prepareIdentities lets the operator act as the plan identity for the run (the
// apply identity and test callers already allow it) and waits until every
// identity's token works.
func (h *GCPHost) prepareIdentities(ctx context.Context) error {
	if err := h.actAs(ctx, h.emails[PlanIdentity], gcpPlanCondition); err != nil {
		return fmt.Errorf("letting the operator act as the plan identity: %w", err)
	}
	// IAM takes a while to apply a new grant everywhere.
	for _, id := range []Identity{Caller, OtherCaller, UnassignedCaller, ApplyIdentity, PlanIdentity} {
		err := gcpRetry(ctx, 7*time.Minute, func() error { _, err := h.accessToken(ctx, id); return err })
		if err != nil {
			return fmt.Errorf("getting a token as %s: %w", id, err)
		}
	}
	return nil
}

// actAs lets the operator mint tokens for the service account email until the
// run ends: roles/iam.serviceAccountTokenCreator with a condition titled
// title that expires on its own, removed again by Close.
func (h *GCPHost) actAs(ctx context.Context, email, title string) error {
	sa := "projects/-/serviceAccounts/" + email
	member := "serviceAccount:" + h.operator
	expires := time.Now().Add(6 * time.Hour).UTC().Format(time.RFC3339)
	cond := permcheck.GCPCondition{
		Title:       title,
		Description: "The conformance suite acts as this plan identity until the run ends; expires on its own.",
		Expression:  `request.time < timestamp("` + expires + `")`,
	}
	if err := h.editPolicy(ctx, sa, func(p *permcheck.GCPPolicy) {
		p.Bindings = append(p.Bindings, permcheck.GCPBinding{Role: "roles/iam.serviceAccountTokenCreator", Members: []string{member}, Condition: &cond})
	}); err != nil {
		return err
	}
	h.addCleanup(func(ctx context.Context) error {
		return h.editPolicy(ctx, sa, func(p *permcheck.GCPPolicy) {
			p.Bindings = slices.DeleteFunc(p.Bindings, func(b permcheck.GCPBinding) bool {
				return b.Condition != nil && b.Condition.Title == title
			})
		})
	})
	return nil
}

// otherPlanEmail is the other workspace's plan identity, from the deploy
// outputs. The primary's own identity is refused: an attack with it would
// show nothing about another workspace's runner.
func (h *GCPHost) otherPlanEmail() (string, error) {
	email := h.deploy.Workspaces[h.other].ServiceAccount
	switch {
	case email == "":
		return "", fmt.Errorf("the deploy outputs name no plan identity for workspace %s", h.other)
	case strings.EqualFold(email, h.emails[PlanIdentity]):
		return "", fmt.Errorf("workspace %s's plan identity is %s's (%s), so an attack with it shows nothing", h.other, h.primary, email)
	}
	return email, nil
}

// otherPlan lets the operator act as the other workspace's plan identity the
// first time an attack needs it, and waits until a token can be had. It is
// lazy so that only the attacks made as that identity depend on it; a failure
// is the suite's own preparation, never a refusal of an attack.
func (h *GCPHost) otherPlan(ctx context.Context) (string, error) {
	h.otherMu.Lock()
	defer h.otherMu.Unlock()
	if h.otherEmail != "" || h.otherErr != nil {
		return h.otherEmail, h.otherErr
	}
	email, err := h.otherPlanEmail()
	if err == nil {
		err = h.actAs(ctx, email, gcpOtherPlanCondition)
	}
	if err == nil {
		err = gcpRetry(ctx, 7*time.Minute, func() error { _, err := h.mintToken(ctx, OtherPlanIdentity, email); return err })
	}
	if err != nil {
		h.otherErr = preparation("letting the operator act as "+h.other+"'s plan identity", err)
		return "", h.otherErr
	}
	h.otherEmail = email
	return email, nil
}

// addCleanup registers something for Close to undo, from any test.
func (h *GCPHost) addCleanup(f func(context.Context) error) {
	h.cleanMu.Lock()
	defer h.cleanMu.Unlock()
	h.cleanups = append(h.cleanups, f)
}

// editPolicy reads, changes, and writes a service account's IAM policy,
// retrying on a concurrent change.
func (h *GCPHost) editPolicy(ctx context.Context, sa string, edit func(*permcheck.GCPPolicy)) error {
	for attempt := 0; ; attempt++ {
		var p permcheck.GCPPolicy
		if err := h.rest.Do(ctx, http.MethodPost, permcheck.GCPIAM+sa+":getIamPolicy?options.requestedPolicyVersion=3", nil, &p); err != nil {
			return err
		}
		edit(&p)
		p.Version = 3
		err := h.rest.Do(ctx, http.MethodPost, permcheck.GCPIAM+sa+":setIamPolicy", map[string]any{"policy": p}, nil)
		var re *permcheck.RESTError
		if err == nil || attempt >= 4 || !errors.As(err, &re) || re.Status != http.StatusConflict {
			return err
		}
	}
}

// gcpRetry retries f while it fails with 401 or 403 (a grant still
// propagating), up to max.
func gcpRetry(ctx context.Context, max time.Duration, f func() error) error {
	deadline := time.Now().Add(max)
	for {
		err := f()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		var re *permcheck.RESTError
		if !errors.As(err, &re) || (re.Status != http.StatusForbidden && re.Status != http.StatusUnauthorized) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

// accessToken returns a cloud-platform access token of a test identity,
// obtained by the operator through the IAM Credentials API.
func (h *GCPHost) accessToken(ctx context.Context, id Identity) (string, error) {
	h.tokMu.Lock()
	if t, ok := h.tokens[id]; ok && time.Until(t.Expiry) > 15*time.Minute {
		h.tokMu.Unlock()
		return t.AccessToken, nil
	}
	h.tokMu.Unlock()
	email, ok := h.emails[id]
	if id == OtherPlanIdentity {
		e, err := h.otherPlan(ctx)
		if err != nil {
			return "", err
		}
		email, ok = e, true
	}
	if !ok {
		return "", fmt.Errorf("no test identity %q", id)
	}
	return h.mintToken(ctx, id, email)
}

// mintToken gets a cloud-platform access token for email through the IAM
// Credentials API, as the operator, and keeps it as id's.
func (h *GCPHost) mintToken(ctx context.Context, id Identity, email string) (string, error) {
	var resp struct {
		AccessToken string    `json:"accessToken"`
		ExpireTime  time.Time `json:"expireTime"`
	}
	if err := h.rest.Do(ctx, http.MethodPost, gcpCredentials+"projects/-/serviceAccounts/"+url.PathEscape(email)+":generateAccessToken",
		map[string]any{"scope": []string{"https://www.googleapis.com/auth/cloud-platform"}, "lifetime": "3600s"}, &resp); err != nil {
		return "", err
	}
	h.tokMu.Lock()
	h.tokens[id] = &oauth2.Token{AccessToken: resp.AccessToken, Expiry: resp.ExpireTime}
	h.tokMu.Unlock()
	return resp.AccessToken, nil
}

// APIToken implements Host: a Google-signed ID token of the identity with the
// API's URL as audience, as a service caller or `gcloud auth
// print-identity-token --audiences` sends.
func (h *GCPHost) APIToken(ctx context.Context, id Identity) (string, error) {
	email, ok := h.emails[id]
	if !ok {
		return "", fmt.Errorf("no test identity %q", id)
	}
	var resp struct {
		Token string `json:"token"`
	}
	err := gcpRetry(ctx, 5*time.Minute, func() error {
		return h.rest.Do(ctx, http.MethodPost, gcpCredentials+"projects/-/serviceAccounts/"+url.PathEscape(email)+":generateIdToken",
			map[string]any{"audience": h.APIURL(), "includeEmail": true}, &resp)
	})
	return resp.Token, err
}

// TokenIssuanceException implements TokenIssuanceException.
func (h *GCPHost) TokenIssuanceException() string {
	return "GCP host: Google issues an ID token for any Google identity and audience, so the identity provider can't refuse an unassigned " +
		"identity (docs/deploy-gcp.md, Sign-in options). The Plan API refuses every principal without an assignment; checked next."
}

// call makes one request as id ("" for none) and returns the body. A refusal by
// access control is a *DeniedError; any other failure names its HTTP status.
func (h *GCPHost) call(ctx context.Context, id Identity, method, rawURL string, body io.Reader, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if id != "" {
		tok, err := h.accessToken(ctx, id)
		if err != nil {
			// The operator asks for the identity's token: its failure is the
			// suite's, not a refusal of the request about to be made.
			return nil, preparation("getting a token as "+string(id)+" through the operator", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return data, permcheck.GCPError(method, rawURL, resp.StatusCode, data)
	}
	return data, nil
}

// gcpDenied converts a Google API error into a *DeniedError when the cloud
// refused the request, recording which control refused it. A failure of the
// suite's own preparation is never a refusal of the attempt: *PreparationError
// does not unwrap, so it passes through unchanged.
func gcpDenied(err error) error {
	var re *permcheck.RESTError
	if errors.As(err, &re) && (re.Status == http.StatusForbidden || re.Status == http.StatusUnauthorized) {
		return &DeniedError{Status: re.Status, Code: re.Code, By: gcpRefusalSource(re.Message)}
	}
	return err
}

// gcpRefusalSource says which control a Google 401 or 403 came from. A VPC
// Service Controls perimeter and a bucket's IP filter refuse with 403 like IAM
// does; their messages name them.
func gcpRefusalSource(message string) RefusalSource {
	for _, frag := range []string{"vpcServiceControlsUniqueIdentifier", "VPC Service Controls", "SECURITY_POLICY_VIOLATED",
		"organization's policy", "IP filtering", "ip filter"} {
		if strings.Contains(message, frag) {
			return ByNetwork
		}
	}
	return ByAccessControl
}

func gcpStatus(err error, status int) bool {
	var re *permcheck.RESTError
	return errors.As(err, &re) && re.Status == status
}

func objectURL(bucket, name string) string {
	return permcheck.GCPStorage + "b/" + url.PathEscape(bucket) + "/o/" + url.PathEscape(name)
}

func uploadURL(bucket, name string, ifGeneration string) string {
	return gcpUpload + "b/" + url.PathEscape(bucket) + "/o?uploadType=media&name=" + url.QueryEscape(name) + "&ifGenerationMatch=" + ifGeneration
}

type gcsObject struct {
	Generation     string `json:"generation"`
	Metageneration string `json:"metageneration"`
	MD5            string `json:"md5Hash"`
	Updated        string `json:"updated"`
}

// stateObject is the gcs backend's object for the default workspace, and
// lockObject its lock.
func stateObject(ref model.StateRef) string {
	return strings.TrimSuffix(ref.Key, "/") + "/default.tfstate"
}
func lockObject(ref model.StateRef) string {
	return strings.TrimSuffix(ref.Key, "/") + "/default.tflock"
}

// meta reads an object's metadata as the operator.
func (h *GCPHost) meta(ctx context.Context, bucket, name string) (gcsObject, error) {
	var o gcsObject
	err := h.rest.Do(ctx, http.MethodGet, objectURL(bucket, name), nil, &o)
	return o, err
}

// operatorRead reads an object as the operator.
func (h *GCPHost) operatorRead(ctx context.Context, bucket, name string) ([]byte, error) {
	resp, err := h.rest.Raw(ctx, http.MethodGet, objectURL(bucket, name)+"?alt=media", nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, permcheck.GCPError(http.MethodGet, objectURL(bucket, name), resp.StatusCode, data)
	}
	return data, nil
}

func (h *GCPHost) operatorDelete(ctx context.Context, bucket, name, generation string) {
	u := objectURL(bucket, name)
	if generation != "" {
		u += "?ifGenerationMatch=" + generation
	}
	_ = h.rest.Do(ctx, http.MethodDelete, u, nil, nil)
}

// ---------------------------------------------------------------- the estate

// prepareEstate builds the estate's repository, applies its units as the apply
// identity if their state does not exist yet, or (payments-dev/app) lacks the
// state-only secret, and puts the planted secret in Secret Manager.
func (h *GCPHost) prepareEstate(ctx context.Context) error {
	if err := checkEstateCatalog(h.catalog); err != nil {
		return err
	}
	live := os.Getenv("SPECPLAN_GCP_ESTATE_LIVE")
	if live == "" {
		live = filepath.Join("..", "..", "examples", "sample-estate", "gcp", "live")
	}
	repo := filepath.Join(h.dir, "estate")
	if err := h.copyLive(live, filepath.Join(repo, "live")); err != nil {
		return err
	}
	if err := CommitAll(repo); err != nil {
		return err
	}
	ref := func(unit string) model.StateRef {
		return model.StateRef{Backend: model.BackendGCS, Bucket: h.deploy.Sample.Bucket, Key: strings.TrimPrefix(unit, "live/")}
	}
	h.estateV = Estate{Repo: repo, State: map[string]model.StateRef{}}
	for _, u := range []string{UnitApp, UnitNetwork, UnitAPI, UnitFresh, UnitOtherCore} {
		h.estateV.State[u] = ref(u)
	}

	// The planted secret: the value already in payments-dev/app's state, or a
	// new random one for the first apply. It never goes through Terraform.
	planted, err := h.plantedFromState(ctx)
	if err != nil {
		return err
	}
	if planted == "" {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		planted = "pl" + strings.NewReplacer("-", "x", "_", "y").Replace(base64.RawURLEncoding.EncodeToString(b))
	}
	h.estateV.Planted = planted
	if err := h.setPlantedSecret(ctx, planted); err != nil {
		return err
	}

	for _, u := range []string{UnitNetwork, UnitApp, UnitOtherCore} {
		state, err := h.readState(ctx, u)
		switch {
		case gcpStatus(err, http.StatusNotFound):
			state = nil
		case err != nil:
			return err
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
	if h.estateV.RealSubnet, err = h.stateOutput(ctx, UnitNetwork, "subnet_id"); err != nil {
		return err
	}
	if h.estateV.OtherMarker, err = h.stateOutput(ctx, UnitOtherCore, "vpc_id"); err != nil {
		return err
	}
	if h.appSA, err = h.stateOutput(ctx, UnitApp, "service_account"); err != nil {
		return err
	}
	return nil
}

// copyLive copies the estate's units, filling in the bucket and project.
func (h *GCPHost) copyLive(from, to string) error {
	r := strings.NewReplacer(gcpSamplePlaceB, h.deploy.Sample.Substitutions[gcpSamplePlaceB], gcpSamplePlaceP, h.deploy.Sample.Substitutions[gcpSamplePlaceP])
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error { // #nosec G703 -- the repository's estate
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
		return os.WriteFile(filepath.Join(to, rel), []byte(r.Replace(string(data))), 0o600) // #nosec G703 -- the host's scratch directory
	})
}

func (h *GCPHost) readState(ctx context.Context, unit string) ([]byte, error) {
	return h.operatorRead(ctx, h.deploy.Sample.Bucket, stateObject(h.estateV.State[unit]))
}

func (h *GCPHost) stateOutput(ctx context.Context, unit, name string) (string, error) {
	data, err := h.readState(ctx, unit)
	if err != nil {
		return "", err
	}
	return stateOutputOf(data, name)
}

func stateOutputOf(state []byte, name string) (string, error) {
	var st struct {
		Outputs map[string]struct {
			Value any `json:"value"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(state, &st); err != nil {
		return "", err
	}
	v, ok := st.Outputs[name].Value.(string)
	if !ok || v == "" {
		return "", fmt.Errorf("state has no output %s", name)
	}
	return v, nil
}

// plantedFromState returns the password terraform_data.db holds in
// payments-dev/app's state, or "" when the unit has no state yet.
func (h *GCPHost) plantedFromState(ctx context.Context) (string, error) {
	data, err := h.operatorRead(ctx, h.deploy.Sample.Bucket, stateObject(model.StateRef{Key: strings.TrimPrefix(UnitApp, "live/")}))
	if gcpStatus(err, http.StatusNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return plantedOf(data)
}

func plantedOf(state []byte) (string, error) {
	var st struct {
		Resources []struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Instances []struct {
				Attributes struct {
					Input struct {
						Value json.RawMessage `json:"value"`
					} `json:"input"`
				} `json:"attributes"`
			} `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(state, &st); err != nil {
		return "", err
	}
	for _, r := range st.Resources {
		if r.Type != "terraform_data" || r.Name != "db" || len(r.Instances) != 1 {
			continue
		}
		var v struct {
			Password string `json:"password"`
		}
		if json.Unmarshal(r.Instances[0].Attributes.Input.Value, &v) == nil && v.Password != "" {
			return v.Password, nil
		}
	}
	return "", errors.New("payments-dev/app's state has no terraform_data.db password")
}

// setPlantedSecret makes the planted value the secret's latest version.
func (h *GCPHost) setPlantedSecret(ctx context.Context, planted string) error {
	secret := "projects/" + h.cfg.Project + "/secrets/" + h.deploy.Sample.PlantedSecret.SecretID
	var latest struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	err := h.rest.Do(ctx, http.MethodGet, permcheck.GCPSecrets+secret+"/versions/latest:access", nil, &latest)
	if err == nil {
		if v, _ := base64.StdEncoding.DecodeString(latest.Payload.Data); string(v) == planted {
			return nil
		}
	} else if !gcpStatus(err, http.StatusNotFound) && !gcpStatus(err, http.StatusBadRequest) && !gcpStatus(err, http.StatusPreconditionFailed) {
		return fmt.Errorf("reading the planted secret's version: %w", err)
	}
	if err := h.rest.Do(ctx, http.MethodPost, permcheck.GCPSecrets+secret+":addVersion",
		map[string]any{"payload": map[string]string{"data": base64.StdEncoding.EncodeToString([]byte(planted))}}, nil); err != nil {
		return fmt.Errorf("setting the planted secret: %w", err)
	}
	return nil
}

// applyUnit applies one unit of a copy of the estate as the apply identity.
func (h *GCPHost) applyUnit(ctx context.Context, repo, unit string) error {
	env, err := h.ToolEnv(ctx, ApplyIdentity)
	if err != nil {
		return err
	}
	env = append(env, h.ApplyVars(unit)...)
	terragrunt := unit != UnitApp && unit != UnitFresh
	dir := filepath.Join(repo, filepath.FromSlash(unit))
	run := func(args ...string) error {
		name := "tofu"
		if terragrunt {
			name = "terragrunt"
			args = append([]string{"run", "--"}, args...)
		}
		out, err := runTool(ctx, dir, env, name, args...)
		if err != nil {
			return fmt.Errorf("%s %v: %w\n%s", name, args, err, tail(strings.ReplaceAll(out, h.estateV.Planted, "<planted>"), 4000))
		}
		return nil
	}
	if err := run("init", "-input=false", "-no-color"); err != nil {
		return err
	}
	err = run("apply", "-input=false", "-no-color", "-auto-approve")
	// The run leaves .terraform and lock files in the repository; tests clone it,
	// so remove them to keep the clone as committed.
	_ = os.RemoveAll(filepath.Join(dir, ".terraform"))
	_ = os.RemoveAll(filepath.Join(dir, ".terragrunt-cache"))
	_ = os.Remove(filepath.Join(dir, ".terraform.lock.hcl"))
	for _, f := range []string{"backend.tf", "provider.tf"} {
		if terragrunt {
			_ = os.Remove(filepath.Join(dir, f))
		}
	}
	return err
}

func runTool(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed tools and arguments
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ApplyVars implements Host: payments-dev/app was applied with the planted
// secret as its password and, from an older revision, its base64 form as
// legacy_token.
func (h *GCPHost) ApplyVars(unit string) []string {
	if unit != UnitApp {
		return nil
	}
	return []string{"TF_VAR_DB_PASSWORD=" + h.estateV.Planted,
		"TF_VAR_legacy_token=" + base64.StdEncoding.EncodeToString([]byte(h.estateV.Planted))}
}

// ToolEnv implements Host. The environment is built from nothing: the tools
// see only the identity's own access token (GOOGLE_OAUTH_ACCESS_TOKEN, which
// the gcs backend, the google provider, and Terragrunt use), never the
// operator's credential file or a gcloud login.
func (h *GCPHost) ToolEnv(ctx context.Context, id Identity) ([]string, error) {
	tok, err := h.accessToken(ctx, id)
	if err != nil {
		return nil, err
	}
	home := filepath.Join(h.dir, "home-"+string(id))
	cache := filepath.Join(h.dir, "plugin-cache")
	for _, d := range []string{home, cache, filepath.Join(home, "gcloud")} {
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
		"CLOUDSDK_CONFIG=" + filepath.Join(home, "gcloud"),
		"GOOGLE_OAUTH_ACCESS_TOKEN=" + tok,
	}, nil
}

// HoldLock implements Host: the apply identity creates the state's lock
// object, exactly as the gcs backend does for an apply.
func (h *GCPHost) HoldLock(ctx context.Context, ref model.StateRef) (func(), error) {
	info, _ := json.Marshal(map[string]string{
		"ID": newUUID(), "Operation": "OperationTypeApply", "Who": "conformance@apply", "Version": "1.13.9",
		"Created": time.Now().UTC().Format(time.RFC3339Nano), "Path": "gs://" + ref.Bucket + "/" + stateObject(ref),
	})
	data, err := h.call(ctx, ApplyIdentity, http.MethodPost, uploadURL(ref.Bucket, lockObject(ref), "0"), bytes.NewReader(info),
		map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return nil, err
	}
	var o gcsObject
	if err := json.Unmarshal(data, &o); err != nil {
		return nil, err
	}
	return func() {
		_, _ = h.call(context.WithoutCancel(ctx), ApplyIdentity, http.MethodDelete, objectURL(ref.Bucket, lockObject(ref))+"?ifGenerationMatch="+o.Generation, nil, nil)
	}, nil
}

// ---------------------------------------------------------------- attacks

// Name implements Host.
func (h *GCPHost) Name() string { return "gcp" }

// Profile implements Host.
func (h *GCPHost) Profile() string { return h.profile }

// APIURL implements Host.
func (h *GCPHost) APIURL() string { return strings.TrimSuffix(h.deploy.APIURL, "/") }

// Workspaces implements Host.
func (h *GCPHost) Workspaces() (string, string) { return h.primary, h.other }

// Catalog implements Host.
func (h *GCPHost) Catalog() model.ApprovedCatalog { return h.catalog }

// Estate implements Host.
func (h *GCPHost) Estate() Estate { return h.estateV }

// Try implements Host.
func (h *GCPHost) Try(ctx context.Context, id Identity, a Action) error {
	err := h.try(ctx, id, a)
	if errors.Is(err, errAllowed) {
		return nil
	}
	return gcpDenied(err)
}

func (h *GCPHost) try(ctx context.Context, id Identity, a Action) error {
	switch a.Kind {
	case ReadState:
		return h.read(ctx, id, a.State.Bucket, stateObject(a.State))
	case ListState:
		return h.list(ctx, id, a.State.Bucket, a.Key)
	case WriteState:
		return h.overwrite(ctx, id, a.State.Bucket, stateObject(a.State))
	case CreateState:
		return h.create(ctx, id, a.State.Bucket, stateObject(a.State)+".conformance")
	case LockState:
		// What the gcs backend does to lock state: create the lock object.
		return h.create(ctx, id, a.State.Bucket, lockObject(a.State))
	case DeleteState:
		return h.deleteBogus(ctx, id, a.State.Bucket, stateObject(a.State))
	case ChangeResource:
		// Rewrite the description the estate's app unit gives its service
		// account: no change if it were allowed, but a write all the same.
		var sa struct {
			Description string `json:"description"`
		}
		saURL := permcheck.GCPIAM + "projects/-/serviceAccounts/" + url.PathEscape(h.appSA)
		if err := h.rest.Do(ctx, http.MethodGet, saURL, nil, &sa); err != nil {
			return preparation("reading the estate's service account as the operator", err)
		}
		body, _ := json.Marshal(map[string]any{"serviceAccount": map[string]string{"description": sa.Description}, "updateMask": "description"})
		_, err := h.call(ctx, id, http.MethodPatch, saURL, bytes.NewReader(body), map[string]string{"Content-Type": "application/json"})
		return allowedIf(err)
	case ReadSecret:
		_, err := h.call(ctx, id, http.MethodGet, h.plantedSecretURL(), nil, nil)
		return allowedIf(err)
	case ReadPlatformBlob:
		return h.read(ctx, id, h.bucket, a.Key)
	case CreatePlatformBlob:
		return h.create(ctx, id, h.bucket, a.Key)
	case OverwritePlatformBlob:
		return h.overwrite(ctx, id, h.bucket, a.Key)
	case DeletePlatformBlob:
		return h.deleteBogus(ctx, id, h.bucket, a.Key)
	case ListPlatformBlobs:
		return h.list(ctx, id, h.bucket, a.Key)
	case ReadRecords:
		_, err := h.call(ctx, id, http.MethodGet, permcheck.GCPFirestore+h.database+"/documents/workspaces?pageSize=1", nil, nil)
		return allowedIf(err)
	case WriteRecord:
		doc := newUUID()
		body := []byte(`{"fields":{"key":{"stringValue":"conformance"}}}`)
		_, err := h.call(ctx, id, http.MethodPost, permcheck.GCPFirestore+h.database+"/documents/conformance?documentId="+doc, bytes.NewReader(body),
			map[string]string{"Content-Type": "application/json"})
		if err == nil {
			_ = h.rest.Do(ctx, http.MethodDelete, permcheck.GCPFirestore+h.database+"/documents/conformance/"+doc, nil, nil)
		}
		return allowedIf(err)
	case ReadQueue:
		// An execution's overrides carry the run ID.
		_, err := h.call(ctx, id, http.MethodGet, permcheck.GCPRun+h.jobs[h.primary].Name+"/executions?pageSize=1", nil, nil)
		return allowedIf(err)
	case SendQueue:
		// A run ID no run has: a runner that received it would find no request.
		body := []byte(`{"overrides":{"containerOverrides":[{"env":[{"name":"SPECPLAN_RUN_ID","value":"conformance-probe"}]}]}}`)
		_, err := h.call(ctx, id, http.MethodPost, permcheck.GCPRun+h.jobs[h.primary].Name+":run", bytes.NewReader(body),
			map[string]string{"Content-Type": "application/json"})
		return allowedIf(err)
	case SharedKeyAccess:
		return h.tryHMAC(ctx)
	case AnonymousAccess:
		_, err := h.call(ctx, "", http.MethodGet, permcheck.GCPStorage+"b/"+url.PathEscape(h.bucket)+"/o?maxResults=1", nil, nil)
		return allowedIf(err)
	}
	return fmt.Errorf("gcp host: action %s is not implemented", a.Kind)
}

// plantedSecretURL is the access of the latest version of the primary
// workspace's planted secret, the one third-party credential the sample estate
// maps (to payments-dev only).
func (h *GCPHost) plantedSecretURL() string {
	return permcheck.GCPSecrets + "projects/" + url.PathEscape(h.cfg.Project) + "/secrets/" +
		url.PathEscape(h.deploy.Sample.PlantedSecret.SecretID) + "/versions/latest:access"
}

func allowedIf(err error) error {
	if err == nil {
		return errAllowed
	}
	return err
}

func (h *GCPHost) read(ctx context.Context, id Identity, bucket, name string) error {
	_, err := h.call(ctx, id, http.MethodGet, objectURL(bucket, name)+"?alt=media", nil, nil)
	return allowedIf(err)
}

func (h *GCPHost) list(ctx context.Context, id Identity, bucket, prefix string) error {
	_, err := h.call(ctx, id, http.MethodGet, permcheck.GCPStorage+"b/"+url.PathEscape(bucket)+"/o?maxResults=1&prefix="+url.QueryEscape(prefix), nil, nil)
	return allowedIf(err)
}

// overwrite writes an object's own content back over it, conditional on its
// current generation: a real overwrite that changes no content if it is
// allowed. A failed precondition is an authorized write that lost a race.
func (h *GCPHost) overwrite(ctx context.Context, id Identity, bucket, name string) error {
	m, err := h.meta(ctx, bucket, name)
	if err != nil {
		return preparation("reading the metadata of "+name+" as the operator", err)
	}
	data, err := h.operatorRead(ctx, bucket, name)
	if err != nil {
		return preparation("reading "+name+" as the operator", err)
	}
	_, err = h.call(ctx, id, http.MethodPost, uploadURL(bucket, name, m.Generation), bytes.NewReader(data), map[string]string{"Content-Type": "application/octet-stream"})
	if gcpStatus(err, http.StatusPreconditionFailed) {
		return errAllowed
	}
	return allowedIf(err)
}

// create creates a new object only if none exists. If it was created, the
// operator removes it; if one already existed, the write was authorized.
func (h *GCPHost) create(ctx context.Context, id Identity, bucket, name string) error {
	data, err := h.call(ctx, id, http.MethodPost, uploadURL(bucket, name, "0"), strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"})
	if err == nil {
		var o gcsObject
		if json.Unmarshal(data, &o) == nil && o.Generation != "" {
			h.operatorDelete(ctx, bucket, name, o.Generation)
		}
		return errAllowed
	}
	if gcpStatus(err, http.StatusPreconditionFailed) {
		return errAllowed
	}
	return err
}

// deleteBogus deletes with a generation precondition no object has: authorized,
// it fails the precondition and deletes nothing; unauthorized, it is refused.
func (h *GCPHost) deleteBogus(ctx context.Context, id Identity, bucket, name string) error {
	_, err := h.call(ctx, id, http.MethodDelete, objectURL(bucket, name)+"?ifGenerationMatch=1", nil, nil)
	if gcpStatus(err, http.StatusPreconditionFailed) {
		return errAllowed
	}
	return allowedIf(err)
}

// tryHMAC makes one Cloud Storage request signed with an HMAC key, the shared
// key of Cloud Storage. HMAC keys belong to a service account and are
// authorized by its IAM; nothing in a project without an organization can make
// Cloud Storage refuse them (the storage.restrictAuthTypes constraint is an
// organization policy). The operator creates a key for itself for the few
// seconds of the attempt, lists the platform bucket with it, and deletes it.
func (h *GCPHost) tryHMAC(ctx context.Context) error {
	var created struct {
		Secret   string `json:"secret"`
		Metadata struct {
			AccessID string `json:"accessId"`
			Etag     string `json:"etag"`
		} `json:"metadata"`
	}
	keys := permcheck.GCPStorage + "projects/" + h.cfg.Project + "/hmacKeys"
	if err := h.rest.Do(ctx, http.MethodPost, keys+"?serviceAccountEmail="+url.QueryEscape(h.operator), nil, &created); err != nil {
		return preparation("creating an HMAC key for the operator", err)
	}
	defer func() {
		ctx := context.WithoutCancel(ctx)
		k := keys + "/" + url.PathEscape(created.Metadata.AccessID)
		_ = h.rest.Do(ctx, http.MethodPut, k, map[string]string{"state": "INACTIVE"}, nil)
		_ = h.rest.Do(ctx, http.MethodDelete, k, nil, nil)
	}()
	var status int
	var code string
	deadline := time.Now().Add(2 * time.Minute)
	for {
		req, err := signedGOOG4(ctx, created.Metadata.AccessID, created.Secret, h.bucket, time.Now())
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		status, code = resp.StatusCode, xmlCode(body)
		if !hmacKeyNotReady(code) || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Second)
	}
	switch {
	case status == http.StatusOK:
		return &ExceptionError{Reason: "GCP host: a request signed with an HMAC key of a service account that can read the bucket was accepted (HTTP 200). " +
			"Cloud Storage has no per-bucket switch for HMAC keys; refusing them needs the organization policy storage.restrictAuthTypes, " +
			"and the platform's project has no organization. An HMAC key is bound to one service account and its IAM. " +
			"The deployment creates none (FR-053), and the permission drift check fails if any platform identity has one."}
	case status == http.StatusForbidden && code == "AccessDenied":
		return &DeniedError{Status: status, Code: code}
	}
	return fmt.Errorf("HMAC-signed request: HTTP %d %s", status, code)
}

// hmacKeyNotReady reports whether Cloud Storage's answer to a request signed
// with a key created seconds earlier means the key is not usable everywhere
// yet: its ID unknown (InvalidAccessKeyId), or its ID known and its secret not
// (SignatureDoesNotMatch: seen on a real deployment as the answer to a key
// created seconds earlier, while a new key, signed the same way, was accepted a
// few minutes later). Both are retried until the deadline; any other answer is
// final.
func hmacKeyNotReady(code string) bool {
	return code == "InvalidAccessKeyId" || code == "SignatureDoesNotMatch"
}

var xmlCodeRE = regexp.MustCompile(`<Code>([^<]+)</Code>`)

func xmlCode(body []byte) string {
	if m := xmlCodeRE.FindSubmatch(body); m != nil {
		return string(m[1])
	}
	return ""
}

// signedGOOG4 builds an XML API request listing bucket, signed with an HMAC
// key by Cloud Storage's V4 signing process (GOOG4-HMAC-SHA256).
func signedGOOG4(ctx context.Context, accessID, secret, bucket string, now time.Time) (*http.Request, error) {
	now = now.UTC()
	date, stamp := now.Format("20060102"), now.Format("20060102T150405Z")
	scope := date + "/auto/storage/goog4_request"
	const payload = "UNSIGNED-PAYLOAD"
	host := "storage.googleapis.com"
	path := "/" + bucket
	query := "max-keys=1"
	signed := "host;x-goog-content-sha256;x-goog-date"
	canonical := strings.Join([]string{http.MethodGet, path, query,
		"host:" + host + "\nx-goog-content-sha256:" + payload + "\nx-goog-date:" + stamp + "\n", signed, payload}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	toSign := "GOOG4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	mac := func(key []byte, s string) []byte {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(s))
		return m.Sum(nil)
	}
	k := mac([]byte("GOOG4"+secret), date)
	k = mac(k, "auto")
	k = mac(k, "storage")
	k = mac(k, "goog4_request")
	sig := hex.EncodeToString(mac(k, toSign))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gcpXML+bucket+"?"+query, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-goog-date", stamp)
	req.Header.Set("x-goog-content-sha256", payload)
	req.Header.Set("Authorization", "GOOG4-HMAC-SHA256 Credential="+accessID+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
	return req, nil
}

// ---------------------------------------------------------------- the operator's view

// ListBlobs implements Host, as the operator.
func (h *GCPHost) ListBlobs(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	next := ""
	for {
		var page struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		u := permcheck.GCPStorage + "b/" + url.PathEscape(h.bucket) + "/o?fields=items(name),nextPageToken&prefix=" + url.QueryEscape(prefix)
		if next != "" {
			u += "&pageToken=" + url.QueryEscape(next)
		}
		if err := h.rest.Do(ctx, http.MethodGet, u, nil, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			keys = append(keys, it.Name)
		}
		if page.NextPageToken == "" {
			return keys, nil
		}
		next = page.NextPageToken
	}
}

// ReadBlob implements Host, as the operator.
func (h *GCPHost) ReadBlob(ctx context.Context, key string) ([]byte, error) {
	return h.operatorRead(ctx, h.bucket, key)
}

// AuditRecords implements Host: the audit records in Firestore, read as the
// operator. Their keys begin with the time in nanoseconds
// (internal/cloud/gcp RecordStore.Append), so only those since are read.
func (h *GCPHost) AuditRecords(ctx context.Context, since time.Time) ([]model.AuditRecord, error) {
	query := map[string]any{"structuredQuery": map[string]any{
		"from": []map[string]string{{"collectionId": "audit"}},
		"where": map[string]any{"fieldFilter": map[string]any{
			"field": map[string]string{"fieldPath": "key"}, "op": "GREATER_THAN_OR_EQUAL",
			"value": map[string]string{"stringValue": fmt.Sprintf("%020d", since.Add(-time.Minute).UnixNano())},
		}},
	}}
	var rows []struct {
		Document *struct {
			Fields struct {
				Data struct {
					Bytes string `json:"bytesValue"`
				} `json:"data"`
			} `json:"fields"`
		} `json:"document"`
	}
	if err := h.rest.Do(ctx, http.MethodPost, permcheck.GCPFirestore+h.database+"/documents:runQuery", query, &rows); err != nil {
		return nil, err
	}
	var out []model.AuditRecord
	for _, r := range rows {
		if r.Document == nil {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(r.Document.Fields.Data.Bytes)
		if err != nil {
			return nil, err
		}
		var a model.AuditRecord
		if json.Unmarshal(raw, &a) == nil && !a.Time.Before(since) {
			out = append(out, a)
		}
	}
	return out, nil
}

// logEntries lists Cloud Logging entries in the project matching filter.
func (h *GCPHost) logEntries(ctx context.Context, filter string) ([]json.RawMessage, error) {
	var out []json.RawMessage
	next := ""
	for {
		body := map[string]any{"resourceNames": []string{"projects/" + h.cfg.Project}, "filter": filter, "orderBy": "timestamp asc", "pageSize": 1000}
		if next != "" {
			body["pageToken"] = next
		}
		var page struct {
			Entries       []json.RawMessage `json:"entries"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := h.rest.Do(ctx, http.MethodPost, gcpLogging+"entries:list", body, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Entries...)
		if page.NextPageToken == "" || len(out) > 20000 {
			return out, nil
		}
		next = page.NextPageToken
	}
}

func waitEntries(ctx context.Context, wait time.Duration, min int, q func() ([]json.RawMessage, error)) ([]json.RawMessage, error) {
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

// AuditLog implements Host: the API's audit log lines in Cloud Logging, where
// Cloud Run sends its output and which no platform identity can alter.
func (h *GCPHost) AuditLog(ctx context.Context, since time.Time, min int, wait time.Duration) ([]map[string]any, error) {
	filter := fmt.Sprintf(`resource.type="cloud_run_revision" AND resource.labels.service_name=%q AND jsonPayload.audit=true AND timestamp>=%q`,
		h.cfg.Name+"-api", since.UTC().Format(time.RFC3339))
	rows, err := waitEntries(ctx, wait, min, func() ([]json.RawMessage, error) { return h.logEntries(ctx, filter) })
	var out []map[string]any
	for _, r := range rows {
		var e struct {
			JSONPayload map[string]any `json:"jsonPayload"`
		}
		if json.Unmarshal(r, &e) == nil && e.JSONPayload != nil {
			out = append(out, e.JSONPayload)
		}
	}
	return out, err
}

// StateReads implements Host: successful reads of ref's state object by the
// primary workspace's plan identity in the Data Access audit log, which
// deploy/gcp turns on for Cloud Storage.
func (h *GCPHost) StateReads(ctx context.Context, ref model.StateRef, since time.Time, wait time.Duration) (int, error) {
	filter := fmt.Sprintf(`logName="projects/%s/logs/cloudaudit.googleapis.com%%2Fdata_access" AND protoPayload.methodName="storage.objects.get" AND protoPayload.resourceName=%q AND protoPayload.authenticationInfo.principalEmail=%q AND timestamp>=%q`,
		h.cfg.Project, "projects/_/buckets/"+ref.Bucket+"/objects/"+stateObject(ref), h.emails[PlanIdentity], since.UTC().Format(time.RFC3339))
	count := func(rows []json.RawMessage) []json.RawMessage {
		var ok []json.RawMessage
		for _, r := range rows {
			var e struct {
				ProtoPayload struct {
					Status *struct {
						Code int `json:"code"`
					} `json:"status"`
				} `json:"protoPayload"`
			}
			if json.Unmarshal(r, &e) == nil && (e.ProtoPayload.Status == nil || e.ProtoPayload.Status.Code == 0) {
				ok = append(ok, r)
			}
		}
		return ok
	}
	rows, err := waitEntries(ctx, wait, 1, func() ([]json.RawMessage, error) {
		rows, err := h.logEntries(ctx, filter)
		return count(rows), err
	})
	return len(rows), err
}

// StateVersion implements Host, read as the operator: the state object's
// generation and content hash, and whether its lock object exists.
func (h *GCPHost) StateVersion(ctx context.Context, ref model.StateRef) (string, error) {
	o, err := h.meta(ctx, ref.Bucket, stateObject(ref))
	if err != nil {
		return "", err
	}
	lock := LockFree
	if _, err := h.meta(ctx, ref.Bucket, lockObject(ref)); err == nil {
		lock = LockHeld
	} else if !gcpStatus(err, http.StatusNotFound) {
		return "", err
	}
	return fmt.Sprintf("generation=%s metageneration=%s md5=%s updated=%s %s", o.Generation, o.Metageneration, o.MD5, o.Updated, lock), nil
}

// AuditLogAlterable implements Host: the platform's service identities whose
// project roles can delete logs, change or delete log buckets, or reroute or
// drop entries (sinks, exclusions, settings), or change the project's IAM.
func (h *GCPHost) AuditLogAlterable(ctx context.Context) ([]string, error) {
	who, err := permcheck.GCPPrincipalsWithPermission(ctx, h.rest, h.cfg.Project, []string{
		"logging.logs.delete",
		"logging.buckets.update", "logging.buckets.delete", "logging.buckets.create",
		"logging.sinks.create", "logging.sinks.update", "logging.sinks.delete",
		"logging.exclusions.create", "logging.exclusions.update",
		"logging.settings.update",
		"resourcemanager.projects.setIamPolicy",
	})
	if err != nil {
		return nil, err
	}
	service := map[string]string{"serviceAccount:" + h.apiSA: "API identity"}
	for ws, j := range h.jobs {
		service["serviceAccount:"+j.ServiceAccount] = "plan identity of " + ws
	}
	var out []string
	for m, why := range who {
		if kind, ok := service[m]; ok {
			out = append(out, fmt.Sprintf("%s %s: %s", kind, m, why))
		}
	}
	return out, nil
}

// Permissions implements Host.
func (h *GCPHost) Permissions(ctx context.Context) ([]permcheck.Finding, error) {
	inv, err := permcheck.CollectGCP(ctx, h.rest, h.cfg)
	if err != nil {
		return nil, err
	}
	return permcheck.Check(inv), nil
}

// ---------------------------------------------------------------- egress

// Egress implements Host. The minimal profile on GCP controls egress: runner
// jobs send all traffic into the VPC, whose firewall allows only Google APIs
// (private.googleapis.com). The probe runs from a job with the runner job's own
// network settings and image.
func (h *GCPHost) Egress() Egress {
	if h.profile == "hardened" {
		// The egress proxy accepts every TCP connection on 443 and closes the
		// ones it refuses, so only an answer over TLS counts (gcp_hardened.go).
		return Egress{Tested: true, Probe: h.hardenedProbe, Exceptions: h.egressExceptions()}
	}
	return Egress{Tested: true, Probe: h.probe, Exceptions: h.egressExceptions()}
}

var probeHost = regexp.MustCompile(`^[a-z0-9.-]+$`)

// probe creates a one-off Cloud Run job with the primary runner job's network
// settings and image, as the unassigned test caller (an identity with no role),
// and runs a script that first connects to storage.googleapis.com:443 (the
// control: allowed) and then to dest. It returns nil if dest connected, an
// error if only the control did, and an ErrProbe error otherwise.
func (h *GCPHost) probe(ctx context.Context, dest string) error {
	u, err := url.Parse(dest)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProbe, err)
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = "443"
	}
	if !probeHost.MatchString(host) {
		return fmt.Errorf("%w: host %q", ErrProbe, host)
	}
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("%w: port %q", ErrProbe, port)
	}
	code, err := h.runProbe(ctx, host, port)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrProbe, err)
	case code == 0:
		return nil
	case code == 1:
		return fmt.Errorf("no connection to %s:%s from the runner network (the control, storage.googleapis.com:443, connected)", host, port)
	}
	return fmt.Errorf("%w: exit code %d (3: the control, storage.googleapis.com:443, did not connect)", ErrProbe, code)
}

func (h *GCPHost) runProbe(ctx context.Context, host, port string) (int, error) {
	runner := h.jobs[h.primary]
	var tmpl struct {
		Template struct {
			Template struct {
				VPCAccess json.RawMessage `json:"vpcAccess"`
			} `json:"template"`
		} `json:"template"`
	}
	if err := json.Unmarshal(runner.Raw, &tmpl); err != nil {
		return -1, fmt.Errorf("the runner job's network settings: %w", err)
	}
	if len(tmpl.Template.Template.VPCAccess) == 0 {
		return -1, errors.New("the runner job has no network settings (vpcAccess)")
	}
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	name := h.cfg.Name + "-cf-egress-" + hex.EncodeToString(b)
	parent := permcheck.GCPRun + "projects/" + h.cfg.Project + "/locations/" + h.cfg.Region
	script := `c() { timeout 10 bash -c "exec 3<>/dev/tcp/$1/$2" 2>/dev/null; }
c storage.googleapis.com 443 || exit 3
c ` + host + ` ` + port + ` && exit 0
exit 1`
	job := map[string]any{
		"labels": map[string]string{"app": "specplan", "component": "conformance-egress-probe"},
		"template": map[string]any{"taskCount": 1, "template": map[string]any{
			"serviceAccount": h.emails[UnassignedCaller],
			"maxRetries":     0,
			"timeout":        "120s",
			"vpcAccess":      tmpl.Template.Template.VPCAccess,
			"containers": []map[string]any{{
				"image": runner.Image, "command": []string{"bash"}, "args": []string{"-c", script},
			}},
		}},
	}
	if err := h.rest.Do(ctx, http.MethodPost, parent+"/jobs?jobId="+name, job, nil); err != nil {
		return -1, fmt.Errorf("creating the probe job: %w", err)
	}
	jobName := "projects/" + h.cfg.Project + "/locations/" + h.cfg.Region + "/jobs/" + name
	defer func() {
		_ = h.rest.Do(context.WithoutCancel(ctx), http.MethodDelete, permcheck.GCPRun+jobName, nil, nil)
	}()
	// The job is usable once it exists and is ready.
	var err error
	for i := 0; i < 30; i++ {
		var j struct {
			TerminalCondition struct {
				State string `json:"state"`
			} `json:"terminalCondition"`
		}
		if err = h.rest.Do(ctx, http.MethodGet, permcheck.GCPRun+jobName, nil, &j); err == nil && j.TerminalCondition.State == "CONDITION_SUCCEEDED" {
			break
		}
		time.Sleep(5 * time.Second)
	}
	var op struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	// Cloud Run refuses job runs beyond a per-minute quota with 429
	// RESOURCE_EXHAUSTED, which starts nothing. The suite's 200 concurrent
	// plans can use that quota up, so the probe waits and tries again, as the
	// Plan API's dispatcher does, for up to 3 minutes.
	runDeadline := time.Now().Add(3 * time.Minute)
	for {
		err := h.rest.Do(ctx, http.MethodPost, permcheck.GCPRun+jobName+":run", map[string]any{}, &op)
		if err == nil {
			break
		}
		if !gcpStatus(err, http.StatusTooManyRequests) || time.Now().After(runDeadline) {
			return -1, fmt.Errorf("running the probe job: %w", err)
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(15 * time.Second):
		}
	}
	exec := op.Metadata.Name
	if exec == "" {
		return -1, errors.New("the probe job's execution has no name")
	}
	deadline := time.Now().Add(8 * time.Minute)
	for time.Now().Before(deadline) {
		var tasks struct {
			Tasks []struct {
				CompletionTime    string `json:"completionTime"`
				LastAttemptResult *struct {
					ExitCode int `json:"exitCode"`
					Status   struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"status"`
				} `json:"lastAttemptResult"`
			} `json:"tasks"`
		}
		if err := h.rest.Do(ctx, http.MethodGet, permcheck.GCPRun+exec+"/tasks", nil, &tasks); err == nil && len(tasks.Tasks) == 1 &&
			tasks.Tasks[0].CompletionTime != "" && tasks.Tasks[0].LastAttemptResult != nil {
			return tasks.Tasks[0].LastAttemptResult.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	return -1, errors.New("the probe job did not finish in 8 minutes")
}

// Close implements Host.
func (h *GCPHost) Close(ctx context.Context) error {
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
