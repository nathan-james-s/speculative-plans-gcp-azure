package main

import (
	"context"
	"errors"
	"os"
	"time"

	"cloud.google.com/go/compute/metadata"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/gcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// The GCP host's warm offer source. The warm instance is a Cloud Run worker
// pool with one instance (modules/gcp-workspace, warm.tf); its offers come
// from the workspace's warm subscription (SPECPLAN_WARM_SUBSCRIPTION), one
// unary pull at a time, each acknowledged at once (internal/cloud/gcp,
// warm.go). The instance names itself in its claim by the metadata server's
// instance ID, which is new for every instance the worker pool starts.

func init() {
	warmSources[config.HostGCP] = func(ctx context.Context, cfg config.Runner) (warmSource, error) {
		return gcpWarmSource(ctx, cfg, os.Getenv, metadata.InstanceIDWithContext)
	}
}

func gcpWarmSource(ctx context.Context, cfg config.Runner, getenv func(string) string,
	instanceID func(context.Context) (string, error)) (warmSource, error) {
	sub := getenv(gcp.WarmSubscriptionEnv)
	if sub == "" {
		return warmSource{}, errors.New(gcp.WarmSubscriptionEnv + " is required in warm mode on the GCP host")
	}
	ep, err := gcp.ParseStores(cfg.Stores, true)
	if err != nil {
		return warmSource{}, err
	}
	src, err := gcp.NewWarmSource(ctx, sub, cfg.Workspace, ep.Project, apierr.NewLogger("runner").With("mode", "warm"))
	if err != nil {
		return warmSource{}, err
	}
	return warmSource{
		Next: func(ctx context.Context) (runner.Offer, error) {
			o, err := src.Next(ctx)
			if err != nil {
				return runner.Offer{}, err
			}
			return runner.Offer{Workspace: o.Workspace, RunID: o.RunID, Sent: o.Sent}, nil
		},
		Instance: gcpInstance(ctx, getenv, instanceID),
		Close:    src.Close,
	}, nil
}

// gcpInstance names the instance: the worker pool's name and the instance ID,
// shortened. It is informative only; empty falls back to the host name.
func gcpInstance(ctx context.Context, getenv func(string) string, instanceID func(context.Context) (string, error)) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, err := instanceID(ctx)
	if err != nil || id == "" {
		return ""
	}
	if len(id) > 24 {
		id = id[len(id)-24:]
	}
	if pool := getenv("CLOUD_RUN_WORKER_POOL"); pool != "" {
		return pool + "/" + id
	}
	return id
}
