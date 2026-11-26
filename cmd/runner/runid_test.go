package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

const goodID = "01jd3k8v2m4n6p8q0r2s4t6v8w"

func claimer(id string, err error, calls *int) claimFunc {
	return func(context.Context) (claimed, error) {
		*calls++
		return claimed{RunID: id}, err
	}
}

func TestResolveRunID(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("queue unreachable")
	cases := []struct {
		name      string
		host      config.HostKind
		env       string
		claimID   string
		claimErr  error
		want      string
		wantErr   error // nil with want == "" means any other error
		wantClaim int
	}{
		{name: "azure claims", host: config.HostAzure, claimID: goodID, want: goodID, wantClaim: 1},
		{name: "azure, empty queue", host: config.HostAzure, claimErr: errNoRun, wantErr: errNoRun, wantClaim: 1},
		{name: "azure, claim fails", host: config.HostAzure, claimErr: boom, wantErr: errClaimedUnusable, wantClaim: 1},
		{name: "azure, path traversal in message", host: config.HostAzure, claimID: "../../other-ws/runs/x", wantErr: errClaimedUnusable, wantClaim: 1},
		{name: "azure, too short", host: config.HostAzure, claimID: "r1", wantErr: errClaimedUnusable, wantClaim: 1},
		{name: "azure, slash", host: config.HostAzure, claimID: "abcdefgh/ijklmnop", wantErr: errClaimedUnusable, wantClaim: 1},
		{name: "azure, empty ID with no error", host: config.HostAzure, claimID: "", wantErr: errClaimedUnusable, wantClaim: 1},
		{name: "azure, variable set", host: config.HostAzure, env: goodID, claimID: "should-not-be-used", want: goodID},
		{name: "gcp, variable set", host: config.HostGCP, env: goodID, want: goodID},
		{name: "gcp never claims", host: config.HostGCP, claimID: goodID},
		{name: "memory never claims", host: config.HostMemory, claimID: goodID},
		{name: "gcp, malformed variable", host: config.HostGCP, env: "../x"},
		{name: "azure, malformed variable is not replaced by a claim", host: config.HostAzure, env: "../x", claimID: goodID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, err := resolveRunID(ctx, tc.host, tc.env, claimer(tc.claimID, tc.claimErr, &calls))
			if calls != tc.wantClaim {
				t.Errorf("claim called %d times, want %d", calls, tc.wantClaim)
			}
			if tc.want != "" {
				if err != nil || got.RunID != tc.want {
					t.Fatalf("got %q, %v; want %q", got.RunID, err, tc.want)
				}
				return
			}
			if err == nil || got.RunID != "" {
				t.Fatalf("got %q, %v; want an error and no ID", got.RunID, err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (errors.Is(err, errNoRun) || errors.Is(err, errClaimedUnusable)) {
				t.Fatalf("err = %v, want a configuration error", err)
			}
		})
	}
}

// An empty queue is the only case that exits 0 without running.
func TestOnlyAnEmptyQueueIsQuiet(t *testing.T) {
	calls := 0
	_, err := resolveRunID(context.Background(), config.HostAzure, "", claimer("", errors.New("wrapped: "+errNoRun.Error()), &calls))
	if errors.Is(err, errNoRun) {
		t.Fatal("an error that only mentions an empty queue was treated as one")
	}
}

func TestCheckExecution(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, ok := range []map[string]string{
		{},
		{"CLOUD_RUN_TASK_COUNT": "1"},
		{"CLOUD_RUN_TASK_COUNT": "1", "CLOUD_RUN_TASK_INDEX": "0"},
	} {
		if err := checkExecution(env(ok)); err != nil {
			t.Errorf("%v refused: %v", ok, err)
		}
	}
	for _, bad := range []map[string]string{
		{"CLOUD_RUN_TASK_COUNT": "2"},
		{"CLOUD_RUN_TASK_COUNT": "0"},
		{"CLOUD_RUN_TASK_COUNT": "01"},
		{"CLOUD_RUN_TASK_COUNT": "many"},
		{"CLOUD_RUN_TASK_COUNT": "1", "CLOUD_RUN_TASK_INDEX": "1"},
		{"CLOUD_RUN_TASK_INDEX": "3"},
	} {
		if err := checkExecution(env(bad)); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// The runner must not depend on its command line: on Cloud Run a job executor can
// override container arguments. No non-test file in this package may mention
// os.Args or the flag package.
func TestRunnerIgnoresCommandLine(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range f.Imports {
			if p := strings.Trim(imp.Path.Value, `"`); p == "flag" || strings.HasSuffix(p, "/pflag") || strings.HasSuffix(p, "/cobra") {
				t.Errorf("%s imports %s", e.Name(), p)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "os" && sel.Sel.Name == "Args" {
				t.Errorf("%s reads os.Args at %s", e.Name(), fset.Position(sel.Pos()))
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no source files checked")
	}
}
