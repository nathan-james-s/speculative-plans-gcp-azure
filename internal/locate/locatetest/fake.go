// Package locatetest provides a fake locate.Renderer for tests in any package.
package locatetest

import (
	"context"
	"fmt"
	"path"
	"sync"
)

// Output is what the fake returns for one unit.
type Output struct {
	Rendered []byte
	Stderr   []byte
	Err      error
}

// Renderer returns canned output per unit directory and records the calls. A
// unit with no entry is an error, so a test notices an unexpected render.
type Renderer struct {
	Units map[string]Output

	mu    sync.Mutex
	calls []string
}

// Render implements locate.Renderer.
func (r *Renderer) Render(_ context.Context, _ string, unitDir string) ([]byte, []byte, error) {
	dir := path.Clean(unitDir)
	r.mu.Lock()
	r.calls = append(r.calls, dir)
	r.mu.Unlock()
	out, ok := r.Units[dir]
	if !ok {
		return nil, nil, fmt.Errorf("locatetest: no render output for %s", dir)
	}
	return out.Rendered, out.Stderr, out.Err
}

// Calls returns the unit directories rendered so far.
func (r *Renderer) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}
