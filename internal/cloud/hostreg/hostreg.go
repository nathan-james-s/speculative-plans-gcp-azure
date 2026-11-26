// Package hostreg is the registry of cloud hosts. Each cloud package registers a
// factory from an init function, and package wire looks it up. It exists as its
// own package so the cloud packages and wire don't import each other.
package hostreg

import (
	"context"
	"sync"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

// Factory builds a host's cloud implementations. forRunner is true in a runner
// process, where the factory must not create a dispatcher or a record-store client:
// a runner identity has no access to either.
type Factory func(ctx context.Context, cfg config.Common, forRunner bool) (iface.Host, error)

var (
	mu        sync.RWMutex
	factories = map[config.HostKind]Factory{}
)

// Register makes a host available.
func Register(kind config.HostKind, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	factories[kind] = f
}

// Lookup returns the factory for a host kind.
func Lookup(kind config.HostKind) (Factory, bool) {
	mu.RLock()
	defer mu.RUnlock()
	f, ok := factories[kind]
	return f, ok
}
