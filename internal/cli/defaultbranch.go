package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// A drift check uses the latest commit of the remote's default branch (the
// owner's rule; contracts/cli-mcp.md "Drift checks"), never the working tree:
// what is deployed comes from that branch, so drift is measured against it, and
// uncommitted or unpushed work can't make a check pass or fail. The commit's
// tree is read from git's object store after a fetch, so local files and local
// commits play no part.

// gitConfigRemote and gitConfigBranch are the per-repository git config keys
// that name the remote and its default branch when the flags don't.
const (
	gitConfigRemote = "iac.driftRemote"
	gitConfigBranch = "iac.driftBranch"
	defaultRemote   = "origin"
)

// upstream is the commit a drift check uses.
type upstream struct {
	remote, branch string
	commit         string
	committed      time.Time
	url            string // redacted
}

func (u upstream) ref() string { return u.remote + "/" + u.branch }

// remoteName is a safe git remote name: it can't be taken for an option.
var remoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// gitNet runs a git command that may reach the network. It never prompts: a
// drift check also runs inside the MCP server, whose stdin is the protocol.
func gitNet(ctx context.Context, root string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...) // #nosec G204 -- fixed git subcommands; names validated
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

// gitConfig returns a git config value of the repository, or "".
func gitConfig(ctx context.Context, root, key string) string {
	out, err := git(ctx, root, "config", "--get", key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// resolveUpstream finds the remote and its default branch, fetches the branch,
// and returns its latest commit. remote and branch are the flags, if given.
func resolveUpstream(ctx context.Context, root, remote, branch string) (upstream, error) {
	u := upstream{remote: remote, branch: branch}
	if u.remote == "" {
		u.remote = gitConfig(ctx, root, gitConfigRemote)
	}
	if u.remote == "" {
		u.remote = defaultRemote
	}
	if !remoteName.MatchString(u.remote) {
		return u, usageErrorf("%q is not a git remote name", u.remote)
	}
	url, err := git(ctx, root, "remote", "get-url", u.remote)
	if err != nil {
		return u, usageErrorf("a drift check uses the latest commit of the remote's default branch, and this repository has no remote %q; "+
			"pass --remote, or set it with git config %s", u.remote, gitConfigRemote)
	}
	u.url = redactRemote(strings.TrimSpace(string(url)))

	if u.branch == "" {
		u.branch = gitConfig(ctx, root, gitConfigBranch)
	}
	if u.branch == "" {
		u.branch = remoteHead(ctx, root, u.remote)
	}
	if u.branch == "" {
		return u, usageErrorf("could not tell which branch is the default branch of remote %q; pass --branch, set it with git config %s, "+
			"or run: git remote set-head %s --auto", u.remote, gitConfigBranch, u.remote)
	}
	if strings.HasPrefix(u.branch, "-") {
		return u, usageErrorf("%q is not a branch name", u.branch)
	}
	if _, err := git(ctx, root, "check-ref-format", "refs/heads/"+u.branch); err != nil {
		return u, usageErrorf("%q is not a branch name", u.branch)
	}

	tracking := "refs/remotes/" + u.remote + "/" + u.branch
	if _, err := gitNet(ctx, root, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head",
		u.remote, "+refs/heads/"+u.branch+":"+tracking); err != nil {
		return u, fmt.Errorf("fetching the default branch %s from remote %s failed, and a drift check needs its latest commit, so nothing was sent: %w",
			u.branch, u.remote, err)
	}
	out, err := git(ctx, root, "rev-parse", "--verify", "--quiet", tracking+"^{commit}")
	if err != nil {
		return u, fmt.Errorf("the fetched branch %s has no commit: %w", u.ref(), err)
	}
	u.commit = strings.TrimSpace(string(out))
	if !commitID.MatchString(u.commit) {
		return u, fmt.Errorf("git reported %q as the commit of %s", u.commit, u.ref())
	}
	out, err = git(ctx, root, "show", "-s", "--format=%cI", u.commit)
	if err != nil {
		return u, err
	}
	if u.committed, err = time.Parse(time.RFC3339, strings.TrimSpace(string(out))); err != nil {
		return u, fmt.Errorf("reading the commit time of %s: %w", u.commit, err)
	}
	return u, nil
}

// remoteHead returns the remote's default branch: from its HEAD as last
// fetched (set by clone or `git remote set-head`), else by asking the remote.
func remoteHead(ctx context.Context, root, remote string) string {
	if out, err := git(ctx, root, "symbolic-ref", "--quiet", "refs/remotes/"+remote+"/HEAD"); err == nil {
		if b, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "refs/remotes/"+remote+"/"); ok {
			return b
		}
	}
	out, err := gitNet(ctx, root, "ls-remote", "--symref", remote, "HEAD")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		// "ref: refs/heads/main\tHEAD"
		if ref, ok := strings.CutPrefix(line, "ref: "); ok {
			ref, _, _ = strings.Cut(ref, "\t")
			if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
				return b
			}
		}
	}
	return ""
}

// localDifference describes what in the working tree a drift check of u
// leaves out: uncommitted changes, and local commits not on the branch.
func localDifference(ctx context.Context, root string, u upstream) []string {
	var out []string
	if st, err := git(ctx, root, "status", "--porcelain"); err == nil && len(bytes.TrimSpace(st)) > 0 {
		out = append(out, "the working tree has uncommitted changes")
	}
	if n, err := git(ctx, root, "rev-list", "--count", u.commit+"..HEAD"); err == nil {
		if c, _ := strconv.Atoi(strings.TrimSpace(string(n))); c > 0 {
			out = append(out, fmt.Sprintf("HEAD has %d commit(s) not on %s", c, u.ref()))
		}
	}
	return out
}

// exportCommit writes the infrastructure files of commit's tree under dst and
// returns their repo-relative paths, how many other files the tree has, and
// warnings. File modes are kept (an executable or a link is refused by the
// bundle rules as it is in a working tree); submodules are left out with a
// warning.
func exportCommit(ctx context.Context, root, commit, dst string) (paths []string, omitted int, warnings []string, err error) {
	listing, err := git(ctx, root, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, 0, nil, err
	}
	type entry struct{ mode, object, path string }
	var want []entry
	for _, rec := range splitZ(listing) {
		// "<mode> <type> <object>\t<path>"
		meta, p, ok := strings.Cut(rec, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, 0, nil, fmt.Errorf("unexpected git ls-tree output %q", rec)
		}
		switch {
		case fields[1] == "commit":
			warnings = append(warnings, fmt.Sprintf("submodule %s is not bundled; check it from its own repository", p))
		case fields[1] != "blob":
		case excludedPath(p) || !isInfraFile(p):
			omitted++
		default:
			want = append(want, entry{mode: fields[0], object: fields[2], path: p})
		}
	}

	dir, err := os.OpenRoot(dst)
	if err != nil {
		return nil, 0, nil, err
	}
	defer dir.Close()
	cmd := exec.CommandContext(ctx, "git", "-C", root, "cat-file", "--batch") // #nosec G204 -- fixed git subcommand
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, 0, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, 0, nil, err
	}
	go func() {
		w := bufio.NewWriter(stdin)
		for _, e := range want {
			_, _ = w.WriteString(e.object + "\n")
		}
		_ = w.Flush()
		_ = stdin.Close()
	}()
	r := bufio.NewReader(stdout)
	readErr := func() error {
		for _, e := range want {
			header, err := r.ReadString('\n')
			if err != nil {
				return fmt.Errorf("reading %s from git: %w", e.path, err)
			}
			f := strings.Fields(header)
			if len(f) != 3 || f[1] != "blob" {
				return fmt.Errorf("git cat-file: unexpected answer %q for %s", strings.TrimSpace(header), e.path)
			}
			size, err := strconv.ParseInt(f[2], 10, 64)
			if err != nil || size < 0 {
				return fmt.Errorf("git cat-file: bad size for %s", e.path)
			}
			if err := writeBlob(dir, e.path, e.mode, io.LimitReader(r, size), size); err != nil {
				return err
			}
			if _, err := r.Discard(1); err != nil { // the newline after the content
				return err
			}
			paths = append(paths, e.path)
		}
		return nil
	}()
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, 0, nil, readErr
	}
	if waitErr != nil {
		return nil, 0, nil, fmt.Errorf("git cat-file: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return paths, omitted, warnings, nil
}

// writeBlob writes one file of a commit under dir, with its git mode.
func writeBlob(dir *os.Root, rel, mode string, r io.Reader, size int64) error {
	native := filepath.FromSlash(rel)
	if d := path.Dir(rel); d != "." {
		if err := dir.MkdirAll(filepath.FromSlash(d), 0o750); err != nil {
			return err
		}
	}
	if mode == "120000" {
		target, err := io.ReadAll(io.LimitReader(r, 4096))
		if err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, r); err != nil {
			return err
		}
		return dir.Symlink(string(target), native)
	}
	perm := os.FileMode(0o600)
	if mode == "100755" {
		perm = 0o700
	}
	f, err := dir.OpenFile(native, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("%s: git returned %d of %d bytes", rel, n, size)
	}
	return err
}

// inCommit reports whether the repo-relative directory scope is in commit's tree.
func inCommit(ctx context.Context, root, commit, scope string) bool {
	if scope == "." {
		return true
	}
	out, err := git(ctx, root, "cat-file", "-t", commit+":"+scope)
	return err == nil && strings.TrimSpace(string(out)) == "tree"
}

// openUpstream bundles the latest commit of the remote's default branch for
// a drift check of dir: the tree as committed, written to a private directory
// that every local step reads, so what is checked is what is uploaded.
func (a *App) openUpstream(ctx context.Context, dir, remote, branch string) (*workTree, upstream, error) {
	var u upstream
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, u, usageErrorf("%v", err)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return nil, u, usageErrorf("%s is not a directory", dir)
	}
	root, ok := findRoot(abs)
	if !ok {
		return nil, u, usageErrorf("a drift check uses the latest commit of the remote's default branch, and %s is not in a git repository", dir)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return nil, u, usageErrorf("%v", err)
	}
	scope := filepath.ToSlash(rel)
	if u, err = resolveUpstream(ctx, root, remote, branch); err != nil {
		return nil, u, err
	}
	if !inCommit(ctx, root, u.commit, scope) {
		return nil, u, usageErrorf("%s is not in commit %s, the latest of %s; a drift check only checks what is pushed to the default branch",
			scope, short(u.commit), u.ref())
	}
	tmp, err := os.MkdirTemp("", "iac-commit-")
	if err != nil {
		return nil, u, err
	}
	t := &workTree{scope: scope, dir: tmp}
	paths, omitted, warnings, err := exportCommit(ctx, root, u.commit, tmp)
	if err == nil {
		t.bundle, err = packFiles(tmp, paths, a.Limits)
	}
	if err != nil {
		t.cleanup()
		var be *BundleError
		if errors.As(err, &be) {
			return nil, u, withCode(ExitUsage, fmt.Errorf("commit %s of %s cannot be bundled:\n  %s", short(u.commit), u.ref(), strings.Join(be.Problems, "\n  ")))
		}
		return nil, u, err
	}
	t.bundle.Omitted += omitted
	t.bundle.Warnings = warnings
	t.bundle.Source = model.BundleSource{Remote: u.url, Revision: u.commit}
	for _, w := range warnings {
		a.warn("%s", w)
	}
	if len(t.bundle.Files) == 0 {
		t.cleanup()
		return nil, u, usageErrorf("no infrastructure files in commit %s of %s", short(u.commit), u.ref())
	}
	fmt.Fprintf(a.Stderr, "drift check of %s at commit %s (committed %s), fetched just now; uncommitted and unpushed changes are never part of a drift check\n",
		sanitize(u.ref()), u.commit, u.committed.UTC().Format(time.RFC3339))
	for _, d := range localDifference(ctx, root, u) {
		a.warn("%s; it is not part of this check", d)
	}
	a.reportOmitted(t.bundle)
	return t, u, nil
}

func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}
