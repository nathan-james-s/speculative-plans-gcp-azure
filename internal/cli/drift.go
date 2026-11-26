package cli

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/mcp"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// `iac drift` and the local drift_check tool (spec US7; contracts/cli-mcp.md
// "Drift checks").
//
// A drift check runs on the latest commit of the remote's default branch,
// never on the working tree (defaultbranch.go): it fetches the branch, checks
// and uploads that commit's tree, and sends the commit time, so the API records
// the commit for the workspace and services can check it later with no
// checkout. Units and their workspaces are resolved from that commit's tree,
// with --workspace taking precedence.
//
//   - Refresh-only (the default) runs `plan -refresh-only`: only what changed
//     outside OpenTofu since the last apply is reported. The code supplies the
//     provider configuration and the state location.
//   - Full compares the commit's code with live infrastructure.
//
// With --revision the check uses a commit already recorded for the workspace:
// nothing is fetched, checked locally, or uploaded (the runner checks it), and
// units and workspaces come from the working tree in DIR.

// operation is the run operation; plan unless drift.go set another.
func (pf planFlags) operation() model.RunOperation {
	if pf.op == "" {
		return model.RunPlan
	}
	return pf.op
}

// permission is the assignment operation the run needs.
func (pf planFlags) permission() model.Operation {
	perm, err := pf.operation().Permission()
	if err != nil {
		return model.OpPlan
	}
	return perm
}

// commitID is what the API accepts as a revision.
var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// driftFlags are `iac drift`'s options.
type driftFlags struct {
	planFlags
	refreshOnly, full bool
	revision          string
	remote, branch    string
	noUnitList        bool
}

// mode sets the run operation from the flags.
func (df *driftFlags) mode() error {
	if df.refreshOnly && df.full {
		return usageErrorf("--refresh-only and --full are exclusive")
	}
	if df.revision != "" && !commitID.MatchString(df.revision) {
		return usageErrorf("--revision must be a commit ID: 7 to 64 lowercase hex characters (git rev-parse HEAD)")
	}
	if df.revision != "" && (df.remote != "" || df.branch != "") {
		return usageErrorf("--revision checks a commit already recorded for the workspace; --remote and --branch choose the commit to fetch instead")
	}
	df.unitList = !df.noUnitList
	df.op = model.RunDriftRefresh
	if df.full {
		df.op = model.RunDriftFull
	}
	return nil
}

func (a *App) cmdDrift(ctx context.Context, args []string) error {
	var df driftFlags
	fs := newFlags("drift")
	fs.BoolVar(&df.refreshOnly, "refresh-only", false, "compare state with live infrastructure (the default)")
	fs.BoolVar(&df.full, "full", false, "compare the commit's code with live infrastructure")
	fs.StringVar(&df.revision, "revision", "", "a default-branch commit recorded for the workspace, checked with no fetch or upload")
	fs.StringVar(&df.remote, "remote", "", "git remote whose default branch is checked (default: git config "+gitConfigRemote+", else origin)")
	fs.StringVar(&df.branch, "branch", "", "the remote's default branch (default: git config "+gitConfigBranch+", else the remote's HEAD)")
	fs.StringVar(&df.workspace, "workspace", "", "workspace to check in")
	fs.BoolVar(&df.noUnitList, "no-unit-list", false, "don't resolve the commit's other units for the workspace's unit listing")
	fs.BoolVar(&df.json, "json", false, "print the RunResult as JSON")
	pos, err := parseFlags(fs, args, 1)
	if err != nil {
		return err
	}
	if err := df.mode(); err != nil {
		return err
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	cfg, err := a.config()
	if err != nil {
		return err
	}
	c, err := a.client(cfg)
	if err != nil {
		return err
	}
	created, err := a.startDrift(ctx, c, cfg, dir, df)
	if err != nil {
		return err
	}
	return a.followRuns(ctx, c, runIDs(created), df.json, created.Omitted)
}

// startDrift starts the drift runs: on the latest commit of the remote's
// default branch, or with a revision on a commit recorded for the workspace.
func (a *App) startDrift(ctx context.Context, c *Client, cfg Config, dir string, df driftFlags) (CreateRunResult, error) {
	if df.revision == "" {
		t, u, err := a.openUpstream(ctx, dir, df.remote, df.branch)
		if err != nil {
			return CreateRunResult{}, err
		}
		defer t.cleanup()
		return a.startTree(ctx, c, cfg, t, df.planFlags, &u.committed)
	}
	t, err := a.openTree(ctx, dir)
	if err != nil {
		return CreateRunResult{}, err
	}
	defer t.cleanup()
	fmt.Fprintf(a.Stderr, "checking commit %s as recorded for the workspace; nothing is fetched or uploaded\n", sanitize(df.revision))
	targets, err := a.resolveTargets(ctx, c, t, df.planFlags)
	if err != nil {
		return CreateRunResult{}, err
	}
	req := gen.RunRequest{
		Operation: gen.RunRequestOperation(df.op),
		Revision:  ptr(df.revision),
		Scope:     ptr(t.scope),
		All:       ptr(false),
	}
	return a.createRuns(ctx, c, req, targets)
}

// mcpDriftCheck is the local drift_check tool: `iac drift` as the local agent.
func (a *App) mcpDriftCheck(ctx context.Context, req *sdk.CallToolRequest, in mcp.DriftCheckInput) (*sdk.CallToolResult, any, error) {
	df := driftFlags{revision: in.Revision, remote: in.Remote, branch: in.Branch}
	df.workspace = in.Workspace
	switch in.Mode {
	case "refresh_only":
		df.refreshOnly = true
	case "full":
		df.full = true
	default:
		return toolError(errors.New(`mode must be "refresh_only" or "full"`))
	}
	if err := df.mode(); err != nil {
		return toolError(err)
	}
	c, cfg, err := a.mcpClient()
	if err != nil {
		return toolError(err)
	}
	prog := &progress{req: req}
	if in.Revision == "" {
		prog.send(ctx, "fetching the remote's default branch, then checking and uploading its latest commit")
	}
	created, err := a.startDrift(ctx, c, cfg, in.Dir, df)
	if err != nil {
		return toolError(err)
	}
	return a.mcpFollow(ctx, prog, c, created, nil, false)
}
