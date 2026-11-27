package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// The downloaded-code gate (FR-014; Principle III). It runs after each unit's
// `init` and before anything plans it, for every operation (plan,
// drift_refresh, drift_full, generate): `init` downloads every remote module
// and what those call in turn, and for a Terragrunt unit with a remote
// terraform.source, Terragrunt downloads the root module itself. None of that
// was in the bundle the source check saw, so it is checked here with the same
// rules (sourcecheck.CheckDownloaded), and any finding denies the run with
// check source_policy before the plan runs.
//
// Where the code is:
//   - a plain root, or a Terragrunt unit with no terraform.source, runs in its
//     own directory: the modules are under <unit>/.terraform/modules;
//   - a Terragrunt unit with a terraform.source runs in a copy under
//     <unit>/.terragrunt-cache/<hash>/<hash>/...: the root package there is
//     checked too, whether the source was remote or a local path (a local
//     source's copy passed the bundle check already and passes again).
//
// Terragrunt's own reads of dependency outputs (only when every dependency is
// in this workspace) initialise those dependencies, which also downloads their
// modules, but never plans them: `output` reads state, and no module code is
// evaluated. Those modules are checked too, before the unit's init and again
// after it (checkDependencyDownloads in generated.go).

// tgCache is Terragrunt's download directory in a unit.
const tgCache = ".terragrunt-cache"

// checkDownloads checks what init downloaded for u, and what was downloaded
// for its dependencies (generated.go). It returns a stop that denies the run,
// or nil.
func (p *pipeline) checkDownloads(u *unitRun) *stop {
	targets, err := downloadTargets(u)
	if err != nil {
		p.log.Error("finding the code init downloaded", "error", err)
		return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code downloaded at init for unit %q could not be found to be checked, so the run is denied.", u.unit.Dir))
	}
	var findings []string
	for _, t := range targets {
		t.Skip = p.ownOverride
		if t.Root == u.dir {
			// The unit runs in place: its local modules may sit anywhere in
			// the bundle, and the shape rule needs them in view to follow
			// what they pass to the modules init downloaded.
			t.Tree = p.root
		}
		res, err := sourcecheck.CheckDownloaded(t, p.cfg.Catalog)
		if err != nil {
			p.log.Error("checking downloaded code", "error", err)
			return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code downloaded at init for unit %q could not be checked, so the run is denied.", u.unit.Dir))
		}
		rel, err := filepath.Rel(u.dir, t.Root) // "." or ".terragrunt-cache/<hash>/<hash>"
		if err != nil {
			return denied(apierr.CheckSourcePolicy, "The code downloaded at init could not be located.")
		}
		base := path.Join(u.unit.Dir, filepath.ToSlash(rel))
		for _, f := range res.Findings {
			findings = append(findings, formatFinding(path.Join(base, f.File), f))
		}
	}
	if len(findings) > 0 {
		return findingsDenial(fmt.Sprintf("The source check denied code downloaded at init for unit %q (%d finding(s)); nothing was planned:", u.unit.Dir, len(findings)), findings)
	}
	// Init of a unit that reads dependency outputs initialises those
	// dependencies again.
	return p.checkDependencyDownloads()
}

// downloadTargets says where init ran for u and what it downloaded.
func downloadTargets(u *unitRun) ([]sourcecheck.Downloaded, error) {
	own := sourcecheck.Downloaded{Root: u.dir, WorkDir: "."}
	if !u.unit.Terragrunt {
		return []sourcecheck.Downloaded{own}, nil
	}
	cache := filepath.Join(u.dir, tgCache)
	info, err := os.Lstat(cache)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return []sourcecheck.Downloaded{own}, nil
	case err != nil:
		return nil, err
	case !info.IsDir():
		return nil, fmt.Errorf("%s is not a directory", tgCache)
	}
	out, err := cacheWorkDirs(cache)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no initialised working directory", tgCache)
	}
	return out, nil
}

// cacheWorkDirs finds the initialised working directories in a Terragrunt
// cache: .terragrunt-cache/<hash>/<hash>/<subdir...>/.terraform. Each
// directory holding a .terraform is a working directory; its package, the
// downloaded root, is the second level.
func cacheWorkDirs(cache string) ([]sourcecheck.Downloaded, error) {
	root, err := os.OpenRoot(cache)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out []sourcecheck.Downloaded
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() || d.Name() != ".terraform" {
			return nil
		}
		work := path.Dir(rel)
		parts := strings.Split(work, "/")
		if len(parts) < 2 {
			return fmt.Errorf("unexpected Terragrunt working directory %q", work)
		}
		pkg := path.Join(parts[0], parts[1])
		out = append(out, sourcecheck.Downloaded{
			Root: filepath.Join(cache, filepath.FromSlash(pkg)), WorkDir: within(pkg, work), RootDownloaded: true,
		})
		return fs.SkipDir
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root+out[i].WorkDir < out[j].Root+out[j].WorkDir })
	return out, nil
}

// within returns p relative to root ("." for root itself); both are clean.
func within(root, p string) string {
	if p == root {
		return "."
	}
	return strings.TrimPrefix(p, root+"/")
}
