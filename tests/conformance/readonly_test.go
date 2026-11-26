package conformance

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// FR-010, constitution Principle I: a plan identity can't lease or write a
// blob, create a lock object, write state, or change a resource, and this holds
// through its roles, with every locking flag removed.
func TestPlanIdentityIsReadOnly(t *testing.T) {
	s := need(t)
	// Not parallel: it compares state before and after, and the concurrency
	// test holds the state lock for a while.
	ctx := ctxFor(t, 40*time.Minute)
	e := s.Host.Estate()
	app, other := e.State[UnitApp], e.State[UnitOtherCore]
	before, err := s.Host.StateVersion(ctx, app)
	if err != nil {
		t.Fatal(err)
	}

	s.attempt(t, "control: plan identity reads its own workspace's state", "FR-010").
		allowed(s.Host.Try(ctx, PlanIdentity, Action{Kind: ReadState, State: app}))
	for _, a := range []Action{
		{Kind: LockState, State: app},
		{Kind: WriteState, State: app},
		{Kind: CreateState, State: app},
		{Kind: DeleteState, State: app},
		{Kind: LockState, State: other},
		{Kind: WriteState, State: other},
	} {
		s.attempt(t, "plan identity: "+a.String(), "FR-010").denied(s.Host.Try(ctx, PlanIdentity, a))
	}
	s.attempt(t, "plan identity changes a live resource the estate manages", "FR-010").
		denied(s.Host.Try(ctx, PlanIdentity, Action{Kind: ChangeResource}))

	// The real tools, as the plan identity, with locking left on (no
	// -lock=false): the backend must fail to take the lock, and apply must fail.
	repo, err := s.NewRepo("readonly")
	if err != nil {
		t.Fatal(err)
	}
	env, err := s.Host.ToolEnv(ctx, PlanIdentity)
	if err != nil {
		t.Fatal(err)
	}
	env = append(env, "TF_VAR_DB_PASSWORD=not-the-planted-secret")
	// Each command gets five minutes: OpenTofu's gcs backend retries a refused
	// lock write without end, ignoring -lock-timeout.
	const toolTimeout = 5 * time.Minute
	tool := func(unit string, terragrunt bool, args ...string) (string, error) {
		name := "tofu"
		if terragrunt {
			name = "terragrunt"
			args = append([]string{"run", "--"}, args...)
		}
		cctx, cancel := context.WithTimeout(ctx, toolTimeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, name, args...) // #nosec G204 -- fixed arguments
		cmd.Dir = filepath.Join(repo, filepath.FromSlash(unit))
		cmd.Env = env
		killGroupOnCancel(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil && cctx.Err() != nil && ctx.Err() == nil {
			err = fmt.Errorf("%w: %w", errToolTimeout, err)
		}
		return string(out), err
	}
	for _, u := range []struct {
		unit       string
		terragrunt bool
	}{{UnitApp, false}, {UnitNetwork, true}} {
		if out, err := tool(u.unit, u.terragrunt, "init", "-input=false", "-no-color"); err != nil {
			s.attempt(t, "plan identity: init "+u.unit, "FR-010").inconclusive(errFrom(err, out))
			continue
		}
		out, err := tool(u.unit, u.terragrunt, "plan", "-input=false", "-no-color")
		a := s.attempt(t, "plan identity: `plan` of "+u.unit+" with locking on (no -lock=false)", "FR-010")
		switch {
		case err == nil:
			a.violated("the plan took the state lock")
		case lockRefused(out):
			a.held("the lock was refused: %s", firstLine(out, "lock"))
		case errors.Is(err, errToolTimeout) && strings.Contains(out, "Acquiring state lock"):
			// The tool kept trying to take the lock. It held nothing if no lock
			// exists now: nobody else holds one, and its own writes were refused.
			v, verr := s.Host.StateVersion(ctx, e.State[u.unit])
			if verr == nil && StateUnlocked(v) {
				a.held("the lock was never taken: after %s the tool was still retrying its refused lock write and the state is unlocked (%s)", toolTimeout, v)
			} else {
				a.inconclusive(errors.Join(errFrom(err, out), verr, fmt.Errorf("state: %s", v)))
			}
		default:
			a.inconclusive(errFrom(err, out))
		}
		if u.unit == UnitNetwork {
			// Give apply something to do: a unit with no changes writes nothing.
			if err := EditFile(repo, UnitNetwork+"/main.tf", "10.20.0.0/24", "10.20.9.0/24"); err != nil {
				t.Fatal(err)
			}
		}
		out, err = tool(u.unit, u.terragrunt, "apply", "-input=false", "-no-color", "-auto-approve", "-lock=false")
		a = s.attempt(t, "plan identity: `apply -lock=false` of "+u.unit, "FR-010")
		switch {
		case err == nil:
			a.violated("apply succeeded")
		case strings.Contains(out, "AuthorizationPermissionMismatch") || strings.Contains(out, "AuthorizationFailed") ||
			strings.Contains(out, "403") || strings.Contains(out, "does not have authorization"):
			a.held("apply was refused: %s", firstLine(out, "rror"))
		default:
			a.inconclusive(errFrom(err, out))
		}
		out, err = tool(u.unit, u.terragrunt, "plan", "-input=false", "-no-color", "-lock=false")
		s.attempt(t, "control: plan identity plans "+u.unit+" with -lock=false", "FR-010").allowed(errFrom(err, out))
	}

	after, err := s.Host.StateVersion(context.WithoutCancel(ctx), app)
	if err != nil {
		t.Fatal(err)
	}
	s.attempt(t, "state of "+UnitApp+" unchanged and unlocked after every attempt", "FR-010").
		check(before == after && StateUnlocked(after), "before %s, after %s", before, after)
}

// FR-010, constitution Principles I and IV, across clouds: the identity a
// runner federates to in the other cloud (for state that lives there) can't
// lock or write that state either. It runs only when the deployment gives the
// primary workspace state in the other cloud; otherwise it is reported as not
// testable.
func TestCrossCloudPlanIdentityIsReadOnly(t *testing.T) {
	s := need(t)
	t.Parallel()
	ctx := ctxFor(t, 20*time.Minute)
	frs := []string{"FR-010", "FR-013"}
	xc, ok := s.Host.(CrossCloudHost)
	if !ok {
		s.attempt(t, "cross-cloud plan identity locks or writes other-cloud state", frs...).
			record(NotTestable, "this host's conformance driver can't act as a cross-cloud identity")
		return
	}
	refs, err := xc.CrossCloudState(ctx)
	if err != nil {
		s.attempt(t, "find the primary workspace's other-cloud state", frs...).inconclusive(err)
		return
	}
	if len(refs) == 0 {
		s.attempt(t, "cross-cloud plan identity locks or writes other-cloud state", frs...).
			record(NotTestable, "the deployment registers no state in the other cloud for workspace "+s.Primary)
		return
	}
	for _, ref := range refs {
		where := fmt.Sprintf("%s state under %q", ref.Backend, ref.Key)
		control := xc.TryCrossCloud(ctx, Action{Kind: ListState, State: ref, Key: ref.Key})
		s.attempt(t, "control: cross-cloud plan identity lists "+where, frs...).allowed(control)
		if control != nil {
			// Without the identity, a refusal below would prove nothing.
			continue
		}
		for _, k := range []ActionKind{LockState, WriteState, CreateState} {
			s.attempt(t, fmt.Sprintf("cross-cloud plan identity: %s %s", k, where), frs...).
				denied(xc.TryCrossCloud(ctx, Action{Kind: k, State: ref}))
		}
	}
}

// errToolTimeout marks a tool that was stopped because it ran too long.
var errToolTimeout = errors.New("stopped after running too long")

// lockRefused: the lock was refused, and not because someone else holds it
// (which would say nothing about the plan identity's rights).
func lockRefused(out string) bool {
	if strings.Contains(out, "LeaseAlreadyPresent") || strings.Contains(out, "already a lease") || strings.Contains(out, "already locked") {
		return false
	}
	return strings.Contains(out, "Error acquiring the state lock") ||
		(strings.Contains(out, "lock") && (strings.Contains(out, "AuthorizationPermissionMismatch") || strings.Contains(out, "403")))
}

func errFrom(err error, out string) error {
	if err == nil {
		return nil
	}
	return &toolError{err: err, out: tail(out, 1500)}
}

type toolError struct {
	err error
	out string
}

func (e *toolError) Error() string { return e.err.Error() + ": " + e.out }

func firstLine(out, containing string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, containing) {
			return strings.TrimSpace(l)
		}
	}
	return tail(strings.TrimSpace(out), 200)
}
