package sourcecheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// Code downloaded at init (FR-014; constitution Principle III). The bundle's
// check covers the module calls in the bundle, but `tofu init` then downloads
// every remote module, and everything those modules call in turn, and
// Terragrunt downloads a remote terraform.source as the unit's root module.
// None of that is in the bundle, and all of it is evaluated by the plan. So
// after init and before any plan, the runner checks it with the same rules:
//
//   - every module in OpenTofu's manifest (.terraform/modules/modules.json)
//     whose source is remote, nested ones included, must be on the module
//     source allowlist;
//   - every downloaded package is checked like a bundle: the OpenTofu files of
//     each module directory the manifest says is used, and every data file the
//     package holds (templates and files those modules may read), by the same
//     allowlists (providers, provisioners, data sources and their hosts,
//     functions, paths, backends, override files, links);
//   - with a remote Terragrunt source, the root module and its local modules,
//     as downloaded, too.
//
// The download itself has happened by then (the egress allowlist is what
// limits where from); nothing downloaded is evaluated before it passes. The
// check fails closed: a manifest that is missing when modules were installed,
// can't be read, or places a module outside the working directory is a
// finding.

// maxManifest caps the module manifest.
const maxManifest = 4 << 20

// Downloaded describes what init downloaded for one root module.
type Downloaded struct {
	// Root is the directory everything is read under, through an os.Root: the
	// unit's directory, or the Terragrunt download directory that holds the
	// root module.
	Root string
	// WorkDir is the root module's directory, where init ran, relative to Root.
	WorkDir string
	// RootDownloaded reports that the root module itself was downloaded (a
	// remote Terragrunt terraform.source), so it and the local modules it calls
	// are checked as a package rooted at Root.
	RootDownloaded bool
	// Skip reports a file the platform wrote itself (rel is relative to Root),
	// which is left out of the check. Nil skips nothing. The shape rule's
	// pass over the module tree (shapes) reads every OpenTofu file of each
	// module directory whatever Skip says: a file left out here was checked
	// before, but its declarations still decide what other files mean.
	Skip func(rel string, data []byte) bool
	// Tree, when set, is a directory that holds Root, under which local modules
	// the root module calls may sit (the bundle's working copy). The shape
	// rule's pass over the module tree reads them there. Empty means Root.
	Tree string
}

// manifestRecord is one module in OpenTofu's manifest.
type manifestRecord struct {
	Key     string `json:"Key"`
	Source  string `json:"Source"`
	Version string `json:"Version"`
	Dir     string `json:"Dir"`
}

// pkg is one downloaded package: a directory under .terraform/modules, or the
// downloaded root.
type pkg struct {
	root    string          // relative to Downloaded.Root; "." for the root package
	used    map[string]bool // module directories, relative to root
	modules []string        // "module.<key> (<source>)"
}

// CheckDownloaded checks the modules init downloaded for one root module, and
// with RootDownloaded the root module's own package. Findings' paths are
// relative to d.Root. An error means the check could not run, and the code
// must be treated as denied.
func CheckDownloaded(d Downloaded, catalog model.ApprovedCatalog) (Result, error) {
	r, err := os.OpenRoot(d.Root)
	if err != nil {
		return Result{}, fmt.Errorf("sourcecheck: open %s: %w", d.Root, err)
	}
	defer r.Close()
	work := path.Clean(d.WorkDir)
	if !inside(work) {
		return Result{}, fmt.Errorf("sourcecheck: working directory %q is outside the root", d.WorkDir)
	}
	var findings []apierr.Finding
	add := func(file, rule, msg string) {
		findings = append(findings, apierr.Finding{File: file, Rule: rule, Message: msg})
	}

	modulesDir := path.Join(work, ".terraform", "modules")
	manifest := path.Join(modulesDir, "modules.json")
	records, present, err := readManifest(r, manifest)
	switch {
	case err != nil:
		add(manifest, rules.ModuleManifest, "OpenTofu's module manifest could not be read: "+err.Error())
		return Result{Findings: sortFindings(findings)}, nil
	case !present:
		if _, err := r.Lstat(modulesDir); err == nil {
			add(manifest, rules.ModuleManifest, "modules were installed but OpenTofu's module manifest is missing, so they can't be checked")
			return Result{Findings: sortFindings(findings)}, nil
		}
	}

	pkgs := map[string]*pkg{}
	pkgOf := func(root string) *pkg {
		p, ok := pkgs[root]
		if !ok {
			p = &pkg{root: root, used: map[string]bool{}}
			pkgs[root] = p
		}
		return p
	}
	if d.RootDownloaded {
		p := pkgOf(".")
		p.used[work] = true
		p.modules = append(p.modules, "the root module (Terragrunt terraform.source)")
	}
	// A module called by a downloaded module is part of downloaded code too,
	// wherever the manifest says it is.
	fetched := map[string]bool{}
	for _, rec := range records {
		dir := path.Clean(path.Join(work, strings.ReplaceAll(rec.Dir, `\`, "/")))
		fetched[rec.Key] = strings.HasPrefix(dir, modulesDir+"/")
	}
	for _, rec := range records {
		if rec.Key == "" {
			continue // the root module
		}
		if parent, _, ok := cutLast(rec.Key, "."); ok && fetched[parent] && !fetched[rec.Key] {
			add(manifest, rules.ModuleManifest, fmt.Sprintf("module.%s is called by a downloaded module but installed at %q, outside .terraform/modules",
				strings.ReplaceAll(rec.Key, ".", ".module."), rec.Dir))
			continue
		}
		name := fmt.Sprintf("module.%s (source %q)", strings.ReplaceAll(rec.Key, ".", ".module."), rec.Source)
		dir := path.Clean(path.Join(work, strings.ReplaceAll(rec.Dir, `\`, "/")))
		if path.IsAbs(rec.Dir) {
			add(manifest, rules.ModuleManifest, fmt.Sprintf("%s is installed at the absolute path %q", name, rec.Dir))
			continue
		}
		rel, downloaded := strings.CutPrefix(dir, modulesDir+"/")
		local := rules.IsLocalSource(rec.Source)
		if (downloaded || !local || d.RootDownloaded) && !inside(dir) {
			// Only a local module of a root in the bundle may sit outside the
			// root module's directory (the bundle's check kept it in the bundle).
			add(manifest, rules.ModuleManifest, fmt.Sprintf("%s is installed at %q, outside the checked directory", name, rec.Dir))
			continue
		}
		if !local {
			if msg := rules.RemoteSourceProblem(rec.Source, catalog.ModuleSources); msg != "" {
				add(manifest, rules.ModuleSource, fmt.Sprintf("%s, downloaded at init: %s", name, msg))
			}
			if !downloaded {
				add(manifest, rules.ModuleManifest, fmt.Sprintf("%s has a remote source but is installed at %q, not under .terraform/modules", name, rec.Dir))
				continue
			}
		}
		switch {
		case downloaded:
			top, _, _ := strings.Cut(rel, "/")
			p := pkgOf(path.Join(modulesDir, top))
			p.used[within(p.root, dir)] = true
			p.modules = append(p.modules, name)
		case d.RootDownloaded:
			// A local module of the downloaded root package.
			p := pkgOf(".")
			p.used[dir] = true
			p.modules = append(p.modules, name)
		}
		// Otherwise a local module in the bundle, which the bundle's check covered.
	}

	roots := make([]string, 0, len(pkgs))
	for k := range pkgs {
		roots = append(roots, k)
	}
	sort.Strings(roots)
	for _, root := range roots {
		p := pkgs[root]
		files, walk, err := readPackage(r, p, d.Skip)
		if err != nil {
			return Result{}, err
		}
		// The shape rule needs each module's callers, so it runs once over the
		// whole tree below rather than per package.
		out := rules.Run(rules.Input{Files: files, Catalog: catalog, SkipShapes: true})
		for i := range out {
			out[i].File = path.Join(p.root, out[i].File)
		}
		out = append(walk, out...)
		if len(out) > 0 {
			sort.Strings(p.modules)
			add(p.root, rules.DownloadedModule, fmt.Sprintf("%s, downloaded at init, failed the source check (%d finding(s) below); nothing was planned",
				strings.Join(dedupe(p.modules), ", "), len(out)))
			findings = append(findings, out...)
		}
	}
	shaped, err := shapes(d, work, records)
	if err != nil {
		return Result{}, err
	}
	findings = append(findings, shaped...)
	return Result{Findings: sortFindings(findings)}, nil
}

// shapes applies the shape rule (rules.Shapes) to the whole module tree of
// the root module: its own directory and every module directory in the
// manifest, downloaded or local, so that a module's count and dynamic blocks
// are judged by what its callers pass it. A module directory outside the tree
// can't be read; a module it calls is then judged as a root, by its own
// declarations, and the bundle's check covered the local module itself.
// Findings' paths are relative to d.Root.
func shapes(d Downloaded, work string, records []manifestRecord) ([]apierr.Finding, error) {
	tree := d.Tree
	if tree == "" {
		tree = d.Root
	}
	rootInTree, err := filepath.Rel(tree, d.Root)
	if err != nil || !inside(filepath.ToSlash(rootInTree)) {
		return nil, fmt.Errorf("sourcecheck: %s is not under %s", d.Root, tree)
	}
	rootInTree = filepath.ToSlash(rootInTree)
	r, err := os.OpenRoot(tree)
	if err != nil {
		return nil, fmt.Errorf("sourcecheck: open %s: %w", tree, err)
	}
	defer r.Close()
	dirOf := map[string]string{"": path.Join(rootInTree, work)}
	for _, rec := range records {
		if rec.Key == "" {
			continue
		}
		dir := path.Clean(path.Join(rootInTree, work, strings.ReplaceAll(rec.Dir, `\`, "/")))
		if path.IsAbs(rec.Dir) || !inside(dir) {
			continue
		}
		dirOf[rec.Key] = dir
	}
	files := map[string][]byte{}
	var total int64
	read := map[string]bool{}
	for _, dir := range dirOf {
		if read[dir] {
			continue
		}
		read[dir] = true
		entries, err := fs.ReadDir(r.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("sourcecheck: read module directory %s: %w", dir, err)
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !rules.KindOf(e.Name()).IsTofu() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				return nil, err
			}
			if info.Size() > MaxFileSize {
				continue // reported by the package check
			}
			if total += info.Size(); total > MaxTotalSize {
				return nil, fmt.Errorf("sourcecheck: the module tree is larger than %d bytes", MaxTotalSize)
			}
			full := path.Join(dir, e.Name())
			data, err := r.ReadFile(full)
			if err != nil {
				return nil, err
			}
			files[full] = data
		}
	}
	calls := func(dir, name string) []string {
		var out []string
		for key, d := range dirOf {
			if key == "" {
				continue
			}
			parent, last, ok := cutLast(key, ".")
			if !ok {
				parent, last = "", key
			}
			if last == name && dirOf[parent] == dir {
				out = append(out, d)
			}
		}
		sort.Strings(out)
		return out
	}
	out := rules.Shapes(rules.Input{Files: files, ModuleDirs: calls})
	for i := range out {
		out[i].File = relTo(rootInTree, out[i].File)
	}
	return out, nil
}

// relTo returns the clean slash path p, relative to the same root as dir,
// as a path relative to dir.
func relTo(dir, p string) string {
	if dir == "." {
		return p
	}
	rel, err := filepath.Rel(filepath.FromSlash(dir), filepath.FromSlash(p))
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}

// within returns the clean path p relative to the directory root, which holds
// it ("." for root itself).
func within(root, p string) string {
	if root == "." || root == p {
		if root == p {
			return "."
		}
		return p
	}
	return strings.TrimPrefix(p, root+"/")
}

// cutLast slices s around the last sep.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// inside reports whether a clean relative path stays under its root.
func inside(p string) bool {
	return !path.IsAbs(p) && p != ".." && !strings.HasPrefix(p, "../")
}

func dedupe(in []string) []string {
	out := in[:0]
	for i, s := range in {
		if i == 0 || s != in[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// readManifest reads OpenTofu's module manifest. present is false when there is
// none (no module was installed).
func readManifest(r *os.Root, rel string) (records []manifestRecord, present bool, err error) {
	info, err := r.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxManifest {
		return nil, true, errors.New("it is not a regular file of a sensible size")
	}
	data, err := r.ReadFile(rel)
	if err != nil {
		return nil, true, err
	}
	var m struct {
		Modules []manifestRecord `json:"Modules"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, true, fmt.Errorf("it is not valid JSON: %w", err)
	}
	return m.Modules, true, nil
}

// readPackage reads a package's files for the rules: OpenTofu files (and any
// file the bundle rules deny by name) in the module directories the manifest
// uses, and data files anywhere, which those modules may read. Other
// configuration (Terragrunt files, tests, variable files, lock files, and
// OpenTofu files of directories no module uses) is never loaded by a plan of
// this root and is left out. Links and special files anywhere are findings:
// a module may read any file of its package.
func readPackage(r *os.Root, p *pkg, skip func(string, []byte) bool) (map[string][]byte, []apierr.Finding, error) {
	files := map[string][]byte{}
	var findings []apierr.Finding
	report := func(rel, rule, msg string) {
		findings = append(findings, apierr.Finding{File: rel, Rule: rule, Message: msg})
	}
	var total int64
	err := fs.WalkDir(r.FS(), p.root, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == p.root {
			return nil
		}
		rel := within(p.root, full)
		typ := d.Type()
		switch {
		case d.IsDir():
			if _, tool := rules.ToolDir(d.Name()); tool {
				return fs.SkipDir // .git of a git package; nested .terraform is its own package
			}
			return nil
		case typ&fs.ModeSymlink != 0:
			report(full, rules.FileSymlink, "a downloaded module contains a symbolic link, which can point outside the module")
			return nil
		case !typ.IsRegular():
			report(full, rules.FileSpecial, "a downloaded module contains a special file")
			return nil
		}
		kind := rules.KindOf(rel)
		used := p.used[path.Dir(rel)]
		switch {
		case kind == rules.KindData:
		case used && (kind.IsTofu() || kind == rules.KindDenied):
		default:
			return nil
		}
		// Hard links are not findings here, unlike in a bundle: Terragrunt and
		// git link the files they fetch, and what the check reads is what the
		// plan reads, with no process in between.
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > MaxFileSize {
			report(full, rules.FileTooLarge, fmt.Sprintf("a downloaded file is larger than %d bytes", MaxFileSize))
			return nil
		}
		if total += info.Size(); total > MaxTotalSize {
			return errTooLarge
		}
		data, err := r.ReadFile(full)
		if err != nil {
			return err
		}
		if skip != nil && skip(full, data) {
			return nil
		}
		files[rel] = data
		return nil
	})
	if errors.Is(err, errTooLarge) {
		return nil, nil, fmt.Errorf("sourcecheck: downloaded module %s is larger than %d bytes", p.root, MaxTotalSize)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("sourcecheck: read downloaded module %s: %w", p.root, err)
	}
	return files, findings, nil
}
