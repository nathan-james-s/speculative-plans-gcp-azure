package sourcecheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// Limits on what the check reads. The bundle validator enforces tighter limits;
// these only keep a working-tree check bounded.
const (
	MaxFileSize  = 4 << 20
	MaxTotalSize = 256 << 20
)

// Bundled reports whether a bundle-relative path belongs in a bundle: OpenTofu,
// Terragrunt, variable, lock, and data files, and no tool caches or metadata
// directories. Bundlers use it to choose files; Check reports any file for which it
// is false.
func Bundled(rel string, isDir bool) bool { return rules.Bundled(rel, isDir) }

// check is the source check of an extracted bundle. Every file it can't place is
// a finding: there is no mode that skips files, so nothing it is given goes
// unchecked.
func check(root string, catalog model.ApprovedCatalog, opts Options) (Result, error) {
	files, findings, err := readBundle(root)
	if err != nil {
		return Result{}, err
	}
	out := rules.Run(rules.Input{
		Files:         files,
		Catalog:       catalog,
		Workspace:     opts.Workspace,
		SameWorkspace: opts.SameWorkspace,
	})
	findings = append(findings, out...)
	return Result{Findings: sortFindings(findings)}, nil
}

// readBundle reads every regular file under root through an os.Root, so no path
// can escape it. Symbolic links are reported and never followed; hard links,
// special files, and tool directories are reported and not read.
func readBundle(root string) (map[string][]byte, []apierr.Finding, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, fmt.Errorf("sourcecheck: open bundle: %w", err)
	}
	defer r.Close()
	files := map[string][]byte{}
	var findings []apierr.Finding
	report := func(rel, rule, msg string) {
		findings = append(findings, apierr.Finding{File: rel, Rule: rule, Message: msg})
	}
	var total int64
	err = fs.WalkDir(r.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		typ := d.Type()
		switch {
		case typ&fs.ModeSymlink != 0:
			report(rel, rules.FileSymlink, "symbolic links can point outside the bundle; replace the link with the file or directory itself")
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.IsDir():
			if !rules.Bundled(rel, true) {
				rule, msg := rules.CheckPath(rel, true)
				report(rel, rule, msg)
				return fs.SkipDir
			}
			if rule, msg := rules.CheckPath(rel, true); rule != "" {
				report(rel, rule, msg)
				return fs.SkipDir
			}
			return nil
		case !typ.IsRegular():
			report(rel, rules.FileSpecial, "only regular files may be in the bundle; remove this device, pipe, or socket")
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if linkCount(info) > 1 {
			report(rel, rules.FileHardlink, "the file has more than one hard link, so it may be shared with a file outside the bundle; copy it instead")
			return nil
		}
		if info.Size() > MaxFileSize {
			report(rel, rules.FileTooLarge, fmt.Sprintf("the file is larger than %d bytes; remove it from the bundle", MaxFileSize))
			return nil
		}
		total += info.Size()
		if total > MaxTotalSize {
			return errTooLarge
		}
		src, err := r.ReadFile(rel)
		if err != nil {
			return err
		}
		files[path.Clean(rel)] = src
		return nil
	})
	if errors.Is(err, errTooLarge) {
		return nil, nil, fmt.Errorf("sourcecheck: bundle is larger than %d bytes", MaxTotalSize)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("sourcecheck: read bundle: %w", err)
	}
	return files, findings, nil
}

var errTooLarge = errors.New("too large")

func sortFindings(f []apierr.Finding) []apierr.Finding {
	// rules.Run already sorts its own findings; merge the file-walk findings in.
	out := append([]apierr.Finding(nil), f...)
	sortByFileLineRule(out)
	return out
}
