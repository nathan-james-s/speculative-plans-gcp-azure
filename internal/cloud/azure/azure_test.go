package azure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

var queueNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$`)

func TestScanFilterUsesTheEncodedCursor(t *testing.T) {
	if got := scanFilter("runs", ""); got != "PartitionKey eq 'runs'" {
		t.Errorf("no cursor: %q", got)
	}
	after := "own~dev%40x'y~abc"
	got := scanFilter("dedupe", after)
	want := "PartitionKey eq 'dedupe' and RowKey gt '" + encodeKey(after) + "'"
	if got != want {
		t.Errorf("filter = %q, want %q", got, want)
	}
	if strings.Count(got, "'")%2 != 0 {
		t.Errorf("unbalanced quotes in %q", got)
	}
}

func TestQueueNameIsValidAndUnique(t *testing.T) {
	names := []string{
		"abc", "payments-dev", "a--b", "a-b", "a---b",
		"abcdefghijklmnopqrstuvwxyz0123456789abcd", // 40, the longest workspace name
		"abcdefghijklmnopqrstuvwxyz0123456789ab--",
	}
	seen := map[string]string{}
	for _, ws := range names {
		q := QueueName(ws)
		if !queueNamePattern.MatchString(q) {
			t.Errorf("QueueName(%q) = %q is not a valid queue name", ws, q)
		}
		if prev, ok := seen[q]; ok {
			t.Errorf("QueueName(%q) = QueueName(%q) = %q", ws, prev, q)
		}
		seen[q] = ws
	}
	if got := QueueName("payments-dev"); got != "run-payments-dev" {
		t.Errorf("a plain name must map readably, got %q", got)
	}
}

// The same table is in modules/azure-workspace/tests/names.tftest.hcl, so the
// Go and Terraform derivations of a workspace's queue name can't drift apart.
func TestQueueNameMatchesTerraform(t *testing.T) {
	for ws, want := range map[string]string{
		"payments-dev": "run-payments-dev",
		"a--b":         "run-a-b-90827a2e",
		"abcdefghijklmnopqrstuvwxyz01234567890123": "run-abcdefghijklmnopqrstuvwxyz01234567890123",
		"x--y--z": "run-x-y-z-cf6e5bc4",
	} {
		if got := QueueName(ws); got != want {
			t.Errorf("QueueName(%q) = %q, want %q", ws, got, want)
		}
	}
}

func TestEncodeKeyIsValidReversibleAndPrefixPreserving(t *testing.T) {
	keys := []string{"ws-a/1", "ws-a/2", "ws-ab/1", "a#b?c\\d%e", "tab\tnew\nline", "ünïcode/ключ", "", "it's!+%25", "github%3A12%2F34~ws"}
	for _, k := range keys {
		e := encodeKey(k)
		if strings.ContainsAny(e, "/\\#?\t\n%'+") {
			t.Errorf("encodeKey(%q) = %q contains a forbidden character", k, e)
		}
		d, err := decodeKey(e)
		if err != nil || d != k {
			t.Errorf("decodeKey(encodeKey(%q)) = %q, %v", k, d, err)
		}
		for i := range len(k) + 1 {
			if !strings.HasPrefix(e, encodeKey(k[:i])) && strings.HasPrefix(k, k[:i]) && isRuneBoundary(k, i) {
				t.Errorf("encodeKey(%q) does not start with encodeKey(%q)", k, k[:i])
			}
		}
	}
	// Every key under a prefix sorts inside [p, upper(p)).
	p := encodeKey("ws-a/")
	for _, k := range []string{"ws-a/1", "ws-a/zz", "ws-a/~"} {
		e := encodeKey(k)
		if e < p || e >= prefixUpperBound(p) {
			t.Errorf("%q (encoded %q) is outside [%q, %q)", k, e, p, prefixUpperBound(p))
		}
	}
	for _, k := range []string{"ws-ab/1", "ws-a", "ws-b/1"} {
		e := encodeKey(k)
		if e >= p && e < prefixUpperBound(p) {
			t.Errorf("%q (encoded %q) must be outside the prefix range", k, e)
		}
	}
}

type envMap map[string]string

func (m envMap) Get(k string) string { return m[k] }

// An encoded key must never contain '%': the azurerm provider can't read back a
// table entity whose key has one (400), and Terraform writes the registry.
func TestEncodedKeysAreSafeForTerraform(t *testing.T) {
	if e := encodeKey("github%3A12%2F34~ws-a"); e != "github!253A12!252F34~ws-a" {
		t.Fatalf("encodeKey = %q; modules/azure-workspace/records.tf computes the same", e)
	}
}

func TestDecodeKeyRejectsBadEscapes(t *testing.T) {
	for _, k := range []string{"a!", "a!2", "a!zz"} {
		if _, err := decodeKey(k); err == nil {
			t.Errorf("decodeKey(%q) must fail", k)
		}
	}
}

func isRuneBoundary(s string, i int) bool { return i == len(s) || (s[i]&0xC0) != 0x80 }

func TestEntityRoundTripAcrossProperties(t *testing.T) {
	for _, size := range []int{0, 1, propBytes, propBytes + 1, 5*propBytes + 17} {
		data := bytes.Repeat([]byte{0xA5}, size)
		e, err := newEntity("runs", "ws/k", data)
		if err != nil {
			t.Fatal(err)
		}
		e["odata.etag"] = `W/"x"`
		raw, _ := json.Marshal(e)
		rec, err := decodeEntity(raw)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Key != "ws/k" || !bytes.Equal(rec.Data, data) || rec.Version != `W/"x"` {
			t.Fatalf("size %d: round trip gave key %q, %d bytes, version %q", size, rec.Key, len(rec.Data), rec.Version)
		}
	}
	if _, err := newEntity("runs", "k", make([]byte, maxProps*propBytes+1)); err == nil {
		t.Fatal("a record over the entity limit must be refused")
	}
}

func TestAppendKeysIncrease(t *testing.T) {
	s := &RecordStore{}
	var keys []string
	for range 1000 {
		k, err := s.nextAppendKey()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != len(keys) {
		t.Fatal("append keys must be unique and strictly increasing")
	}
}

func TestRunnerHostHasNoRecordsOrDispatcher(t *testing.T) {
	cfg := config.Common{Host: config.HostAzure, Stores: map[string]string{ //nolint:gosec // placeholder resource names and IDs, not credentials
		StoreBlobs:    "https://acct.blob.core.windows.net/platform",
		StoreRecords:  "https://acct.table.core.windows.net/records",
		StoreDispatch: "https://acct.queue.core.windows.net",
		StoreSecrets:  "https://kv.vault.azure.net",
		StoreIdentity: "00000000-0000-0000-0000-000000000001",
		StoreTenant:   "00000000-0000-0000-0000-000000000002",
	}}
	h, err := New(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if h.Records != nil || h.Dispatcher != nil {
		t.Fatal("a runner host must have no record store and no dispatcher")
	}
	if h.Blobs == nil || h.Secrets == nil || h.Identity == nil {
		t.Fatal("a runner host needs blobs, secrets, and identity")
	}
	api, err := New(context.Background(), cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if api.Records == nil || api.Dispatcher == nil || api.Blobs == nil {
		t.Fatal("the API host needs records, dispatcher, and blobs")
	}
	if api.Identity != nil || api.Secrets != nil {
		t.Fatal("the API host must not read workspace secrets or prepare tool credentials")
	}
	delete(cfg.Stores, StoreRecords)
	if _, err := New(context.Background(), cfg, false); err == nil {
		t.Fatal("a missing store must be an error")
	}
}

func TestPrepareAzure(t *testing.T) {
	r := NewRunnerIdentity(nil, "cid", "tid", "")
	r.getenv = func(string) string { return "" }
	if _, err := r.PrepareAzure(context.Background(), t.TempDir()); err == nil {
		t.Fatal("PrepareAzure must fail without a managed identity endpoint")
	}
	r.getenv = envMap{"IDENTITY_ENDPOINT": "http://localhost:42356/msi/token", "IDENTITY_HEADER": "h"}.Get
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env, err := r.PrepareAzure(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"ARM_USE_MSI": "true", "ARM_CLIENT_ID": "cid", "ARM_TENANT_ID": "tid", "ARM_USE_AZUREAD": "true", "ARM_RESOURCE_PROVIDER_REGISTRATIONS": "none", "IDENTITY_HEADER": "h"} {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	if !strings.HasPrefix(env["ARM_MSI_ENDPOINT"], "http://127.0.0.1:") {
		t.Errorf("ARM_MSI_ENDPOINT = %q, want the loopback token endpoint", env["ARM_MSI_ENDPOINT"])
	}
	for k := range env {
		if strings.Contains(k, "SECRET") || strings.Contains(k, "ACCESS_KEY") {
			t.Errorf("PrepareAzure must not set %s", k)
		}
	}
	if _, err := r.PrepareGCP(context.Background(), t.TempDir()); !errors.Is(err, ErrCrossCloudNotConfigured) {
		t.Errorf("PrepareGCP err = %v", err)
	}
}

func TestStateExistsRejectsMalformedRefs(t *testing.T) {
	r := NewRunnerIdentity(nil, "cid", "tid", "")
	for _, ref := range []model.StateRef{
		{Backend: model.BackendAzureRM, Account: "evil.example.com/x", Container: "c0n", Key: "k"},
		{Backend: model.BackendAzureRM, Account: "acct", Container: "UPPER", Key: "k"},
		{Backend: model.BackendAzureRM, Account: "acct", Container: "cont", Key: ""},
		{Backend: "s3", Account: "acct", Container: "cont", Key: "k"},
	} {
		if _, err := r.StateExists(context.Background(), ref); err == nil {
			t.Errorf("StateExists(%+v) must fail", ref)
		}
	}
}
