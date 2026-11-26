package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// The initialised-backend check (contracts/runner.md, between steps 6 and 6b).
//
// The location rule approves the state location `terragrunt render` reports.
// What OpenTofu reads is the backend `init` configured, from a configuration
// Terragrunt evaluates again for init, plan and every later command. The source
// check denies the plain ways to make the two differ (a backend chosen by
// get_terraform_command(), the time, the environment, or a dependency's
// outputs), but the guarantee is here: after each unit's init, and before any
// plan, show or output reads state, the runner reads the backend OpenTofu
// recorded in every working directory it initialised for the unit
// (.terraform/terraform.tfstate) and denies the run, with check location_rule,
// unless it is exactly the approved location: the same backend type, account,
// container and key, or bucket and prefix, and no other setting but the ones a
// backend may set. A unit planned on the runner's in-run local backend must be
// on exactly that file.
//
// Later commands can't move the unit to another backend: OpenTofu refuses to
// run plan, show or providers schema, and refuses an init without -reconfigure
// or -migrate-state (neither of which the runner or Terragrunt passes), when the
// configured backend differs from the one recorded.
//
// Terragrunt reads a dependency's outputs (only when every dependency is in
// this workspace and has state) by running init and output in the dependency's
// working directory, or, when its remote_state generates the backend, in a new
// temporary directory each time, and it does so again for every command of the
// unit. So:
//   - the backend file of a temporary output directory, which the runner pins
//     byte for byte, is compared with the dependency's approved location before
//     it is pinned (allowDependencyDirs);
//   - each dependency working directory OpenTofu initialised while the unit was
//     prepared is checked the same way, and the runner keeps a copy of what it
//     verified;
//   - the unit's own commands then run with a guard in place of OpenTofu
//     (writeRunGuard) that starts OpenTofu in a dependency working directory
//     only while its recorded backend has exactly the verified bytes, before
//     and after an init, and in a temporary output directory only on a pinned
//     backend file and without -backend-config arguments.

// maxSavedBackend caps .terraform/terraform.tfstate, which the tool user wrote.
const maxSavedBackend = 1 << 20

// expectedBackend is the backend a working directory must have been
// initialised with: the approved state location, or, when local is set, the
// runner's own in-run local backend at that path.
type expectedBackend struct {
	ref   model.StateRef
	local string
}

func (e expectedBackend) String() string {
	if e.local != "" {
		return "the run's own local state"
	}
	return describeRef(e.ref)
}

// expectedFor is the backend of the unit or dependency at the bundle-relative
// dir whose approved location is ref.
func (p *pipeline) expectedFor(dir string, ref model.StateRef) expectedBackend {
	if l := p.localBackends[dir]; l != "" {
		return expectedBackend{local: l}
	}
	return expectedBackend{ref: ref}
}

// noteLocal records that the unit or dependency at dir is planned on the
// runner's local backend at statePath.
func (p *pipeline) noteLocal(dir, statePath string) {
	if p.localBackends == nil {
		p.localBackends = map[string]string{}
	}
	p.localBackends[dir] = statePath
}

// savedBackend reads the backend `init` recorded in a working directory. It
// reads through an os.Root (the tool user wrote it) and returns the file's
// bytes too. A missing file is fs.ErrNotExist. A selected workspace other than
// default is an error: it changes which state object the backend reads.
func savedBackend(dir string) (typ string, cfg map[string]any, raw []byte, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, nil, err
	}
	defer root.Close()
	name := filepath.Join(".terraform", "terraform.tfstate")
	info, err := root.Lstat(name)
	if err != nil {
		return "", nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSavedBackend {
		return "", nil, nil, errors.New("OpenTofu's record of the backend is not a regular file of a sensible size")
	}
	raw, err = root.ReadFile(name)
	if err != nil {
		return "", nil, nil, err
	}
	if env, err := root.ReadFile(filepath.Join(".terraform", "environment")); err == nil {
		if w := strings.TrimSpace(string(env)); w != "" && w != "default" {
			return "", nil, nil, fmt.Errorf("OpenTofu workspace %q is selected, not default", w)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", nil, nil, err
	}
	var doc struct {
		Backend *struct {
			Type   string                     `json:"type"`
			Config map[string]json.RawMessage `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", nil, nil, errors.New("OpenTofu's record of the backend could not be read")
	}
	if doc.Backend == nil || doc.Backend.Type == "" {
		return "", nil, nil, errors.New("OpenTofu recorded no backend")
	}
	cfg = map[string]any{}
	for k, v := range doc.Backend.Config {
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			return "", nil, nil, fmt.Errorf("backend setting %s could not be read", k)
		}
		cfg[k] = x
	}
	return doc.Backend.Type, cfg, raw, nil
}

// backendInFile returns the one backend a generated OpenTofu file declares,
// with its literal arguments.
func backendInFile(data []byte, name string) (string, map[string]any, error) {
	f, diags := hclsyntax.ParseConfig(data, name, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return "", nil, fmt.Errorf("%s does not parse", name)
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return "", nil, fmt.Errorf("%s does not parse", name)
	}
	typ := ""
	var cfg map[string]any
	for _, tb := range body.Blocks {
		if tb.Type != "terraform" {
			continue
		}
		for _, b := range tb.Body.Blocks {
			if b.Type != "backend" && b.Type != "cloud" {
				continue
			}
			if b.Type == "cloud" || len(b.Labels) != 1 || typ != "" {
				return "", nil, fmt.Errorf("%s does not declare exactly one backend", name)
			}
			if len(b.Body.Blocks) > 0 {
				return "", nil, fmt.Errorf("%s: the backend has a nested block", name)
			}
			typ, cfg = b.Labels[0], map[string]any{}
			for k, a := range b.Body.Attributes {
				v, diags := a.Expr.Value(nil)
				if diags.HasErrors() || !v.IsWhollyKnown() {
					return "", nil, fmt.Errorf("%s: backend argument %s is not a literal", name, k)
				}
				x, err := plainValue(v)
				if err != nil {
					return "", nil, fmt.Errorf("%s: backend argument %s: %w", name, k, err)
				}
				cfg[k] = x
			}
		}
	}
	if typ == "" {
		return "", nil, fmt.Errorf("%s declares no backend", name)
	}
	return typ, cfg, nil
}

// plainValue converts a literal to what encoding/json would decode it to.
func plainValue(v cty.Value) (any, error) {
	switch {
	case v.IsNull():
		return nil, nil
	case v.Type() == cty.String:
		return v.AsString(), nil
	case v.Type() == cty.Bool:
		return v.True(), nil
	case v.Type() == cty.Number:
		f, _ := v.AsBigFloat().Float64()
		return f, nil
	}
	return nil, errors.New("not a string, number or bool")
}

// unset reports whether a backend setting has no effect: null, false, empty,
// or zero.
func unset(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case string:
		return x == ""
	case float64:
		return x == 0
	}
	return false
}

// matchBackend reports how a backend differs from want, or nil when it is
// exactly the expected location.
func matchBackend(typ string, cfg map[string]any, want expectedBackend) error {
	text := func(key string) (string, error) {
		switch v := cfg[key].(type) {
		case nil:
			return "", nil
		case string:
			return v, nil
		}
		return "", fmt.Errorf("%s is not a string", key)
	}
	same := func(key, w string) error {
		got, err := text(key)
		if err != nil {
			return err
		}
		if got != w {
			return fmt.Errorf("%s is %q, not %q", key, got, w)
		}
		return nil
	}
	var wantType string
	var checks []error
	var allowed map[string]bool
	switch {
	case want.local != "":
		wantType = "local"
		allowed = map[string]bool{"path": true}
		if typ == wantType {
			checks = append(checks, same("path", want.local))
		}
	case want.ref.Backend == model.BackendAzureRM:
		wantType = "azurerm"
		allowed = rules.BackendAttributes[wantType]
		if typ == wantType {
			checks = append(checks, same("storage_account_name", want.ref.Account),
				same("container_name", want.ref.Container), same("key", want.ref.Key))
		}
	case want.ref.Backend == model.BackendGCS:
		wantType = "gcs"
		allowed = rules.BackendAttributes[wantType]
		if typ == wantType {
			checks = append(checks, same("bucket", want.ref.Bucket), same("prefix", want.ref.Key))
		}
	default:
		return fmt.Errorf("no backend %q is expected", want.ref.Backend)
	}
	if typ != wantType {
		return fmt.Errorf("the backend is %q, not %q", typ, wantType)
	}
	if err := errors.Join(checks...); err != nil {
		return err
	}
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] && !unset(cfg[k]) {
			return fmt.Errorf("backend setting %s is set", k)
		}
	}
	return nil
}

// checkInitialised is the initialised-backend check for one unit, after its
// init and before anything reads its state: every working directory OpenTofu
// initialised for the unit must have recorded exactly the approved backend.
func (p *pipeline) checkInitialised(u *unitRun) *stop {
	want := p.expectedFor(u.unit.Dir, u.ref)
	targets, err := downloadTargets(u)
	if err != nil {
		// The downloaded-code gate fails the same way (checkDownloads).
		p.log.Error("finding the directories init prepared", "error", err)
		return denied(apierr.CheckSourcePolicy, fmt.Sprintf("The code downloaded at init for unit %q could not be found to be checked, so the run is denied.", u.unit.Dir))
	}
	for _, t := range targets {
		dir := filepath.Join(t.Root, filepath.FromSlash(t.WorkDir))
		typ, cfg, _, err := savedBackend(dir)
		if err != nil {
			p.log.Error("reading the initialised backend", "error", err)
			return denied(apierr.CheckLocationRule, fmt.Sprintf("The backend unit %q was initialised with could not be read, so nothing of it was planned.", u.unit.Dir))
		}
		if err := matchBackend(typ, cfg, want); err != nil {
			return denied(apierr.CheckLocationRule, fmt.Sprintf(
				"Unit %q was initialised with a backend other than the state location the location rule approved (%s): %v. Nothing of it was planned.", u.unit.Dir, want, err))
		}
	}
	p.log.Info("initialised backend matches the approved location", "unit", u.unit.Dir, "dirs", len(targets))
	return nil
}

// checkTempBackend compares the backend file of a dependency's temporary
// output directory (the runner's own copy) with the dependency's approved
// location. Such a directory holds only the file Terragrunt generated from the
// dependency's remote_state, never the runner's local override.
func (p *pipeline) checkTempBackend(file, target string) *stop {
	data, err := os.ReadFile(file) // #nosec G304 -- the runner's own copy
	if err == nil {
		var typ string
		var cfg map[string]any
		typ, cfg, err = backendInFile(data, filepath.Base(file))
		if err == nil {
			err = matchBackend(typ, cfg, expectedBackend{ref: p.targets[target].ref})
		}
	}
	if err != nil {
		return denied(apierr.CheckLocationRule, fmt.Sprintf(
			"Terragrunt prepared to read the outputs of dependency %q from a backend other than its state location (%s): %v. Its outputs were not read and nothing was planned.", target, describeRef(p.targets[target].ref), err))
	}
	p.log.Info("dependency output backend matches its location", "dependency", target)
	return nil
}

// verifyDependencyDirs checks the recorded backend of every dependency working
// directory OpenTofu has initialised since the last call (physical paths in
// p.allowed) against the dependency's approved location, and keeps a copy of
// each one that matches for the guard (writeRunGuard). A directory that holds
// no recorded backend is not verified, and the guard starts nothing there.
func (p *pipeline) verifyDependencyDirs(physRoot string) *stop {
	for _, d := range sortedKeys(p.allowed) {
		if _, done := p.verified[d]; done {
			continue
		}
		target, ok := p.targetOf(physRoot, d)
		if !ok || p.targets[target] == nil {
			return denied(apierr.CheckSourcePolicy, "Terragrunt prepared a working directory that is not a dependency of the unit, so the run is denied.")
		}
		want := p.expectedFor(target, p.targets[target].ref)
		typ, cfg, raw, err := savedBackend(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = matchBackend(typ, cfg, want)
		}
		if err != nil {
			return denied(apierr.CheckLocationRule, fmt.Sprintf(
				"Terragrunt initialised dependency %q with a backend other than its state location (%s): %v. Nothing was planned.", target, want, err))
		}
		dir := filepath.Join(p.cfg.WorkDir, "bin", "backend")
		if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- the tool user's guard reads it
			return failed("The runner could not prepare a dependency.")
		}
		copyPath := filepath.Join(dir, strconv.Itoa(len(p.verified)))
		if err := os.WriteFile(copyPath, raw, 0o444); err != nil { // #nosec G306 -- the tool user's guard reads it
			return failed("The runner could not prepare a dependency.")
		}
		if p.verified == nil {
			p.verified = map[string]string{}
		}
		p.verified[d] = copyPath
		p.log.Info("dependency backend verified", "dependency", target)
	}
	return nil
}
