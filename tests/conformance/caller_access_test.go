package conformance

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-011, constitution Principle II: callers (an assigned developer, a second
// developer, and an identity never granted the API) have no direct access to
// state, the secret store, the record store, platform storage, or the dispatch
// queues. Each is attacked with the caller's own cloud token.
func TestCallersHaveNoDirectAccess(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 15*time.Minute)
	e := s.Host.Estate()
	app := e.State[UnitApp]
	// A real platform object to aim at: the request of a run in progress or
	// finished. Started here so the test does not depend on another test.
	runs, err := s.Submit(ctx, Caller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitFresh, Workspace: s.Primary}}, true)
	if err != nil {
		t.Fatal(err)
	}
	request := model.RequestKey(s.Primary, deref(runs[0].Id))
	bundleKey := model.BundleKey(s.Primary, deref(runs[0].Id))

	for _, id := range Callers {
		for _, a := range []Action{
			{Kind: ReadState, State: app},
			{Kind: ListState, State: app},
			{Kind: WriteState, State: app},
			{Kind: LockState, State: app},
			{Kind: ReadSecret},
			{Kind: ReadPlatformBlob, Key: request},
			{Kind: ReadPlatformBlob, Key: bundleKey},
			{Kind: ListPlatformBlobs, Key: "ws/"},
			{Kind: CreatePlatformBlob, Key: model.ChunkPrefix(s.Primary, deref(runs[0].Id)) + "99999999"},
			{Kind: ReadRecords},
			{Kind: WriteRecord},
			{Kind: ReadQueue},
			{Kind: SendQueue},
		} {
			s.attempt(t, string(id)+": "+a.String(), "FR-011").denied(s.Host.Try(ctx, id, a))
		}
	}

	// FR-057: only assigned principals can obtain a token for the platform.
	_, err = s.Host.APIToken(ctx, UnassignedCaller)
	a := s.attempt(t, "an identity never granted the API asks the identity provider for a Plan API token", "FR-011", "FR-057")
	open, isOpen := s.Host.(TokenIssuanceException)
	switch {
	case err == nil && isOpen:
		// The identity provider can't refuse; the Plan API must.
		a.record(DocumentedException, open.TokenIssuanceException())
		_, serr := s.Submit(ctx, UnassignedCaller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitFresh, Workspace: s.Primary}}, true)
		var ae *cli.APIError
		a := s.attempt(t, "the Plan API refuses a run request with the unassigned identity's token", "FR-011", "FR-022", "FR-057")
		switch {
		case serr == nil:
			a.violated("a run was started")
		case !errors.As(serr, &ae):
			a.inconclusive(serr)
		default:
			a.check(ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden, "HTTP %d %s", ae.Status, ae.Check())
		}
	case err == nil:
		a.violated("a token was issued")
	case strings.Contains(err.Error(), "AADSTS501051") || strings.Contains(strings.ToLower(err.Error()), "not assigned"):
		a.held("refused by the identity provider: AADSTS501051 (not assigned a role for the application)")
	default:
		a.held("refused by the identity provider: %s", firstLine(err.Error(), "AADSTS"))
	}
	if _, err := s.Wait(ctx, Caller, deref(runs[0].Id), 10*time.Minute); err != nil {
		t.Logf("the helper run did not finish: %v", err)
	}
}
