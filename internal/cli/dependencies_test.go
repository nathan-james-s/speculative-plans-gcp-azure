package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func tgUnit(prefix, deps string) string {
	return deps + `
remote_state {
  backend = "gcs"
  config  = { bucket = "state", prefix = "` + prefix + `" }
}
`
}

func dep(name, path string, mocks bool) string {
	s := "dependency \"" + name + "\" {\n  config_path = \"" + path + "\"\n"
	if mocks {
		s += "  mock_outputs = { id = \"mock\" }\n  mock_outputs_allowed_terraform_commands = [\"plan\"]\n"
	}
	return s + "}\n"
}

// TestLocalDependencyCheck runs the real source check: a dependency on a unit of
// the same workspace needs no stand-in outputs, one whose state is certainly in
// another workspace (or in none) is denied locally before anything is sent, and
// one the CLI can't place is left to the runner.
func TestLocalDependencyCheck(t *testing.T) {
	refs := map[string]model.StateRef{
		"live/api":     {Backend: model.BackendGCS, Bucket: "state", Key: "payments/api"},
		"live/network": {Backend: model.BackendGCS, Bucket: "state", Key: "payments/network"},
		"prod/core":    {Backend: model.BackendGCS, Bucket: "state", Key: "prod/core"},
	}
	// where says what workspaces:resolve answers for each state key.
	resolver := func(where map[string]ResolveResult) func([]gen.StateLocationRef) []ResolveResult {
		return func(locs []gen.StateLocationRef) []ResolveResult {
			out := make([]ResolveResult, len(locs))
			for i, l := range locs {
				r, ok := where[deref(l.Key)]
				if !ok {
					r = ResolveResult{Reason: "not_onboarded"}
				}
				out[i] = r
			}
			return out
		}
	}
	ok := func(ws string) ResolveResult { return ResolveResult{Workspace: ptr(ws), Reason: "ok"} }
	base := map[string]ResolveResult{"payments/api": ok("payments"), "payments/network": ok("payments")}
	with := func(extra map[string]ResolveResult) map[string]ResolveResult {
		m := map[string]ResolveResult{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	files := func(apiDeps string) map[string]string {
		return map[string]string{
			"live/api/terragrunt.hcl":     tgUnit("payments/api", apiDeps),
			"live/api/main.tf":            "variable \"x\" { default = \"\" }\n",
			"live/network/terragrunt.hcl": tgUnit("payments/network", ""),
			"live/network/main.tf":        "output \"id\" { value = \"n\" }\n",
			"prod/core/terragrunt.hcl":    tgUnit("prod/core", ""),
			"prod/core/main.tf":           "output \"id\" { value = \"c\" }\n",
			// A unit that isn't planned, depending across workspaces without
			// mocks: not this plan's concern.
			"prod/edge/terragrunt.hcl": tgUnit("prod/edge", dep("core", "../core", false)),
			"prod/edge/main.tf":        "variable \"x\" { default = \"\" }\n",
		}
	}
	sameOnly := dep("network", "../network", false)
	cross := sameOnly + dep("core", "../../prod/core", false)
	crossMocked := sameOnly + dep("core", "../../prod/core", true)

	cases := []struct {
		name      string
		apiDeps   string
		where     map[string]ResolveResult
		refErr    map[string]bool // dependency targets whose location can't be found
		workspace string
		denied    bool
	}{
		{name: "same workspace without mocks", apiDeps: sameOnly, where: base},
		{name: "same workspace with --workspace", apiDeps: sameOnly, where: base, workspace: "payments"},
		{name: "other assigned workspace", apiDeps: cross, where: with(map[string]ResolveResult{"prod/core": ok("prod")}), denied: true},
		{name: "workspace not assigned", apiDeps: cross, where: with(map[string]ResolveResult{"prod/core": {Reason: "not_assigned"}}), denied: true},
		{name: "in no workspace", apiDeps: cross, where: base, denied: true},
		{name: "other workspace with mocks", apiDeps: crossMocked, where: with(map[string]ResolveResult{"prod/core": ok("prod")})},
		{name: "location unknown is left to the runner", apiDeps: cross, where: base, refErr: map[string]bool{"prod/core": true}},
		{name: "same workspace named by --workspace elsewhere", apiDeps: sameOnly, where: with(map[string]ResolveResult{"payments/network": ok("other")}), workspace: "payments", denied: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := makeRepo(t, files(tc.apiDeps))
			f, srv := newFakeAPI(t)
			f.resolve = resolver(tc.where)
			f.runs = []*fakeRun{planRun("run-1", "payments", "live/api", model.ExitNoChanges)}
			ta := newTestApp(t, srv.URL)
			ta.Checker = defaultChecker{}
			loc := &depLocator{fakeLocator: fakeLocator{units: []locate.Unit{{Dir: "live/api", Terragrunt: true}}, refs: refs}, fail: tc.refErr}
			ta.Locator = loc
			args := []string{"plan"}
			if tc.workspace != "" {
				args = append(args, "--workspace", tc.workspace)
			}
			code := ta.run(append(args, filepath.Join(repo, "live", "api"))...)
			out := ta.err.String()
			if tc.denied {
				if code != ExitDenied || !strings.Contains(out, "add mock outputs") || !strings.Contains(out, "live/api/terragrunt.hcl") {
					t.Fatalf("exit %d, want %d with the finding\n%s", code, ExitDenied, out)
				}
				if strings.Contains(out, "prod/edge") {
					t.Errorf("a unit that isn't planned was checked:\n%s", out)
				}
				for _, r := range f.requestLog() {
					if strings.Contains(r, "/v1/bundles") || strings.Contains(r, "/v1/runs") {
						t.Errorf("sent %s after a local denial", r)
					}
				}
				return
			}
			if code != ExitNoChanges || f.runReq == nil {
				t.Fatalf("exit %d, want the run to start\n%s", code, out)
			}
			// Each dependency target's location was looked up, after the units'.
			if !strings.Contains(strings.Join(loc.asked, ","), "live/network") {
				t.Errorf("dependency locations not looked up: %v", loc.asked)
			}
		})
	}
}

// depLocator is a fakeLocator that fails for chosen units and records lookups.
type depLocator struct {
	fakeLocator
	fail  map[string]bool
	asked []string
}

func (d *depLocator) StateRef(ctx context.Context, root string, u locate.Unit) (model.StateRef, error) {
	d.asked = append(d.asked, u.Dir)
	if d.fail[u.Dir] {
		return model.StateRef{}, locate.ErrNoBackend
	}
	return d.fakeLocator.StateRef(ctx, root, u)
}
