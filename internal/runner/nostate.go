package runner

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Units with no state (research.md R8). Both the azurerm and gcs backends take a
// lock and write an empty state when no state object exists, even with
// -lock=false, and a read-only identity can't do either. So when the state object
// is absent the runner plans a rewritten working copy whose backend is a local
// file inside the run's temporary directory. Planning against empty state is
// exactly what the real backend would have done.
//
// The rewrite is an override file, which replaces the unit's backend block. The
// source check denies override files in submitted code, and the runner checks
// again here, so the platform's override is the only one.

// localBackendFile is the override file the runner writes.
const localBackendFile = "zz_specplan_local_backend_override.tf"

// isOverrideFile reports whether OpenTofu treats a file name as an override file.
func isOverrideFile(name string) bool {
	for _, ext := range []string{".tf", ".tofu", ".tf.json", ".tofu.json"} {
		if base, ok := strings.CutSuffix(name, ext); ok {
			return base == "override" || strings.HasSuffix(base, "_override")
		}
	}
	return false
}

// rewriteToLocalBackend writes the override into unitDir. statePath is the local
// state file, outside the bundle.
func rewriteToLocalBackend(unitDir, statePath string) error {
	entries, err := os.ReadDir(unitDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if isOverrideFile(e.Name()) {
			return fmt.Errorf("unit already contains override file %q", e.Name())
		}
	}
	return os.WriteFile(filepath.Join(unitDir, localBackendFile), localBackendContent(statePath), 0o644) // #nosec G306 -- no secrets
}

// rewriteToLocalBackend writes the override and remembers it as the runner's
// own, so the code checks leave exactly that file out wherever Terragrunt
// copies it.
func (p *pipeline) rewriteToLocalBackend(unitDir, statePath string) error {
	if err := rewriteToLocalBackend(unitDir, statePath); err != nil {
		return err
	}
	p.ownOverrideFor(statePath)
	return nil
}

// ownOverrideFor records the override for statePath as the runner's own.
func (p *pipeline) ownOverrideFor(statePath string) {
	if p.overrides == nil {
		p.overrides = map[string]bool{}
	}
	p.overrides[string(localBackendContent(statePath))] = true
}

// ownOverride reports whether a file is one of the runner's own overrides.
func (p *pipeline) ownOverride(rel string, data []byte) bool {
	return path.Base(rel) == localBackendFile && p.overrides[string(data)]
}

// localBackendContent is the override the runner writes for a unit planned on
// a local backend at statePath.
func localBackendContent(statePath string) []byte {
	return []byte(fmt.Sprintf(`# Written by the platform runner: this unit has no state yet, so it is planned
# against an empty local state that is discarded when the run ends.
terraform {
  backend "local" {
    path = %s
  }
}
`, hclString(statePath)))
}

// hclString quotes a runner-chosen path as an HCL string literal, escaping
// template sequences.
func hclString(s string) string {
	q := strconv.Quote(s)
	q = strings.ReplaceAll(q, "${", "$${")
	return strings.ReplaceAll(q, "%{", "%%{")
}

// writeTofuShim writes the tofu wrapper Terragrunt uses for units planned on an
// in-run local backend. A Terragrunt `remote_state` block without `generate`
// makes Terragrunt pass the backend settings to `init` as -backend-config
// arguments, which a local backend rejects; the shim drops exactly those
// arguments and runs the real binary.
//
// It drops them only when tofu runs inside one of localDirs (the directories the
// runner rewrote, where Terragrunt also keeps its cache). A dependency whose
// outputs Terragrunt reads from a real backend runs elsewhere and keeps them.
func writeTofuShim(path, tofu string, localDirs []string) error {
	if strings.ContainsAny(tofu, "'\n") {
		return fmt.Errorf("tofu path %q can't be quoted for the shim", tofu)
	}
	if len(localDirs) == 0 {
		return fmt.Errorf("the shim needs at least one directory")
	}
	patterns := make([]string, 0, len(localDirs))
	for _, d := range localDirs {
		if !filepath.IsAbs(d) || strings.ContainsAny(d, "\n\r\x00") {
			return fmt.Errorf("directory %q can't be used in the shim", d)
		}
		// Quoted pattern text is literal in a case pattern; only the trailing /*
		// is a glob.
		patterns = append(patterns, shellQuote(strings.TrimSuffix(d, "/"))+"/*")
	}
	script := `#!/bin/sh
# Written by the platform runner for units planned on an in-run local backend.
# See nostate.go.
drop=
case "$(pwd -P)/" in
  ` + strings.Join(patterns, "|") + `) drop=1 ;;
esac
for a do
  shift
  case "$a" in
    -backend-config=*) [ -n "$drop" ] || set -- "$@" "$a" ;;
    *) set -- "$@" "$a" ;;
  esac
done
exec '` + tofu + `' "$@"
`
	return os.WriteFile(path, []byte(script), 0o555) // #nosec G306 -- an executable the tool user runs
}

// shellQuote quotes s as one single-quoted sh word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
