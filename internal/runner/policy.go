package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Policy results, as in the API contract.
const (
	PolicyPass = "pass"
	PolicyWarn = "warn"
	PolicyFail = "fail"
)

// PolicyReport is the body of a unit's policy chunk.
type PolicyReport struct {
	Result   string   `json:"result"`
	Messages []string `json:"messages"`
}

type conftestResult struct {
	Failures []struct {
		Msg string `json:"msg"`
	} `json:"failures"`
	Warnings []struct {
		Msg string `json:"msg"`
	} `json:"warnings"`
}

// policyMode is what step 9 does in this run, decided once before any tool
// runs (checkPolicy).
type policyMode struct {
	// on evaluates the policy on every unit's plan data.
	on bool
	// dir is the policy conftest evaluates when on: Config.PolicyDir, or the
	// unpacked policy archive.
	dir string
	// skipped, when set, says why the policy is not evaluated although one is
	// expected: each unit's policy chunk then says so, with result warn.
	skipped string
}

// Why a policy directory can't be used; each completes "its directory ...".
var (
	errPolicyMissing    = errors.New("is missing")
	errPolicyUnreadable = errors.New("can't be read")
	errPolicyEmpty      = errors.New("holds no policy (.rego) file")
)

// maxPolicyEntries bounds the walk that looks for a policy file.
const maxPolicyEntries = 10000

// policyDirProblem reports why dir can't serve as the plan policy, or nil. A
// usable directory can be read and holds at least one .rego file that is not
// a test (conftest finds no rule in an empty directory and would pass
// everything).
func policyDirProblem(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errPolicyMissing
	case err != nil:
		return errPolicyUnreadable
	case !info.IsDir():
		return errPolicyUnreadable
	}
	found := false
	seen := 0
	walkErr := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if seen++; seen > maxPolicyEntries {
			return fs.SkipAll
		}
		name := d.Name()
		if d.Type().IsRegular() && strings.HasSuffix(name, ".rego") && !strings.HasSuffix(name, "_test.rego") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	switch {
	case walkErr != nil:
		return errPolicyUnreadable
	case !found:
		return errPolicyEmpty
	}
	return nil
}

// checkPolicy decides step 9 before anything runs, and fails closed: with
// blocking on, a policy that can't be used fails the run, because a blocking
// policy that is never evaluated would let every plan through. That is a
// policy directory that is missing, unreadable, or empty (or not set at all),
// or a policy archive (Config.PolicyArchive) that is missing, can't be read,
// is too large, doesn't match its SHA-256, can't be unpacked, or holds no
// policy. With blocking off the run goes on, and the skip is logged and
// reported in each unit's policy chunk.
func (p *pipeline) checkPolicy(ctx context.Context) *stop {
	if a := p.cfg.PolicyArchive; a != nil {
		dir := filepath.Join(p.cfg.WorkDir, "policy")
		err := fetchPolicyArchive(ctx, p.deps.Blobs, *a, dir, defaultPolicyArchiveLimits)
		if err == nil {
			err = policyDirProblem(dir)
		}
		return p.usePolicy("archive", dir, err)
	}
	dir := p.cfg.PolicyDir
	if dir == "" {
		if p.cfg.PolicyBlocking {
			p.log.Error("plan policy: blocking is on but no policy directory is set")
			return failed("The plan policy is configured to block, but no policy directory is set, so the run fails.")
		}
		p.log.Info("plan policy: none configured")
		return nil
	}
	return p.usePolicy("directory", dir, policyDirProblem(dir))
}

// usePolicy settles step 9 for the policy in dir (what is "directory" or
// "archive"), given the problem found with it, or nil.
func (p *pipeline) usePolicy(what, dir string, problem error) *stop {
	if problem != nil {
		if p.cfg.PolicyBlocking {
			p.log.Error("plan policy: the policy "+what+" can't be used; blocking is on, so the run fails",
				"reason", problem.Error(), "detail", policyProblemDetail(problem))
			return failed(fmt.Sprintf("The plan policy is configured to block, but its %s %s, so the run fails.", what, problem))
		}
		p.log.Warn("plan policy skipped: the policy "+what+" can't be used",
			"reason", problem.Error(), "detail", policyProblemDetail(problem))
		p.policy = policyMode{skipped: fmt.Sprintf("skipped: the plan policy was not evaluated because its %s %s.", what, problem)}
		return nil
	}
	if what == "archive" {
		p.log.Info("plan policy: evaluating the policy archive", "key", p.cfg.PolicyArchive.Key)
	}
	p.policy = policyMode{on: true, dir: dir}
	return nil
}

// evaluatePolicy runs the adopter's plan policy with conftest on one unit's plan
// data (contracts/runner.md step 9). The plan data goes in on stdin and is never
// written to disk. Plan data is derived from submitted code, so conftest runs
// as the tool user (Cmd.Untrusted), like every other tool, never as the
// runner's own user. Its working directory and HOME are the run's scratch
// directory, which the runner owns and the tool user can enter but not write:
// no conftest.toml from the bundle can apply, and nothing an earlier tool left
// behind is read. The policy itself (the image's directory or the unpacked
// archive) is the runner's too, readable by the tool user and not writable by
// it. Messages may quote plan values, so the report is redacted with
// everything else.
func (p *pipeline) evaluatePolicy(ctx context.Context, planJSON []byte) (PolicyReport, error) {
	res, err := p.proc.Run(ctx, Cmd{
		Path: p.cfg.Tools.Conftest,
		Args: []string{"test", "--no-color", "--output", "json", "--no-fail", "--parser", "json",
			"--all-namespaces", "--policy", p.policy.dir, "-"},
		Dir:       p.scratch,
		Env:       []string{"PATH=/usr/bin:/bin", "HOME=" + p.scratch},
		Stdin:     bytes.NewReader(planJSON),
		Untrusted: true,
	})
	if err != nil {
		return PolicyReport{}, fmt.Errorf("plan policy: %w", err)
	}
	if res.ExitCode != 0 {
		return PolicyReport{}, fmt.Errorf("plan policy: conftest exited %d", res.ExitCode)
	}
	var results []conftestResult
	if err := json.Unmarshal(res.Stdout, &results); err != nil {
		return PolicyReport{}, errors.New("plan policy: conftest output is not valid JSON")
	}
	rep := PolicyReport{Result: PolicyPass, Messages: []string{}}
	for _, r := range results {
		for _, f := range r.Failures {
			rep.Result = PolicyFail
			rep.Messages = append(rep.Messages, "deny: "+f.Msg)
		}
		for _, w := range r.Warnings {
			if rep.Result == PolicyPass {
				rep.Result = PolicyWarn
			}
			rep.Messages = append(rep.Messages, "warn: "+w.Msg)
		}
	}
	return rep, nil
}

// worstPolicy combines unit results: fail beats warn beats pass.
func worstPolicy(a, b string) string {
	rank := map[string]int{"": 0, PolicyPass: 1, PolicyWarn: 2, PolicyFail: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}
