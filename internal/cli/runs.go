package cli

import (
	"context"
	"fmt"
	"strings"
)

func (a *App) cmdWhoami(ctx context.Context, args []string) error {
	fs := newFlags("whoami")
	asJSON := fs.Bool("json", false, "print JSON")
	if _, err := parseFlags(fs, args, 0); err != nil {
		return err
	}
	c, err := a.apiClient()
	if err != nil {
		return err
	}
	who, err := c.WhoAmI(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Stdout, who)
	}
	caller := ""
	if who.CallerType != nil {
		caller = string(*who.CallerType)
	}
	fmt.Fprintf(a.Stdout, "principal:   %s\ncaller type: %s\n", sanitize(deref(who.Principal)), sanitize(caller))
	if who.Assignments == nil || len(*who.Assignments) == 0 {
		fmt.Fprintln(a.Stdout, "workspaces:  none")
		return nil
	}
	fmt.Fprintln(a.Stdout, "workspaces:")
	for _, as := range *who.Assignments {
		var ops []string
		if as.Operations != nil {
			for _, o := range *as.Operations {
				ops = append(ops, string(o))
			}
		}
		fmt.Fprintf(a.Stdout, "  %s: %s\n", sanitize(deref(as.Workspace)), sanitize(strings.Join(ops, ", ")))
	}
	return nil
}

func (a *App) apiClient() (*Client, error) {
	cfg, err := a.config()
	if err != nil {
		return nil, err
	}
	return a.client(cfg)
}

// runArg parses `CMD RUN_ID [--json]`.
func runArg(name string, args []string) (id string, asJSON bool, err error) {
	fs := newFlags(name)
	j := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args, 1)
	if err != nil {
		return "", false, err
	}
	if len(pos) != 1 || pos[0] == "" {
		return "", false, usageErrorf("usage: iac %s RUN_ID [--json]", name)
	}
	return pos[0], *j, nil
}

func (a *App) cmdAttach(ctx context.Context, args []string) error {
	id, asJSON, err := runArg("attach", args)
	if err != nil {
		return err
	}
	c, err := a.apiClient()
	if err != nil {
		return err
	}
	return a.followRuns(ctx, c, []string{id}, asJSON, nil)
}

func (a *App) cmdStatus(ctx context.Context, args []string) error {
	id, asJSON, err := runArg("status", args)
	if err != nil {
		return err
	}
	c, err := a.apiClient()
	if err != nil {
		return err
	}
	run, err := c.GetRun(ctx, id)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(a.Stdout, run)
	}
	fmt.Fprintln(a.Stdout, describeRun(run))
	if run.CreatedAt != nil {
		fmt.Fprintf(a.Stdout, "created:  %s\n", run.CreatedAt.Format("2006-01-02 15:04:05 MST"))
	}
	if run.FinishedAt != nil {
		fmt.Fprintf(a.Stdout, "finished: %s\n", run.FinishedAt.Format("2006-01-02 15:04:05 MST"))
	}
	return nil
}

func (a *App) cmdResult(ctx context.Context, args []string) error {
	id, asJSON, err := runArg("result", args)
	if err != nil {
		return err
	}
	c, err := a.apiClient()
	if err != nil {
		return err
	}
	res, err := c.GetResult(ctx, id)
	if err != nil {
		return err
	}
	if asJSON {
		if err := writeJSON(a.Stdout, res); err != nil {
			return err
		}
	} else {
		printResult(a.Stdout, res)
	}
	if code := runExitCode(res.Run); code != ExitNoChanges {
		return withCode(code, errSilent)
	}
	return nil
}

// cmdUnits lists the units in the working tree. It needs no network. Unit
// discovery only lists directories; it never renders, so it runs without the
// source check. With --revision it lists the units of a default-branch commit
// recorded for a workspace, which the API reads (the caller needs drift there).
func (a *App) cmdUnits(ctx context.Context, args []string) error {
	fs := newFlags("units")
	revision := fs.String("revision", "", "list the units of this default-branch commit, recorded for the workspace")
	workspace := fs.String("workspace", "", "with --revision: the workspace whose recorded commit to list (default: your only workspace with drift)")
	pos, err := parseFlags(fs, args, 1)
	if err != nil {
		return err
	}
	if *revision != "" {
		return a.recordedUnits(ctx, *revision, *workspace, pos)
	}
	if *workspace != "" {
		return usageErrorf("--workspace goes with --revision; the working tree's units need no workspace")
	}
	dir := "."
	if len(pos) == 1 {
		dir = pos[0]
	}
	t, err := a.openTree(ctx, dir)
	if err != nil {
		return err
	}
	defer t.cleanup()
	units, err := a.Locator.FindUnits(t.dir, t.scope, true)
	if err != nil {
		return fmt.Errorf("finding units: %w", err)
	}
	for _, u := range units {
		fmt.Fprintln(a.Stdout, u.Dir)
	}
	return nil
}

// recordedUnits is `iac units --revision`: the units of a recorded commit.
func (a *App) recordedUnits(ctx context.Context, revision, workspace string, pos []string) error {
	if len(pos) > 0 {
		return usageErrorf("--revision lists a recorded commit's units and takes no directory")
	}
	if !commitID.MatchString(revision) {
		return usageErrorf("--revision must be a commit ID: 7 to 64 lowercase hex characters")
	}
	c, err := a.apiClient()
	if err != nil {
		return err
	}
	units, err := c.RecordedUnits(ctx, workspace, revision)
	if err != nil {
		return err
	}
	for _, u := range units {
		fmt.Fprintln(a.Stdout, sanitize(u))
	}
	return nil
}
