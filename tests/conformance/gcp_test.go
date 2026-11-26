package conformance

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// Offline tests of the GCP host's own logic; the host itself runs only
// against a live deployment.

func TestGCPStateObjectsAreTheBackendsOwn(t *testing.T) {
	ref := model.StateRef{Backend: model.BackendGCS, Bucket: "b", Key: "payments-dev/app"}
	if got := stateObject(ref); got != "payments-dev/app/default.tfstate" {
		t.Errorf("state object %q", got)
	}
	if got := lockObject(ref); got != "payments-dev/app/default.tflock" {
		t.Errorf("lock object %q", got)
	}
}

func TestGCPPlantedSecretIsReadFromState(t *testing.T) {
	state := []byte(`{"version":4,"resources":[
	  {"mode":"managed","type":"google_service_account","name":"app","instances":[{"attributes":{"email":"x"}}]},
	  {"mode":"managed","type":"terraform_data","name":"db","instances":[{"attributes":{"input":{"value":{"name":"orders","password":"s3cret"},"type":["object",{}]}}}]},
	  {"mode":"managed","type":"terraform_data","name":"legacy","instances":[{"attributes":{"input":{"value":"czNjcmV0","type":"string"}}}]}
	],"outputs":{"service_account":{"value":"app@p.iam.gserviceaccount.com","type":"string"}}}`)
	if p, err := plantedOf(state); err != nil || p != "s3cret" {
		t.Fatalf("planted %q, %v", p, err)
	}
	if v, err := stateOutputOf(state, "service_account"); err != nil || v != "app@p.iam.gserviceaccount.com" {
		t.Fatalf("output %q, %v", v, err)
	}
	if _, err := stateOutputOf(state, "missing"); err == nil {
		t.Fatal("a missing output was found")
	}
	if _, err := plantedOf([]byte(`{"resources":[]}`)); err == nil {
		t.Fatal("a state without the secret was accepted")
	}
}

func TestGCPDeniedIsOnlyAccessControl(t *testing.T) {
	for status, denied := range map[int]bool{401: true, 403: true, 404: false, 412: false, 500: false} {
		err := gcpDenied(permcheck.GCPError("GET", "https://x", status, []byte(`{"error":{"status":"X","message":"m"}}`)))
		if IsDenied(err) != denied {
			t.Errorf("HTTP %d: denied %v", status, IsDenied(err))
		}
		if !denied && !strings.Contains(err.Error(), "HTTP "+strconv.Itoa(status)) {
			t.Errorf("HTTP %d: the error does not name the status: %v", status, err)
		}
	}
}

// A key created seconds earlier is retried while Cloud Storage does not know it
// yet, its ID or its secret; a refusal or an acceptance is final.
func TestGCPHMACKeyNotReady(t *testing.T) {
	for code, want := range map[string]bool{
		"InvalidAccessKeyId":    true,
		"SignatureDoesNotMatch": true,
		"AccessDenied":          false,
		"":                      false,
	} {
		if got := hmacKeyNotReady(code); got != want {
			t.Errorf("hmacKeyNotReady(%q) = %v, want %v", code, got, want)
		}
	}
}

func TestGCPHMACRequestIsSignedV4(t *testing.T) {
	now := time.Date(2026, 11, 19, 4, 5, 6, 0, time.UTC)
	req, err := signedGOOG4(context.Background(), "GOOG1EXAMPLE", "secret", "plat", now)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodGet || req.URL.String() != "https://storage.googleapis.com/plat?max-keys=1" {
		t.Errorf("request %s %s", req.Method, req.URL)
	}
	auth := req.Header.Get("Authorization")
	want := regexp.MustCompile(`^GOOG4-HMAC-SHA256 Credential=GOOG1EXAMPLE/20261119/auto/storage/goog4_request, SignedHeaders=host;x-goog-content-sha256;x-goog-date, Signature=[0-9a-f]{64}$`)
	if !want.MatchString(auth) || req.Header.Get("x-goog-date") != "20261119T040506Z" {
		t.Errorf("headers: %q %q", auth, req.Header.Get("x-goog-date"))
	}
	other, _ := signedGOOG4(context.Background(), "GOOG1EXAMPLE", "other", "plat", now)
	if other.Header.Get("Authorization") == auth {
		t.Error("the signature does not depend on the secret")
	}
	if xmlCode([]byte(`<?xml version='1.0'?><Error><Code>AccessDenied</Code></Error>`)) != "AccessDenied" {
		t.Error("XML error code")
	}
}

func TestBackendConfigPointsAtTheRef(t *testing.T) {
	gcs := BackendConfig(model.StateRef{Backend: model.BackendGCS, Bucket: "st", Key: "network-prod/core"}, "network-prod/core")
	if !strings.Contains(gcs, `bucket = "st"`) || !strings.Contains(gcs, `prefix = "network-prod/core"`) {
		t.Errorf("gcs: %s", gcs)
	}
	az := model.StateRef{Backend: model.BackendAzureRM, Account: "acct", Container: "tfstate", Key: "network-prod/core/terraform.tfstate"}
	got := BackendConfig(az, UnitPath(az))
	if !strings.Contains(got, `storage_account_name = "acct"`) || !strings.Contains(got, `key                  = "network-prod/core/terraform.tfstate"`) {
		t.Errorf("azurerm: %s", got)
	}
	if computed := BackendConfig(model.StateRef{Backend: model.BackendGCS, Bucket: "st"}, `${join("/", local.parts)}`); !strings.Contains(computed, `prefix = "${join("/", local.parts)}"`) {
		t.Errorf("computed: %s", computed)
	}
}

func TestLockMarkers(t *testing.T) {
	for v, locked := range map[string]bool{
		"generation=1 " + LockHeld:        true,
		"generation=1 " + LockFree:        false,
		"etag=x lease=leased/locked":      true,
		"etag=x lease=available/unlocked": false,
	} {
		if StateLocked(v) != locked || StateUnlocked(v) == locked {
			t.Errorf("%q: locked %v unlocked %v", v, StateLocked(v), StateUnlocked(v))
		}
	}
}

func TestExceptionsAreNotRefusals(t *testing.T) {
	err := error(&ExceptionError{Reason: "r"})
	if IsDenied(err) {
		t.Fatal("a documented exception counted as a refusal")
	}
	var ex *ExceptionError
	if !errors.As(err, &ex) || ex.Reason != "r" {
		t.Fatal("exception lost")
	}
}
