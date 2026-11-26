package gcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	run "cloud.google.com/go/run/apiv2"
	"cloud.google.com/go/run/apiv2/runpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// RunIDEnv is the environment variable that carries the run ID into a runner
// execution. It is the only override the dispatcher sends.
const RunIDEnv = "SPECPLAN_RUN_ID"

// WorkspacePlaceholder is replaced by the workspace name in the dispatch template.
const WorkspacePlaceholder = "{workspace}"

var (
	workspaceRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$`)
	runIDRE     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// jobRunner is the part of the Run Admin API client the dispatcher uses.
type jobRunner interface {
	RunJob(ctx context.Context, req *runpb.RunJobRequest) (string, error)
}

// Dispatcher is an iface.Dispatcher that starts one execution of the workspace's
// Cloud Run job with the run ID as an environment override.
//
// The API's identity holds roles/run.jobsExecutorWithOverrides on each workspace
// job and nothing else on it (docs/spikes/gcp-job-exec.md). Each job has
// max_retries = 0, so one call is at most one attempt.
type Dispatcher struct {
	jobs jobRunner
	// template is the job's full resource name with WorkspacePlaceholder in it,
	// for example "projects/p/locations/r/jobs/specplan-ws-{workspace}".
	template string
	// retryFor bounds how long a dispatch refused for quota is retried, and
	// sleep waits between attempts (replaced in tests).
	retryFor time.Duration
	sleep    func(context.Context, time.Duration) error

	// The warm runner (warm.go): workspaces whose runs are also offered to
	// their warm instance, the publisher, and where publish failures are
	// logged. offers is nil when no workspace has a warm runner.
	warm           WarmSettings
	offers         offerPublisher
	log            *slog.Logger
	publishTimeout time.Duration
}

// quotaRetryFor is how long Dispatch retries a refusal for quota. Cloud Run
// limits job run requests per minute and region; a burst of runs (the
// conformance suite's 200 concurrent plans with the source-policy corpus) went
// over it, and those runs were rejected before anything ran.
const quotaRetryFor = 90 * time.Second

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// NewDispatcher wraps a Run Admin API jobs client. The caller owns the client.
func NewDispatcher(client *run.JobsClient, template string) (*Dispatcher, error) {
	return newDispatcher(runJobsClient{client}, template)
}

func newDispatcher(jobs jobRunner, template string) (*Dispatcher, error) {
	if !strings.HasPrefix(template, "projects/") || !strings.Contains(template, "/jobs/") ||
		strings.Count(template, WorkspacePlaceholder) != 1 {
		return nil, fmt.Errorf("dispatch template %q must be projects/<p>/locations/<r>/jobs/<name with %s>", template, WorkspacePlaceholder)
	}
	return &Dispatcher{jobs: jobs, template: template, retryFor: quotaRetryFor, sleep: sleepCtx}, nil
}

// JobName returns the job resource name for a workspace.
func (d *Dispatcher) JobName(workspace string) string {
	return strings.Replace(d.template, WorkspacePlaceholder, workspace, 1)
}

// Dispatch implements iface.Dispatcher. An error wraps iface.ErrNotStarted
// only when no execution can have been created (refused).
func (d *Dispatcher) Dispatch(ctx context.Context, workspace, runID string) error {
	if !workspaceRE.MatchString(workspace) {
		return fmt.Errorf("dispatch: %w: invalid workspace name %q", iface.ErrNotStarted, workspace)
	}
	if !runIDRE.MatchString(runID) {
		return fmt.Errorf("dispatch: %w: invalid run ID %q", iface.ErrNotStarted, runID)
	}
	name := d.JobName(workspace)
	// Only the run ID is overridden. Args, task count, and timeout are left as
	// the job defines them.
	req := &runpb.RunJobRequest{
		Name: name,
		Overrides: &runpb.RunJobRequest_Overrides{
			ContainerOverrides: []*runpb.RunJobRequest_Overrides_ContainerOverride{{
				Env: []*runpb.EnvVar{{Name: RunIDEnv, Values: &runpb.EnvVar_Value{Value: runID}}},
			}},
		},
	}
	// A refusal for quota creates no execution, so retrying it can't start the
	// run twice. Any other error is returned at once.
	var waited time.Duration
	wait := 5 * time.Second
	for {
		_, err := d.jobs.RunJob(ctx, req)
		if err == nil {
			// Only now, with the job's execution accepted, is the run offered
			// to a warm instance; the offer never fails the dispatch.
			d.offer(ctx, workspace, runID)
			return nil
		}
		if status.Code(err) != codes.ResourceExhausted || waited+wait > d.retryFor {
			if refused(err) {
				return fmt.Errorf("dispatch %s to %s: %w: %w", runID, name, iface.ErrNotStarted, err)
			}
			return fmt.Errorf("dispatch %s to %s: %w", runID, name, err)
		}
		if serr := d.sleep(ctx, wait); serr != nil {
			// The last answer was a quota refusal, and no attempt follows.
			return fmt.Errorf("dispatch %s to %s: %w: %w (while waiting to retry: %w)", runID, name, iface.ErrNotStarted, err, serr)
		}
		waited += wait
		wait = min(2*wait, 20*time.Second)
	}
}

// refused reports whether a RunJob error means no execution was created. The
// client makes one attempt per call (RunJob has no retry settings), so a
// status is the answer to that one request. These codes refuse the request
// itself: a malformed request, a job that doesn't exist, a missing
// permission, no credential, a failed precondition, or a quota refusal (which
// creates no execution; see Dispatcher). A code the client sets itself before
// sending (for example Unauthenticated when it has no token) means nothing was
// sent. DeadlineExceeded, Unavailable, Unknown, Internal, Aborted, Canceled and
// AlreadyExists do not count: the request may have been carried out.
func refused(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.NotFound, codes.PermissionDenied, codes.Unauthenticated,
		codes.FailedPrecondition, codes.ResourceExhausted, codes.OutOfRange, codes.Unimplemented:
		return true
	}
	return false
}

type runJobsClient struct{ c *run.JobsClient }

// RunJob returns as soon as the service has created the execution; it doesn't
// wait for the execution to finish.
func (r runJobsClient) RunJob(ctx context.Context, req *runpb.RunJobRequest) (string, error) {
	op, err := r.c.RunJob(ctx, req)
	if err != nil {
		return "", err
	}
	if op == nil {
		return "", errors.New("run job: no operation returned")
	}
	return op.Name(), nil
}
