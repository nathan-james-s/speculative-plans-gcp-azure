package gcp

import (
	"context"
	"errors"
	"testing"

	"cloud.google.com/go/firestore"
	pubsub "cloud.google.com/go/pubsub/v2/apiv1"
	run "cloud.google.com/go/run/apiv2"
	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/storage"
	"google.golang.org/api/option"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

// offlineClients creates every client without credentials, so no test here
// reaches Google, and counts which ones were created.
func offlineClients(t *testing.T, made map[string]int) clients {
	t.Helper()
	opts := []option.ClientOption{option.WithoutAuthentication(), option.WithEndpoint("localhost:1")}
	closeLater := func(name string, c interface{ Close() error }) {
		made[name]++
		t.Cleanup(func() { _ = c.Close() })
	}
	return clients{
		storage: func(ctx context.Context) (*storage.Client, error) {
			c, err := storage.NewClient(ctx, option.WithoutAuthentication())
			if err == nil {
				closeLater("storage", c)
			}
			return c, err
		},
		secrets: func(ctx context.Context) (*secretmanager.Client, error) {
			c, err := secretmanager.NewClient(ctx, opts...)
			if err == nil {
				closeLater("secrets", c)
			}
			return c, err
		},
		firestore: func(ctx context.Context, project, database string) (*firestore.Client, error) {
			c, err := firestore.NewClientWithDatabase(ctx, project, database, opts...)
			if err == nil {
				closeLater("firestore", c)
			}
			return c, err
		},
		jobs: func(ctx context.Context) (*run.JobsClient, error) {
			c, err := run.NewJobsClient(ctx, opts...)
			if err == nil {
				closeLater("jobs", c)
			}
			return c, err
		},
		topics: func(ctx context.Context) (*pubsub.TopicAdminClient, error) {
			c, err := pubsub.NewTopicAdminClient(ctx, opts...)
			if err == nil {
				closeLater("topics", c)
			}
			return c, err
		},
	}
}

func hostStores() map[string]string {
	return map[string]string{
		StoreRecords:  "projects/p1/databases/specplan",
		StoreBlobs:    "specplan-platform-abc",
		StoreSecrets:  "projects/p1",
		StoreDispatch: "projects/p1/locations/us-central1/jobs/specplan-ws-{workspace}",
	}
}

// The API host reads no workspace secret and prepares no tool credentials, so
// it holds neither a Secret Manager client nor a runner identity; the runner
// host holds both, and no record store or dispatcher.
func TestHostClientsByRole(t *testing.T) {
	ctx := context.Background()
	cfg := config.Common{Host: config.HostGCP, Stores: hostStores()}

	made := map[string]int{}
	api, err := newHost(ctx, cfg, false, offlineClients(t, made))
	if err != nil {
		t.Fatal(err)
	}
	if api.Secrets != nil || api.Identity != nil {
		t.Errorf("the API host holds secrets %v and identity %v", api.Secrets, api.Identity)
	}
	if api.Records == nil || api.Dispatcher == nil || api.Blobs == nil {
		t.Error("the API host needs records, a dispatcher, and blobs")
	}
	if made["secrets"] != 0 || made["topics"] != 0 || made["storage"] != 1 || made["firestore"] != 1 || made["jobs"] != 1 {
		t.Errorf("the API host created clients %v", made)
	}

	made = map[string]int{}
	runner, err := newHost(ctx, cfg, true, offlineClients(t, made))
	if err != nil {
		t.Fatal(err)
	}
	if runner.Records != nil || runner.Dispatcher != nil {
		t.Error("a runner host must have no record store and no dispatcher")
	}
	if runner.Blobs == nil || runner.Secrets == nil || runner.Identity == nil {
		t.Error("a runner host needs blobs, secrets, and identity")
	}
	if made["secrets"] != 1 || made["firestore"] != 0 || made["jobs"] != 0 || made["topics"] != 0 {
		t.Errorf("the runner host created clients %v", made)
	}
}

// A client that can't be created fails the host.
func TestHostClientFailure(t *testing.T) {
	cfg := config.Common{Host: config.HostGCP, Stores: hostStores()}
	boom := errors.New("no credentials")
	made := map[string]int{}
	c := offlineClients(t, made)
	c.jobs = func(context.Context) (*run.JobsClient, error) { return nil, boom }
	if _, err := newHost(context.Background(), cfg, false, c); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the jobs client's error", err)
	}
	c = offlineClients(t, made)
	c.secrets = func(context.Context) (*secretmanager.Client, error) { return nil, boom }
	if _, err := newHost(context.Background(), cfg, true, c); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the secret manager client's error", err)
	}
}
