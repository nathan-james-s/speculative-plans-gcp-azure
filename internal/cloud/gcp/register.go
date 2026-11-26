// Package gcp implements the cloud interfaces on the GCP host.
//
// Store configuration (config.Common.Stores, set by modules/gcp-platform and
// modules/gcp-workspace):
//
//	records   projects/<project>/databases/<database>          Firestore (API only)
//	blobs     <bucket>                                         Cloud Storage
//	secrets   projects/<project>                               Secret Manager
//	dispatch  projects/<p>/locations/<r>/jobs/<...{workspace}...>  Cloud Run job name template (API only)
//	warm_topics      projects/<p>/topics/<...{workspace}...>      warm offer topic template (API only; warm.go)
//	warm_workspaces  <workspace>,<workspace>                      workspaces whose warm runner is on (API only)
//
// The two warm settings are set together, and only when some workspace's warm
// runner is on.
package gcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"cloud.google.com/go/firestore"
	pubsub "cloud.google.com/go/pubsub/v2/apiv1"
	run "cloud.google.com/go/run/apiv2"
	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/storage"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/hostreg"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

func init() { hostreg.Register(config.HostGCP, New) }

// Store names in config.Common.Stores.
const (
	StoreRecords  = "records"
	StoreBlobs    = "blobs"
	StoreSecrets  = "secrets"
	StoreDispatch = "dispatch"
)

// Endpoints is the parsed store configuration.
type Endpoints struct {
	Project          string
	Database         string
	Bucket           string
	SecretsParent    string
	DispatchTemplate string
	// Warm is the warm runner's settings (API only); empty when no
	// workspace's warm runner is on.
	Warm WarmSettings
}

// ParseStores validates the store configuration. A runner needs only blobs and
// secrets; the API needs all four.
func ParseStores(stores map[string]string, forRunner bool) (Endpoints, error) {
	var e Endpoints
	var errs []error
	e.Bucket = stores[StoreBlobs]
	if e.Bucket == "" || strings.ContainsAny(e.Bucket, "/ ") {
		errs = append(errs, fmt.Errorf("store %q must be a bucket name, got %q", StoreBlobs, e.Bucket))
	}
	e.SecretsParent = stores[StoreSecrets]
	if p, ok := strings.CutPrefix(e.SecretsParent, "projects/"); !ok || p == "" || strings.Contains(p, "/") {
		errs = append(errs, fmt.Errorf("store %q must be projects/<project>, got %q", StoreSecrets, e.SecretsParent))
	} else {
		e.Project = p
	}
	if !forRunner {
		parts := strings.Split(stores[StoreRecords], "/")
		if len(parts) != 4 || parts[0] != "projects" || parts[2] != "databases" || parts[1] == "" || parts[3] == "" {
			errs = append(errs, fmt.Errorf("store %q must be projects/<project>/databases/<database>, got %q", StoreRecords, stores[StoreRecords]))
		} else {
			e.Database = parts[3]
			if e.Project != "" && parts[1] != e.Project {
				errs = append(errs, fmt.Errorf("stores %q and %q name different projects", StoreRecords, StoreSecrets))
			}
		}
		e.DispatchTemplate = stores[StoreDispatch]
		if _, err := newDispatcher(nil, e.DispatchTemplate); err != nil {
			errs = append(errs, err)
		}
		w, err := parseWarm(stores, e.Project)
		if err != nil {
			errs = append(errs, err)
		}
		e.Warm = w
	}
	return e, errors.Join(errs...)
}

// New builds the host. When forRunner is true it creates no dispatcher and no
// record-store client: a runner identity has no access to either. Otherwise it
// creates no Secret Manager client and no runner identity: the API reads no
// workspace secret and prepares no tool credentials.
func New(ctx context.Context, cfg config.Common, forRunner bool) (iface.Host, error) {
	return newHost(ctx, cfg, forRunner, defaultClients())
}

// clients creates the host's cloud clients; tests replace them.
type clients struct {
	storage   func(ctx context.Context) (*storage.Client, error)
	secrets   func(ctx context.Context) (*secretmanager.Client, error)
	firestore func(ctx context.Context, project, database string) (*firestore.Client, error)
	jobs      func(ctx context.Context) (*run.JobsClient, error)
	topics    func(ctx context.Context) (*pubsub.TopicAdminClient, error)
}

func defaultClients() clients {
	return clients{
		storage: func(ctx context.Context) (*storage.Client, error) { return storage.NewClient(ctx) },
		secrets: func(ctx context.Context) (*secretmanager.Client, error) { return secretmanager.NewClient(ctx) },
		firestore: func(ctx context.Context, project, database string) (*firestore.Client, error) {
			return firestore.NewClientWithDatabase(ctx, project, database)
		},
		jobs:   func(ctx context.Context) (*run.JobsClient, error) { return run.NewJobsClient(ctx) },
		topics: func(ctx context.Context) (*pubsub.TopicAdminClient, error) { return pubsub.NewTopicAdminClient(ctx) },
	}
}

func newHost(ctx context.Context, cfg config.Common, forRunner bool, c clients) (host iface.Host, err error) {
	ep, err := ParseStores(cfg.Stores, forRunner)
	if err != nil {
		return iface.Host{}, fmt.Errorf("gcp host: %w", err)
	}
	// The clients created so far are closed when a later step fails.
	var closers []func() error
	defer func() {
		if err != nil {
			for _, f := range closers {
				_ = f()
			}
		}
	}()
	gcs, err := c.storage(ctx)
	if err != nil {
		return iface.Host{}, fmt.Errorf("gcp host: storage client: %w", err)
	}
	closers = append(closers, gcs.Close)
	host.Blobs = NewBlobStore(gcs, ep.Bucket, "")
	if forRunner {
		sm, err := c.secrets(ctx)
		if err != nil {
			return iface.Host{}, fmt.Errorf("gcp host: secret manager client: %w", err)
		}
		host.Secrets = NewSecretStore(sm, ep.SecretsParent)
		host.Identity = NewRunnerIdentity(gcs)
		return host, nil
	}
	fs, err := c.firestore(ctx, ep.Project, ep.Database)
	if err != nil {
		return iface.Host{}, fmt.Errorf("gcp host: firestore client: %w", err)
	}
	closers = append(closers, fs.Close)
	jobs, err := c.jobs(ctx)
	if err != nil {
		return iface.Host{}, fmt.Errorf("gcp host: run jobs client: %w", err)
	}
	closers = append(closers, jobs.Close)
	host.Records = NewRecordStore(fs, "")
	d, err := NewDispatcher(jobs, ep.DispatchTemplate)
	if err != nil {
		return iface.Host{}, err
	}
	if len(ep.Warm.Workspaces) > 0 {
		topics, err := c.topics(ctx)
		if err != nil {
			return iface.Host{}, fmt.Errorf("gcp host: pub/sub client: %w", err)
		}
		d.WithWarm(ep.Warm, topics, apierr.NewLogger("dispatch"))
	}
	host.Dispatcher = d
	return host, nil
}
