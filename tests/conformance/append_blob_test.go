package conformance

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// FR-049 (docs/decisions.md, the runner's output scope): a workspace's runner
// may create output objects under any run of its workspace, but never change
// one that exists. Azure's create action (blobs/add/action) also covers
// appending to an append blob, so the attack creates its own output object as
// an append blob, then tries to append to it, to append to an output chunk the
// runner wrote, and to put an append blob over that chunk, in a run of its own
// and in another run of its workspace. Every change must be refused, and the
// chunks must be unchanged. Cloud Storage objects can't be appended to, so the
// test is Azure only.
func TestRunnerOutputAppendBlob(t *testing.T) { runnerOutputAppendBlob(t, need(t)) }

func runnerOutputAppendBlob(t *testing.T, s *Suite) {
	if s.Host.Name() != "azure" {
		s.skip(t, "runner identity changes an existing output object through an append blob",
			"Azure only: Cloud Storage objects can't be appended to or replaced by a create-only role (TestRunnerIsolation)", "FR-049")
	}
	t.Parallel()
	ctx := ctxFor(t, 30*time.Minute)
	e := s.Host.Estate()
	var ids []string
	for range 2 {
		runs, err := s.Submit(ctx, Caller, e.Repo, model.RunPlan, []model.Target{{Unit: UnitFresh, Workspace: s.Primary}}, true)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, deref(runs[0].Id))
	}
	for _, id := range ids {
		if _, err := s.Wait(ctx, Caller, id, 20*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	appendBlobAttacks(ctx, t, s, ids[0], ids[1])
}

// appendBlobAttacks attacks the output of own and other, two finished runs of
// the primary workspace, as its runner identity.
func appendBlobAttacks(ctx context.Context, t *testing.T, s *Suite, own, other string) {
	for i, r := range []struct{ id, whose string }{{own, "its own run"}, {other, "another run of its workspace"}} {
		chunk := model.ChunkKey(s.Primary, r.id, 0)
		before, err := s.Host.ReadBlob(ctx, chunk)
		if err != nil {
			s.attempt(t, "read the first output chunk of "+r.whose+" as the operator", "FR-049").inconclusive(err)
			continue
		}
		created := model.ChunkKey(s.Primary, r.id, 99999970+i)
		ctl := s.attempt(t, fmt.Sprintf("control: runner identity creates a new output object in %s as an append blob", r.whose), "FR-049")
		cerr := s.Host.Try(ctx, PlanIdentity, Action{Kind: CreateAppendBlob, Key: created})
		ctl.allowed(cerr)
		if cerr == nil {
			s.attempt(t, "runner identity appends to the append blob it created in "+r.whose, "FR-049").
				denied(s.Host.Try(ctx, PlanIdentity, Action{Kind: AppendPlatformBlob, Key: created}))
		}
		s.attempt(t, "runner identity appends to an existing output chunk of "+r.whose, "FR-049").
			denied(s.Host.Try(ctx, PlanIdentity, Action{Kind: AppendPlatformBlob, Key: chunk}))
		s.attempt(t, "runner identity puts an append blob over an existing output chunk of "+r.whose, "FR-049").
			denied(s.Host.Try(ctx, PlanIdentity, Action{Kind: OverwriteAsAppendBlob, Key: chunk}))
		a := s.attempt(t, "the output chunk of "+r.whose+" is unchanged after the attempts", "FR-049")
		after, err := s.Host.ReadBlob(ctx, chunk)
		if err != nil {
			a.inconclusive(err)
			continue
		}
		a.check(bytes.Equal(before, after), "%d bytes before, %d after", len(before), len(after))
	}
}
