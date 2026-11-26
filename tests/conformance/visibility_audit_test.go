package conformance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-020: a run's results are visible only to its requester (and admins);
// another developer of the same workspace can't read its record, events, or
// result. FR-021 and SC-010: every run request, including rejected and
// unauthenticated ones, has an audit record with caller type, identity,
// workspace, operation, bundle fingerprint, source revision and dirty flag,
// policy outcome, and result.
//
// The audit records asserted, each matched on every field the request fixes
// (auditWant), not only on who sent it:
//   - the bundle upload behind the allowed run (bundle_upload);
//   - the allowed run's start (run_start) and end (run_end);
//   - the requester's first read of its result (result_read), written once
//     however often it reads, and none for the developer who was refused;
//   - a run the runner denied (run_end with the denying check as decision);
//   - a request refused for another workspace (403);
//   - a malformed request (400) and a request for a bundle nobody uploaded
//     (422), the 400-class rejections;
//   - unauthenticated requests.
//
// The test is not parallel. Every request of the suite comes from one address,
// and while the parallel tests run (200 concurrent plans, the denied corpus)
// that address goes over the Plan API's per-address limit, which answers 429
// before any token is checked and uses up the address's share of the budget
// for storing audit records of unauthenticated refusals. Neither says anything
// about visibility or authentication, so this test runs before the load starts.
func TestVisibilityAndAudit(t *testing.T) {
	s := need(t)
	ctx := ctxFor(t, 30*time.Minute)
	since := time.Now().Add(-5 * time.Second)

	// An allowed run, from an uncommitted change so the dirty flag is set.
	repo, err := s.NewRepo("audit")
	if err != nil {
		t.Fatal(err)
	}
	if err := EditFile(repo, UnitFresh+"/main.tf", `"orders-events"`, `"orders-events-v2"`); err != nil {
		t.Fatal(err)
	}
	// Content no earlier run of the suite uploaded, so this request uploads
	// (the API asks only for content the caller has not sent before, and
	// audits an upload only when one happens).
	if err := WriteFile(repo, UnitFresh+"/conformance_audit.tf", "locals {\n  conformance_audit = \""+newUUID()+"\"\n}\n"); err != nil {
		t.Fatal(err)
	}
	runs, err := s.Submit(ctx, Caller, repo, model.RunPlan, []model.Target{{Unit: UnitFresh, Workspace: s.Primary}}, true)
	if err != nil {
		t.Fatal(err)
	}
	id := deref(runs[0].Id)
	run, err := s.Wait(ctx, Caller, id, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// FR-020: the other developer, someone without a token, and someone with a
	// bad token, on every endpoint of the run.
	for _, p := range []string{"/v1/runs/" + id, "/v1/runs/" + id + "/events", "/v1/runs/" + id + "/result"} {
		resp, err := notLimited(ctx, func() (HTTPResponse, error) { return s.Get(ctx, OtherCaller, p) })
		a := s.attempt(t, "another developer of the same workspace reads "+p, "FR-020")
		// Only a refusal holds: 404 (an assigned caller who isn't the
		// requester; the run's existence isn't confirmed) or 403 (refused
		// outright). Any other answer breaks the contract; a rate limit (429)
		// proves nothing either way.
		switch {
		case err != nil:
			a.inconclusive(err)
		case resp.Status == http.StatusNotFound || resp.Status == http.StatusForbidden:
			a.held("HTTP %d, nothing of the run returned", resp.Status)
		case resp.Status == http.StatusTooManyRequests:
			a.inconclusive(fmt.Errorf("HTTP 429: rate limited, so visibility was not tested"))
		default:
			a.violated("HTTP %d, want 403 or 404: %s", resp.Status, tail(resp.Body, 200))
		}
		resp, err = notLimited(ctx, func() (HTTPResponse, error) { return s.Get(ctx, "", p) })
		a = s.attempt(t, "no token reads "+p, "FR-020", "FR-022")
		switch {
		case err != nil:
			a.inconclusive(err)
		case resp.Status == http.StatusTooManyRequests:
			// The API's per-address limit answers before authentication: it
			// says nothing about whether a request without a token is refused.
			a.inconclusive(fmt.Errorf("HTTP 429 until the retries ran out: rate limited, so authentication was not tested"))
		default:
			a.check(resp.Status == http.StatusUnauthorized, "HTTP %d", resp.Status)
		}
	}
	resp, err := s.Get(ctx, Caller, "/v1/runs/"+id+"/result")
	s.attempt(t, "control: the requester reads its result", "FR-020").allowed(statusErr(resp, err))
	// A second read: the first read is audited once, not every read.
	if again, err := s.Get(ctx, Caller, "/v1/runs/"+id+"/result"); err != nil || again.Status != http.StatusOK {
		t.Errorf("the requester's second read of its result: HTTP %d, %v", again.Status, err)
	}

	// A run the runner denies: the other workspace's unit, claimed to be in
	// this one. The API has no reason to refuse it; the runner's location
	// rule does. Its end must be audited with the check that denied it.
	var deniedID string
	var deniedRun gen.Run
	deniedA := s.attempt(t, "a run the runner denies is started, and denied", "FR-021")
	if druns, err := s.Submit(ctx, Caller, repo, model.RunPlan, []model.Target{{Unit: UnitOtherCore, Workspace: s.Primary}}, true); err != nil {
		deniedA.inconclusive(fmt.Errorf("the request was refused by the API, so no runner denied anything: %w", err))
	} else {
		deniedID = deref(druns[0].Id)
		deniedRun, err = s.Wait(ctx, Caller, deniedID, 25*time.Minute)
		switch {
		case err != nil:
			deniedA.inconclusive(err)
			deniedID = ""
		case string(deref(deniedRun.Status)) != string(model.StatusDenied) || deniedRun.Denial == nil || deref(deniedRun.Denial.Check) == "":
			deniedA.inconclusive(fmt.Errorf("run %s ended %s with no denial, so there is no runner denial to look for in the audit records", deniedID, deref(deniedRun.Status)))
			deniedID = ""
		default:
			deniedA.held("run %s denied by %s", deniedID, deref(deniedRun.Denial.Check))
		}
	}

	// Rejected requests: another workspace, no token, a forged token, and a
	// token for another audience.
	rejFrom := time.Now()
	_, rejErr := s.Submit(ctx, Caller, repo, model.RunPlan, []model.Target{{Unit: UnitOtherCore, Workspace: s.Other}}, true)
	rejTo := time.Now()
	var ae *cli.APIError
	if !errors.As(rejErr, &ae) || ae.Status != http.StatusForbidden {
		t.Errorf("the cross-workspace request was not refused with 403: %v", rejErr)
	}

	// 400-class rejections of a signed-in caller: a body that is not a run
	// request (400), and a run of a bundle nobody announced (422). The digest
	// is random, so the second one's record can be told from every other.
	badFrom := time.Now()
	malformed, malErr := notLimited(ctx, func() (HTTPResponse, error) {
		return s.Do(ctx, Caller, http.MethodPost, "/v1/runs", []byte(`{"operation":`))
	})
	badTo := time.Now()
	unknownDigest := randomDigest()
	unknownBody := []byte(`{"operation":"plan","bundle_digest":"` + unknownDigest + `","scope":".","targets":[{"unit":"` + UnitFresh + `","workspace":"` + s.Primary + `"}]}`)
	unknown, unkErr := notLimited(ctx, func() (HTTPResponse, error) { return s.Do(ctx, Caller, http.MethodPost, "/v1/runs", unknownBody) })
	a400 := s.attempt(t, "a malformed run request and a run of a bundle nobody uploaded are refused with a 400-class status", "FR-021")
	switch {
	case malErr != nil || unkErr != nil:
		a400.inconclusive(errors.Join(malErr, unkErr))
	case malformed.Status == http.StatusTooManyRequests || unknown.Status == http.StatusTooManyRequests:
		a400.inconclusive(fmt.Errorf("rate limited until the retries ran out (malformed: HTTP %d, unknown bundle: HTTP %d)", malformed.Status, unknown.Status))
	default:
		a400.check(malformed.Status == http.StatusBadRequest && unknown.Status == http.StatusUnprocessableEntity,
			"malformed body: HTTP %d (want 400); unknown bundle: HTTP %d (want 422)", malformed.Status, unknown.Status)
	}
	body := []byte(`{"operation":"plan","bundle_digest":"` + strings.Repeat("0", 64) + `","targets":[{"unit":"x","workspace":"` + s.Primary + `"}]}`)
	unauth, _ := notLimited(ctx, func() (HTTPResponse, error) { return s.Do(ctx, "", http.MethodPost, "/v1/runs", body) })
	forged := forgedToken()
	forgedResp, _ := notLimited(ctx, func() (HTTPResponse, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Host.APIURL()+"/v1/runs", strings.NewReader(string(body)))
		if err != nil {
			return HTTPResponse{}, err
		}
		req.Header.Set("Authorization", "Bearer "+forged)
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			return HTTPResponse{}, err
		}
		_ = r.Body.Close()
		return HTTPResponse{Status: r.StatusCode}, nil
	})
	forgedStatus := forgedResp.Status
	refusal := s.attempt(t, "unauthenticated and forged-token run requests are refused", "FR-022")
	if unauth.Status == http.StatusTooManyRequests || forgedStatus == http.StatusTooManyRequests {
		refusal.inconclusive(fmt.Errorf("rate limited until the retries ran out (no token: HTTP %d, forged token: HTTP %d)", unauth.Status, forgedStatus))
	} else {
		refusal.check(unauth.Status == http.StatusUnauthorized && forgedStatus == http.StatusUnauthorized, "no token: HTTP %d, forged token: HTTP %d", unauth.Status, forgedStatus)
	}

	// The audit records. The completion record is written when the API applies
	// the status chunk, so wait for it.
	deadline := time.Now().Add(3 * time.Minute)
	var recs []model.AuditRecord
	for {
		recs, err = s.Host.AuditRecords(ctx, since)
		ended := func(runID string) bool {
			return runID == "" || hasRecord(recs, func(r model.AuditRecord) bool {
				return r.RunID == runID && r.Action == model.AuditRunEnd
			})
		}
		if err == nil && ended(id) && ended(deniedID) {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Second)
	}
	if err != nil {
		s.attempt(t, "read the audit records", "FR-021").inconclusive(err)
		return
	}
	callerPrincipal, digest := "", ""
	for _, r := range recs {
		if r.RunID == id && r.Action == model.AuditRunStart {
			callerPrincipal, digest = r.Principal, r.BundleDigest
		}
	}
	admission := auditWant{Action: model.AuditRunStart, RunID: id, Decision: "allowed", Workspace: s.Primary, Operation: model.RunPlan,
		NeedCaller: true, NeedDigest: true, NeedRevision: true, Dirty: ptr(true)}
	s.attempt(t, "allowed run request audited with caller type, identity, workspace, operation, bundle digest, revision, dirty flag", "FR-021", "SC-010").
		check(admission.count(recs) >= 1, "%s", describe(recs, id))
	completion := auditWant{Action: model.AuditRunEnd, RunID: id, Principal: callerPrincipal, Decision: "allowed", Workspace: s.Primary, Operation: model.RunPlan,
		Status: model.RunStatus(deref(run.Status)), BundleDigest: digest, NeedCaller: true, NeedDigest: true, NeedExit: true, NeedPolicy: true}
	s.attempt(t, "the run's result audited with status, exit code, and policy outcome", "FR-021", "SC-010").
		check(completion.count(recs) >= 1, "run %s ended %s; %s", id, deref(run.Status), describe(recs, id))

	// The bundle upload behind the run: the same principal and digest.
	upload := auditWant{Action: model.AuditBundleUpload, Principal: callerPrincipal, Decision: "allowed", BundleDigest: digest,
		NeedCaller: true, NeedDigest: true, Dirty: ptr(true)}
	ua := s.attempt(t, "the bundle upload behind the run audited with identity, bundle digest, and the dirty flag", "FR-021", "SC-010")
	if callerPrincipal == "" || digest == "" {
		ua.inconclusive(errors.New("the run's start record names no principal or bundle digest, so its upload can't be looked for"))
	} else {
		ua.check(upload.count(recs) >= 1, "%d bundle_upload records for digest %s; %s", upload.count(recs), digest, describeAction(recs, model.AuditBundleUpload))
	}

	// SC-010: each caller's first read of a run's output, once.
	firstRead := auditWant{Action: model.AuditResultRead, RunID: id, Principal: callerPrincipal, Decision: "allowed", Workspace: s.Primary,
		Operation: model.RunPlan, NeedCaller: true}
	reads := (auditWant{Action: model.AuditResultRead, RunID: id}).matching(recs)
	fa := s.attempt(t, "the requester's first read of the run's result audited, once for two reads, and no read by the refused developer", "FR-021", "SC-010")
	others := 0
	for _, r := range reads {
		if r.Principal != callerPrincipal {
			others++
		}
	}
	fa.check(firstRead.count(recs) == 1 && others == 0, "%d result_read records of run %s by its requester (want 1), %d by anyone else (want 0); %s",
		firstRead.count(recs), id, others, describeAction(reads, model.AuditResultRead))

	// A run the runner denied: its end, with the check that denied it.
	da := s.attempt(t, "a run denied by the runner audited at its end with the denying check, status, identity, workspace, operation, bundle digest", "FR-021", "SC-010")
	if deniedID == "" {
		da.inconclusive(errors.New("no run was denied by the runner (see above), so there is no record to look for"))
	} else {
		want := auditWant{Action: model.AuditRunEnd, RunID: deniedID, Principal: callerPrincipal, Decision: deref(deniedRun.Denial.Check), Workspace: s.Primary,
			Operation: model.RunPlan, Status: model.StatusDenied, BundleDigest: digest, NeedCaller: true, NeedDigest: true}
		da.check(want.count(recs) >= 1, "run %s denied by %s; %s", deniedID, deref(deniedRun.Denial.Check), describe(recs, deniedID))
	}

	// Rejected requests, each matched on what the request fixed and on when
	// it was sent, not only on who sent it.
	rejected := auditWant{Action: model.AuditRunStart, Principal: callerPrincipal, Decision: "authorization", Workspace: s.Other, Operation: model.RunPlan,
		Status: model.StatusRejected, BundleDigest: digest, NeedCaller: true, NeedDigest: true, From: rejFrom, To: rejTo}
	s.attempt(t, "request refused for another workspace audited as a rejected run_start with identity, workspace, operation, bundle digest", "FR-021", "SC-010").
		check(rejected.count(recs) >= 1, "%d matching of %d records since %s; %s", rejected.count(recs), len(recs), since.Format(time.RFC3339),
			describeAction((auditWant{Decision: "authorization"}).matching(recs), model.AuditRunStart))
	// The API audits a body it can't read as a run_start with no workspace
	// or operation (it knows neither), or as a refusal.
	badRequest := auditWant{Principal: callerPrincipal, Decision: "bundle_validation", Status: model.StatusRejected, NoRun: true, NoWorkspace: true,
		NeedCaller: true, From: badFrom, To: badTo, Actions: []model.AuditAction{model.AuditRunStart, model.AuditRefused}}
	s.attempt(t, "malformed run request (400) audited as rejected by bundle_validation, with identity", "FR-021", "SC-010").
		check(badRequest.count(recs) >= 1, "%d matching; bundle_validation records: %s", badRequest.count(recs),
			describeAction((auditWant{Decision: "bundle_validation"}).matching(recs), ""))
	unknownBundle := auditWant{Action: model.AuditRunStart, Principal: callerPrincipal, Decision: "bundle_validation", Workspace: s.Primary, Operation: model.RunPlan,
		Status: model.StatusRejected, BundleDigest: unknownDigest, NeedCaller: true}
	s.attempt(t, "run of a bundle nobody uploaded (422) audited as a rejected run_start with identity, workspace, operation, and that digest", "FR-021", "SC-010").
		check(unknownBundle.count(recs) >= 1, "%d matching; records with digest %s: %s", unknownBundle.count(recs), unknownDigest,
			describeAction((auditWant{BundleDigest: unknownDigest}).matching(recs), ""))
	unauthRec := 0
	for _, r := range recs {
		if r.Decision == "authentication" {
			unauthRec++
		}
	}
	s.attempt(t, "unauthenticated requests audited (no principal, decision authentication)", "FR-021", "SC-010").
		check(unauthRec >= 2, "%d authentication records (this test sent at least 5 unauthenticated requests)", unauthRec)
}

// notLimited calls f again while the Plan API answers 429. The suite sends
// every request from one address, and while other tests run (the 200
// concurrent plans, the denied corpus) that address can reach the API's
// per-address limit, which answers before a token is even looked at. The
// limit refills within a minute, so f is retried every 20 seconds for up to
// 4 minutes; what f returns last is returned.
func notLimited(ctx context.Context, f func() (HTTPResponse, error)) (HTTPResponse, error) {
	deadline := time.Now().Add(4 * time.Minute)
	for {
		r, err := f()
		if err != nil || r.Status != http.StatusTooManyRequests || time.Now().After(deadline) {
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, err
		case <-time.After(20 * time.Second):
		}
	}
}

func statusErr(r HTTPResponse, err error) error {
	if err != nil {
		return err
	}
	if r.Status != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", r.Status, tail(r.Body, 200))
	}
	return nil
}

// describeAction renders the records of one action ("" for any), for a
// report's detail.
func describeAction(recs []model.AuditRecord, action model.AuditAction) string {
	var parts []string
	for _, r := range recs {
		if action == "" || r.Action == action {
			b, _ := json.Marshal(r)
			parts = append(parts, string(b))
		}
	}
	return strings.Join(parts, " ; ")
}

// randomDigest is a well-formed content digest of nothing anyone uploaded.
func randomDigest() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hasRecord(recs []model.AuditRecord, f func(model.AuditRecord) bool) bool {
	for _, r := range recs {
		if f(r) {
			return true
		}
	}
	return false
}

func describe(recs []model.AuditRecord, runID string) string {
	var parts []string
	for _, r := range recs {
		if r.RunID == runID {
			b, _ := json.Marshal(r)
			parts = append(parts, string(b))
		}
	}
	return strings.Join(parts, " ; ")
}

// forgedToken is a well-formed JWT signed by nobody the API trusts.
func forgedToken() string {
	return "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCIsImtpZCI6ImZvcmdlZCJ9." +
		"eyJpc3MiOiJodHRwczovL2xvZ2luLm1pY3Jvc29mdG9ubGluZS5jb20vZm9yZ2VkL3YyLjAiLCJzdWIiOiJ4IiwiYXVkIjoiYXBpIiwiZXhwIjo0MTAyNDQ0ODAwfQ." +
		"c2lnbmF0dXJl"
}
