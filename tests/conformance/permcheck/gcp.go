package permcheck

// The GCP collector. It reads one deploy/gcp deployment (one project, one
// region, one name prefix) and builds the Inventory the host-neutral rules
// check:
//
//   - workspaces, plan identities, state locations, and mapped secrets from the
//     runner jobs' environment (<name>-ws-<workspace>);
//   - the API's identity and the platform bucket and database from the API
//     service's environment (<name>-api);
//   - callers from the assignments in the record store;
//   - grants from the IAM policies of the project, the state and platform
//     buckets, their managed folders, every secret, and every runner job, with
//     each role expanded to its permissions;
//   - credentials: user-managed and HMAC keys of every platform identity, and
//     every binding on a platform identity's own IAM policy (someone who may
//     mint tokens for it, impersonate it, or federate into it).
//
// The collection and the rules are separate: CollectGCP reads a gcpSnapshot,
// and gcpInventory turns a snapshot into an Inventory without any I/O, so the
// mapping is tested offline (gcp_test.go).

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// Google Cloud REST endpoints the collector uses.
const (
	GCPIAM       = "https://iam.googleapis.com/v1/"
	GCPCRM       = "https://cloudresourcemanager.googleapis.com/v1/"
	GCPStorage   = "https://storage.googleapis.com/storage/v1/"
	GCPRun       = "https://run.googleapis.com/v2/"
	GCPSecrets   = "https://secretmanager.googleapis.com/v1/" // #nosec G101 -- an API endpoint, not a credential
	GCPFirestore = "https://firestore.googleapis.com/v1/"
	gcpScope     = "https://www.googleapis.com/auth/cloud-platform"
)

// GCPCredentials loads the credential file at path, which must be a service
// account key or an external account (workload identity federation, as
// google-github-actions/auth writes). There is no fallback to any other
// credential: the check runs as exactly the identity named.
func GCPCredentials(ctx context.Context, path string) (*google.Credentials, error) {
	if path == "" {
		return nil, errors.New("no credential file: set GOOGLE_APPLICATION_CREDENTIALS")
	}
	data, err := os.ReadFile(path) // #nosec G304 -- a path the operator names
	if err != nil {
		return nil, err
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("credential file: %w", err)
	}
	switch google.CredentialsType(head.Type) {
	case google.ServiceAccount, google.ExternalAccount:
		return google.CredentialsFromJSONWithType(ctx, data, google.CredentialsType(head.Type), gcpScope)
	}
	return nil, fmt.Errorf("credential file: type %q is not a service account or an external account", head.Type)
}

// GCPREST calls Google Cloud REST APIs with one token source.
type GCPREST struct {
	Tokens oauth2.TokenSource
	HTTP   *http.Client
}

// Do sends a request with a JSON body (nil for none) and decodes a JSON
// response into out (which may be nil). A non-2xx answer is a *RESTError.
func (c *GCPREST) Do(ctx context.Context, method, rawURL string, body, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	resp, err := c.Raw(ctx, method, rawURL, rd, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return GCPError(method, rawURL, resp.StatusCode, data)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Raw sends a request with the token and returns the response as is.
func (c *GCPREST) Raw(ctx context.Context, method, rawURL string, body io.Reader, headers map[string]string) (*http.Response, error) {
	tok, err := c.Tokens.Token()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	tok.SetAuthHeader(req)
	for k, v := range headers {
		if body != nil || k != "Content-Type" {
			req.Header.Set(k, v)
		}
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	return hc.Do(req)
}

// GCPError turns a Google API error response into a *RESTError.
func GCPError(method, rawURL string, status int, data []byte) *RESTError {
	var e struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &e)
	msg := e.Error.Message
	if msg == "" {
		msg = strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
	}
	return &RESTError{Method: method, URL: rawURL, Status: status, Code: e.Error.Status, Message: msg}
}

// GCPPolicy is an IAM policy (version 3, with conditions).
type GCPPolicy struct {
	Version  int          `json:"version,omitempty"`
	Etag     string       `json:"etag,omitempty"`
	Bindings []GCPBinding `json:"bindings,omitempty"`
}

// GCPBinding is one role binding.
type GCPBinding struct {
	Role      string        `json:"role"`
	Members   []string      `json:"members"`
	Condition *GCPCondition `json:"condition,omitempty"`
}

// GCPCondition is an IAM condition.
type GCPCondition struct {
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Expression  string `json:"expression"`
}

// GCPConfig names the deployment to check.
type GCPConfig struct {
	Project string
	Region  string
	// Name is the deployment's name prefix (deploy/gcp's name).
	Name string
	// AllowedIssuers are workload identity pools (projects/<n>/locations/global/
	// workloadIdentityPools/<pool>) the deployment federates into on purpose.
	AllowedIssuers []string
}

// gcpSnapshot is everything the collector read from one deployment.
type gcpSnapshot struct {
	Project        string
	Workspaces     []Workspace       // PlanPrincipal is an IAM member
	Jobs           map[string]string // workspace -> job resource name
	APIPrincipal   string
	PlatformBucket string
	Database       string // projects/<p>/databases/<d>
	Callers        []string
	ProjectPolicy  GCPPolicy
	Buckets        map[string]GCPPolicy            // bucket -> policy
	Folders        map[string]map[string]GCPPolicy // bucket -> managed folder -> policy
	Secrets        map[string]GCPPolicy            // secret ID -> policy
	JobPolicies    map[string]GCPPolicy            // workspace -> policy
	Identities     map[string]GCPPolicy            // platform principal -> its own policy
	Keys           []Credential
	Roles          map[string][]string // role -> permissions
	AllowedIssuers []string

	// The warm runners (modules/gcp-workspace, warm.tf), for the workspaces
	// the API's SPECPLAN_STORES lists in warm_workspaces: each one's topic,
	// every subscription attached to that topic, and its worker pool, with
	// their IAM policies.
	WarmTopics    map[string]string    // workspace -> topic
	WarmSubs      map[string][]string  // workspace -> subscriptions on its topic
	WarmPools     map[string]string    // workspace -> worker pool, found by SPECPLAN_WORKSPACE
	TopicPolicies map[string]GCPPolicy // topic -> policy
	SubPolicies   map[string]GCPPolicy // subscription -> policy
	PoolPolicies  map[string]GCPPolicy // workspace -> worker pool policy
}

// GCPPubSub is the Pub/Sub REST endpoint.
const GCPPubSub = "https://pubsub.googleapis.com/v1/"

// collectWarm reads the warm runners' topics, subscriptions and worker pools.
func collectWarm(ctx context.Context, c *GCPREST, cfg GCPConfig, stores map[string]string, s *gcpSnapshot) error {
	s.WarmTopics, s.WarmSubs, s.WarmPools = map[string]string{}, map[string][]string{}, map[string]string{}
	s.TopicPolicies, s.SubPolicies, s.PoolPolicies = map[string]GCPPolicy{}, map[string]GCPPolicy{}, map[string]GCPPolicy{}
	tmpl, list := stores["warm_topics"], stores["warm_workspaces"]
	if (tmpl == "") != (list == "") {
		return errors.New("the API's SPECPLAN_STORES has only one of warm_topics and warm_workspaces")
	}
	for _, ws := range strings.Split(list, ",") {
		if ws = strings.TrimSpace(ws); ws == "" {
			continue
		}
		topic := strings.Replace(tmpl, "{workspace}", ws, 1)
		s.WarmTopics[ws] = topic
		var p GCPPolicy
		if err := c.Do(ctx, http.MethodGet, GCPPubSub+topic+":getIamPolicy?options.requestedPolicyVersion=3", nil, &p); err != nil {
			return fmt.Errorf("reading warm topic %s's IAM policy: %w", topic, err)
		}
		s.TopicPolicies[topic] = p
		next := ""
		for {
			var page struct {
				Subscriptions []string `json:"subscriptions"`
				NextPageToken string   `json:"nextPageToken"`
			}
			u := GCPPubSub + topic + "/subscriptions?pageSize=100"
			if next != "" {
				u += "&pageToken=" + url.QueryEscape(next)
			}
			if err := c.Do(ctx, http.MethodGet, u, nil, &page); err != nil {
				return fmt.Errorf("listing warm topic %s's subscriptions: %w", topic, err)
			}
			s.WarmSubs[ws] = append(s.WarmSubs[ws], page.Subscriptions...)
			if page.NextPageToken == "" {
				break
			}
			next = page.NextPageToken
		}
		for _, sub := range s.WarmSubs[ws] {
			// A subscription in another project, attached to this topic,
			// receives every offer: read its policy if we can, and report
			// it either way through the topic's attach permission.
			var sp GCPPolicy
			if err := c.Do(ctx, http.MethodGet, GCPPubSub+sub+":getIamPolicy?options.requestedPolicyVersion=3", nil, &sp); err != nil {
				return fmt.Errorf("reading warm subscription %s's IAM policy: %w", sub, err)
			}
			s.SubPolicies[sub] = sp
		}
	}
	next := ""
	for {
		var page struct {
			WorkerPools   []json.RawMessage `json:"workerPools"`
			NextPageToken string            `json:"nextPageToken"`
		}
		u := GCPRun + "projects/" + cfg.Project + "/locations/" + cfg.Region + "/workerPools?pageSize=100"
		if next != "" {
			u += "&pageToken=" + url.QueryEscape(next)
		}
		if err := c.Do(ctx, http.MethodGet, u, nil, &page); err != nil {
			return fmt.Errorf("listing worker pools: %w", err)
		}
		for _, raw := range page.WorkerPools {
			var wp runResource
			if err := json.Unmarshal(raw, &wp); err != nil {
				return err
			}
			var envs [][]runEnv
			for _, ct := range wp.Template.Containers {
				envs = append(envs, ct.Env)
			}
			ws := envMap(envs...)["SPECPLAN_WORKSPACE"]
			short := wp.Name[strings.LastIndex(wp.Name, "/")+1:]
			if ws == "" || !strings.HasPrefix(short, cfg.Name+"-wp-") {
				continue
			}
			s.WarmPools[ws] = wp.Name
			var p GCPPolicy
			if err := c.Do(ctx, http.MethodGet, GCPRun+wp.Name+":getIamPolicy?options.requestedPolicyVersion=3", nil, &p); err != nil {
				return fmt.Errorf("reading worker pool %s's IAM policy: %w", wp.Name, err)
			}
			s.PoolPolicies[ws] = p
		}
		if page.NextPageToken == "" {
			return nil
		}
		next = page.NextPageToken
	}
}

// CollectGCP reads the deployment and builds the Inventory. The credential
// needs to read IAM policies, roles, and keys in the project, and the records
// database (the deployer, roles/owner, can).
func CollectGCP(ctx context.Context, c *GCPREST, cfg GCPConfig) (Inventory, error) {
	s, err := collectGCP(ctx, c, cfg)
	if err != nil {
		return Inventory{}, err
	}
	return gcpInventory(s), nil
}

type runEnv struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type runResource struct {
	Name     string `json:"name"`
	Template struct {
		ServiceAccount string `json:"serviceAccount"` // services
		Containers     []struct {
			Env []runEnv `json:"env"`
		} `json:"containers"`
		Template struct { // jobs
			ServiceAccount string `json:"serviceAccount"`
			Containers     []struct {
				Image   string   `json:"image"`
				Env     []runEnv `json:"env"`
				Command []string `json:"command"`
			} `json:"containers"`
		} `json:"template"`
	} `json:"template"`
}

func envMap(envs ...[]runEnv) map[string]string {
	m := map[string]string{}
	for _, es := range envs {
		for _, e := range es {
			m[e.Name] = e.Value
		}
	}
	return m
}

// GCPRunnerJobs lists the deployment's runner jobs (<name>-ws-<workspace>) and
// returns each one's resource and environment by workspace.
func GCPRunnerJobs(ctx context.Context, c *GCPREST, cfg GCPConfig) (map[string]GCPJob, error) {
	out := map[string]GCPJob{}
	next := ""
	for {
		var page struct {
			Jobs          []json.RawMessage `json:"jobs"`
			NextPageToken string            `json:"nextPageToken"`
		}
		u := GCPRun + "projects/" + cfg.Project + "/locations/" + cfg.Region + "/jobs?pageSize=100"
		if next != "" {
			u += "&pageToken=" + url.QueryEscape(next)
		}
		if err := c.Do(ctx, http.MethodGet, u, nil, &page); err != nil {
			return nil, fmt.Errorf("listing runner jobs: %w", err)
		}
		for _, raw := range page.Jobs {
			var j runResource
			if err := json.Unmarshal(raw, &j); err != nil {
				return nil, err
			}
			short := j.Name[strings.LastIndex(j.Name, "/")+1:]
			if !strings.HasPrefix(short, cfg.Name+"-ws-") {
				continue
			}
			var env map[string]string
			var image string
			for _, ct := range j.Template.Template.Containers {
				env = envMap(ct.Env)
				image = ct.Image
			}
			ws := env["SPECPLAN_WORKSPACE"]
			if ws == "" {
				continue
			}
			out[ws] = GCPJob{Name: j.Name, ServiceAccount: j.Template.Template.ServiceAccount, Env: env, Image: image, Raw: raw}
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		next = page.NextPageToken
	}
}

// GCPJob is one runner job.
type GCPJob struct {
	Name           string
	ServiceAccount string
	Image          string
	Env            map[string]string
	Raw            json.RawMessage
}

// GCPAPIService reads the API service: its identity and environment.
func GCPAPIService(ctx context.Context, c *GCPREST, cfg GCPConfig) (serviceAccount string, env map[string]string, err error) {
	var svc runResource
	u := GCPRun + "projects/" + cfg.Project + "/locations/" + cfg.Region + "/services/" + cfg.Name + "-api"
	if err := c.Do(ctx, http.MethodGet, u, nil, &svc); err != nil {
		return "", nil, fmt.Errorf("reading the API service: %w", err)
	}
	var envs [][]runEnv
	for _, ct := range svc.Template.Containers {
		envs = append(envs, ct.Env)
	}
	return svc.Template.ServiceAccount, envMap(envs...), nil
}

func collectGCP(ctx context.Context, c *GCPREST, cfg GCPConfig) (gcpSnapshot, error) {
	s := gcpSnapshot{
		Project: cfg.Project, Jobs: map[string]string{}, Buckets: map[string]GCPPolicy{},
		Folders: map[string]map[string]GCPPolicy{}, Secrets: map[string]GCPPolicy{}, JobPolicies: map[string]GCPPolicy{},
		Identities: map[string]GCPPolicy{}, Roles: map[string][]string{}, AllowedIssuers: cfg.AllowedIssuers,
	}
	jobs, err := GCPRunnerJobs(ctx, c, cfg)
	if err != nil {
		return s, err
	}
	if len(jobs) == 0 {
		return s, fmt.Errorf("no runner jobs %s-ws-* in %s/%s", cfg.Name, cfg.Project, cfg.Region)
	}
	stateBuckets := map[string]bool{}
	for ws, j := range jobs {
		w := Workspace{Name: ws, PlanPrincipal: "serviceAccount:" + j.ServiceAccount}
		var locs []struct {
			Backend string `json:"backend"`
			Bucket  string `json:"bucket"`
			Prefix  string `json:"prefix"`
		}
		if err := json.Unmarshal([]byte(j.Env["SPECPLAN_STATE_LOCATIONS"]), &locs); err != nil {
			return s, fmt.Errorf("job %s: SPECPLAN_STATE_LOCATIONS: %w", j.Name, err)
		}
		for _, l := range locs {
			if l.Backend == "gcs" {
				w.Locations = append(w.Locations, Location{Store: l.Bucket, Prefix: l.Prefix})
				stateBuckets[l.Bucket] = true
			}
		}
		var creds map[string]string
		if v := j.Env["SPECPLAN_THIRD_PARTY_CREDENTIALS"]; v != "" {
			if err := json.Unmarshal([]byte(v), &creds); err != nil {
				return s, fmt.Errorf("job %s: SPECPLAN_THIRD_PARTY_CREDENTIALS: %w", j.Name, err)
			}
		}
		for _, id := range creds {
			w.Secrets = append(w.Secrets, id)
		}
		sort.Strings(w.Secrets)
		s.Workspaces = append(s.Workspaces, w)
		s.Jobs[ws] = j.Name
	}
	sort.Slice(s.Workspaces, func(i, j int) bool { return s.Workspaces[i].Name < s.Workspaces[j].Name })

	apiSA, apiEnv, err := GCPAPIService(ctx, c, cfg)
	if err != nil {
		return s, err
	}
	s.APIPrincipal = "serviceAccount:" + apiSA
	var stores map[string]string
	if err := json.Unmarshal([]byte(apiEnv["SPECPLAN_STORES"]), &stores); err != nil {
		return s, fmt.Errorf("the API's SPECPLAN_STORES: %w", err)
	}
	s.PlatformBucket, s.Database = stores["blobs"], stores["records"]
	if s.PlatformBucket == "" || s.Database == "" {
		return s, errors.New("the API's SPECPLAN_STORES has no blobs or records")
	}
	if err := collectWarm(ctx, c, cfg, stores, &s); err != nil {
		return s, err
	}

	if s.Callers, err = gcpCallers(ctx, c, s.Database); err != nil {
		return s, err
	}

	if err := c.Do(ctx, http.MethodPost, GCPCRM+"projects/"+cfg.Project+":getIamPolicy",
		map[string]any{"options": map[string]int{"requestedPolicyVersion": 3}}, &s.ProjectPolicy); err != nil {
		return s, fmt.Errorf("reading the project's IAM policy: %w", err)
	}
	buckets := []string{s.PlatformBucket}
	for b := range stateBuckets {
		buckets = append(buckets, b)
	}
	for _, b := range buckets {
		var p GCPPolicy
		if err := c.Do(ctx, http.MethodGet, GCPStorage+"b/"+url.PathEscape(b)+"/iam?optionsRequestedPolicyVersion=3", nil, &p); err != nil {
			return s, fmt.Errorf("reading bucket %s's IAM policy: %w", b, err)
		}
		s.Buckets[b] = p
		folders, err := gcpManagedFolders(ctx, c, b)
		if err != nil {
			return s, err
		}
		s.Folders[b] = map[string]GCPPolicy{}
		for _, f := range folders {
			var fp GCPPolicy
			if err := c.Do(ctx, http.MethodGet, GCPStorage+"b/"+url.PathEscape(b)+"/managedFolders/"+url.PathEscape(f)+"/iam?optionsRequestedPolicyVersion=3", nil, &fp); err != nil {
				return s, fmt.Errorf("reading managed folder %s/%s's IAM policy: %w", b, f, err)
			}
			s.Folders[b][f] = fp
		}
	}
	secrets, err := gcpSecretIDs(ctx, c, cfg.Project)
	if err != nil {
		return s, err
	}
	for _, id := range secrets {
		var p GCPPolicy
		if err := c.Do(ctx, http.MethodGet, GCPSecrets+"projects/"+cfg.Project+"/secrets/"+url.PathEscape(id)+":getIamPolicy?options.requestedPolicyVersion=3", nil, &p); err != nil {
			return s, fmt.Errorf("reading secret %s's IAM policy: %w", id, err)
		}
		s.Secrets[id] = p
	}
	for ws, job := range s.Jobs {
		var p GCPPolicy
		if err := c.Do(ctx, http.MethodGet, GCPRun+job+":getIamPolicy?options.requestedPolicyVersion=3", nil, &p); err != nil {
			return s, fmt.Errorf("reading job %s's IAM policy: %w", job, err)
		}
		s.JobPolicies[ws] = p
	}

	platform := []string{s.APIPrincipal}
	for _, w := range s.Workspaces {
		platform = append(platform, w.PlanPrincipal)
	}
	for _, member := range platform {
		email := strings.TrimPrefix(member, "serviceAccount:")
		sa := "projects/-/serviceAccounts/" + url.PathEscape(email)
		var p GCPPolicy
		if err := c.Do(ctx, http.MethodPost, GCPIAM+sa+":getIamPolicy?options.requestedPolicyVersion=3", nil, &p); err != nil {
			return s, fmt.Errorf("reading %s's IAM policy: %w", email, err)
		}
		s.Identities[member] = p
		var keys struct {
			Keys []struct {
				Name string `json:"name"`
			} `json:"keys"`
		}
		if err := c.Do(ctx, http.MethodGet, GCPIAM+sa+"/keys?keyTypes=USER_MANAGED", nil, &keys); err != nil {
			return s, fmt.Errorf("listing %s's keys: %w", email, err)
		}
		for _, k := range keys.Keys {
			s.Keys = append(s.Keys, Credential{Principal: member, Kind: "key", Detail: "user-managed key " + k.Name[strings.LastIndex(k.Name, "/")+1:]})
		}
		var hmac struct {
			Items []struct {
				AccessID string `json:"accessId"`
				State    string `json:"state"`
			} `json:"items"`
		}
		if err := c.Do(ctx, http.MethodGet, GCPStorage+"projects/"+cfg.Project+"/hmacKeys?serviceAccountEmail="+url.QueryEscape(email), nil, &hmac); err != nil {
			return s, fmt.Errorf("listing %s's HMAC keys: %w", email, err)
		}
		for _, k := range hmac.Items {
			s.Keys = append(s.Keys, Credential{Principal: member, Kind: "HMAC key", Detail: fmt.Sprintf("HMAC key %s (%s): signs Cloud Storage requests as this identity", k.AccessID, k.State)})
		}
	}

	var roles []string
	for _, p := range s.allPolicies() {
		for _, b := range p.Bindings {
			if !slices.Contains(roles, b.Role) {
				roles = append(roles, b.Role)
			}
		}
	}
	for _, r := range roles {
		perms, err := GCPRolePermissions(ctx, c, r)
		if err != nil {
			return s, err
		}
		s.Roles[r] = perms
	}
	return s, nil
}

func (s gcpSnapshot) allPolicies() []GCPPolicy {
	out := []GCPPolicy{s.ProjectPolicy}
	for _, p := range s.Buckets {
		out = append(out, p)
	}
	for _, fs := range s.Folders {
		for _, p := range fs {
			out = append(out, p)
		}
	}
	for _, m := range []map[string]GCPPolicy{s.Secrets, s.JobPolicies, s.TopicPolicies, s.SubPolicies, s.PoolPolicies} {
		for _, p := range m {
			out = append(out, p)
		}
	}
	return out
}

// GCPRolePermissions returns a predefined or custom role's permissions.
func GCPRolePermissions(ctx context.Context, c *GCPREST, role string) ([]string, error) {
	var r struct {
		IncludedPermissions []string `json:"includedPermissions"`
	}
	if err := c.Do(ctx, http.MethodGet, GCPIAM+role, nil, &r); err != nil {
		return nil, fmt.Errorf("reading role %s: %w", role, err)
	}
	return r.IncludedPermissions, nil
}

func gcpManagedFolders(ctx context.Context, c *GCPREST, bucket string) ([]string, error) {
	var out []string
	next := ""
	for {
		var page struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		u := GCPStorage + "b/" + url.PathEscape(bucket) + "/managedFolders"
		if next != "" {
			u += "?pageToken=" + url.QueryEscape(next)
		}
		if err := c.Do(ctx, http.MethodGet, u, nil, &page); err != nil {
			return nil, fmt.Errorf("listing managed folders of %s: %w", bucket, err)
		}
		for _, f := range page.Items {
			out = append(out, f.Name)
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		next = page.NextPageToken
	}
}

func gcpSecretIDs(ctx context.Context, c *GCPREST, project string) ([]string, error) {
	var out []string
	next := ""
	for {
		var page struct {
			Secrets []struct {
				Name string `json:"name"`
			} `json:"secrets"`
			NextPageToken string `json:"nextPageToken"`
		}
		u := GCPSecrets + "projects/" + project + "/secrets?pageSize=250"
		if next != "" {
			u += "&pageToken=" + url.QueryEscape(next)
		}
		if err := c.Do(ctx, http.MethodGet, u, nil, &page); err != nil {
			return nil, fmt.Errorf("listing secrets: %w", err)
		}
		for _, s := range page.Secrets {
			out = append(out, s.Name[strings.LastIndex(s.Name, "/")+1:])
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		next = page.NextPageToken
	}
}

// gcpCallers reads every assigned principal from the record store's
// assignments and returns those that are Google identities, as IAM members.
// Other principals (GitHub repositories, Entra identities) hold nothing in
// Google Cloud.
func gcpCallers(ctx context.Context, c *GCPREST, database string) ([]string, error) {
	seen := map[string]bool{}
	next := ""
	for {
		var page struct {
			Documents []struct {
				Fields struct {
					Data struct {
						Bytes string `json:"bytesValue"`
					} `json:"data"`
				} `json:"fields"`
			} `json:"documents"`
			NextPageToken string `json:"nextPageToken"`
		}
		u := GCPFirestore + database + "/documents/assignments?pageSize=300"
		if next != "" {
			u += "&pageToken=" + url.QueryEscape(next)
		}
		if err := c.Do(ctx, http.MethodGet, u, nil, &page); err != nil {
			return nil, fmt.Errorf("reading the assignments: %w", err)
		}
		for _, d := range page.Documents {
			raw, err := base64.StdEncoding.DecodeString(d.Fields.Data.Bytes)
			if err != nil {
				return nil, fmt.Errorf("an assignment's data: %w", err)
			}
			var a struct {
				Principal string `json:"principal"`
			}
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, fmt.Errorf("an assignment's data: %w", err)
			}
			if m := GCPMember(a.Principal); m != "" {
				seen[m] = true
			}
		}
		if page.NextPageToken == "" {
			break
		}
		next = page.NextPageToken
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out, nil
}

// GCPMember turns a google:<email> principal into an IAM member, or "" for
// other kinds.
func GCPMember(principal string) string {
	email, ok := strings.CutPrefix(principal, "google:")
	if !ok || email == "" {
		return ""
	}
	if strings.HasSuffix(email, ".gserviceaccount.com") {
		return "serviceAccount:" + email
	}
	return "user:" + email
}

// ---------------------------------------------------------------- the mapping (no I/O)

// gcpInventory turns a snapshot into an Inventory.
func gcpInventory(s gcpSnapshot) Inventory {
	inv := Inventory{
		Host:               "gcp",
		Workspaces:         s.Workspaces,
		Callers:            s.Callers,
		PlatformPrincipals: []string{s.APIPrincipal},
		AllowedIssuers:     s.AllowedIssuers,
		Names:              map[string]string{s.APIPrincipal: "API identity"},
		Credentials:        slices.Clone(s.Keys),
	}
	for _, w := range s.Workspaces {
		inv.Names[w.PlanPrincipal] = "plan identity of " + w.Name
	}
	for _, c := range s.Callers {
		if inv.Names[c] == "" {
			inv.Names[c] = "caller"
		}
	}
	stateBuckets := map[string]bool{}
	for _, w := range s.Workspaces {
		for _, l := range w.Locations {
			stateBuckets[l.Store] = true
		}
	}
	// Everyone the rules look at, for allUsers and allAuthenticatedUsers.
	everyone := slices.Clone(s.Callers)
	for _, w := range s.Workspaces {
		everyone = append(everyone, w.PlanPrincipal)
	}
	everyone = append(everyone, s.APIPrincipal)
	members := func(b GCPBinding) []string {
		var out []string
		for _, m := range b.Members {
			switch {
			case m == "allUsers" || m == "allAuthenticatedUsers":
				out = append(out, everyone...)
			case strings.HasPrefix(m, "projectViewer:"):
				out = append(out, s.projectMembers("roles/viewer")...)
			case strings.HasPrefix(m, "projectEditor:"):
				out = append(out, s.projectMembers("roles/editor")...)
			case strings.HasPrefix(m, "projectOwner:"):
				out = append(out, s.projectMembers("roles/owner")...)
			default:
				out = append(out, m)
			}
		}
		return out
	}
	add := func(b GCPBinding, r Resource, a Access, via string) {
		if !a.Any() {
			return
		}
		for _, m := range members(b) {
			inv.Grants = append(inv.Grants, Grant{Principal: m, Role: b.Role, Resource: r, Access: a, Via: via + " " + b.Role + conditionNote(b)})
		}
	}

	// Project-level bindings reach every protected resource of their service.
	for _, b := range s.ProjectPolicy.Bindings {
		perms := s.Roles[b.Role]
		via := "project " + s.Project
		bucketCond, bucketScoped := bucketOfCondition(b.Condition)
		for bucket := range stateBuckets {
			if bucketScoped && bucketCond != bucket {
				continue
			}
			add(b, Resource{Kind: KindState, ID: "gs://" + bucket, Location: Location{Store: bucket}}, storageAccess(perms, true), via)
		}
		if !bucketScoped || bucketCond == s.PlatformBucket {
			add(b, Resource{Kind: KindPlatform, ID: "gs://" + s.PlatformBucket}, storageAccess(perms, false), via)
		}
		if db, ok := databaseOfCondition(b.Condition); !ok || db == s.Database {
			add(b, Resource{Kind: KindRecords, ID: s.Database}, recordsAccess(perms), via)
		}
		add(b, Resource{Kind: KindSecret, ID: "projects/" + s.Project + "/secrets/*"}, secretAccess(perms), via)
		for ws, job := range s.Jobs {
			add(b, Resource{Kind: KindQueue, ID: job, Workspace: ws}, jobAccess(perms), via)
		}
		for ws, topic := range s.WarmTopics {
			add(b, Resource{Kind: KindQueue, ID: topic, Workspace: ws}, topicAccess(perms), via)
		}
		for ws, subs := range s.WarmSubs {
			for _, sub := range subs {
				add(b, Resource{Kind: KindQueue, ID: sub, Workspace: ws}, subscriptionAccess(perms), via)
			}
		}
		// Project-level permissions outside the read-only rule (the rule of
		// extra_read_actions, an allowlist) are reported for plan identities even
		// when no other mapping above reads them as access.
		if oa, nr := otherAccess(perms), notReadOnly("gcp", perms); oa.Any() || len(nr) > 0 {
			for _, m := range members(b) {
				inv.Grants = append(inv.Grants, Grant{Principal: m, Role: b.Role, Resource: Resource{Kind: KindOther, ID: "projects/" + s.Project},
					Access: oa, NotReadOnly: nr, Via: via + " " + b.Role + conditionNote(b)})
			}
		}
	}

	for bucket, p := range s.Buckets {
		state, platform := stateBuckets[bucket], bucket == s.PlatformBucket
		for _, b := range p.Bindings {
			perms := s.Roles[b.Role]
			via := "bucket " + bucket
			prefix, narrowed := objectPrefixOfCondition(bucket, b.Condition)
			if state {
				add(b, Resource{Kind: KindState, ID: "gs://" + bucket + "/" + prefix, Location: Location{Store: bucket, Prefix: prefix}}, storageAccess(perms, true), via)
			}
			if platform {
				r := Resource{Kind: KindPlatform, ID: "gs://" + bucket}
				if narrowed {
					r.Paths = []string{prefix}
					if glob, ok := outputGlobOfCondition(bucket, b.Condition); ok {
						r.Paths = []string{glob}
					}
				} else if name, ok := objectOfCondition(bucket, b.Condition); ok {
					r.Paths, r.Exact = []string{name}, true
				}
				add(b, r, storageAccess(perms, false), via)
			}
		}
	}
	for bucket, folders := range s.Folders {
		state, platform := stateBuckets[bucket], bucket == s.PlatformBucket
		for folder, p := range folders {
			for _, b := range p.Bindings {
				perms := s.Roles[b.Role]
				via := "managed folder " + bucket + "/" + folder
				if state {
					add(b, Resource{Kind: KindState, ID: "gs://" + bucket + "/" + folder, Location: Location{Store: bucket, Prefix: folder}}, storageAccess(perms, true), via)
				}
				if platform {
					add(b, Resource{Kind: KindPlatform, ID: "gs://" + bucket + "/" + folder, Paths: []string{folder}}, storageAccess(perms, false), via)
				}
			}
		}
	}
	for id, p := range s.Secrets {
		for _, b := range p.Bindings {
			add(b, Resource{Kind: KindSecret, ID: "projects/" + s.Project + "/secrets/" + id, Name: id}, secretAccess(s.Roles[b.Role]), "secret "+id)
		}
	}
	for ws, p := range s.JobPolicies {
		for _, b := range p.Bindings {
			add(b, Resource{Kind: KindQueue, ID: s.Jobs[ws], Workspace: ws}, jobAccess(s.Roles[b.Role]), "job "+s.Jobs[ws])
		}
	}

	// The warm runners: a topic is the workspace's offer channel (publishing
	// is sending to it; attaching a subscription reads every offer), and each
	// subscription on it receives the offers.
	for ws, topic := range s.WarmTopics {
		for _, b := range s.TopicPolicies[topic].Bindings {
			add(b, Resource{Kind: KindQueue, ID: topic, Workspace: ws}, topicAccess(s.Roles[b.Role]), "warm topic "+topic)
		}
	}
	for ws, subs := range s.WarmSubs {
		for _, sub := range subs {
			for _, b := range s.SubPolicies[sub].Bindings {
				add(b, Resource{Kind: KindQueue, ID: sub, Workspace: ws}, subscriptionAccess(s.Roles[b.Role]), "warm subscription "+sub)
			}
		}
	}
	// A worker pool runs as its workspace's plan identity: anyone who holds a
	// role on it could change what runs there, or read its configuration. The
	// deployment grants no role on it, the API's identity included.
	planOf := map[string]string{}
	for _, w := range s.Workspaces {
		planOf[w.Name] = w.PlanPrincipal
	}
	for ws, p := range s.PoolPolicies {
		principal := planOf[ws]
		if principal == "" {
			principal = "serviceAccount:(worker pool " + s.WarmPools[ws] + ")"
		}
		for _, b := range p.Bindings {
			for _, m := range b.Members {
				inv.Credentials = append(inv.Credentials, Credential{Principal: principal, Kind: "delegated",
					Detail: fmt.Sprintf("%s holds %s on warm worker pool %s, which runs as this identity%s", m, b.Role, s.WarmPools[ws], conditionNote(b))})
			}
		}
	}

	// Anyone in a platform identity's own policy can act as it or change who can.
	for principal, p := range s.Identities {
		for _, b := range p.Bindings {
			for _, m := range b.Members {
				c := Credential{Principal: principal, Kind: "delegated", Detail: fmt.Sprintf("%s holds %s on this identity%s", m, b.Role, conditionNote(b))}
				if b.Role == "roles/iam.workloadIdentityUser" && (strings.HasPrefix(m, "principal://") || strings.HasPrefix(m, "principalSet://")) {
					c.Kind = "federated"
					c.Issuer, c.Subject = splitFederatedMember(m)
				}
				inv.Credentials = append(inv.Credentials, c)
			}
		}
	}
	sort.SliceStable(inv.Grants, func(i, j int) bool {
		if inv.Grants[i].Principal != inv.Grants[j].Principal {
			return inv.Grants[i].Principal < inv.Grants[j].Principal
		}
		return inv.Grants[i].Resource.ID < inv.Grants[j].Resource.ID
	})
	return inv
}

func (s gcpSnapshot) projectMembers(role string) []string {
	var out []string
	for _, b := range s.ProjectPolicy.Bindings {
		if b.Role == role && b.Condition == nil {
			out = append(out, b.Members...)
		}
	}
	return out
}

func conditionNote(b GCPBinding) string {
	if b.Condition == nil {
		return ""
	}
	if b.Condition.Title != "" {
		return " (condition " + b.Condition.Title + ")"
	}
	return " (condition " + b.Condition.Expression + ")"
}

// splitFederatedMember splits principal://iam.googleapis.com/<pool>/subject/<s>
// (or principalSet://...) into the pool and the rest.
func splitFederatedMember(m string) (issuer, subject string) {
	rest := m[strings.Index(m, "://")+3:]
	rest = strings.TrimPrefix(rest, "iam.googleapis.com/")
	for _, sep := range []string{"/subject/", "/group/", "/attribute."} {
		if i := strings.Index(rest, sep); i >= 0 {
			return rest[:i], rest[i+1:]
		}
	}
	return rest, ""
}

// Conditions the platform's modules write, and the only forms that narrow a
// grant. Anything else leaves the grant as wide as its scope, so an unfamiliar
// condition is reported, not trusted.
var (
	databaseCondition = regexp.MustCompile(`^resource\.name == "(projects/[^"/]+/databases/[^"/]+)"$`)
	startsWithObject  = regexp.MustCompile(`^resource\.name\.startsWith\("projects/_/buckets/([^"/]+)/objects/([^"]*)"\)`)
	// The runner's create condition. Since 2026-11-25 the module adds a third
	// clause that keeps the run ID to one path segment; a deployment applied
	// before has the first two only. Both are read as ws/<w>/runs/*/out/*.
	outputCondition = regexp.MustCompile(`^resource\.name\.startsWith\("projects/_/buckets/([^"/]+)/objects/([^"]*)"\) && resource\.name\.extract\("projects/_/buckets/([^"/]+)/objects/([^"{]*)\{([a-z_]+)\}/out/"\) != ""` +
		`(?: && resource\.name\.extract\("projects/_/buckets/([^"/]+)/objects/([^"{]*)\{([a-z_]+)\}/out/"\) == resource\.name\.extract\("projects/_/buckets/([^"/]+)/objects/([^"{]*)\{([a-z_]+)\}/"\))?$`)
	bucketCondition = regexp.MustCompile(`^resource\.name\.startsWith\("projects/_/buckets/([^"/]+)/"\)$`)
	// One object by its exact name: the runner's read of the deployment's plan
	// policy archive (modules/gcp-workspace, runner_policy_archive).
	objectCondition = regexp.MustCompile(`^resource\.name == "projects/_/buckets/([^"/]+)/objects/([^"*?\[]+)"$`)
)

// objectOfCondition returns the one object a bucket binding's condition limits
// it to, by its exact name.
func objectOfCondition(bucket string, c *GCPCondition) (string, bool) {
	if c == nil {
		return "", false
	}
	m := objectCondition.FindStringSubmatch(strings.TrimSpace(c.Expression))
	if m == nil || m[1] != bucket {
		return "", false
	}
	return m[2], true
}

func databaseOfCondition(c *GCPCondition) (string, bool) {
	if c == nil {
		return "", false
	}
	if m := databaseCondition.FindStringSubmatch(strings.TrimSpace(c.Expression)); m != nil {
		return m[1], true
	}
	return "", false
}

func bucketOfCondition(c *GCPCondition) (string, bool) {
	if c == nil {
		return "", false
	}
	e := strings.TrimSpace(c.Expression)
	if m := bucketCondition.FindStringSubmatch(e); m != nil {
		return m[1], true
	}
	if m := startsWithObject.FindStringSubmatch(e); m != nil {
		return m[1], true
	}
	return "", false
}

// objectPrefixOfCondition returns the object prefix a bucket binding's
// condition limits it to.
func objectPrefixOfCondition(bucket string, c *GCPCondition) (string, bool) {
	if c == nil {
		return "", false
	}
	m := startsWithObject.FindStringSubmatch(strings.TrimSpace(c.Expression))
	if m == nil || m[1] != bucket {
		return "", false
	}
	return m[2], true
}

// outputGlobOfCondition recognizes the runner's create condition
// (modules/gcp-workspace): names under ws/<w>/runs/ with an out/ segment after
// the run ID, as the glob ws/<w>/runs/*/out/*.
func outputGlobOfCondition(bucket string, c *GCPCondition) (string, bool) {
	if c == nil {
		return "", false
	}
	m := outputCondition.FindStringSubmatch(strings.TrimSpace(c.Expression))
	if m == nil || m[1] != bucket || m[3] != bucket || m[2] != m[4] || !strings.HasSuffix(m[2], "/runs/") {
		return "", false
	}
	// The third clause, when present, must name the same bucket, prefix, and
	// placeholder as the second.
	if m[6] != "" && (m[6] != bucket || m[9] != bucket || m[7] != m[2] || m[10] != m[2] || m[8] != m[5] || m[11] != m[5]) {
		return "", false
	}
	return m[2] + "*/out/*", true
}

func has(perms []string, p ...string) bool {
	for _, x := range p {
		if slices.Contains(perms, x) {
			return true
		}
	}
	return false
}

// storageAccess maps Cloud Storage permissions. On state, creating an object is
// also taking the lock: the gcs backend's lock is a new <prefix>/<ws>.tflock.
func storageAccess(perms []string, state bool) Access {
	a := Access{
		Read:   has(perms, "storage.objects.get"),
		List:   has(perms, "storage.objects.list"),
		Create: has(perms, "storage.objects.create"),
		Write: has(perms, "storage.objects.delete", "storage.objects.update", "storage.objects.restore",
			"storage.buckets.update", "storage.buckets.delete", "storage.managedFolders.delete"),
		Admin: has(perms, "storage.objects.setIamPolicy", "storage.buckets.setIamPolicy", "storage.managedFolders.setIamPolicy",
			"storage.hmacKeys.create"),
	}
	a.Lock = state && a.Create
	return a
}

func recordsAccess(perms []string) Access {
	return Access{
		Read:   has(perms, "datastore.entities.get", "datastore.databases.export"),
		List:   has(perms, "datastore.entities.list"),
		Create: has(perms, "datastore.entities.create"),
		Write:  has(perms, "datastore.entities.update", "datastore.entities.delete", "datastore.databases.update", "datastore.databases.delete", "datastore.databases.import"),
	}
}

func secretAccess(perms []string) Access {
	return Access{
		Read: has(perms, "secretmanager.versions.access"),
		Write: has(perms, "secretmanager.versions.add", "secretmanager.versions.destroy", "secretmanager.versions.disable",
			"secretmanager.versions.enable", "secretmanager.secrets.update", "secretmanager.secrets.delete"),
		Admin: has(perms, "secretmanager.secrets.setIamPolicy"),
	}
}

// jobAccess maps Cloud Run job permissions: running a job is sending to the
// workspace's dispatch path; an execution's overrides carry run IDs.
func jobAccess(perms []string) Access {
	return Access{
		Read:   has(perms, "run.executions.get", "run.executions.list", "run.tasks.get", "run.tasks.list"),
		Create: has(perms, "run.jobs.run", "run.jobs.runWithOverrides"),
		Write:  has(perms, "run.jobs.update", "run.jobs.delete", "run.executions.delete", "run.executions.cancel"),
		Admin:  has(perms, "run.jobs.setIamPolicy"),
	}
}

// topicAccess maps Pub/Sub topic permissions: publishing is sending an offer;
// attaching a subscription (possibly from another project) receives every
// offer, so it counts as reading the channel.
func topicAccess(perms []string) Access {
	return Access{
		Read:   has(perms, "pubsub.topics.attachSubscription"),
		Create: has(perms, "pubsub.topics.publish"),
		Write:  has(perms, "pubsub.topics.update", "pubsub.topics.delete", "pubsub.topics.detachSubscription", "pubsub.topics.updateTag"),
		Admin:  has(perms, "pubsub.topics.setIamPolicy"),
	}
}

// subscriptionAccess maps Pub/Sub subscription permissions: consuming is
// pulling and acknowledging offers.
func subscriptionAccess(perms []string) Access {
	return Access{
		Consume: has(perms, "pubsub.subscriptions.consume"),
		Write:   has(perms, "pubsub.subscriptions.update", "pubsub.subscriptions.delete"),
		Admin:   has(perms, "pubsub.subscriptions.setIamPolicy"),
	}
}

// otherAccess: anything beyond reads at project scope is a change; changing
// access control or minting credentials for another identity is admin.
func otherAccess(perms []string) Access {
	var a Access
	for _, p := range perms {
		verb := p[strings.LastIndex(p, ".")+1:]
		switch {
		case strings.HasPrefix(verb, "get") || strings.HasPrefix(verb, "list") || strings.HasPrefix(verb, "search") ||
			verb == "access" || verb == "query" || verb == "read" || verb == "lookup" || verb == "export":
		case verb == "setIamPolicy" || p == "iam.serviceAccounts.actAs" || p == "iam.serviceAccounts.implicitDelegation" ||
			p == "iam.serviceAccounts.signBlob" || p == "iam.serviceAccounts.signJwt" || p == "iam.serviceAccountKeys.create" ||
			p == "storage.hmacKeys.create":
			a.Admin = true
		default:
			a.Write = true
		}
	}
	// getAccessToken and getOpenIdToken read like reads but mint credentials.
	if has(perms, "iam.serviceAccounts.getAccessToken", "iam.serviceAccounts.getOpenIdToken") {
		a.Admin = true
	}
	return a
}

// GCPPrincipalsWithPermission returns the members whose project-level bindings
// grant at least one of perms, with the role that does.
func GCPPrincipalsWithPermission(ctx context.Context, c *GCPREST, project string, perms []string) (map[string]string, error) {
	var p GCPPolicy
	if err := c.Do(ctx, http.MethodPost, GCPCRM+"projects/"+project+":getIamPolicy",
		map[string]any{"options": map[string]int{"requestedPolicyVersion": 3}}, &p); err != nil {
		return nil, fmt.Errorf("reading the project's IAM policy: %w", err)
	}
	out := map[string]string{}
	roles := map[string][]string{}
	for _, b := range p.Bindings {
		if _, ok := roles[b.Role]; !ok {
			rp, err := GCPRolePermissions(ctx, c, b.Role)
			if err != nil {
				return nil, err
			}
			roles[b.Role] = rp
		}
		for _, want := range perms {
			if slices.Contains(roles[b.Role], want) {
				for _, m := range b.Members {
					out[m] = b.Role + " (" + want + ")" + conditionNote(b)
				}
				break
			}
		}
	}
	return out, nil
}
