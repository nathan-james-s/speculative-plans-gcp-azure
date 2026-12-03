package consistency

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Pins that live in versions.env but that the modules and workflows must hold
// as literals, and settings that must not be weakened by an edit.

// parseHCL parses one file of the repository.
func parseHCL(t *testing.T, rel string) *hclsyntax.Body {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, rel)) //nolint:gosec // a file of this repository
	if err != nil {
		t.Fatal(err)
	}
	f, diags := hclparse.NewParser().ParseHCL(data, rel)
	if diags.HasErrors() {
		t.Fatalf("%s: %v", rel, diags)
	}
	return f.Body.(*hclsyntax.Body)
}

// literalStrings returns every string literal in an expression, in source
// order: the value of a literal, or each branch of a conditional of literals.
func literalStrings(e hclsyntax.Expression) []string {
	var out []string
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		if l, ok := n.(*hclsyntax.LiteralValueExpr); ok && l.Val.Type() == cty.String {
			out = append(out, l.Val.AsString())
		}
		return nil
	})
	return out
}

// The egress proxies boot from the image families versions.env names: the
// modules hold them as literals (docs/decisions.md keeps families, not builds,
// so there is no build to pin), and this keeps the two in step.
func TestProxyImageFamiliesMatchVersionsEnv(t *testing.T) {
	env := readVersionsEnv(t)
	for _, k := range []string{"AZURE_PROXY_IMAGE_PUBLISHER", "AZURE_PROXY_IMAGE_OFFER", "AZURE_PROXY_IMAGE_SKU", "AZURE_PROXY_IMAGE_SKU_ARM64", "GCP_PROXY_IMAGE_FAMILY"} {
		if env[k] == "" {
			t.Fatalf("versions.env has no %s", k)
		}
	}

	// Azure: the proxy VM's source_image_reference.
	const azure = "modules/azure-hardened/proxy.tf"
	found := 0
	for _, r := range parseHCL(t, azure).Blocks {
		if r.Type != "resource" {
			continue
		}
		for _, b := range r.Body.Blocks {
			if b.Type != "source_image_reference" {
				continue
			}
			found++
			for attr, want := range map[string][]string{
				"publisher": {env["AZURE_PROXY_IMAGE_PUBLISHER"]},
				"offer":     {env["AZURE_PROXY_IMAGE_OFFER"]},
				"sku":       {env["AZURE_PROXY_IMAGE_SKU"], env["AZURE_PROXY_IMAGE_SKU_ARM64"]},
			} {
				a, ok := b.Body.Attributes[attr]
				if !ok {
					t.Errorf("%s: %s.%s has no %s", azure, r.Labels[0], r.Labels[1], attr)
					continue
				}
				got := literalStrings(a.Expr)
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(slices.Compact(got), want) {
					t.Errorf("%s: %s.%s source_image_reference.%s is %q; versions.env says %q", azure, r.Labels[0], r.Labels[1], attr, got, want)
				}
			}
		}
	}
	if found != 1 {
		t.Errorf("%s: %d source_image_reference blocks, want the proxy's one", azure, found)
	}

	// GCP: the default of the image variable.
	const gcp = "modules/gcp-hardened/variables.tf"
	var def string
	for _, b := range parseHCL(t, gcp).Blocks {
		if b.Type == "variable" && len(b.Labels) == 1 && b.Labels[0] == "image" {
			if a, ok := b.Body.Attributes["default"]; ok {
				if v, diags := a.Expr.Value(nil); !diags.HasErrors() && v.Type() == cty.String {
					def = v.AsString()
				}
			}
		}
	}
	if def != env["GCP_PROXY_IMAGE_FAMILY"] {
		t.Errorf("%s: variable \"image\" defaults to %q; versions.env GCP_PROXY_IMAGE_FAMILY is %q", gcp, def, env["GCP_PROXY_IMAGE_FAMILY"])
	}
}

// goImageVersion is the Go version in a golang image reference's tag
// (golang:1.27-trixie@sha256:...): major.minor, and the patch when the tag
// names one.
var goImageVersion = regexp.MustCompile(`^(?:[^/@]+/)*golang:(\d+\.\d+)(?:\.(\d+))?(?:[-@]|$)`)

// goImageAgrees reports whether a golang image reference builds with the Go
// version GO_VERSION pins: the same minor version, and the same patch if the
// tag names one.
func goImageAgrees(image, goVersion string) bool {
	m := goImageVersion.FindStringSubmatch(image)
	if m == nil {
		return false
	}
	parts := strings.Split(goVersion, ".")
	if len(parts) != 3 || m[1] != parts[0]+"."+parts[1] {
		return false
	}
	return m[2] == "" || m[2] == parts[2]
}

// The runner's build image and go.mod build with the same Go: RUNNER_GO_IMAGE
// names the minor version GO_VERSION pins.
func TestRunnerGoImageMatchesGoVersion(t *testing.T) {
	env := readVersionsEnv(t)
	if !goImageAgrees(env["RUNNER_GO_IMAGE"], env["GO_VERSION"]) {
		t.Errorf("versions.env: RUNNER_GO_IMAGE %q is not Go %s (GO_VERSION)", env["RUNNER_GO_IMAGE"], env["GO_VERSION"])
	}
	for _, tc := range []struct {
		image, goVersion string
		want             bool
	}{
		{"golang:1.27-trixie@sha256:f18c", "1.27.4", true},
		{"golang:1.27.4-trixie@sha256:f18c", "1.27.4", true},
		{"golang:1.27@sha256:f18c", "1.27.4", true},
		{"docker.io/library/golang:1.27-trixie@sha256:f18c", "1.27.4", true},
		{"golang:1.26-trixie@sha256:f18c", "1.27.4", false},
		{"golang:1.27.3-trixie@sha256:f18c", "1.27.4", false},
		{"golang:1.2-trixie", "1.27.4", false},
		{"golang:trixie@sha256:f18c", "1.27.4", false},
		{"debian:trixie-slim@sha256:a72b", "1.27.4", false},
		{"golang:1.27-trixie", "1.27", false},
	} {
		if got := goImageAgrees(tc.image, tc.goVersion); got != tc.want {
			t.Errorf("goImageAgrees(%q, %q) = %v, want %v", tc.image, tc.goVersion, got, tc.want)
		}
	}
}

// workflowFiles are the GitHub Actions workflows of the repository and of its
// examples, which adopters copy.
func workflowFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, root := range []string{".github/workflows", "examples"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, root), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repoRoot, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if skipDir(rel, d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".yml") || strings.HasSuffix(path, ".yaml") {
				out = append(out, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// Every action and reusable workflow a workflow uses, in this repository's
// workflows and in the examples adopters copy, is pinned to a full commit SHA:
// a tag or branch can be moved to other code.
func TestWorkflowActionsArePinnedToCommits(t *testing.T) {
	files := workflowFiles(t)
	if len(files) == 0 {
		t.Fatal("no workflow files found")
	}
	uses := 0
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(repoRoot, rel)) //nolint:gosec // a file of this repository
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if usesLine.MatchString(line) {
				uses++
			}
			if ref, bad := unpinnedUses(line); bad {
				t.Errorf("%s:%d: uses %s is not pinned to a full commit SHA", rel, i+1, ref)
			}
		}
	}
	if uses < 10 {
		t.Errorf("found only %d uses: lines in %d files; is the checker reading them?", uses, len(files))
	}
}

// protectedResources are the resources whose prevent_destroy keeps audit data
// from a plain destroy (docs/deploy-azure.md and docs/deploy-gcp.md,
// "Destroy"), by file and address. Each must keep prevent_destroy = true.
var protectedResources = map[string][]string{
	"modules/gcp-platform/audit_protection.tf":   {"terraform_data.audit_protection"},
	"modules/azure-platform/audit_protection.tf": {"azurerm_management_lock.audit"},
}

// preventDestroy returns, for each resource of a file that has a lifecycle
// block, whether its prevent_destroy is literally true ("" when absent,
// "true", "false", or "not a literal").
func preventDestroy(body *hclsyntax.Body) map[string]string {
	out := map[string]string{}
	for _, r := range body.Blocks {
		if r.Type != "resource" || len(r.Labels) != 2 {
			continue
		}
		addr := r.Labels[0] + "." + r.Labels[1]
		out[addr] = ""
		for _, l := range r.Body.Blocks {
			if l.Type != "lifecycle" {
				continue
			}
			a, ok := l.Body.Attributes["prevent_destroy"]
			if !ok {
				continue
			}
			v, diags := a.Expr.Value(nil)
			switch {
			case diags.HasErrors() || v.Type() != cty.Bool || !v.IsKnown():
				out[addr] = "not a literal"
			case v.True():
				out[addr] = "true"
			default:
				out[addr] = "false"
			}
		}
	}
	return out
}

// The audit-protection resources keep prevent_destroy = true, and no resource
// in deploy/ or modules/ sets it to anything but true. A protected resource
// that loses it, or a new prevent_destroy this list does not know, fails here.
func TestAuditProtectionPreventsDestroy(t *testing.T) {
	seen := map[string]map[string]string{}
	for _, dir := range []string{"deploy", "modules"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".terraform" || d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".tf") {
				return nil
			}
			rel, _ := filepath.Rel(repoRoot, path)
			rel = filepath.ToSlash(rel)
			seen[rel] = preventDestroy(parseHCL(t, rel))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for file, addrs := range protectedResources {
		for _, addr := range addrs {
			got, ok := seen[file][addr]
			switch {
			case !ok:
				t.Errorf("%s: protected resource %s is gone", file, addr)
			case got != "true":
				t.Errorf("%s: %s must keep lifecycle { prevent_destroy = true }; it is %q", file, addr, got)
			}
		}
	}
	for file, byAddr := range seen {
		for addr, v := range byAddr {
			if v == "" {
				continue
			}
			if v != "true" {
				t.Errorf("%s: %s has prevent_destroy %s", file, addr, v)
			}
			if !slices.Contains(protectedResources[file], addr) {
				t.Errorf("%s: %s has prevent_destroy but is not in protectedResources: add it, so that losing it fails this test", file, addr)
			}
		}
	}

	// The check itself.
	for src, want := range map[string]string{
		"resource \"x\" \"a\" {\n  lifecycle {\n    prevent_destroy = true\n  }\n}\n":  "true",
		"resource \"x\" \"a\" {\n  lifecycle {\n    prevent_destroy = false\n  }\n}\n": "false",
		"resource \"x\" \"a\" {\n  lifecycle {\n    ignore_changes = [tags]\n  }\n}\n": "",
		"resource \"x\" \"a\" {}\n": "",
		"resource \"x\" \"a\" {\n  lifecycle {\n    prevent_destroy = var.p\n  }\n}\n": "not a literal",
	} {
		f, diags := hclparse.NewParser().ParseHCL([]byte(src), "x.tf")
		if diags.HasErrors() {
			t.Fatal(diags)
		}
		if got := preventDestroy(f.Body.(*hclsyntax.Body))["x.a"]; got != want {
			t.Errorf("preventDestroy(%q) = %q, want %q", src, got, want)
		}
	}
}
