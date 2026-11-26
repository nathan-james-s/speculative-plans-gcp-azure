package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// The Azure host's warm offer source. A workspace's warm instance is a
// Container App with one replica, under the workspace's identity, in its job's
// environment (modules/azure-workspace, warm.tf). It learns of a run the way a
// job execution does, from the workspace's dispatch queue: it polls the queue
// and holds a message (receives it hidden for 30 s, azure.QueueReceiver.Hold).
// The offer carries the message's delete as its acknowledgement, which the
// instance calls only once the run is claimed (runner.WarmWait). A message
// whose claim fails, or whose instance stops before claiming, is not deleted:
// it comes back when the hold ends, and the job runs it. A message that comes
// back after its run was claimed (the delete failed) finds the claim taken.
// The job's scaler sees the same message; a job execution that finds the queue
// empty exits 0, and one that gets the message first claims the run as usual.

func init() { warmSources[config.HostAzure] = azureWarmSource }

// warmPollEnv sets how long the instance waits after finding the queue empty,
// as a Go duration from 1s to 10s; 3s when unset. Terraform sets it from the
// workspace module's warm_poll_interval_seconds.
const warmPollEnv = "SPECPLAN_WARM_POLL_INTERVAL"

const (
	defaultWarmPoll = 3 * time.Second
	minWarmPoll     = time.Second
	maxWarmPoll     = 10 * time.Second
)

func azureWarmSource(_ context.Context, cfg config.Runner) (warmSource, error) {
	return newAzureWarmSource(cfg, os.Getenv, func(cfg config.Runner) (func(context.Context) (azure.Held, error), error) {
		cred, err := azure.Credential(cfg.Stores[azure.StoreIdentity])
		if err != nil {
			return nil, err
		}
		r, err := azure.NewQueueReceiver(cfg.Stores[azure.StoreDispatch], cred, cfg.Workspace, nil)
		if err != nil {
			return nil, err
		}
		return r.Hold, nil
	})
}

// receiverFactory builds the function that holds one message of the
// workspace's queue (azure.QueueReceiver.Hold).
type receiverFactory func(cfg config.Runner) (func(context.Context) (azure.Held, error), error)

func newAzureWarmSource(cfg config.Runner, getenv func(string) string, build receiverFactory) (warmSource, error) {
	if cfg.Stores[azure.StoreDispatch] == "" {
		return warmSource{}, errors.New("the dispatch queue endpoint is not configured")
	}
	interval, err := warmPollInterval(getenv(warmPollEnv))
	if err != nil {
		return warmSource{}, err
	}
	receive, err := build(cfg)
	if err != nil {
		return warmSource{}, err
	}
	poller := &azure.QueuePoller{Receive: receive, Interval: interval, Log: apierr.NewLogger("runner").With("mode", string(config.ModeWarm))}
	return warmSource{
		Next: func(ctx context.Context) (runner.Offer, error) {
			got, err := poller.Next(ctx)
			if err != nil {
				return runner.Offer{}, err
			}
			if got.Delete == nil {
				return runner.Offer{}, errors.New("the dispatch queue returned a message without a delete")
			}
			return runner.Offer{Workspace: got.Workspace, RunID: got.RunID, Sent: got.Inserted, Ack: got.Delete}, nil
		},
		Instance: azureInstance(getenv),
	}, nil
}

// azureInstance names this container in a run's claim (informative only).
// Container Apps restarts a warm instance's container in place, in the same
// replica, so the replica's name is the same for every run the replica
// serves; the container's own ID, the last element of its cgroup path, tells
// the containers apart. Without one, the time the source was built does.
func azureInstance(getenv func(string) string) string {
	replica := getenv("CONTAINER_APP_REPLICA_NAME")
	cgroup, _ := os.ReadFile("/proc/self/cgroup")
	return instanceOf(replica, string(cgroup), time.Now())
}

func instanceOf(replica, cgroup string, now time.Time) string {
	if replica == "" {
		replica = "replica"
	}
	if id := containerID(cgroup); id != "" {
		return replica + "/" + id
	}
	return replica + "@" + now.UTC().Format("20060102T150405.000000000Z")
}

// containerID returns the first 12 characters of the container ID in a
// /proc/self/cgroup listing: the last element of a cgroup path, when it is 32
// or more hexadecimal characters.
func containerID(cgroup string) string {
	for _, line := range strings.Split(cgroup, "\n") {
		path := line[strings.LastIndexByte(line, ':')+1:]
		last := path[strings.LastIndexByte(path, '/')+1:]
		last = strings.TrimSuffix(strings.TrimPrefix(last, "cri-containerd-"), ".scope")
		if len(last) >= 32 && strings.Trim(last, "0123456789abcdef") == "" {
			return last[:12]
		}
	}
	return ""
}

// warmPollInterval parses SPECPLAN_WARM_POLL_INTERVAL.
func warmPollInterval(v string) (time.Duration, error) {
	if v == "" {
		return defaultWarmPoll, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < minWarmPoll || d > maxWarmPoll {
		return 0, fmt.Errorf("%s must be a duration from %s to %s, got %q", warmPollEnv, minWarmPoll, maxWarmPoll, v)
	}
	return d, nil
}
