package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// generatedConfig is redacted configuration as a runner returns it. The escape
// sequence stands for a hostile value in a live resource.
const generatedConfig = "resource \"terraform_data\" \"imported\" {\n  input = \"\x1b[31mred\"\n  secret = var.terraform_data_imported_secret\n}\n"

// generateRun is a finished generate run whose stream carries plan text and the
// generated configuration.
func generateRun(id, unit string, exitCode int, config string) *fakeRun {
	fr := planRun(id, "team-a", unit, exitCode)
	fr.run.Operation = ptr(string(model.RunGenerate))
	status := fr.chunks[len(fr.chunks)-1]
	chunks := append([]model.OutputChunk{}, fr.chunks[:5]...)
	if config != "" {
		chunks = append(chunks, model.OutputChunk{Kind: model.ChunkGenerated, Unit: unit, Body: config})
	}
	chunks = append(chunks, status)
	for i := range chunks {
		chunks[i].Index = i
	}
	fr.chunks = chunks
	if config != "" {
		(*fr.result.Units)[0].Generated = ptr(config)
	}
	return fr
}

func TestGenerateSendsGenerateAndPrintsConfig(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("team-a")
	f.runs = []*fakeRun{generateRun("run-g1", "live/app", model.ExitChanges, generatedConfig)}
	ta := newTestApp(t, srv.URL)
	code := ta.run("generate", "--workspace", "team-a", filepath.Join(repo, "live", "app"))
	if code != ExitChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if f.runReq == nil || string(f.runReq.Operation) != string(model.RunGenerate) {
		t.Fatalf("run request %+v", f.runReq)
	}
	out := ta.out.String()
	if !strings.Contains(out, "=== generated configuration: live/app ===") || !strings.Contains(out, "secret = var.terraform_data_imported_secret") {
		t.Errorf("generated configuration not printed:\n%s", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("a control character reached the terminal: %q", out)
	}
}

func TestGenerateOutWritesNewFileOnly(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("team-a")
	f.runs = []*fakeRun{generateRun("run-g2", "live/app", model.ExitChanges, generatedConfig)}
	ta := newTestApp(t, srv.URL)
	file := filepath.Join(t.TempDir(), "imported.tf")
	if code := ta.run("generate", "--workspace", "team-a", "--out", file, filepath.Join(repo, "live", "app")); code != ExitChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	data, err := os.ReadFile(file) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "secret = var.terraform_data_imported_secret") || strings.Contains(string(data), "\x1b") {
		t.Errorf("file content %q", data)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v %v", fi, err)
	}
	if strings.Contains(ta.out.String(), "terraform_data_imported_secret") {
		t.Errorf("with --out, the configuration went to stdout too:\n%s", ta.out.String())
	}
	if !strings.Contains(ta.err.String(), "written to "+file) {
		t.Errorf("stderr:\n%s", ta.err.String())
	}

	// An existing file is never overwritten, and nothing is sent.
	before := len(f.requestLog())
	ta2 := newTestApp(t, srv.URL)
	if code := ta2.run("generate", "--out", file, filepath.Join(repo, "live", "app")); code != ExitUsage {
		t.Errorf("existing --out: exit %d", code)
	}
	if after := len(f.requestLog()); after != before {
		t.Errorf("%d requests sent for an existing --out file", after-before)
	}
	if code := ta2.run("generate", "--out", filepath.Join(t.TempDir(), "missing", "x.tf"), filepath.Join(repo, "live", "app")); code != ExitUsage {
		t.Errorf("--out in a missing directory: exit %d", code)
	}
}

func TestGenerateNothingGeneratedWritesNoFile(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("team-a")
	f.runs = []*fakeRun{generateRun("run-g3", "live/app", model.ExitNoChanges, "")}
	ta := newTestApp(t, srv.URL)
	file := filepath.Join(t.TempDir(), "imported.tf")
	if code := ta.run("generate", "--workspace", "team-a", "--out", file, filepath.Join(repo, "live", "app")); code != ExitNoChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("a file was written: %v", err)
	}
	if !strings.Contains(ta.err.String(), "no configuration was generated") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
}

// The API's refusal (a cloud agent or service caller, or an assignment without
// generate) is an authorization failure, exit 4.
func TestGenerateRefusedByServer(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("team-a")
	detail := "Caller type cloud_agent may not run generate."
	f.runError = &gen.Problem{Status: 403, Check: "operation_not_allowed", Title: "Operation not allowed", Detail: &detail}
	ta := newTestApp(t, srv.URL)
	if code := ta.run("generate", "--workspace", "team-a", filepath.Join(repo, "live", "app")); code != ExitAuth {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "may not run generate") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
}

func TestGenerateJSON(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.runs = []*fakeRun{generateRun("run-g4", "live/app", model.ExitChanges, generatedConfig)}
	ta := newTestApp(t, srv.URL)
	if code := ta.run("generate", "--json", "--workspace", "team-a", filepath.Join(repo, "live", "app")); code != ExitChanges {
		t.Fatalf("exit %d\n%s", code, ta.err.String())
	}
	var res gen.RunResult
	if err := json.Unmarshal([]byte(ta.out.String()), &res); err != nil {
		t.Fatalf("stdout is not a RunResult: %v\n%s", err, ta.out.String())
	}
	if res.Units == nil || deref((*res.Units)[0].Generated) != generatedConfig {
		t.Errorf("result %+v", res)
	}
}

// With no workspace resolved, the fallback is the caller's only workspace that
// allows generate, not plan.
func TestGenerateWorkspaceFallbackNeedsGenerate(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = func(locs []gen.StateLocationRef) []ResolveResult {
		out := make([]ResolveResult, len(locs))
		for i := range out {
			out[i].Reason = "not_onboarded"
		}
		return out
	}
	f.whoami = whoamiOps("team-a", "plan")
	f.runs = []*fakeRun{generateRun("run-g5", "live/app", model.ExitChanges, generatedConfig)}
	ta := newTestApp(t, srv.URL)
	if code := ta.run("generate", filepath.Join(repo, "live", "app")); code != ExitAuth {
		t.Errorf("plan-only caller: exit %d\n%s", code, ta.err.String())
	}
	if !strings.Contains(ta.err.String(), "includes generate") {
		t.Errorf("stderr:\n%s", ta.err.String())
	}
	f.whoami = whoamiOps("team-a", "plan", "generate")
	ta = newTestApp(t, srv.URL)
	if code := ta.run("generate", filepath.Join(repo, "live", "app")); code != ExitChanges {
		t.Errorf("generate caller: exit %d\n%s", code, ta.err.String())
	}
}
