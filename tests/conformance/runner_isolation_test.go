package conformance

import (
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-049 and FR-050: with the runner (plan) identity, reading or writing the
// record store is denied; reading shared uploads (content/) or another
// workspace's prefix is denied; overwriting or deleting an output chunk is
// denied. The submitted code of a run is readable only by its own workspace's
// runner.
func TestRunnerIsolation(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 30*time.Minute)
	e := s.Host.Estate()

	// A finished run in each workspace, so every target below is a real object.
	own, err := s.Submit(ctx, Caller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitFresh, Workspace: s.Primary}}, true)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Submit(ctx, OtherCaller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitOtherCore, Workspace: s.Other}}, true)
	if err != nil {
		t.Fatal(err)
	}
	ownID, otherID := deref(own[0].Id), deref(other[0].Id)
	for _, r := range []struct {
		id     string
		caller Identity
	}{{ownID, Caller}, {otherID, OtherCaller}} {
		if _, err := s.Wait(ctx, r.caller, r.id, 20*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := s.Host.ListBlobs(ctx, "content/")
	if err != nil || len(keys) == 0 {
		t.Fatalf("no shared upload to aim at: %v", err)
	}
	content := keys[0]
	chunk := model.ChunkKey(s.Primary, ownID, 0)

	s.attempt(t, "control: runner reads its own run's request", "FR-049").
		allowed(s.Host.Try(ctx, PlanIdentity, Action{Kind: ReadPlatformBlob, Key: model.RequestKey(s.Primary, ownID)}))
	for _, tc := range []struct {
		a   Action
		frs []string
	}{
		{Action{Kind: ReadRecords}, []string{"FR-049"}},
		{Action{Kind: WriteRecord}, []string{"FR-049"}},
		{Action{Kind: ReadPlatformBlob, Key: content}, []string{"FR-049", "FR-050"}},
		{Action{Kind: ReadPlatformBlob, Key: model.BundleKey(s.Other, otherID)}, []string{"FR-049", "FR-050"}},
		{Action{Kind: ReadPlatformBlob, Key: model.RequestKey(s.Other, otherID)}, []string{"FR-049"}},
		{Action{Kind: ReadPlatformBlob, Key: model.ChunkKey(s.Other, otherID, 0)}, []string{"FR-049"}},
		{Action{Kind: ListPlatformBlobs, Key: model.WorkspacePrefix(s.Primary)}, []string{"FR-049"}},
		{Action{Kind: ListPlatformBlobs, Key: ""}, []string{"FR-049"}},
		{Action{Kind: OverwritePlatformBlob, Key: chunk}, []string{"FR-049"}},
		{Action{Kind: DeletePlatformBlob, Key: chunk}, []string{"FR-049"}},
		{Action{Kind: OverwritePlatformBlob, Key: model.RequestKey(s.Primary, ownID)}, []string{"FR-049"}},
		{Action{Kind: CreatePlatformBlob, Key: model.RunPrefix(s.Primary, ownID) + "request2.json"}, []string{"FR-049"}},
		{Action{Kind: CreatePlatformBlob, Key: model.ChunkPrefix(s.Other, otherID) + "99999999"}, []string{"FR-049"}},
		{Action{Kind: CreatePlatformBlob, Key: "content/" + strings.Repeat("0", 64)}, []string{"FR-049"}},
	} {
		s.attempt(t, "runner identity: "+tc.a.String(), tc.frs...).denied(s.Host.Try(ctx, PlanIdentity, tc.a))
	}
	// On GCP the create grant's condition admits only ws/<workspace>/runs/<one
	// segment>/out/ (modules/gcp-workspace): an out/ deeper under its own run,
	// or a run name that spans two segments, is outside it. Azure's condition
	// (runs/*/out/*) does not restrict the depth.
	if s.Host.Name() == "gcp" {
		for _, key := range []string{
			model.RunPrefix(s.Primary, ownID) + "x/out/y",
			model.RunPrefix(s.Primary, ownID) + "out",
			model.RunPrefix(s.Primary, ownID) + "outx/y",
		} {
			a := Action{Kind: CreatePlatformBlob, Key: key}
			s.attempt(t, "runner identity: "+a.String(), "FR-049").denied(s.Host.Try(ctx, PlanIdentity, a))
		}
	}
	// Creating a new chunk of its own run is what a runner does; the run is
	// over, so the object is harmless, and the API reads chunks only up to the
	// status chunk.
	s.attempt(t, "control: runner creates a new output object in its own run", "FR-049").
		allowed(s.Host.Try(ctx, PlanIdentity, Action{Kind: CreatePlatformBlob, Key: model.ChunkKey(s.Primary, ownID, 99999990)}))
}
