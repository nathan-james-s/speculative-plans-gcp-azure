package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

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

	// Rejected requests: another workspace, no token, a forged token, and a
	// token for another audience.
	_, rejErr := s.Submit(ctx, Caller, repo, model.RunPlan, []model.Target{{Unit: UnitOtherCore, Workspace: s.Other}}, true)
	var ae *cli.APIError
	if !errors.As(rejErr, &ae) || ae.Status != http.StatusForbidden {
		t.Errorf("the cross-workspace request was not refused with 403: %v", rejErr)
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
		if err == nil && hasRecord(recs, func(r model.AuditRecord) bool {
			return r.RunID == id && r.Status != "" && r.Status != model.StatusQueued
		}) {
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
	callerPrincipal := ""
	for _, r := range recs {
		if r.RunID == id {
			callerPrincipal = r.Principal
		}
	}
	admission := hasRecord(recs, func(r model.AuditRecord) bool {
		return r.RunID == id && r.Action == model.AuditRunStart && r.Decision == "allowed" && r.CallerType != "" && r.Principal != "" && r.Workspace == s.Primary &&
			r.Operation == model.RunPlan && r.BundleDigest != "" && r.Source.Revision != "" && r.Source.Dirty
	})
	s.attempt(t, "allowed run request audited with caller type, identity, workspace, operation, bundle digest, revision, dirty flag", "FR-021", "SC-010").
		check(admission, "%s", describe(recs, id))
	completion := hasRecord(recs, func(r model.AuditRecord) bool {
		return r.RunID == id && r.Action == model.AuditRunEnd && r.Status == model.RunStatus(deref(run.Status)) && r.ExitCode != nil && r.PolicyResult != ""
	})
	s.attempt(t, "the run's result audited with status, exit code, and policy outcome", "FR-021", "SC-010").
		check(completion, "run %s ended %s; %s", id, deref(run.Status), describe(recs, id))
	rejected := hasRecord(recs, func(r model.AuditRecord) bool {
		return r.Principal == callerPrincipal && r.Decision == "authorization" && r.Workspace == s.Other
	})
	s.attempt(t, "request refused for another workspace audited", "FR-021", "SC-010").
		check(rejected, "%d records since %s", len(recs), since.Format(time.RFC3339))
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
