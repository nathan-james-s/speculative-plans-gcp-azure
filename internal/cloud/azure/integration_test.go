package azure

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/data/aztables"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface/contracttest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// The integration test runs the shared contract suite against real Azure
// services. It is skipped unless SPECPLAN_AZURE_IT_ACCOUNT and
// SPECPLAN_AZURE_IT_VAULT are set; testdata/integration creates both. The
// identity comes from the default credential chain (for example AZURE_CLIENT_ID,
// AZURE_TENANT_ID, and AZURE_CLIENT_SECRET for a service principal).
type itEnv struct {
	account string
	vault   string
	cred    azcore.TokenCredential
}

func integration(t *testing.T) itEnv {
	t.Helper()
	account, vault := os.Getenv("SPECPLAN_AZURE_IT_ACCOUNT"), os.Getenv("SPECPLAN_AZURE_IT_VAULT")
	if account == "" || vault == "" {
		t.Skip("set SPECPLAN_AZURE_IT_ACCOUNT and SPECPLAN_AZURE_IT_VAULT to run the Azure integration test")
	}
	cred, err := Credential("")
	if err != nil {
		t.Skipf("no Azure credentials: %v", err)
	}
	return itEnv{account: account, vault: vault, cred: cred}
}

func randName(prefix string) string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func (e itEnv) url(svc string) string {
	return fmt.Sprintf("https://%s.%s.core.windows.net", e.account, svc)
}

func TestIntegrationRecordStore(t *testing.T) {
	env := integration(t)
	svc, err := aztables.NewServiceClient(env.url("table"), env.cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	contracttest.RecordStore(t, func(t *testing.T) iface.RecordStore {
		name := randName("it")
		if _, err := svc.CreateTable(context.Background(), name, nil); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = svc.DeleteTable(context.Background(), name, nil) })
		s, err := NewRecordStore(env.url("table")+"/"+name, env.cred)
		if err != nil {
			t.Fatal(err)
		}
		return s
	})
}

// Keys with characters Table Storage treats specially must round-trip through a
// point read, not only a query; the contract suite reads such keys only by
// query. The registry keys Terraform writes contain '%' (from PrincipalKey).
func TestIntegrationRecordStoreAwkwardKeys(t *testing.T) {
	env := integration(t)
	ctx := context.Background()
	svc, err := aztables.NewServiceClient(env.url("table"), env.cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	name := randName("it")
	if _, err := svc.CreateTable(ctx, name, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = svc.DeleteTable(context.Background(), name, nil) })
	s, err := NewRecordStore(env.url("table")+"/"+name, env.cred)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"github%3A12%2F34~ws-a", "a/b", "it's", "x!y", "p+q", "h#?\\", "ünï"}
	for _, k := range keys {
		v, err := s.Put(ctx, "assignments", k, []byte(k), iface.Precondition{MustNotExist: true})
		if err != nil {
			t.Fatalf("Put(%q): %v", k, err)
		}
		rec, err := s.Get(ctx, "assignments", k)
		if err != nil || string(rec.Data) != k || rec.Key != k {
			t.Fatalf("Get(%q) = %+v, %v", k, rec, err)
		}
		if _, err := s.Put(ctx, "assignments", k, []byte("v2"), iface.Precondition{IfVersion: v}); err != nil {
			t.Fatalf("conditional Put(%q): %v", k, err)
		}
	}
	recs, err := s.Query(ctx, "assignments", "github%3A12")
	if err != nil || len(recs) != 1 || recs[0].Key != keys[0] {
		t.Fatalf("Query by prefix = %+v, %v", recs, err)
	}
}

func newContainer(t *testing.T, env itEnv) string {
	t.Helper()
	c, err := azblob.NewClient(env.url("blob"), env.cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	name := randName("it-")
	if _, err := c.CreateContainer(context.Background(), name, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.DeleteContainer(context.Background(), name, nil) })
	return name
}

func TestIntegrationBlobStore(t *testing.T) {
	env := integration(t)
	contracttest.BlobStore(t, func(t *testing.T) iface.BlobStore {
		s, err := NewBlobStore(env.url("blob")+"/"+newContainer(t, env), env.cred)
		if err != nil {
			t.Fatal(err)
		}
		return s
	})
}

func TestIntegrationDispatcherAndClaim(t *testing.T) {
	env := integration(t)
	ctx := context.Background()
	qs, err := azqueue.NewServiceClient(env.url("queue"), env.cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The contract suite dispatches to ws-a and ws-b.
	for _, ws := range []string{"ws-a", "ws-b", "ws-c"} {
		q := qs.NewQueueClient(QueueName(ws))
		if _, err := q.Create(ctx, nil); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = q.Delete(context.Background(), nil) })
	}
	d, err := NewDispatcher(env.url("queue"), env.cred)
	if err != nil {
		t.Fatal(err)
	}
	contracttest.Dispatcher(t, d, func(t *testing.T) []contracttest.Dispatched {
		var out []contracttest.Dispatched
		for _, ws := range []string{"ws-a", "ws-b"} {
			resp, err := qs.NewQueueClient(QueueName(ws)).PeekMessages(ctx, &azqueue.PeekMessagesOptions{NumberOfMessages: to.Ptr(int32(32))})
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range resp.Messages {
				var msg Message
				if err := json.Unmarshal([]byte(*m.MessageText), &msg); err != nil {
					t.Fatal(err)
				}
				if msg.Workspace != ws {
					t.Errorf("message for %q is on the queue of %q", msg.Workspace, ws)
				}
				out = append(out, contracttest.Dispatched{Workspace: msg.Workspace, RunID: msg.RunID})
			}
		}
		return out
	}, contracttest.Dispatched{Workspace: "ws-no-runner", RunID: "run-4"}) // no such queue

	// The runner claims each message once; then the queue is empty.
	got := map[string]bool{}
	for range 2 {
		id, err := ClaimRun(ctx, env.url("queue"), env.cred, "ws-a")
		if err != nil {
			t.Fatal(err)
		}
		got[id] = true
	}
	if !got["run-1"] || !got["run-3"] {
		t.Fatalf("claimed %v, want run-1 and run-3", got)
	}
	if _, err := ClaimRun(ctx, env.url("queue"), env.cred, "ws-a"); !errors.Is(err, ErrNoRun) {
		t.Fatalf("claim on an empty queue: err = %v, want ErrNoRun", err)
	}

	// A message naming another workspace is refused, and still consumed.
	forged, _ := json.Marshal(Message{Workspace: "ws-b", RunID: "run-9"})
	if _, err := qs.NewQueueClient(QueueName("ws-c")).EnqueueMessage(ctx, string(forged), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimRun(ctx, env.url("queue"), env.cred, "ws-c"); err == nil || !strings.Contains(err.Error(), "not \"ws-c\"") {
		t.Fatalf("forged workspace: err = %v", err)
	}
	if _, err := ClaimRun(ctx, env.url("queue"), env.cred, "ws-c"); !errors.Is(err, ErrNoRun) {
		t.Fatalf("a refused message must not be redelivered: err = %v", err)
	}
	// A malformed run ID is refused.
	bad, _ := json.Marshal(Message{Workspace: "ws-c", RunID: "../../content"})
	if _, err := qs.NewQueueClient(QueueName("ws-c")).EnqueueMessage(ctx, string(bad), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimRun(ctx, env.url("queue"), env.cred, "ws-c"); err == nil || !strings.Contains(err.Error(), "invalid run ID") {
		t.Fatalf("malformed run ID: err = %v", err)
	}
}

func TestIntegrationSecretStore(t *testing.T) {
	env := integration(t)
	ctx := context.Background()
	c, err := azsecrets.NewClient(env.vault, env.cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	name := randName("it-")
	value := []byte(randName("value-"))
	if _, err := c.SetSecret(ctx, name, azsecrets.SetSecretParameters{Value: to.Ptr(string(value))}, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.DeleteSecret(context.Background(), name, nil) })
	s, err := NewSecretStore(env.vault, env.cred)
	if err != nil {
		t.Fatal(err)
	}
	contracttest.SecretStore(t, s, name, value, randName("absent-"))
}

func TestIntegrationRunnerIdentity(t *testing.T) {
	env := integration(t)
	container := newContainer(t, env)
	c, err := azblob.NewClient(env.url("blob"), env.cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.UploadBuffer(context.Background(), container, "units/app/terraform.tfstate", []byte(`{"version":4}`), nil); err != nil {
		t.Fatal(err)
	}
	id := NewRunnerIdentity(env.cred, "cid", "tid", "")
	existing := model.StateRef{Backend: model.BackendAzureRM, Account: env.account, Container: container, Key: "units/app/terraform.tfstate"}
	absent := existing
	absent.Key = "units/new/terraform.tfstate"
	contracttest.RunnerIdentity(t, id, existing, absent)
}
