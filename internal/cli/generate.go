package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// `iac generate` and the local generate_config tool (spec US8). Both send the
// working tree like a plan, with operation generate: the platform plans the
// unit's import blocks with configuration generation, read-only, and returns the
// redacted configuration. The generated configuration is data from live
// resources; it is shown or written as it is, never interpreted.

func (a *App) cmdGenerate(ctx context.Context, args []string) error {
	pf := planFlags{op: model.RunGenerate}
	var out string
	flags := newFlags("generate")
	flags.StringVar(&out, "out", "", "write the generated configuration to FILE, which must not exist")
	flags.StringVar(&pf.workspace, "workspace", "", "workspace to generate in")
	flags.BoolVar(&pf.json, "json", false, "print the RunResult as JSON")
	pos, err := parseFlags(flags, args, 1)
	if err != nil {
		return err
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	if out != "" {
		if err := checkOutFile(out); err != nil {
			return err
		}
	}
	cfg, err := a.config()
	if err != nil {
		return err
	}
	c, err := a.client(cfg)
	if err != nil {
		return err
	}
	created, err := a.startPlan(ctx, c, cfg, dir, pf)
	if err != nil {
		return err
	}
	return a.followGenerate(ctx, c, runIDs(created), pf.json, out, created.Omitted)
}

// checkOutFile refuses a --out path that exists or whose directory doesn't, as
// OpenTofu's -generate-config-out does, before anything is sent.
func checkOutFile(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return usageErrorf("%s already exists; choose a new file", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return usageErrorf("%v", err)
	}
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || !fi.IsDir() {
		return usageErrorf("the directory of %s does not exist", path)
	}
	return nil
}

// followGenerate streams each run like followRuns. With out set, the generated
// configuration goes to that file instead of standard output.
func (a *App) followGenerate(ctx context.Context, c *Client, ids []string, asJSON bool, out string, omitted *int) error {
	results := make([]gen.RunResult, 0, len(ids))
	codes := make([]int, 0, len(ids))
	for _, id := range ids {
		r := newRenderer(a.Stdout, a.Stderr, asJSON)
		show := func(ch model.OutputChunk) {
			if out != "" && ch.Kind == model.ChunkGenerated {
				return
			}
			r.chunk(ch)
		}
		if err := follow(ctx, c, id, a.streamOpts(), show); err != nil {
			return a.interrupted(ctx, ids, err)
		}
		r.endSection()
		res, err := a.waitResult(ctx, c, id)
		if err != nil {
			return a.interrupted(ctx, ids, err)
		}
		results = append(results, res)
		codes = append(codes, runExitCode(res.Run))
		if res.Run != nil {
			fmt.Fprintln(a.Stderr, describeRun(*res.Run))
		}
	}
	if out != "" {
		if err := writeGenerated(out, generatedOf(results)); err != nil {
			return err
		}
		if generatedOf(results) == "" {
			a.warn("no configuration was generated, so %s was not written", out)
		} else {
			fmt.Fprintf(a.Stderr, "generated configuration written to %s\n", out)
		}
	}
	if asJSON {
		shown := make([]any, len(results))
		for i, res := range results {
			shown[i] = withOmitted(res, omitted)
		}
		var err error
		if len(shown) == 1 {
			err = writeJSON(a.Stdout, shown[0])
		} else {
			err = writeJSON(a.Stdout, shown)
		}
		if err != nil {
			return err
		}
	}
	if code := combineExit(codes); code != ExitNoChanges {
		return withCode(code, errSilent)
	}
	return nil
}

// generatedOf joins the generated configuration of every unit of every result.
func generatedOf(results []gen.RunResult) string {
	var parts []string
	for _, res := range results {
		if res.Units == nil {
			continue
		}
		for _, u := range *res.Units {
			if g := deref(u.Generated); strings.TrimSpace(g) != "" {
				parts = append(parts, strings.TrimRight(g, "\n")+"\n")
			}
		}
	}
	return strings.Join(parts, "\n")
}

// writeGenerated writes the configuration to a new file. Nothing is written
// when there is none. Control characters are removed, as on a terminal.
func writeGenerated(path, config string) error {
	if config == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the caller's own --out path
	if err != nil {
		return fmt.Errorf("writing the generated configuration: %w", err)
	}
	_, err = f.WriteString(sanitize(config))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("writing the generated configuration: %w", err)
	}
	return nil
}

func (a *App) mcpGenerateConfig(ctx context.Context, req *sdk.CallToolRequest, in mcp.GenerateConfigInput) (*sdk.CallToolResult, any, error) {
	c, cfg, err := a.mcpClient()
	if err != nil {
		return toolError(err)
	}
	prog := &progress{req: req}
	prog.send(ctx, "checking and uploading the working tree")
	created, err := a.startPlan(ctx, c, cfg, in.Dir, planFlags{op: model.RunGenerate})
	if err != nil {
		return toolError(err)
	}
	out := mcp.GenerateConfigOutput{DataNotice: mcp.DataNotice, Runs: []mcp.StartedRun{}}
	for _, r := range created.Runs {
		out.Runs = append(out.Runs, mcp.StartedRun{RunID: deref(r.Id), Workspace: deref(r.Workspace)})
		prog.send(ctx, fmt.Sprintf("run %s started in workspace %s; poll get_status with run_id %s",
			deref(r.Id), deref(r.Workspace), deref(r.Id)))
	}

	wait, cancel := context.WithTimeout(ctx, a.mcpWait())
	defer cancel()
	var codes []int
	for _, sr := range out.Runs {
		err := follow(wait, c, sr.RunID, a.streamOpts(), func(ch model.OutputChunk) {
			if ch.Kind == model.ChunkProgress {
				prog.send(ctx, unitPrefix(ch.Unit)+progressLine(ch.Body))
			}
		})
		var res gen.RunResult
		if err == nil {
			res, err = a.waitResult(wait, c, sr.RunID)
		}
		if err != nil {
			if wait.Err() != nil && ctx.Err() == nil {
				// As plan: finished false, no results, no generated
				// configuration (contracts/cli-mcp.md).
				prog.send(ctx, "still running; poll get_status and get_result")
				out.Results = nil
				return nil, out, nil
			}
			return toolError(fmt.Errorf("following run %s (it continues on the platform; poll get_status): %w", sr.RunID, err))
		}
		out.Results = append(out.Results, res)
		codes = append(codes, runExitCode(res.Run))
	}
	code := combineExit(codes)
	out.Finished, out.ExitCode = true, &code
	out.Generated = generatedOf(out.Results)
	return nil, out, nil
}
