package runner

import (
	"context"
	"errors"
	"sync"
)

// ErrGateClosed means a process was requested before the source check passed.
var ErrGateClosed = errors.New("no tool may run before the source check passes")

// gate is opened once, by the pipeline, immediately after the source check passes
// (contracts/runner.md step 2). Every process the pipeline starts goes through a
// gatedProc, so a bug that reorders the steps fails closed instead of running
// `terragrunt render`, which executes code, on an unchecked bundle.
type gate struct {
	mu   sync.Mutex
	open bool
}

func (g *gate) openGate() {
	g.mu.Lock()
	g.open = true
	g.mu.Unlock()
}

func (g *gate) isOpen() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.open
}

type gatedProc struct {
	gate  *gate
	inner ProcRunner
}

func (p gatedProc) Run(ctx context.Context, c Cmd) (ProcResult, error) {
	if !p.gate.isOpen() {
		return ProcResult{}, ErrGateClosed
	}
	return p.inner.Run(ctx, c)
}
