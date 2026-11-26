package locate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/zclconf/go-cty/cty"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck/rules"
)

// cleanRel validates a bundle-relative directory and returns it in clean form.
func cleanRel(p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	if strings.Contains(p, "\\") || path.IsAbs(p) {
		return "", fmt.Errorf("locate: %q must be a relative path with forward slashes", p)
	}
	c := path.Clean(p)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("locate: %q points outside the bundle", p)
	}
	return c, nil
}

var unitConfigs = []string{"terragrunt.hcl", "terragrunt.hcl.json"}

func isTofuFile(name string) bool {
	k := rules.KindOf(name)
	return k == rules.KindTofu || k == rules.KindTofuJSON
}

// findUnits implements FindUnits.
func findUnits(root, scope string, all bool) ([]Unit, error) {
	scope, err := cleanRel(scope)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("locate: open bundle: %w", err)
	}
	defer r.Close()
	fsys := r.FS()
	if info, err := fs.Stat(fsys, scope); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("locate: %s is not a directory in the bundle", scope)
	}
	if !all {
		u, ok, err := unitAt(fsys, scope)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("locate: %s has no terragrunt.hcl and no OpenTofu files", scope)
		}
		return []Unit{u}, nil
	}
	// With all, every unit below scope counts, as the spec defines a unit:
	//
	//   - A directory with a terragrunt.hcl is a Terragrunt unit.
	//   - A directory of OpenTofu files with no terragrunt.hcl is a plain root
	//     when its own files declare a backend block with arguments. Every
	//     planned unit needs one (the runner denies a unit whose state location
	//     it cannot read), and a module never declares one, so this tells a root
	//     from the modules beside it. A directory with an empty
	//     `backend "azurerm" {}` for Terragrunt to fill in is still a module.
	//
	// Telling them apart only parses HCL; it runs no tool and evaluates nothing.
	// The CLI, the API's unit listing, and the runner all use this one rule.
	var units []Unit
	err = fs.WalkDir(fsys, scope, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if p != scope && !rules.Bundled(p, true) {
			return fs.SkipDir
		}
		u, ok, err := unitAt(fsys, p)
		if err != nil || !ok {
			return err
		}
		if !u.Terragrunt {
			// A plain root's StateRef only parses HCL; no renderer is used.
			if _, err := stateRef(context.Background(), root, u, nil); errors.Is(err, ErrNoBackend) {
				return nil // a module
			}
			// Any other error means the directory declares a backend that can't
			// be read (for example a non-literal argument). It is meant as a
			// root, so it stays a unit, and planning it reports why its state
			// location is unknown.
		}
		units = append(units, u)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("locate: walk %s: %w", scope, err)
	}
	sort.Slice(units, func(i, j int) bool { return units[i].Dir < units[j].Dir })
	if len(units) == 0 {
		return nil, fmt.Errorf("locate: no units under %s: no directory has a terragrunt.hcl or OpenTofu files with a backend block", scope)
	}
	return units, nil
}

func unitAt(fsys fs.FS, dir string) (Unit, bool, error) {
	for _, n := range unitConfigs {
		if info, err := fs.Stat(fsys, path.Join(dir, n)); err == nil && info.Mode().IsRegular() {
			return Unit{Dir: dir, Terragrunt: true}, true, nil
		}
	}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return Unit{}, false, fmt.Errorf("locate: read %s: %w", dir, err)
	}
	for _, e := range entries {
		if e.Type().IsRegular() && isTofuFile(e.Name()) {
			return Unit{Dir: dir}, true, nil
		}
	}
	return Unit{}, false, nil
}

// candidate is one place a unit's backend was found.
type candidate struct {
	from    string
	backend string
	attrs   map[string]cty.Value
	partial bool // a backend block with no arguments, filled in by remote_state
}

// stateRef implements StateRef.
func stateRef(ctx context.Context, root string, unit Unit, r Renderer) (model.StateRef, error) {
	dir, err := cleanRel(unit.Dir)
	if err != nil {
		return model.StateRef{}, err
	}
	broot, err := os.OpenRoot(root)
	if err != nil {
		return model.StateRef{}, fmt.Errorf("locate: open bundle: %w", err)
	}
	defer broot.Close()

	own, err := backendsInDir(broot, dir)
	if err != nil {
		return model.StateRef{}, err
	}
	if !unit.Terragrunt {
		return pick(dir, nil, nil, own)
	}
	if r == nil {
		return model.StateRef{}, errors.New("locate: a Terragrunt unit needs a renderer")
	}
	rendered, stderr, err := r.Render(ctx, root, dir)
	if err != nil {
		return model.StateRef{}, fmt.Errorf("locate: render %s: %w", dir, err)
	}
	if err := ScanStderr(stderr); err != nil {
		return model.StateRef{}, fmt.Errorf("locate: render %s: %w", dir, err)
	}
	var doc renderedConfig
	if err := json.Unmarshal(rendered, &doc); err != nil {
		return model.StateRef{}, fmt.Errorf("locate: render %s: output is not JSON: %w", dir, err)
	}
	rs, err := doc.remoteState(dir)
	if err != nil {
		return model.StateRef{}, err
	}
	gen, err := doc.generated(dir)
	if err != nil {
		return model.StateRef{}, err
	}
	// A local terraform.source holds the module that is actually planned; its
	// files can declare the backend too.
	if srcDir, ok := resolveLocalSource(root, dir, doc.localSource()); ok {
		{
			more, err := backendsInDir(broot, srcDir)
			if err != nil {
				return model.StateRef{}, err
			}
			own = append(own, more...)
		}
	}
	return pick(dir, rs, gen, own)
}

// pick chooses the unit's backend: remote_state wins over a generated backend,
// which wins over a backend block in the unit's own files. Conflicting complete
// backends are an error rather than a guess.
func pick(dir string, rs *candidate, gen, own []candidate) (model.StateRef, error) {
	if len(gen) > 1 {
		return model.StateRef{}, fmt.Errorf("locate: %s: more than one generate block writes a backend", dir)
	}
	var chosen *candidate
	switch {
	case rs != nil:
		chosen = rs
	case len(gen) == 1:
		chosen = &gen[0]
	default:
		var complete []candidate
		for _, c := range own {
			if !c.partial {
				complete = append(complete, c)
			}
		}
		if len(complete) > 1 {
			return model.StateRef{}, fmt.Errorf("locate: %s: more than one backend block", dir)
		}
		if len(complete) == 1 {
			chosen = &complete[0]
		}
	}
	if chosen == nil {
		return model.StateRef{}, ErrNoBackend
	}
	for _, c := range append(append([]candidate(nil), gen...), own...) {
		if c.backend != chosen.backend {
			return model.StateRef{}, fmt.Errorf("locate: %s: %s declares backend %q but %s declares %q", dir, chosen.from, chosen.backend, c.from, c.backend)
		}
		if !c.partial && c.from != chosen.from {
			a, _ := toRef(c)
			b, _ := toRef(*chosen)
			if a != b {
				return model.StateRef{}, fmt.Errorf("locate: %s: %s and %s declare different state locations", dir, chosen.from, c.from)
			}
		}
	}
	return toRef(*chosen)
}

// renderedConfig is the part of `terragrunt render --format json` locate reads.
type renderedConfig struct {
	RemoteState *struct {
		Backend string                     `json:"backend"`
		Config  map[string]json.RawMessage `json:"config"`
	} `json:"remote_state"`
	Generate map[string]struct {
		Path     string          `json:"path"`
		Contents string          `json:"contents"`
		Disable  json.RawMessage `json:"disable"`
	} `json:"generate"`
	Terraform *struct {
		Source *string `json:"source"`
	} `json:"terraform"`
}

func (d renderedConfig) remoteState(dir string) (*candidate, error) {
	if d.RemoteState == nil || d.RemoteState.Backend == "" {
		return nil, nil
	}
	c := &candidate{from: "remote_state", backend: d.RemoteState.Backend, attrs: map[string]cty.Value{}}
	if _, ok := rules.BackendAttributes[c.backend]; !ok {
		return nil, fmt.Errorf("locate: %s: remote_state backend %q is not supported", dir, c.backend)
	}
	for k, raw := range d.RemoteState.Config {
		if !rules.BackendAttributes[c.backend][k] && !rules.RemoteStateExtra[c.backend][k] {
			return nil, fmt.Errorf("locate: %s: remote_state argument %s is not allowed", dir, k)
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			if strings.Contains(s, "${") || strings.Contains(s, "%{") {
				return nil, fmt.Errorf("locate: %s: remote_state %s is not a literal after rendering", dir, k)
			}
			c.attrs[k] = cty.StringVal(s)
			continue
		}
		var bv bool
		if err := json.Unmarshal(raw, &bv); err == nil {
			c.attrs[k] = cty.BoolVal(bv)
			continue
		}
		return nil, fmt.Errorf("locate: %s: remote_state %s is not a literal string after rendering", dir, k)
	}
	return c, nil
}

func (d renderedConfig) generated(dir string) ([]candidate, error) {
	names := make([]string, 0, len(d.Generate))
	for n := range d.Generate {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []candidate
	for _, n := range names {
		g := d.Generate[n]
		if string(g.Disable) == "true" {
			continue
		}
		file, diags := hclsyntax.ParseConfig([]byte(g.Contents), "generate."+n, hcl.Pos{Line: 1, Column: 1})
		if diags.HasErrors() {
			return nil, fmt.Errorf("locate: %s: generate %q does not parse: %s", dir, n, diags.Error())
		}
		cs, err := backendsInBody(file.Body, "generate "+n)
		if err != nil {
			return nil, fmt.Errorf("locate: %s: %w", dir, err)
		}
		out = append(out, cs...)
	}
	return out, nil
}

func (d renderedConfig) localSource() string {
	if d.Terraform == nil || d.Terraform.Source == nil {
		return ""
	}
	return *d.Terraform.Source
}

// resolveLocalSource turns a rendered local terraform.source into a
// bundle-relative directory. Remote sources and paths outside the bundle report
// false.
func resolveLocalSource(root, dir, src string) (string, bool) {
	if src == "" || strings.Contains(src, "::") || strings.Contains(src, "://") || strings.Contains(src, "@") {
		return "", false
	}
	base, sub := src, ""
	if i := strings.Index(src, "//"); i >= 0 {
		base, sub = src[:i], src[i+2:]
	}
	var rel string
	if filepath.IsAbs(base) {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return "", false
		}
		r, err := filepath.Rel(absRoot, base)
		if err != nil {
			return "", false
		}
		rel = filepath.ToSlash(r)
	} else {
		first := strings.SplitN(base, "/", 2)[0]
		if strings.Contains(first, ".") && !strings.HasPrefix(first, ".") {
			return "", false
		}
		rel = path.Join(dir, base)
	}
	out, err := cleanRel(path.Join(rel, sub))
	if err != nil {
		return "", false
	}
	return out, true
}

// backendsInDir reads the backend blocks of the OpenTofu files directly in dir,
// honouring OpenTofu's rule that a .tofu file hides the .tf file of the same name.
func backendsInDir(r *os.Root, dir string) ([]candidate, error) {
	entries, err := fs.ReadDir(r.FS(), dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("locate: read %s: %w", dir, err)
	}
	present := map[string]bool{}
	for _, e := range entries {
		if e.Type().IsRegular() {
			present[e.Name()] = true
		}
	}
	var out []candidate
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !isTofuFile(name) {
			continue
		}
		if strings.HasSuffix(name, ".tf") && present[strings.TrimSuffix(name, ".tf")+".tofu"] ||
			strings.HasSuffix(name, ".tf.json") && present[strings.TrimSuffix(name, ".tf.json")+".tofu.json"] {
			continue
		}
		rel := path.Join(dir, name)
		src, err := r.ReadFile(rel)
		if err != nil {
			return nil, fmt.Errorf("locate: read %s: %w", rel, err)
		}
		var file *hcl.File
		var diags hcl.Diagnostics
		if strings.HasSuffix(name, ".json") {
			file, diags = hcljson.Parse(src, rel)
		} else {
			file, diags = hclsyntax.ParseConfig(src, rel, hcl.Pos{Line: 1, Column: 1})
		}
		if diags.HasErrors() {
			return nil, fmt.Errorf("locate: parse %s: %s", rel, diags.Error())
		}
		cs, err := backendsInBody(file.Body, rel)
		if err != nil {
			return nil, err
		}
		out = append(out, cs...)
	}
	return out, nil
}

var (
	terraformSchema = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "terraform"}}}
	backendSchema   = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "backend", LabelNames: []string{"type"}}, {Type: "cloud"}}}
)

// backendsInBody returns the backend blocks in a body. Every argument must be a
// literal: evaluating with no context fails on any reference or function call.
func backendsInBody(body hcl.Body, from string) ([]candidate, error) {
	content, _, diags := body.PartialContent(terraformSchema)
	if diags.HasErrors() {
		return nil, fmt.Errorf("%s: %s", from, diags.Error())
	}
	var out []candidate
	for _, tb := range content.Blocks {
		inner, _, diags := tb.Body.PartialContent(backendSchema)
		if diags.HasErrors() {
			return nil, fmt.Errorf("%s: %s", from, diags.Error())
		}
		for _, bb := range inner.Blocks {
			if bb.Type == "cloud" {
				return nil, fmt.Errorf("%s: the cloud block is not supported", from)
			}
			attrs, diags := bb.Body.JustAttributes()
			if diags.HasErrors() {
				return nil, fmt.Errorf("%s: backend %s: %s", from, bb.Labels[0], diags.Error())
			}
			c := candidate{from: from, backend: bb.Labels[0], attrs: map[string]cty.Value{}, partial: len(attrs) == 0}
			for name, a := range attrs {
				v, diags := a.Expr.Value(nil)
				// In JSON, evaluating without a context returns template text as
				// is, so look for interpolation markers as well.
				if diags.HasErrors() || !v.IsWhollyKnown() || v.IsNull() || hasTemplate(v) {
					return nil, fmt.Errorf("%s: backend argument %s is not a literal", from, name)
				}
				c.attrs[name] = v
			}
			out = append(out, c)
		}
	}
	return out, nil
}

// hasTemplate reports whether any string in v contains template syntax.
func hasTemplate(v cty.Value) bool {
	found := false
	_ = cty.Walk(v, func(_ cty.Path, x cty.Value) (bool, error) {
		if x.Type() == cty.String && x.IsKnown() && !x.IsNull() {
			s := x.AsString()
			if strings.Contains(s, "${") || strings.Contains(s, "%{") {
				found = true
			}
		}
		return true, nil
	})
	return found
}

var (
	accountRE   = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	containerRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9]|-[a-z0-9]){2,62}$|^\$root$`)
	bucketRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,220}[a-z0-9]$`)
)

func str(c candidate, k string) (string, error) {
	v, ok := c.attrs[k]
	if !ok {
		return "", nil
	}
	if v.Type() != cty.String {
		return "", fmt.Errorf("locate: %s: %s must be a string", c.from, k)
	}
	return v.AsString(), nil
}

// toRef maps a backend to a StateRef and validates every part, so a crafted key
// can't name one location while reading another.
func toRef(c candidate) (model.StateRef, error) {
	if _, ok := rules.BackendAttributes[c.backend]; !ok {
		return model.StateRef{}, fmt.Errorf("locate: %s: backend %q is not supported", c.from, c.backend)
	}
	for k := range c.attrs {
		if !rules.BackendAttributes[c.backend][k] && !rules.RemoteStateExtra[c.backend][k] {
			return model.StateRef{}, fmt.Errorf("locate: %s: backend argument %s is not allowed", c.from, k)
		}
	}
	switch c.backend {
	case "azurerm":
		acct, err1 := str(c, "storage_account_name")
		cont, err2 := str(c, "container_name")
		key, err3 := str(c, "key")
		if err := errors.Join(err1, err2, err3); err != nil {
			return model.StateRef{}, err
		}
		if !accountRE.MatchString(acct) {
			return model.StateRef{}, fmt.Errorf("locate: %s: storage_account_name %q is not a valid account name", c.from, acct)
		}
		if !containerRE.MatchString(cont) {
			return model.StateRef{}, fmt.Errorf("locate: %s: container_name %q is not a valid container name", c.from, cont)
		}
		if err := checkKey(key, true); err != nil {
			return model.StateRef{}, fmt.Errorf("locate: %s: key: %w", c.from, err)
		}
		return model.StateRef{Backend: model.BackendAzureRM, Account: acct, Container: cont, Key: key}, nil
	case "gcs":
		bucket, err1 := str(c, "bucket")
		prefix, err2 := str(c, "prefix")
		if err := errors.Join(err1, err2); err != nil {
			return model.StateRef{}, err
		}
		if !bucketRE.MatchString(bucket) || strings.Contains(bucket, "..") {
			return model.StateRef{}, fmt.Errorf("locate: %s: bucket %q is not a valid bucket name", c.from, bucket)
		}
		if err := checkKey(prefix, false); err != nil {
			return model.StateRef{}, fmt.Errorf("locate: %s: prefix: %w", c.from, err)
		}
		return model.StateRef{Backend: model.BackendGCS, Bucket: bucket, Key: prefix}, nil
	}
	return model.StateRef{}, fmt.Errorf("locate: %s: backend %q is not supported", c.from, c.backend)
}

// checkKey rejects keys that a storage service or HTTP client might normalize into
// a different object than the string says.
func checkKey(k string, required bool) error {
	if k == "" {
		if required {
			return errors.New("is required")
		}
		return nil
	}
	if strings.HasPrefix(k, "/") || strings.Contains(k, "//") || strings.ContainsAny(k, "\\%?#") {
		return fmt.Errorf("%q must be a plain relative path", k)
	}
	for _, r := range k {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%q contains a control character", k)
		}
	}
	for _, seg := range strings.Split(strings.TrimSuffix(k, "/"), "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("%q contains a %q segment", k, seg)
		}
	}
	return nil
}
