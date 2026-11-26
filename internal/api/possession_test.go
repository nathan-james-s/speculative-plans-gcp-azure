package api

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// announce posts a manifest of files (path -> content) and returns the bundle
// digest and what the server says is missing.
func (h *harness) announce(token string, files map[string]string) (string, []string) {
	h.t.Helper()
	var m []model.ManifestEntry
	for p, body := range files {
		m = append(m, model.ManifestEntry{Path: p, Size: int64(len(body)), Digest: bundle.ContentDigest([]byte(body))})
	}
	var ann struct {
		BundleDigest string   `json:"bundle_digest"`
		Missing      []string `json:"missing"`
	}
	h.json(http.MethodPost, "/v1/bundles", token, map[string]any{"files": m}, http.StatusOK, &ann)
	return ann.BundleDigest, ann.Missing
}

func digestsOf(files map[string]string) []string {
	var out []string
	for _, body := range files {
		out = append(out, bundle.ContentDigest([]byte(body)))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (h *harness) contentBlobs() int {
	h.t.Helper()
	keys, err := h.host.Blobs.List(context.Background(), "content/", "")
	if err != nil {
		h.t.Fatal(err)
	}
	return len(keys)
}

// Content possession is per principal: a caller in another workspace can't learn
// that content exists, can't use it by naming its digest, and gains it only by
// sending the bytes; storage stays deduplicated; and a caller re-uploading skips
// what it already sent.
func TestContentPossessionIsPerPrincipal(t *testing.T) {
	h := newHarness(t)
	// Workspace A is payments (dev); workspace B is quiet (bob, a developer there
	// and nowhere else).
	const bob = "entra:bob"
	h.putAssignment(model.Assignment{Principal: bob, CallerType: model.CallerDeveloper, Workspace: "quiet", Operations: []model.Operation{model.OpPlan}})
	secret := map[string]string{"main.tf": "terraform {}\n", "pin.tf": "locals { pin = \"4821\" }\n"}
	h.upload(dev, secret)
	stored := h.contentBlobs()

	// 1. No existence oracle: content that dev uploaded and content nobody has
	// uploaded get the same answer, everything missing.
	guessRight := map[string]string{"pin.tf": "locals { pin = \"4821\" }\n"}
	guessWrong := map[string]string{"pin.tf": "locals { pin = \"4822\" }\n"}
	_, missRight := h.announce(bob, guessRight)
	_, missWrong := h.announce(bob, guessWrong)
	if !slices.Equal(missRight, digestsOf(guessRight)) || !slices.Equal(missWrong, digestsOf(guessWrong)) {
		t.Fatalf("another workspace's caller can tell stored content apart: right guess %v, wrong guess %v", missRight, missWrong)
	}

	// 2. Naming a digest without sending the bytes gets nothing: no run, no units.
	stolen, missing := h.announce(bob, secret)
	if !slices.Equal(missing, digestsOf(secret)) {
		t.Fatalf("missing %v", missing)
	}
	p := h.problem(http.MethodPost, "/v1/runs", bob, planBody(stolen, "quiet"))
	if p.Check != "bundle_validation" || !strings.Contains(p.Detail, "not uploaded") {
		t.Errorf("run from content never sent: %+v", p)
	}
	if p := h.problem(http.MethodGet, "/v1/units?bundle_digest="+stolen, bob, nil); p.Check != "not_ready" {
		t.Errorf("units from content never sent: %+v", p)
	}
	if len(h.disp.Seen()) != 0 {
		t.Fatal("a run was dispatched from content its caller never sent")
	}
	if keys, _ := h.host.Blobs.List(context.Background(), "ws/quiet/", ""); len(keys) != 0 {
		t.Errorf("another caller's content was copied into workspace B: %v", keys)
	}

	// 3. Bytes that don't match the digest give no possession.
	wrong := tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "pin.tf", Mode: 0o644, Size: int64(len(guessWrong["pin.tf"]))})
	if resp := h.do(http.MethodPut, "/v1/bundles/"+stolen+"/content", bob, wrong); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("wrong bytes: %d", resp.StatusCode)
	}
	if _, missing := h.announce(bob, secret); !slices.Equal(missing, digestsOf(secret)) {
		t.Errorf("wrong bytes gave possession: missing %v", missing)
	}

	// 4. Sending the real bytes gives possession; nothing new is stored.
	if got := h.upload(bob, secret); got != stolen {
		t.Fatalf("digest %s", got)
	}
	if n := h.contentBlobs(); n != stored {
		t.Errorf("content stored twice: %d blobs, want %d", n, stored)
	}
	if r := h.startRun(bob, planBody(stolen, "quiet")); r.Status != model.StatusQueued {
		t.Errorf("run after upload: %+v", r)
	}

	// 5. The same caller re-uploading skips what it already sent.
	changed := map[string]string{"main.tf": secret["main.tf"], "pin.tf": secret["pin.tf"], "new.tf": "locals { x = 1 }\n"}
	if _, missing := h.announce(dev, changed); !slices.Equal(missing, digestsOf(map[string]string{"new.tf": changed["new.tf"]})) {
		t.Errorf("re-upload by the same caller: missing %v, want only new.tf", missing)
	}
	if _, missing := h.announce(dev, secret); len(missing) != 0 {
		t.Errorf("unchanged re-upload: missing %v", missing)
	}
}

// Possession of content whose stored copy is gone (retention) is not enough: the
// caller is asked to send it again.
func TestPossessionWithoutStoredContentIsMissing(t *testing.T) {
	h := newHarness(t)
	body := "locals { y = 2 }\n"
	d := bundle.ContentDigest([]byte(body))
	if _, err := iface.PutJSON(context.Background(), h.host.Records, iface.KindDedupe, possessionKey(dev, d),
		possession{Digest: d, Size: int64(len(body))}, iface.Precondition{}); err != nil {
		t.Fatal(err)
	}
	if _, missing := h.announce(dev, map[string]string{"y.tf": body}); !slices.Equal(missing, []string{d}) {
		t.Errorf("missing %v", missing)
	}
	// And the stored copy alone, without possession, is not enough either.
	if err := h.host.Blobs.Put(context.Background(), model.ContentKey(bundle.ContentDigest([]byte("z\n"))), bytes.NewReader([]byte("z\n")), true); err != nil {
		t.Fatal(err)
	}
	if _, missing := h.announce(dev, map[string]string{"z.tf": "z\n"}); len(missing) != 1 {
		t.Errorf("stored content without possession: missing %v", missing)
	}
}

// An authenticated caller with no assignment can't make POST /v1/runs write run
// records. Each refusal of such a signed-in caller is audited (one record per
// request, never a run) and logged.
func TestUnassignedRunRequestsAreBounded(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.UntrustedAuditPerMinute = 10 }) // 2 per principal
	runsBefore := h.recordCount(iface.KindRun)
	auditsBefore := len(h.auditRecords())
	body := map[string]any{"operation": "plan", "bundle_digest": strings.Repeat("a", 64),
		"targets": []map[string]string{{"unit": "a", "workspace": "payments"}, {"unit": "b", "workspace": "search"}, {"unit": "c", "workspace": "quiet"}}}
	for range 20 {
		if p := h.problem(http.MethodPost, "/v1/runs", stranger, body); p.Status != http.StatusForbidden || p.Check != "authorization" {
			t.Fatalf("problem %+v", p)
		}
	}
	// Many unassigned principals, as anyone with a Google account could be.
	for i := range 30 {
		h.problem(http.MethodPost, "/v1/runs", "google:x"+strings.Repeat("y", i)+"@example.com", body)
	}
	if n := h.recordCount(iface.KindRun); n != runsBefore {
		t.Errorf("unassigned callers created %d run records", n-runsBefore)
	}
	audits := h.auditRecords()[auditsBefore:]
	if len(audits) != 50 {
		t.Errorf("%d audit records stored for 50 refusals of signed-in callers, want 50", len(audits))
	}
	strangerRecs := 0
	for _, a := range audits {
		if a.Decision != "authorization" || a.Status != model.StatusRejected || a.RunID != "" {
			t.Errorf("audit %+v", a)
		}
		if a.Principal == stranger {
			strangerRecs++
		}
	}
	if strangerRecs != 20 {
		t.Errorf("one principal has %d records for 20 refusals", strangerRecs)
	}
	if got := strings.Count(h.logs.String(), `"msg":"unassigned caller refused"`); got != 50 {
		t.Errorf("%d refusals logged, want 50", got)
	}
	// The body is never read.
	tb := &trackingBody{r: strings.NewReader(`{"operation":"plan"}`)}
	req, _ := http.NewRequest(http.MethodPost, "/v1/runs", nil)
	req.Body = tb
	req.Header.Set("Authorization", "Bearer "+stranger)
	rec := httptest.NewRecorder()
	h.api.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || tb.read {
		t.Errorf("status %d, body read %v", rec.Code, tb.read)
	}
	// An assigned caller refused in a workspace it is assigned to still gets a
	// rejected run record, even with the untrusted budget spent.
	before := h.recordCount(iface.KindRun)
	notAssignedOp := planBody(h.upload(dev, sampleFiles), "search") // search: plan only
	notAssignedOp["operation"] = "generate"
	if p := h.problem(http.MethodPost, "/v1/runs", dev, notAssignedOp); p.Check != "authorization" {
		t.Fatalf("problem %+v", p)
	}
	if h.recordCount(iface.KindRun) == before {
		t.Error("an assigned caller's refusal was not recorded as a run")
	}
}

// An assigned caller naming workspaces it is not assigned to can't make each
// request store one rejected run per workspace (up to 500): those refusals take
// the untrusted budget, as unassigned callers' do, and every one is logged.
// Refusals in its own workspaces are always stored.
func TestUnassignedWorkspacesInARequestAreBounded(t *testing.T) {
	h := newHarness(t, func(_ *config.API, o *Options) { o.UntrustedAuditPerMinute = 10 }) // 2 per principal
	digest := h.upload(dev, sampleFiles)
	runsBefore := h.recordCount(iface.KindRun)
	auditsBefore := len(h.auditRecords())
	var targets []map[string]string
	for i := range maxTargets - 1 {
		targets = append(targets, map[string]string{"unit": "u", "workspace": fmt.Sprintf("not-mine-%03d", i)})
	}
	targets = append(targets, map[string]string{"unit": "env/dev", "workspace": "payments"})
	body := map[string]any{"operation": "plan", "bundle_digest": digest, "targets": targets}
	for range 3 {
		if p := h.problem(http.MethodPost, "/v1/runs", dev, body); p.Status != http.StatusForbidden || p.Check != "authorization" {
			t.Fatalf("problem %+v", p)
		}
	}
	var stored []model.Run
	for _, r := range h.allRuns() {
		if r.Status != model.StatusRejected {
			t.Errorf("run %+v", r)
		}
		stored = append(stored, r)
	}
	unassigned, own := 0, 0
	for _, r := range stored {
		if r.Workspace == "payments" {
			own++
		} else {
			unassigned++
		}
	}
	if n := h.recordCount(iface.KindRun) - runsBefore; n > 2*(2+3) { // run records and index entries
		t.Errorf("%d run records for %d refusals", n, 3*maxTargets)
	}
	if unassigned != 2 || own != 3 {
		t.Errorf("stored rejected runs: %d for unassigned workspaces (want the share of 2), %d for payments (want 3)", unassigned, own)
	}
	if n := len(h.auditRecords()) - auditsBefore; n != 2+3 {
		t.Errorf("%d audit records stored, want 5", n)
	}
	if got := strings.Count(h.logs.String(), `"msg":"run refused for a workspace the caller is not assigned to"`); got != 3*(maxTargets-1) {
		t.Errorf("%d refusals logged, want %d", got, 3*(maxTargets-1))
	}
	if n := len(h.disp.Seen()); n != 0 {
		t.Errorf("%d dispatched", n)
	}
}

func (h *harness) recordCount(kind string) int {
	h.t.Helper()
	recs, err := h.host.Records.Query(context.Background(), kind, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return len(recs)
}
