package gcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	run "cloud.google.com/go/run/apiv2"
	"cloud.google.com/go/run/apiv2/runpb"
	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface/contracttest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The integration test runs the shared contract suite against a real deployment
// of deploy/gcp. It is skipped unless these variables are set (the root's
// integration_test_env output prints them) and Application Default Credentials
// are available. The deployment must have workspaces "ws-a" and "ws-b".
//
//	SPECPLAN_GCP_IT_PROJECT    project ID
//	SPECPLAN_GCP_IT_DATABASE   Firestore database ID
//	SPECPLAN_GCP_IT_BUCKET     platform bucket
//	SPECPLAN_GCP_IT_DISPATCH   job name template with {workspace}
//
// Every test writes under a random prefix and removes what it wrote.
type itEnv struct{ project, database, bucket, dispatch string }

func integrationEnv(t *testing.T) itEnv {
	t.Helper()
	e := itEnv{
		project:  os.Getenv("SPECPLAN_GCP_IT_PROJECT"),
		database: os.Getenv("SPECPLAN_GCP_IT_DATABASE"),
		bucket:   os.Getenv("SPECPLAN_GCP_IT_BUCKET"),
		dispatch: os.Getenv("SPECPLAN_GCP_IT_DISPATCH"),
	}
	if e.project == "" || e.database == "" || e.bucket == "" || e.dispatch == "" {
		t.Skip("set SPECPLAN_GCP_IT_PROJECT, _DATABASE, _BUCKET, and _DISPATCH to run against GCP")
	}
	return e
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func TestIntegrationRecordStore(t *testing.T) {
	e := integrationEnv(t)
	ctx := context.Background()
	client, err := firestore.NewClientWithDatabase(ctx, e.project, e.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	contracttest.RecordStore(t, func(t *testing.T) iface.RecordStore {
		prefix := "it" + randHex(4) + "_"
		t.Cleanup(func() {
			for _, kind := range []string{"runs", "audit", "dedupe"} {
				deleteCollection(t, client, prefix+kind)
			}
		})
		return NewRecordStore(client, prefix)
	})
}

func deleteCollection(t *testing.T, client *firestore.Client, name string) {
	ctx := context.Background()
	refs, err := client.Collection(name).DocumentRefs(ctx).GetAll()
	if err != nil {
		t.Logf("cleanup %s: %v", name, err)
		return
	}
	for _, r := range refs {
		if _, err := r.Delete(ctx); err != nil {
			t.Logf("cleanup %s: %v", r.Path, err)
		}
	}
}

func TestIntegrationRecordStoreReadsTerraformLayout(t *testing.T) {
	e := integrationEnv(t)
	ctx := context.Background()
	client, err := firestore.NewClientWithDatabase(ctx, e.project, e.database)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	// modules/gcp-workspace writes workspace records; they must decode.
	s := NewRecordStore(client, "")
	var ws model.Workspace
	if _, err := iface.GetJSON(ctx, s, iface.KindWorkspace, "ws-a", &ws); err != nil {
		t.Fatalf("workspace record written by Terraform: %v", err)
	}
	if ws.Name != "ws-a" || ws.RunnerRef == "" || ws.IdentityRef == "" {
		t.Fatalf("workspace record = %+v", ws)
	}
	if err := ws.Validate(); err != nil {
		t.Fatalf("workspace record from Terraform is invalid: %v", err)
	}
	recs, err := s.Query(ctx, iface.KindAssignment, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		var a model.Assignment
		if err := json.Unmarshal(r.Data, &a); err != nil {
			t.Fatalf("assignment %s: %v", r.Key, err)
		}
		if err := a.Validate(); err != nil {
			t.Fatalf("assignment %s from Terraform is invalid: %v", r.Key, err)
		}
	}
}

func TestIntegrationBlobStore(t *testing.T) {
	e := integrationEnv(t)
	ctx := context.Background()
	client, err := storage.NewClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	contracttest.BlobStore(t, func(t *testing.T) iface.BlobStore {
		root := "it/" + randHex(4) + "/"
		t.Cleanup(func() { deletePrefix(t, client.Bucket(e.bucket), root) })
		return NewBlobStore(client, e.bucket, root)
	})
}

func deletePrefix(t *testing.T, b *storage.BucketHandle, prefix string) {
	ctx := context.Background()
	it := b.Objects(ctx, &storage.Query{Prefix: prefix})
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return
		}
		if err != nil {
			t.Logf("cleanup list %s: %v", prefix, err)
			return
		}
		if err := b.Object(attrs.Name).Delete(ctx); err != nil {
			t.Logf("cleanup %s: %v", attrs.Name, err)
		}
	}
}

func TestIntegrationSecretStore(t *testing.T) {
	e := integrationEnv(t)
	ctx := context.Background()
	client, err := secretmanager.NewClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	parent := "projects/" + e.project
	id := "it-" + randHex(4)
	secret, err := client.CreateSecret(ctx, &secretmanagerpb.CreateSecretRequest{
		Parent:   parent,
		SecretId: id,
		Secret: &secretmanagerpb.Secret{
			Labels:      map[string]string{"app": "specplan", "purpose": "integration-test"},
			Replication: &secretmanagerpb.Replication{Replication: &secretmanagerpb.Replication_Automatic_{Automatic: &secretmanagerpb.Replication_Automatic{}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A defer, not t.Cleanup: cleanups run after the deferred client.Close.
	defer func() {
		if err := client.DeleteSecret(ctx, &secretmanagerpb.DeleteSecretRequest{Name: secret.GetName()}); err != nil {
			t.Errorf("cleanup: delete secret %s: %v", secret.GetName(), err)
		}
	}()
	value := []byte("integration-test-value-" + randHex(8))
	if _, err := client.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  secret.GetName(),
		Payload: &secretmanagerpb.SecretPayload{Data: value},
	}); err != nil {
		t.Fatal(err)
	}
	contracttest.SecretStore(t, NewSecretStore(client, parent), id, value, "it-missing-"+randHex(4))
}

func TestIntegrationRunnerIdentity(t *testing.T) {
	e := integrationEnv(t)
	ctx := context.Background()
	client, err := storage.NewClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	root := "it/" + randHex(4) + "/"
	defer deletePrefix(t, client.Bucket(e.bucket), root)
	w := client.Bucket(e.bucket).Object(StateObject(root + "present")).NewWriter(ctx)
	_, _ = w.Write([]byte(`{"version":4}`))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	existing := model.StateRef{Backend: model.BackendGCS, Bucket: e.bucket, Key: root + "present"}
	absent := model.StateRef{Backend: model.BackendGCS, Bucket: e.bucket, Key: root + "absent"}
	contracttest.RunnerIdentity(t, NewRunnerIdentity(client), existing, absent)
}

func TestIntegrationDispatcher(t *testing.T) {
	e := integrationEnv(t)
	ctx := context.Background()
	jobs, err := run.NewJobsClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer jobs.Close()
	execs, err := run.NewExecutionsClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer execs.Close()
	d, err := NewDispatcher(jobs, e.dispatch)
	if err != nil {
		t.Fatal(err)
	}
	// Run IDs are unique to this test run, so earlier runs' executions are ignored.
	tag := randHex(3)
	contracttest.Dispatcher(t, tagged{d, tag}, func(t *testing.T) []contracttest.Dispatched {
		var got []contracttest.Dispatched
		for _, ws := range []string{"ws-a", "ws-b"} {
			it := execs.ListExecutions(ctx, &runpb.ListExecutionsRequest{Parent: d.JobName(ws)})
			for {
				x, err := it.Next()
				if errors.Is(err, iterator.Done) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if x.GetCreateTime().AsTime().Before(time.Now().Add(-30 * time.Minute)) {
					continue
				}
				for _, c := range x.GetTemplate().GetContainers() {
					for _, env := range c.GetEnv() {
						if env.GetName() == RunIDEnv && strings.HasSuffix(env.GetValue(), "-"+tag) {
							got = append(got, contracttest.Dispatched{Workspace: ws, RunID: strings.TrimSuffix(env.GetValue(), "-"+tag)})
						}
					}
				}
			}
		}
		return got
	}, contracttest.Dispatched{Workspace: "ws-no-runner-" + tag, RunID: "run-4"}) // no such job
}

// tagged makes this test's run IDs unique without changing what the contract
// suite compares.
type tagged struct {
	d   *Dispatcher
	tag string
}

func (t tagged) Dispatch(ctx context.Context, workspace, runID string) error {
	if runID == "" {
		// The suite's empty run ID must stay empty.
		return t.d.Dispatch(ctx, workspace, runID)
	}
	return t.d.Dispatch(ctx, workspace, runID+"-"+t.tag)
}

// The API host, built from the API's own store configuration against the real
// deployment, has no Secret Manager client and no runner identity, and its
// record store and blob store work.
func TestIntegrationAPIHostHasNoSecretsOrIdentity(t *testing.T) {
	e := integrationEnv(t)
	ctx := context.Background()
	cfg := config.Common{Host: config.HostGCP, Stores: map[string]string{
		StoreRecords:  "projects/" + e.project + "/databases/" + e.database,
		StoreBlobs:    e.bucket,
		StoreSecrets:  "projects/" + e.project,
		StoreDispatch: e.dispatch,
	}}
	h, err := New(ctx, cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if h.Secrets != nil || h.Identity != nil {
		t.Fatal("the API host must not have a secret store or a runner identity")
	}
	if h.Records == nil || h.Blobs == nil || h.Dispatcher == nil {
		t.Fatal("the API host needs records, blobs, and a dispatcher")
	}
	if _, err := h.Records.Get(ctx, "it-api-host", "never-"+randHex(4)); !errors.Is(err, iface.ErrNotFound) {
		t.Fatalf("Records.Get of an absent key = %v, want ErrNotFound", err)
	}
	if ok, err := h.Blobs.Exists(ctx, "it/never-"+randHex(4)); err != nil || ok {
		t.Fatalf("Blobs.Exists = %v, %v", ok, err)
	}
}

func TestIntegrationRunnerHostHasNoRecordsOrDispatcher(t *testing.T) {
	e := integrationEnv(t)
	cfg := config.Common{Host: config.HostGCP, Stores: map[string]string{
		StoreBlobs:   e.bucket,
		StoreSecrets: "projects/" + e.project,
	}}
	h, err := New(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if h.Records != nil || h.Dispatcher != nil {
		t.Fatal("a runner host must not have a record store or a dispatcher")
	}
	if h.Blobs == nil || h.Secrets == nil || h.Identity == nil {
		t.Fatal("a runner host needs blobs, secrets, and identity")
	}
	ok, err := h.Blobs.Exists(context.Background(), "it/never-"+randHex(4))
	if err != nil || ok {
		t.Fatalf("Exists = %v, %v", ok, err)
	}
}
