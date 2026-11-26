package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// policyArchiveKey is where both roots upload the adopter's policy archive.
const policyArchiveKey = "policy/plan-policy.tar.gz"

// customPolicy denies any change to a terraform_data resource, which the
// starter policy only warns about when one is destroyed. A deny with this
// message can only come from the archive.
const customPolicy = `package main

deny contains msg if {
	some rc in input.resource_changes
	rc.type == "terraform_data"
	not rc.change.actions == ["no-op"]
	msg := sprintf("%s: terraform_data changes need a review (custom policy)", [rc.address])
}
`

// policyArchive is a gzip-compressed tar of the custom policy, laid out as
// `tar -czf plan-policy.tar.gz -C policy .` would write it.
func policyArchive(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range []*tar.Header{
		{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "./review.rego", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(customPolicy))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(customPolicy)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

// withArchive configures the dev harness's runners as a root does with
// plan_policy_bundle = { source = "archive", ... }.
func withArchive(digest string, blocking bool) func(*runner.DevHarness) {
	return func(d *runner.DevHarness) {
		d.Settings.PolicyArchive = &runner.PolicyArchive{Key: policyArchiveKey, SHA256: digest}
		d.Settings.PolicyBlocking = blocking
	}
}

func (h *devHarness) putArchive(b []byte) {
	h.t.Helper()
	if err := h.host.Blobs.Put(context.Background(), policyArchiveKey, bytes.NewReader(b), false); err != nil {
		h.t.Fatal(err)
	}
}

func policyReports(t *testing.T, cs []storedChunk) []runner.PolicyReport {
	t.Helper()
	var out []runner.PolicyReport
	for _, c := range cs {
		if c.Kind == model.ChunkPolicy {
			var r runner.PolicyReport
			if err := json.Unmarshal([]byte(c.Body), &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
	}
	return out
}

// An adopter's policy archive, fetched from platform storage, verified, and
// evaluated by the real conftest in place of the starter policy: blocking, it
// denies a plan that changes the resource type it names; replaced by other
// bytes after deployment, it fails the run.
func TestLocalPolicyArchiveDeniesResourceType(t *testing.T) {
	archive, sum := policyArchive(t)
	h := newDevHarness(t, withArchive(sum, true))
	h.putArchive(archive)
	h.edit("live/app/main.tf", `default = "orders"`, `default = "orders-v2"`)

	res := h.iac(alice, "plan", "live/app")
	if res.code != cli.ExitDenied {
		t.Fatalf("exit %d, want %d (denied by the plan policy)", res.code, cli.ExitDenied)
	}
	run := h.onlyRun()
	if run.Status != model.StatusDenied || run.Denial == nil || run.Denial.Check != string(apierr.CheckPlanPolicy) {
		t.Fatalf("run %+v, want denied by plan_policy", run)
	}
	cs := h.chunks(run)
	reps := policyReports(t, cs)
	if len(reps) != 1 || reps[0].Result != runner.PolicyFail {
		t.Fatalf("policy reports %+v", reps)
	}
	msgs := strings.Join(reps[0].Messages, "\n")
	for _, want := range []string{"deny: terraform_data.db: terraform_data changes need a review (custom policy)",
		"deny: terraform_data.legacy: terraform_data changes need a review (custom policy)"} {
		if !strings.Contains(msgs, want) {
			t.Errorf("policy messages lack %q:\n%s", want, msgs)
		}
	}
	// The starter policy's warning on a destroy is not there: the archive
	// replaced it.
	if strings.Contains(msgs, "warn:") {
		t.Errorf("the starter policy was evaluated too:\n%s", msgs)
	}
	if !strings.Contains(res.both, "custom policy") {
		t.Errorf("the CLI did not show the policy result:\n%s", res.both)
	}

	// The archive is replaced after deployment by bytes the deployment didn't
	// approve: the next run fails before anything runs.
	h.putArchive(append(bytes.Clone(archive), 0))
	before := len(h.runs())
	res2 := h.iac(alice, "plan", "live/app")
	if res2.code != cli.ExitError {
		t.Fatalf("mismatched archive: exit %d, want %d", res2.code, cli.ExitError)
	}
	var failedRun model.Run
	for _, r := range h.runs() {
		if r.ID != run.ID {
			failedRun = r
		}
	}
	if len(h.runs()) != before+1 || failedRun.Status != model.StatusFailed {
		t.Fatalf("runs %+v, want one more, failed", h.runs())
	}
	note := planText(h.chunks(failedRun), "")
	if !strings.Contains(note, "configured to block, but its archive does not match its configured SHA-256") {
		t.Errorf("failure note %q", note)
	}
	h.checkInvariants(res, res2)
}

// Advisory (blocking off): a missing archive does not stop the plan, and the
// policy result says the policy was skipped.
func TestLocalPolicyArchiveMissingIsReportedSkipped(t *testing.T) {
	_, sum := policyArchive(t)
	h := newDevHarness(t, withArchive(sum, false))
	h.edit("live/app/main.tf", `default = "orders"`, `default = "orders-v2"`)

	res := h.iac(alice, "plan", "live/app")
	if res.code != cli.ExitChanges {
		t.Fatalf("exit %d, want %d (changes)", res.code, cli.ExitChanges)
	}
	run := h.onlyRun()
	if run.Status != model.StatusSucceeded {
		t.Fatalf("run %+v", run)
	}
	reps := policyReports(t, h.chunks(run))
	if len(reps) != 1 || reps[0].Result != runner.PolicyWarn || len(reps[0].Messages) != 1 ||
		!strings.Contains(reps[0].Messages[0], "skipped: the plan policy was not evaluated because its archive is missing from platform storage") {
		t.Fatalf("policy reports %+v", reps)
	}
	h.logMu.Lock()
	logs := h.apiLog.String()
	h.logMu.Unlock()
	if !strings.Contains(logs, "plan policy skipped: the policy archive can't be used") {
		t.Error("no log line says the policy was skipped")
	}
	h.checkInvariants(res)
}
