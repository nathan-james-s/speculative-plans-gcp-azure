package api

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func TestWhoami(t *testing.T) {
	h := newHarness(t)
	var out struct {
		Principal   string
		CallerType  string `json:"caller_type"`
		Assignments []struct {
			Workspace  string
			Operations []string
		}
	}
	h.json(http.MethodGet, "/v1/whoami", dev, nil, http.StatusOK, &out)
	if out.Principal != dev || out.CallerType != "developer" || len(out.Assignments) != 3 || out.Assignments[1].Workspace != "payments" ||
		!slices.Equal(out.Assignments[1].Operations, []string{"plan", "drift", "generate"}) {
		t.Errorf("whoami %+v", out)
	}
	h.json(http.MethodGet, "/v1/whoami", devAgent, nil, http.StatusOK, &out)
	if out.CallerType != "local_agent" {
		t.Errorf("agent client caller type %s", out.CallerType)
	}
	h.json(http.MethodGet, "/v1/whoami", stranger, nil, http.StatusOK, &out)
	if out.Principal != stranger || len(out.Assignments) != 0 {
		t.Errorf("stranger %+v", out)
	}
}

func TestResolve(t *testing.T) {
	h := newHarness(t)
	az := func(container, key string) map[string]string {
		return map[string]string{"backend": "azurerm", "account": "st", "container": container, "key": key}
	}
	body := map[string]any{"locations": []any{
		az("shared", "payments/app/terraform.tfstate"),
		map[string]string{"backend": "gcs", "bucket": "state", "key": "search/api"},
		az("shared", "quiet/x.tfstate"), // registered, not assigned to dev
		az("shared", "unknown/x.tfstate"),
		az("other", "payments/x.tfstate"),
	}}
	var out struct {
		Results []struct {
			Workspace *string
			Reason    string
		}
	}
	h.json(http.MethodPost, "/v1/workspaces:resolve", dev, body, http.StatusOK, &out)
	want := []struct{ ws, reason string }{{"payments", "ok"}, {"search", "ok"}, {"", "not_assigned"}, {"", "not_onboarded"}, {"", "not_onboarded"}}
	if len(out.Results) != len(want) {
		t.Fatalf("results %+v", out.Results)
	}
	for i, w := range want {
		got := out.Results[i]
		if got.Reason != w.reason || (w.ws == "") != (got.Workspace == nil) || (got.Workspace != nil && *got.Workspace != w.ws) {
			t.Errorf("location %d: %+v, want %+v", i, got, w)
		}
	}
	// Longest prefix wins: a nested registration inside payments' prefix.
	h.putWorkspace(model.Workspace{Name: "payments-db", StateLocations: []model.StateLocation{azLoc("payments-db", "payments-db/")}})
	h.api.workspaces.mu.Lock()
	h.api.workspaces.byName = nil // drop the cache
	h.api.workspaces.mu.Unlock()
	h.json(http.MethodPost, "/v1/workspaces:resolve", dev, map[string]any{"locations": []any{az("shared", "payments-db/x")}}, http.StatusOK, &out)
	if out.Results[0].Reason != "not_assigned" {
		t.Errorf("payments-db/x resolved to %+v", out.Results[0])
	}

	for name, bad := range map[string]any{
		"no locations":  map[string]any{"locations": []any{}},
		"bad backend":   map[string]any{"locations": []any{map[string]string{"backend": "s3", "bucket": "b"}}},
		"azure no acct": map[string]any{"locations": []any{map[string]string{"backend": "azurerm", "container": "c"}}},
		"gcs with acct": map[string]any{"locations": []any{map[string]string{"backend": "gcs", "bucket": "b", "account": "a"}}},
	} {
		if p := h.problem(http.MethodPost, "/v1/workspaces:resolve", dev, bad); p.Status != http.StatusBadRequest {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

// A registry with overlapping locations is refused rather than resolved
// ambiguously.
func TestResolveFailsClosedOnInconsistentRegistry(t *testing.T) {
	h := newHarness(t)
	h.putWorkspace(model.Workspace{Name: "intruder", StateLocations: []model.StateLocation{azLoc("intruder", "payments/x/")}})
	resp := h.do(http.MethodPost, "/v1/workspaces:resolve", dev, map[string]any{"locations": []any{
		map[string]string{"backend": "azurerm", "account": "st", "container": "shared", "key": "payments/x/y"}}})
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func tarOf(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for _, e := range entries {
		hdr := e
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			_, _ = tw.Write(bytes.Repeat([]byte("a"), int(hdr.Size)))
		}
	}
	_ = tw.Close()
	var out bytes.Buffer
	zw, _ := zstd.NewWriter(&out)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	return out.Bytes()
}

func TestBundleEndpoints(t *testing.T) {
	h := newHarness(t)
	digest := h.upload(dev, sampleFiles)

	// Announcing the same manifest again finds nothing missing for the caller who
	// uploaded it, and everything missing for anyone else (possession is per
	// principal: TestContentPossessionIsPerPrincipal).
	m := []model.ManifestEntry{
		{Path: "main.tf", Size: int64(len(sampleFiles["main.tf"])), Digest: bundle.ContentDigest([]byte(sampleFiles["main.tf"]))},
		{Path: "env/dev/terragrunt.hcl", Size: int64(len(sampleFiles["env/dev/terragrunt.hcl"])), Digest: bundle.ContentDigest([]byte(sampleFiles["env/dev/terragrunt.hcl"]))},
	}
	var ann struct {
		BundleDigest string `json:"bundle_digest"`
		Missing      []string
	}
	h.json(http.MethodPost, "/v1/bundles", dev, map[string]any{"files": m}, http.StatusOK, &ann)
	if ann.BundleDigest != digest || len(ann.Missing) != 0 {
		t.Errorf("re-announce by the uploader %+v", ann)
	}
	h.json(http.MethodPost, "/v1/bundles", agent, map[string]any{"files": m}, http.StatusOK, &ann)
	if ann.BundleDigest != digest || len(ann.Missing) != 2 {
		t.Errorf("announce by another caller %+v", ann)
	}

	// Content is stored only under content/, never under a workspace prefix.
	keys, _ := h.host.Blobs.List(context.Background(), "", "")
	for _, k := range keys {
		if !strings.HasPrefix(k, "content/") {
			t.Errorf("upload wrote %s", k)
		}
	}

	// Uploads are checked against the caller's own manifest.
	data := []byte("a")
	var small struct {
		BundleDigest string `json:"bundle_digest"`
	}
	h.json(http.MethodPost, "/v1/bundles", dev, map[string]any{"files": []model.ManifestEntry{{Path: "a.tf", Size: 1, Digest: bundle.ContentDigest(data)}}}, http.StatusOK, &small)
	put := func(token, d string, body []byte) (int, string) {
		resp := h.do(http.MethodPut, "/v1/bundles/"+d+"/content", token, body)
		if resp.StatusCode == http.StatusNoContent {
			return resp.StatusCode, ""
		}
		p := h.problem(http.MethodPut, "/v1/bundles/"+d+"/content", token, body)
		rule := ""
		if len(p.Findings) > 0 {
			rule = p.Findings[0].Rule
		}
		return p.Status, string(p.Check) + "/" + rule
	}
	cases := []struct {
		name  string
		token string
		body  []byte
		want  string
	}{
		{"not in manifest", dev, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "b.tf", Mode: 0o644, Size: 1}), "bundle_validation/manifest"},
		{"wrong content", dev, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "a.tf", Mode: 0o644, Size: 2}), "bundle_validation/manifest"},
		{"symlink", dev, tarOf(t, tar.Header{Typeflag: tar.TypeSymlink, Name: "a.tf", Linkname: "/etc/passwd"}), "bundle_validation/symlink"},
		{"executable", dev, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "a.tf", Mode: 0o755, Size: 1}), "bundle_validation/executable"},
		{"escape", dev, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "../a.tf", Mode: 0o644, Size: 1}), "bundle_validation/path_escape"},
		{"not compressed", dev, []byte("plain"), "bundle_validation/format"},
		{"someone else's bundle", agent, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "a.tf", Mode: 0o644, Size: 1}), "not_found/"},
		{"bad digest", dev, nil, "not_found/"},
	}
	for _, tc := range cases {
		d := small.BundleDigest
		if tc.name == "bad digest" {
			d = "ZZZ"
		}
		if status, got := put(tc.token, d, tc.body); got != tc.want {
			t.Errorf("%s: %d %s, want %s", tc.name, status, got, tc.want)
		}
	}
	if status, _ := put(dev, small.BundleDigest, tarOf(t, tar.Header{Typeflag: tar.TypeReg, Name: "a.tf", Mode: 0o644, Size: 1})); status != http.StatusNoContent {
		t.Errorf("valid upload: %d", status)
	}

	for name, body := range map[string]any{
		"empty":      map[string]any{"files": []any{}},
		"binary ext": map[string]any{"files": []model.ManifestEntry{{Path: "a.exe", Size: 1, Digest: bundle.ContentDigest(data)}}},
		"oversize":   map[string]any{"files": []model.ManifestEntry{{Path: "a.tf", Size: 2 << 20, Digest: bundle.ContentDigest(data)}}},
		"long source": map[string]any{"files": []model.ManifestEntry{{Path: "a.tf", Size: 1, Digest: bundle.ContentDigest(data)}},
			"source": map[string]any{"remote": strings.Repeat("x", 600)}},
	} {
		if p := h.problem(http.MethodPost, "/v1/bundles", dev, body); p.Check != "bundle_validation" {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

func TestUnits(t *testing.T) {
	var seenRoot string
	h := newHarness(t, func(_ *config.API, o *Options) {
		o.FindUnits = func(root, scope string, all bool) ([]locate.Unit, error) {
			seenRoot = root
			if _, err := os.Stat(filepath.Join(root, "env", "dev", "terragrunt.hcl")); err != nil || scope != "." || !all {
				return nil, errors.New("bundle not materialised")
			}
			return []locate.Unit{{Dir: "env/dev", Terragrunt: true}, {Dir: "."}}, nil
		}
	})
	digest := h.upload(dev, sampleFiles)
	var out struct{ Units []string }
	h.json(http.MethodGet, "/v1/units?bundle_digest="+digest, dev, nil, http.StatusOK, &out)
	if !slices.Equal(out.Units, []string{".", "env/dev"}) {
		t.Errorf("units %v", out.Units)
	}
	if _, err := os.Stat(seenRoot); !os.IsNotExist(err) {
		t.Error("extracted bundle was not removed")
	}
	if p := h.problem(http.MethodGet, "/v1/units?bundle_digest="+digest, agent, nil); p.Check != "not_found" {
		t.Errorf("another caller: %+v", p)
	}
	if p := h.problem(http.MethodGet, "/v1/units?bundle_digest="+digest, stranger, nil); p.Check != "authorization" {
		t.Errorf("unassigned caller: %+v", p)
	}
	if p := h.problem(http.MethodGet, "/v1/units", dev, nil); p.Status != http.StatusBadRequest {
		t.Errorf("missing parameter: %+v", p)
	}
}
