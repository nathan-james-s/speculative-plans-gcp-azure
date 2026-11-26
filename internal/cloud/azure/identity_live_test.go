package azure

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// TestGCPFederationLive runs PrepareGCP and StateExists with a real managed
// identity, then plans a unit with gcs state with the tools and the environment
// PrepareGCP returned, the way the runner does. It needs Azure compute with the
// workspace's managed identity, the cross-cloud root applied for it, and the
// tools on PATH, so it runs only when SPECPLAN_XC_LIVE=1:
//
//	SPECPLAN_XC_LIVE=1
//	SPECPLAN_XC_CLIENT_ID=<the workspace managed identity's client ID>
//	SPECPLAN_GCP_FEDERATION=<as modules/azure-workspace sets it>, or its fields in
//	SPECPLAN_XC_AUDIENCE, SPECPLAN_XC_PROVIDER, and SPECPLAN_XC_SERVICE_ACCOUNT
//	SPECPLAN_XC_UNIT=<a directory holding a unit with a gcs backend>
//	SPECPLAN_XC_BUCKET=<its bucket>  SPECPLAN_XC_PREFIX=<its backend prefix>
func TestGCPFederationLive(t *testing.T) {
	if os.Getenv("SPECPLAN_XC_LIVE") != "1" {
		t.Skip("set SPECPLAN_XC_LIVE=1 on Azure compute with the workspace's managed identity")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cred, err := Credential(os.Getenv("SPECPLAN_XC_CLIENT_ID"))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunnerIdentity(cred, os.Getenv("SPECPLAN_XC_CLIENT_ID"), "", "")
	// The settings as separate variables, for hosts that can't pass JSON in one.
	if os.Getenv(EnvGCPFederation) == "" {
		b, _ := json.Marshal(GCPFederation{Audience: os.Getenv("SPECPLAN_XC_AUDIENCE"), Provider: os.Getenv("SPECPLAN_XC_PROVIDER"), ServiceAccount: os.Getenv("SPECPLAN_XC_SERVICE_ACCOUNT")})
		r.getenv = func(k string) string {
			if k == EnvGCPFederation {
				return string(b)
			}
			return os.Getenv(k)
		}
	}

	bucket, prefix := os.Getenv("SPECPLAN_XC_BUCKET"), os.Getenv("SPECPLAN_XC_PREFIX")
	ok, err := r.StateExists(ctx, model.StateRef{Backend: model.BackendGCS, Bucket: bucket, Key: prefix})
	t.Logf("StateExists(own state) = %v, %v", ok, err)
	if err != nil || !ok {
		t.Errorf("the unit's state must be found through the federation")
	}
	ok, err = r.StateExists(ctx, model.StateRef{Backend: model.BackendGCS, Bucket: bucket, Key: "gcp-host/gcp-state"})
	t.Logf("StateExists(another prefix) = %v, %v", ok, err)
	if err == nil {
		t.Errorf("state outside the workspace's prefix must be refused, got %v", ok)
	}

	env, err := r.PrepareGCP(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PrepareGCP set %v", keys(env))
	tool := append(os.Environ(), "TF_IN_AUTOMATION=1", "TF_INPUT=0")
	for k, v := range env {
		tool = append(tool, k+"="+v)
	}
	unit := os.Getenv("SPECPLAN_XC_UNIT")
	for _, args := range [][]string{{"init", "-input=false", "-no-color"}, {"plan", "-lock=false", "-input=false", "-no-color", "-detailed-exitcode"}} {
		cmd := exec.CommandContext(ctx, "tofu", args...) // #nosec G204 -- fixed arguments
		cmd.Dir, cmd.Env = unit, tool
		out, err := cmd.CombinedOutput()
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		t.Logf("tofu %s: exit %d\n%s", args[0], code, lastLines(string(out), 12))
		if args[0] == "plan" && code != 0 || args[0] == "init" && err != nil {
			t.Errorf("tofu %s: exit %d, want 0", args[0], code)
		}
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
