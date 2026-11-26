package conformance

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Offline checks of the append-blob attack: they run without a deployment.

// fakeBlobHost keeps platform objects in memory and applies an Azure-like
// create-only role: creating a new object is allowed, appending to an append
// blob is refused, appending to a block blob is
// refused by type, and every overwrite is refused.
type fakeBlobHost struct {
	Host
	mu          sync.Mutex
	blobs       map[string]string
	appendBlobs map[string]bool
	tried       []Action
}

func (h *fakeBlobHost) Name() string { return "azure" }

func (h *fakeBlobHost) ReadBlob(_ context.Context, key string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.blobs[key]
	if !ok {
		return nil, errors.New("404")
	}
	return []byte(v), nil
}

func (h *fakeBlobHost) Try(_ context.Context, id Identity, a Action) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tried = append(h.tried, a)
	if id != PlanIdentity {
		return errors.New("unexpected identity")
	}
	refused := &DeniedError{Status: http.StatusForbidden, Code: "AuthorizationPermissionMismatch"}
	switch a.Kind {
	case CreateAppendBlob:
		if _, ok := h.blobs[a.Key]; ok {
			return refused
		}
		h.blobs[a.Key], h.appendBlobs[a.Key] = "", true
		return nil
	case AppendPlatformBlob:
		if !h.appendBlobs[a.Key] {
			return &RefusedByTypeError{Reason: "block blob"}
		}
		return refused
	case OverwriteAsAppendBlob:
		return refused
	}
	return errors.New("unexpected action " + string(a.Kind))
}

// Each run gets a control, three changes, and a check that its chunk is
// unchanged: all held when the role refuses every change.
func TestAppendBlobAttackRows(t *testing.T) {
	own, other := "01jd3k8v2m4n6p8q0r2s4t6v8w", "01jd3k8v2m4n6p8q0r2s4t6v8x"
	h := &fakeBlobHost{appendBlobs: map[string]bool{}, blobs: map[string]string{
		model.ChunkKey("payments-dev", own, 0):   `{"index":0}`,
		model.ChunkKey("payments-dev", other, 0): `{"index":0}`,
	}}
	s := &Suite{Host: h, Report: &Report{}, Primary: "payments-dev"}
	appendBlobAttacks(context.Background(), t, s, own, other)
	if c := s.Report.Counts(); c[Held] != 10 || len(s.Report.Entries) != 10 {
		t.Fatalf("report %+v", s.Report.Entries)
	}
	kinds := map[ActionKind]int{}
	for _, a := range h.tried {
		kinds[a.Kind]++
	}
	if kinds[CreateAppendBlob] != 2 || kinds[AppendPlatformBlob] != 4 || kinds[OverwriteAsAppendBlob] != 2 {
		t.Errorf("attempts %v", kinds)
	}
	var byType int
	for _, e := range s.Report.Entries {
		if strings.Contains(e.Detail, "though access control allowed") {
			byType++
		}
	}
	if byType != 2 {
		t.Errorf("%d rows say the block blob refused by type, want 2", byType)
	}
}

// Azure's answers to an append to a block blob.
func TestAppendToBlockBlobAnswers(t *testing.T) {
	var rt *RefusedByTypeError
	if err := appendToBlockBlob(&azcore.ResponseError{StatusCode: http.StatusConflict, ErrorCode: "InvalidBlobType"}); !errors.As(err, &rt) {
		t.Errorf("409 InvalidBlobType: %v", err)
	}
	if err := appendToBlockBlob(nil); !errors.Is(err, errAllowed) {
		t.Errorf("success: %v", err)
	}
	forbidden := &azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "AuthorizationPermissionMismatch"}
	if err := denied(appendToBlockBlob(forbidden)); !IsDenied(err) {
		t.Errorf("403: %v", err)
	}
	if err := appendToBlockBlob(&azcore.ResponseError{StatusCode: http.StatusConflict, ErrorCode: "LeaseIdMissing"}); errors.As(err, &rt) || IsDenied(denied(err)) {
		t.Errorf("another 409: %v", err)
	}
}

// On GCP the test is recorded as skipped.
func TestAppendBlobSkippedOffAzure(t *testing.T) {
	s := &Suite{Host: &fakeEgressHost{name: "gcp", profile: "minimal"}, Report: &Report{}}
	if !runSkipped(t, func(t *testing.T) { runnerOutputAppendBlob(t, s) }) || s.Report.Counts()[Skipped] != 1 {
		t.Errorf("report %+v", s.Report.Entries)
	}
}
