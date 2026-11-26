// Package wire selects the cloud implementation for a process from its
// configuration. It is the only place the core learns which host it runs on.
package wire

import (
	"context"
	"fmt"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/hostreg"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

// RunHandler executes one run in process. Only the memory host uses it: real hosts
// start a separate runner execution instead.
type RunHandler func(ctx context.Context, workspace, runID string)

func build(ctx context.Context, cfg config.Common, forRunner bool, onDispatch RunHandler) (iface.Host, error) {
	if cfg.Host == config.HostMemory {
		h, _ := memory.NewHost(onDispatch)
		return h, nil
	}
	f, ok := hostreg.Lookup(cfg.Host)
	if !ok {
		return iface.Host{}, fmt.Errorf("unknown host %q", cfg.Host)
	}
	return f(ctx, cfg, forRunner)
}

// Host returns the cloud implementations for the Plan API. onDispatch is used by the
// memory host to run dispatched work in process and may be nil.
func Host(ctx context.Context, cfg config.Common, onDispatch RunHandler) (iface.Host, error) {
	return build(ctx, cfg, false, onDispatch)
}

// RunnerHost returns the cloud implementations for a runner. It never includes a
// dispatcher or the record store, whatever the factory returned.
func RunnerHost(ctx context.Context, cfg config.Common) (iface.Host, error) {
	h, err := build(ctx, cfg, true, nil)
	if err != nil {
		return iface.Host{}, err
	}
	h.Dispatcher, h.Records = nil, nil
	return h, nil
}
