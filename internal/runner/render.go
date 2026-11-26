package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
)

// tgRenderer is the runner's locate.Renderer: `terragrunt render` with exactly
// locate.RenderArgs (JSON output, dependency outputs skipped, JSON logs, no
// auto-init) in the unit's directory, as the tool user, with the lockdown
// environment. It goes through the gated process runner, so it can only run after
// the source check has passed.
//
// The arguments are locate's because locate.StateRef reads both streams: it
// fails on any stderr line that is not a JSON log entry below error level, since
// render's exit code is unreliable.
type tgRenderer struct {
	proc  ProcRunner
	tools Tools
	env   []string
}

func (r tgRenderer) Render(ctx context.Context, bundleRoot, unitDir string) (rendered, stderr []byte, err error) {
	dir := filepath.Join(bundleRoot, filepath.FromSlash(unitDir))
	res, err := r.proc.Run(ctx, Cmd{
		Path:      r.tools.Terragrunt,
		Args:      slices.Clone(locate.RenderArgs),
		Dir:       dir,
		Env:       r.env,
		Untrusted: true,
	})
	if err != nil {
		return nil, res.Stderr, err
	}
	if res.ExitCode != 0 {
		return res.Stdout, res.Stderr, fmt.Errorf("terragrunt render exited %d", res.ExitCode)
	}
	if len(res.Stdout) == 0 {
		return nil, res.Stderr, errors.New("terragrunt render produced no output")
	}
	return res.Stdout, res.Stderr, nil
}
