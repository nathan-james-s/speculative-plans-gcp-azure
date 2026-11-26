package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// `iac mcp` (T081) is the local MCP server on stdio, beside the working tree. It
// acts as the signed-in developer and is recorded as local_agent: on the Azure
// host it signs in with the deployment's agent client (`iac login --agent`); with
// IAC_TOKEN set, that token is used as is. Tool definitions are shared with the
// remote tools in internal/mcp.
//
// Standard output carries only the protocol. Everything the CLI would print goes
// to standard error, which MCP clients keep as the server's log.

// mcpWaitLimit is how long plan waits for its runs before returning their IDs for
// the agent to poll.
const mcpWaitLimit = 15 * time.Minute

func (a *App) cmdMCP(ctx context.Context, args []string) error {
	fs := newFlags("mcp")
	if _, err := parseFlags(fs, args, 0); err != nil {
		return err
	}
	out := a.Stdout
	a.Stdout = io.Discard // nothing but the protocol may reach stdout
	transport := &sdk.IOTransport{Reader: io.NopCloser(a.Stdin), Writer: nopWriteCloser{out}}
	err := a.mcpServer().Run(ctx, transport)
	if ctx.Err() != nil {
		return ctx.Err() // interrupted: exit 130, as every command (App.Run)
	}
	if err == nil || errors.Is(err, io.EOF) {
		return nil // the client closed stdin
	}
	return fmt.Errorf("serving MCP: %w", err)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// mcpServer builds the server with the local tools this build implements.
func (a *App) mcpServer() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "iac", Title: "Speculative plans", Version: a.Version}, &sdk.ServerOptions{
		Instructions: "Plans run the working tree on the platform, read-only, as the signed-in developer. " +
			"Call check_source before plan for quick feedback. plan returns its run IDs in progress " +
			"notifications as soon as the runs start; poll get_status and get_result with them. " + mcp.DataRule,
	})
	sdk.AddTool(s, mcp.Tool[mcp.CheckSourceInput](mcp.ToolCheckSource), a.mcpCheckSource)
	sdk.AddTool(s, mcp.Tool[mcp.PlanInput](mcp.ToolPlan), a.mcpPlan)
	sdk.AddTool(s, mcp.Tool[mcp.DriftCheckInput](mcp.ToolDriftCheck), a.mcpDriftCheck)
	sdk.AddTool(s, mcp.Tool[mcp.GenerateConfigInput](mcp.ToolGenerateConfig), a.mcpGenerateConfig)
	sdk.AddTool(s, mcp.Tool[mcp.GetStatusInput](mcp.ToolGetStatus), a.mcpGetStatus)
	sdk.AddTool(s, mcp.Tool[mcp.GetResultInput](mcp.ToolGetResult), a.mcpGetResult)
	sdk.AddTool(s, mcp.Tool[mcp.ListUnitsInput](mcp.ToolListUnits), a.mcpListUnits)
	return s
}

// mcpClient is the Plan API client the tools use: the local agent's sign-in, a
// user agent that names the MCP server, and the caller-type declaration on every
// request, so the API records the caller as local_agent on either host.
func (a *App) mcpClient() (*Client, Config, error) {
	cfg, err := a.config()
	if err != nil {
		return nil, cfg, err
	}
	c, err := a.clientAs(cfg, cfg.Host == hostAzure, "iac-mcp/"+a.Version)
	if err != nil {
		return nil, cfg, err
	}
	c.headers = map[string]string{callerTypeHeader: string(model.CallerLocalAgent)}
	return c, cfg, nil
}

// toolError turns an error into a tool result. A problem document from the API is
// returned unchanged (for example operation_not_allowed) with the data notice
// added; failed source-check findings are returned as data; anything else
// becomes a tool error with the data notice, since its text can quote paths,
// unit names, and tool output from submitted code.
func toolError(err error) (*sdk.CallToolResult, any, error) {
	var ae *APIError
	if errors.As(err, &ae) && ae.Problem != nil && len(ae.Raw) > 0 {
		return mcp.ProblemResult(ae.Raw), nil, nil
	}
	var cf *checkFailedError
	if errors.As(err, &cf) {
		data, merr := json.Marshal(checkOutput(false, 0, cf.findings))
		if merr == nil {
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: string(data)}}, StructuredContent: json.RawMessage(data)}, nil, nil
		}
	}
	return mcp.ErrorResult(sanitize(err.Error())), nil, nil
}

func checkOutput(passed bool, files int, findings []apierr.Finding) mcp.CheckSourceOutput {
	out := mcp.CheckSourceOutput{DataNotice: mcp.DataNotice, Passed: passed, Files: files, Findings: []mcp.Finding{}}
	for _, f := range findings {
		out.Findings = append(out.Findings, mcp.Finding{File: f.File, Line: f.Line, Rule: f.Rule, Message: f.Message})
	}
	return out
}

func (a *App) mcpCheckSource(ctx context.Context, _ *sdk.CallToolRequest, in mcp.CheckSourceInput) (*sdk.CallToolResult, any, error) {
	cfg, err := a.config()
	if err != nil {
		return toolError(err)
	}
	t, err := a.openTree(ctx, in.Dir)
	if err != nil {
		return toolError(err)
	}
	defer t.cleanup()
	res, err := a.runCheck(t, cfg, "")
	if err != nil {
		return toolError(err)
	}
	return nil, checkOutput(res.OK(), len(t.bundle.Files), res.Findings), nil
}

func (a *App) mcpListUnits(ctx context.Context, _ *sdk.CallToolRequest, in mcp.ListUnitsInput) (*sdk.CallToolResult, any, error) {
	t, err := a.openTree(ctx, in.Dir)
	if err != nil {
		return toolError(err)
	}
	defer t.cleanup()
	units, err := a.Locator.FindUnits(t.dir, t.scope, true)
	if err != nil {
		return toolError(fmt.Errorf("finding units: %w", err))
	}
	out := mcp.UnitsOutput{DataNotice: mcp.DataNotice, Units: []string{}}
	for _, u := range units {
		out.Units = append(out.Units, u.Dir)
	}
	return nil, out, nil
}

func (a *App) mcpGetStatus(ctx context.Context, _ *sdk.CallToolRequest, in mcp.GetStatusInput) (*sdk.CallToolResult, any, error) {
	c, _, err := a.mcpClient()
	if err != nil {
		return toolError(err)
	}
	run, err := c.GetRun(ctx, in.RunID)
	if err != nil {
		return toolError(err)
	}
	return nil, mcp.StatusOutput{DataNotice: mcp.DataNotice, Run: run}, nil
}

func (a *App) mcpGetResult(ctx context.Context, _ *sdk.CallToolRequest, in mcp.GetResultInput) (*sdk.CallToolResult, any, error) {
	c, _, err := a.mcpClient()
	if err != nil {
		return toolError(err)
	}
	res, err := c.GetResult(ctx, in.RunID)
	if err != nil {
		return toolError(err)
	}
	mcp.StripPlanText(&res, in.IncludePlanText)
	return nil, mcp.ResultOutput{DataNotice: mcp.DataNotice, Result: res}, nil
}

// progress sends progress notifications for one tool call, when the client asked
// for them with a progress token.
type progress struct {
	req *sdk.CallToolRequest
	n   float64
}

func (p *progress) send(ctx context.Context, msg string) {
	token := p.req.Params.GetProgressToken()
	if token == nil || p.req.Session == nil {
		return
	}
	p.n++
	_ = p.req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: token, Progress: p.n, Message: sanitize(msg)})
}

func (a *App) mcpPlan(ctx context.Context, req *sdk.CallToolRequest, in mcp.PlanInput) (*sdk.CallToolResult, any, error) {
	c, cfg, err := a.mcpClient()
	if err != nil {
		return toolError(err)
	}
	prog := &progress{req: req}
	prog.send(ctx, "checking and uploading the working tree")
	created, err := a.startPlan(ctx, c, cfg, in.Dir, planFlags{all: in.All, fast: in.Fast, workspace: in.Workspace})
	if err != nil {
		return toolError(err)
	}
	return a.mcpFollow(ctx, prog, c, created, in.Wait, in.IncludePlanText)
}

// mcpFollow reports started runs to the agent and, unless wait is false, waits
// for their results until the wait limit, as plan and drift_check do.
func (a *App) mcpFollow(ctx context.Context, prog *progress, c *Client, created CreateRunResult, waitFor *bool, includePlanText bool) (*sdk.CallToolResult, any, error) {
	out := mcp.PlanOutput{DataNotice: mcp.DataNotice, GroupID: deref(created.GroupID), Runs: []mcp.StartedRun{}, OmittedFiles: created.Omitted}
	for _, r := range created.Runs {
		out.Runs = append(out.Runs, mcp.StartedRun{RunID: deref(r.Id), Workspace: deref(r.Workspace)})
		// The run ID goes out first, so an agent can poll instead of waiting.
		prog.send(ctx, fmt.Sprintf("run %s started in workspace %s; poll get_status with run_id %s",
			deref(r.Id), deref(r.Workspace), deref(r.Id)))
	}
	if waitFor != nil && !*waitFor {
		return nil, out, nil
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
				// The wait limit passed: hand back the run IDs to poll, and
				// no results (contracts/cli-mcp.md), not those of the runs
				// that happened to finish first.
				prog.send(ctx, "still running; poll get_status and get_result")
				out.Results = nil
				return nil, out, nil
			}
			return toolError(fmt.Errorf("following run %s (it continues on the platform; poll get_status): %w", sr.RunID, err))
		}
		mcp.StripPlanText(&res, includePlanText)
		out.Results = append(out.Results, res)
		codes = append(codes, runExitCode(res.Run))
	}
	code := combineExit(codes)
	out.Finished, out.ExitCode = true, &code
	return nil, out, nil
}

func (a *App) mcpWait() time.Duration {
	if a.MCPWaitLimit > 0 {
		return a.MCPWaitLimit
	}
	return mcpWaitLimit
}
