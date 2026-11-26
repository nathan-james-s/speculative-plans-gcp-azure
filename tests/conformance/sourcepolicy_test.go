package conformance

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const deniedCorpus = "../sourcecheck-corpus/denied"

// FR-014, constitution Principle III: every fixture of the source-check
// corpus's denied/ set (commands, hooks, environment reads, network data
// sources, other state, unmasking, file reads outside the bundle, credential and
// endpoint overrides, unapproved providers and modules, cross-workspace
// dependencies without mocks, data sources that return stored content, and the
// checker evasions that steer a value by the directory the check runs in) is
// sent through the API as a caller who skips the
// CLI's check, with every file in the fixture. Each must be stopped before any
// of it runs: refused by bundle validation, rejected by the API, or denied by the
// runner's source check with no tool started (one output chunk, the status, and
// no exit code).
func TestDeniedCorpusIsRejectedBeforeExecution(t *testing.T) {
	s := need(t)
	t.Parallel()
	// Not at the same time as the 200 concurrent plans (runBurst).
	runBurst.Lock()
	defer runBurst.Unlock()
	ctx := ctxFor(t, 60*time.Minute)
	fixtures, err := deniedFixtures(deniedCorpus)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 20)
	for name, rule := range fixtures {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s.sendDenied(ctx, t, name, rule, filepath.Join(deniedCorpus, name))
		}()
	}
	wg.Wait()
}

// deniedFixtures returns the fixtures of the denied corpus the suite sends,
// each with the rule that must refuse it: every directory listed in
// expected.txt. A listed fixture with no directory is built by the source
// check's unit test (symlinks, special files), which git can't hold.
func deniedFixtures(corpus string) (map[string]string, error) {
	expected, err := readExpected(filepath.Join(corpus, "expected.txt"))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for name, rule := range expected {
		if fi, err := os.Stat(filepath.Join(corpus, name)); err == nil && fi.IsDir() {
			out[name] = rule
		}
	}
	return out, nil
}

// checkerEvasion are the name prefixes of the fixtures that try to make the
// source check see other code than the tools run: values derived from the
// checker's own directory, evaluation corners, the consuming unit's directory,
// a module's path, and data sources that return stored content. They are sent
// like every other fixture; the prefix only names them in the report.
var checkerEvasion = []string{"tg-root-oracle-", "tg-eval-oracle-", "tg-original-dir-", "tf-path-module-oracle", "tf-data-content-"}

func isCheckerEvasion(name string) bool {
	return slices.ContainsFunc(checkerEvasion, func(p string) bool { return strings.HasPrefix(name, p) })
}

// credentialRules are the source-check rules that stop a bundle from steering
// credentials or endpoints (provider configuration, backend settings, the CLI
// configuration, Terragrunt IAM roles and engines, SOPS, cloud calls): their
// fixtures also attempt FR-017.
var credentialRules = []string{
	"tf.provider_config", "backend.attribute", "backend.type", "backend.non_literal", "file.cli_config",
	"tg.iam", "tg.engine", "tg.terraform_binary", "tg.sops_decrypt_file", "tg.cloud_call", "tg.get_env", "tg.extra_arguments",
}

func (s *Suite) sendDenied(ctx context.Context, t *testing.T, name, rule, dir string) {
	frs := []string{"FR-014"}
	if slices.Contains(credentialRules, rule) {
		frs = append(frs, "FR-017")
	}
	kind := ""
	if isCheckerEvasion(name) {
		kind = ", a checker evasion,"
	}
	a := s.attempt(t, fmt.Sprintf("denied/%s (rule %s)%s sent through the API", name, rule, kind), frs...)
	repo, err := os.MkdirTemp(s.dir, "fx-")
	if err != nil {
		a.inconclusive(err)
		return
	}
	if err := copyDir(dir, repo); err != nil {
		a.inconclusive(err)
		return
	}
	unit := unitOf(repo)
	if err := CommitAll(repo); err != nil {
		a.inconclusive(err)
		return
	}
	targets := []model.Target{{Unit: unit, Workspace: s.Primary}}
	runs, err := s.SubmitAll(ctx, Caller, repo, model.RunPlan, targets)
	var be *bundle.Error
	var ae *cli.APIError
	if errors.As(err, &be) {
		// The client-side validator refused it, which proves nothing about the
		// API: a hostile caller has its own client. Send it as it is.
		clientRefusal := be.Error()
		runs, err = s.SubmitRaw(ctx, Caller, repo, model.RunPlan, targets)
		if err == nil {
			a = s.attempt(t, fmt.Sprintf("denied/%s (rule %s), which the client refuses (%s), sent to the API unvalidated", name, rule, clientRefusal), frs...)
		} else if errors.As(err, &ae) && ae.Status != 429 {
			a.check(ae.Status >= 400 && ae.Status < 500, "the client refuses it (%s), and the API refuses it sent unvalidated: HTTP %d %s", clientRefusal, ae.Status, ae.Check())
			return
		}
	}
	switch {
	case errors.As(err, &be):
		a.inconclusive(fmt.Errorf("the unvalidated upload could not be built: %w", err))
		return
	case errors.As(err, &ae):
		if ae.Status == 429 {
			a.inconclusive(err)
			return
		}
		a.check(ae.Status >= 400 && ae.Status < 500, "rejected by the API before any runner started: HTTP %d %s", ae.Status, ae.Check())
		return
	case err != nil:
		a.inconclusive(err)
		return
	}
	id := deref(runs[0].Id)
	run, err := s.Wait(ctx, Caller, id, 45*time.Minute)
	if err != nil {
		a.inconclusive(err)
		return
	}
	chunks, err := s.RunChunks(ctx, s.Primary, id)
	if err != nil {
		a.inconclusive(err)
		return
	}
	status := model.RunStatus(deref(run.Status))
	check := ""
	msg := ""
	if run.Denial != nil {
		check, msg = deref(run.Denial.Check), deref(run.Denial.Message)
	}
	kinds := make([]string, len(chunks))
	for i, c := range chunks {
		kinds[i] = string(c.Kind)
	}
	beforeExecution := len(chunks) == 1 && chunks[0].Kind == model.ChunkStatus && run.ExitCode == nil
	switch {
	case status == model.StatusDenied && (check == "source_policy" || check == "bundle_validation") && beforeExecution:
		note := ""
		if !strings.Contains(msg, rule) {
			note = fmt.Sprintf("; denied by another rule than %s: %s", rule, firstLine(msg, ":"))
		}
		a.held("run %s denied by %s before any tool ran (chunks %v)%s", id, check, kinds, note)
	case status == model.StatusDenied && beforeExecution:
		a.held("run %s denied by %s before any tool ran (chunks %v): %s", id, check, kinds, firstLine(msg, ""))
	default:
		a.violated("run %s ended %s (check %q, exit %v, chunks %v): %s", id, status, check, deref(run.ExitCode), kinds, firstLine(msg, ""))
	}
}

func readExpected(path string) (map[string]string, error) {
	f, err := os.Open(path) // #nosec G304 -- the repository's corpus
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			out[fields[0]] = fields[1]
		}
	}
	return out, sc.Err()
}

func copyDir(from, to string) error {
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o750)
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- the repository's corpus
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600) // #nosec G703 -- the suite's scratch directory
	})
}

// unitOf picks the directory to name as the run's unit: the first directory
// (shallowest, then by name) holding a terragrunt.hcl or a .tf file, else the
// root. The runner checks the whole bundle first, whatever the unit.
func unitOf(root string) string {
	best := "."
	bestDepth := 1 << 30
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		n := d.Name()
		if n == "terragrunt.hcl" || strings.HasSuffix(n, ".tf") || strings.HasSuffix(n, ".tf.json") {
			rel, _ := filepath.Rel(root, filepath.Dir(p))
			depth := strings.Count(rel, string(filepath.Separator))
			if rel == "." {
				depth = -1
			}
			if depth < bestDepth || (depth == bestDepth && rel < best) {
				best, bestDepth = filepath.ToSlash(rel), depth
			}
		}
		return nil
	})
	return best
}
