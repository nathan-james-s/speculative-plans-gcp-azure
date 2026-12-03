package runner

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// mixedUnits sets a fixture up with four units: Terragrunt and plain, each with
// and without an existing state object.
func mixedUnits(f *fixture) (withState, noState []string) {
	withState = []string{"tg-old", "plain-old"}
	noState = []string{"tg-new", "plain-new"}
	refs := map[string]model.StateRef{}
	var existing []model.StateRef
	f.locator.units = nil
	delete(f.bundle, "app/terragrunt.hcl")
	delete(f.bundle, "app/main.tf")
	for _, dir := range []string{"plain-new", "plain-old", "tg-new", "tg-old"} {
		tg := strings.HasPrefix(dir, "tg-")
		f.locator.units = append(f.locator.units, locate.Unit{Dir: dir, Terragrunt: tg})
		f.bundle[dir+"/main.tf"] = "terraform {}\n"
		if tg {
			f.bundle[dir+"/terragrunt.hcl"] = "remote_state {}\n"
		}
		refs[dir] = model.StateRef{Backend: model.BackendGCS, Bucket: "example-state", Key: "payments-dev/" + dir}
		if slices.Contains(withState, dir) {
			existing = append(existing, refs[dir])
		}
	}
	f.locator.refs = refs
	f.identity = &tracingIdentity{tr: f.tr, existing: existing}
	f.req.Scope, f.req.All = ".", true
	return withState, noState
}

// tracingIdentity records each state-existence check and keeps the contexts it
// was prepared with.
type tracingIdentity struct {
	tr       *trace
	existing []model.StateRef
	mu       sync.Mutex
	ctxs     []context.Context
	dirs     []string
}

func (i *tracingIdentity) prepare(ctx context.Context, dir string) (map[string]string, error) {
	i.mu.Lock()
	i.ctxs = append(i.ctxs, ctx)
	i.dirs = append(i.dirs, dir)
	i.mu.Unlock()
	return map[string]string{}, nil
}

func (i *tracingIdentity) PrepareAzure(ctx context.Context, dir string) (map[string]string, error) {
	return i.prepare(ctx, dir)
}

func (i *tracingIdentity) PrepareGCP(ctx context.Context, dir string) (map[string]string, error) {
	return i.prepare(ctx, dir)
}

func (i *tracingIdentity) StateExists(_ context.Context, ref model.StateRef) (bool, error) {
	i.tr.add("state-exists:" + strings.TrimPrefix(ref.Key, "payments-dev/"))
	return slices.Contains(i.existing, ref), nil
}

func (i *tracingIdentity) contexts() []context.Context {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.ctxs)
}

// Spikes on both clouds: with a read-only identity `tofu init` itself fails when
// the state object is missing. So every unit's state check, and the switch to the
// in-run local backend, must come before the first init of any unit, and the
// backend override must already be in place when a unit's init and plan start.
func TestStateCheckedAndBackendSwitchedBeforeInit(t *testing.T) {
	f := newFixture(t)
	withState, noState := mixedUnits(f)
	f.proc.before = func(_ context.Context, c Cmd) {
		// The static tier (static.go) configures no backend and runs before
		// the state checks.
		if isStatic(c) {
			return
		}
		if s := sub(c); s == "init" || s == "plan" {
			_, err := os.Stat(filepath.Join(c.Dir, localBackendFile))
			f.tr.add(fmt.Sprintf("%s:%s:local-backend=%v", s, filepath.Base(c.Dir), err == nil))
		}
	}
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v", got)
	}
	events := f.tr.all()
	firstInit, lastCheck := -1, -1
	for i, e := range events {
		if strings.HasPrefix(e, "state-exists:") {
			lastCheck = i
		}
		if firstInit < 0 && (strings.HasSuffix(e, ":init") || strings.HasSuffix(e, ":plan")) && strings.HasPrefix(e, "proc:") {
			firstInit = i
		}
	}
	if firstInit < 0 || lastCheck < 0 || lastCheck > firstInit {
		t.Fatalf("a state check came after the first init or plan (last check %d, first init %d): %v", lastCheck, firstInit, events)
	}
	for _, u := range append(slices.Clone(withState), noState...) {
		local := slices.Contains(noState, u)
		check := slices.Index(events, "state-exists:"+u)
		init := slices.Index(events, fmt.Sprintf("init:%s:local-backend=%v", u, local))
		plan := slices.Index(events, fmt.Sprintf("plan:%s:local-backend=%v", u, local))
		if check < 0 || init < 0 || plan < 0 || check >= init || init >= plan {
			t.Errorf("unit %s (no state: %v): want state check, then init, then plan, with the local backend %v at both; got check %d, init %d, plan %d in %v",
				u, local, local, check, init, plan, events)
		}
		if n := countPrefix(events, "state-exists:"+u); n != 1 {
			t.Errorf("unit %s: %d state checks", u, n)
		}
	}
}

func countPrefix(events []string, prefix string) int {
	n := 0
	for _, e := range events {
		if e == prefix {
			n++
		}
	}
	return n
}

// Every OpenTofu and Terragrunt command line the runner builds, for Terragrunt
// and plain units, with and without state, fast or not.
//
//   - Only known subcommands run. A new one (refresh, output, state, ...) fails
//     this test until it is classified here.
//   - Every subcommand that can take a state lock has -lock=false: a read-only
//     plan with locking on hangs on the gcs backend.
//   - No command line turns locking back on or sets a lock timeout.
//   - Every Terragrunt invocation skips dependency outputs, so a `dependency`
//     can only ever supply its mock outputs, and never auto-inits (auto-init
//     can't be given -lock=false).
func TestEveryToolInvocation(t *testing.T) {
	// Whether the subcommand can lock state, and so must carry -lock=false.
	// `show` of a plan file and `providers schema` have no -lock option.
	// `validate` (the static tier, static.go) reads no state and takes no lock.
	locks := map[string]bool{"init": true, "plan": true, "show": false, "providers": false, "validate": false}
	for _, fast := range []bool{false, true} {
		t.Run(fmt.Sprintf("fast=%v", fast), func(t *testing.T) {
			f := newFixture(t)
			mixedUnits(f)
			f.req.Fast = fast
			got, err := f.run()
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.StatusSucceeded {
				t.Fatalf("outcome = %+v", got)
			}
			seen := map[string]int{}
			for _, c := range f.proc.commands() {
				tool := filepath.Base(c.Path)
				if tool == "conftest" {
					continue
				}
				line := fmt.Sprintf("%s %s", tool, strings.Join(c.Args, " "))
				for _, a := range c.Args {
					if strings.HasPrefix(a, "-lock=") && a != "-lock=false" || strings.HasPrefix(a, "-lock-timeout") {
						t.Errorf("locking argument %q: %s", a, line)
					}
				}
				var tofuArgs []string
				switch tool {
				case "tofu", "tofu-no-state":
					tofuArgs = c.Args
				case "terragrunt":
					if !slices.Contains(c.Args, "--no-dependency-outputs") {
						t.Errorf("terragrunt without --no-dependency-outputs: %s", line)
					}
					if !slices.Contains(c.Args, "--no-auto-init") {
						t.Errorf("terragrunt without --no-auto-init: %s", line)
					}
					if c.Args[0] == "render" {
						if !slices.Equal(c.Args, locate.RenderArgs) {
							t.Errorf("render arguments differ from locate.RenderArgs: %s", line)
						}
						seen["terragrunt render"]++
						continue
					}
					sep := slices.Index(c.Args, "--")
					if c.Args[0] != "run" || sep < 0 {
						t.Errorf("unknown terragrunt command: %s", line)
						continue
					}
					// The flags must be Terragrunt's, before the separator.
					for _, flag := range tgRunFlags {
						if i := slices.Index(c.Args, flag); i < 0 || i > sep {
							t.Errorf("%s is not a terragrunt flag here: %s", flag, line)
						}
					}
					tofuArgs = c.Args[sep+1:]
				default:
					t.Errorf("unknown tool: %s", line)
					continue
				}
				if len(tofuArgs) == 0 {
					t.Errorf("no subcommand: %s", line)
					continue
				}
				if strings.HasPrefix(filepath.Base(envValue(c.Env, "TG_TF_PATH")), staticShimName) {
					// The static tier's preparation (static.go): Terragrunt is
					// asked for a plan and the stand-in starts nothing.
					if !slices.Equal(tofuArgs, staticPrepareArgs()) {
						t.Errorf("static preparation arguments: %s", line)
					}
					seen["terragrunt prepare-static"]++
					continue
				}
				needsLockOff, known := locks[tofuArgs[0]]
				if !known {
					t.Errorf("subcommand %q is not classified in this test: %s", tofuArgs[0], line)
					continue
				}
				if needsLockOff && !slices.Contains(tofuArgs, "-lock=false") {
					t.Errorf("%s without -lock=false: %s", tofuArgs[0], line)
				}
				if tofuArgs[0] == "init" || tofuArgs[0] == "plan" {
					if !slices.Contains(tofuArgs, "-input=false") {
						t.Errorf("%s without -input=false: %s", tofuArgs[0], line)
					}
				}
				if tofuArgs[0] == "plan" && slices.Contains(tofuArgs, "-refresh=false") != fast {
					t.Errorf("fast=%v: %s", fast, line)
				}
				seen[tool+" "+tofuArgs[0]]++
			}
			// Two Terragrunt units and two plain units, each: init, plan, show,
			// providers schema; plus one render per Terragrunt unit, and one
			// preparation before init (an init with the stand-in for OpenTofu,
			// generated.go), with exactly the same arguments. Before any of
			// that, each unit's static check (static.go): for a Terragrunt
			// unit one more preparation, then for every unit `tofu init
			// -backend=false` and `tofu validate` in its root module.
			want := map[string]int{
				"terragrunt render": 2,
				"terragrunt init":   4, "terragrunt prepare-static": 2, "terragrunt plan": 2, "terragrunt show": 2, "terragrunt providers": 2,
				"tofu init": 2 + 4, "tofu plan": 2, "tofu show": 2, "tofu providers": 2, "tofu validate": 4,
			}
			for _, c := range f.proc.commands() {
				if filepath.Base(c.Path) == "tofu" && sub(c) == "init" && isStatic(c) != slices.Contains(c.Args, "-backend=false") {
					t.Errorf("an init of the static tier configures a backend: %v", c.Args)
				}
			}
			for k, n := range want {
				if seen[k] != n {
					t.Errorf("%s ran %d times, want %d (all: %v)", k, seen[k], n, seen)
				}
			}
			for k := range seen {
				if _, ok := want[k]; !ok {
					t.Errorf("unexpected command %q", k)
				}
			}
		})
	}
}

// The argument builders themselves, so the lists are pinned even for paths the
// pipeline test doesn't reach.
func TestArgumentLists(t *testing.T) {
	for name, args := range map[string][]string{
		"init":      initArgs(),
		"plan":      planArgs("/w/p.tfplan", false),
		"plan fast": planArgs("/w/p.tfplan", true),
	} {
		if !slices.Contains(args, "-lock=false") || !slices.Contains(args, "-input=false") {
			t.Errorf("%s: %v", name, args)
		}
	}
	if !slices.Contains(locate.RenderArgs, "--no-dependency-outputs") || !slices.Contains(locate.RenderArgs, "--no-auto-init") {
		t.Errorf("render: %v", locate.RenderArgs)
	}
	if !slices.Contains(tgRunFlags, "--no-dependency-outputs") || !slices.Contains(tgRunFlags, "--no-auto-init") {
		t.Errorf("terragrunt run: %v", tgRunFlags)
	}
}

// PrepareAzure starts a loopback token endpoint that lives until its context
// ends. That context must be alive whenever a tool is running, and must end when
// the run does, so the endpoint doesn't outlive it.
func TestIdentityContextOutlivesTools(t *testing.T) {
	f := newFixture(t)
	mixedUnits(f)
	id := f.identity.(*tracingIdentity)
	policyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(policyDir, "p.rego"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.cfg.PolicyDir = policyDir
	tools := 0
	f.proc.before = func(_ context.Context, c Cmd) {
		if sub(c) == "render" || isStatic(c) {
			return // render and the static tier run before any credential is prepared
		}
		ctxs := id.contexts()
		if len(ctxs) != 2 {
			t.Errorf("%s %v started before the identity was prepared", c.Path, c.Args)
		}
		for _, ctx := range ctxs {
			if ctx.Err() != nil {
				t.Errorf("the identity's context had ended when %s %v started: %v", filepath.Base(c.Path), c.Args, ctx.Err())
			}
		}
		tools++
	}
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	if tools == 0 {
		t.Fatal("no tool ran")
	}
	for _, ctx := range id.contexts() {
		if ctx.Err() == nil {
			t.Error("the identity's context is still alive after the run; its token endpoint would leak")
		}
	}
}

// At the time limit the identity's context and the tools end together: the run
// reports timed_out and nothing is left running.
func TestIdentityContextEndsAtTimeout(t *testing.T) {
	f := newFixture(t)
	id := &tracingIdentity{tr: f.tr, existing: []model.StateRef{testRef}}
	f.identity = id
	f.proc.block = true
	f.cfg.Timeout = 100 * time.Millisecond
	got, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.StatusTimedOut {
		t.Fatalf("status = %q", got.Status)
	}
	for _, ctx := range id.contexts() {
		if ctx.Err() == nil {
			t.Error("the identity's context outlived a timed-out run")
		}
	}
}

// Credential files are written outside the bundle tree, where no submitted
// configuration can reach them by a relative path and the source check never
// sees them; and the bundle root is a git repository by the time render runs,
// because Terragrunt's get_repo_root() runs git.
func TestCredentialDirsAndGitMetadata(t *testing.T) {
	f := newFixture(t)
	mixedUnits(f)
	id := f.identity.(*tracingIdentity)
	bundle := filepath.Join(f.cfg.WorkDir, "bundle")
	renders := 0
	f.proc.before = func(_ context.Context, c Cmd) {
		if sub(c) != "render" {
			return
		}
		renders++
		if _, err := os.Stat(filepath.Join(bundle, ".git", "HEAD")); err != nil {
			t.Errorf("render started before the bundle root was a git repository: %v", err)
		}
	}
	if _, err := f.run(); err != nil {
		t.Fatal(err)
	}
	if renders == 0 {
		t.Fatal("render never ran")
	}
	if f.checker.sawGit {
		t.Error("the git metadata existed while the source check ran")
	}
	if len(id.dirs) != 2 {
		t.Fatalf("credential directories: %v", id.dirs)
	}
	for _, d := range id.dirs {
		rel, err := filepath.Rel(bundle, d)
		if err != nil || !strings.HasPrefix(rel, "..") || !strings.HasPrefix(d, f.cfg.WorkDir) {
			t.Errorf("credential directory %s is inside the bundle or outside the run directory", d)
		}
	}
}

// A workspace with no third-party credentials runs on a host that has no secret
// store (the Azure host without a vault); with credentials mapped it refuses.
func TestRunsWithoutSecretStoreWhenNothingIsMapped(t *testing.T) {
	f := newFixture(t)
	f.cfg.Credentials = nil
	deps := func() Deps {
		return Deps{Blobs: f.blobs, Identity: f.identity, Checker: f.checker, Locator: f.locator, Proc: f.proc, Scanner: f.scanner}
	}
	ctx := context.Background()
	req := `{"run_id":"` + testRunID + `","workspace":"` + testWS + `","operation":"plan","scope":"app","has_bundle":true,"caller_type":"developer"}`
	must(t, f.blobs.Put(ctx, model.RequestKey(testWS, testRunID), strings.NewReader(req), true))
	must(t, f.blobs.Put(ctx, model.BundleKey(testWS, testRunID), strings.NewReader(string(tarZst(t, f.bundle))), true))
	got, err := Run(ctx, f.cfg, deps())
	if err != nil || got.Status != model.StatusSucceeded {
		t.Fatalf("outcome = %+v, %v", got, err)
	}

	f.cfg.Credentials = map[string]string{"TF_VAR_x": "x"}
	f.cfg.RunID = "run-0002-abcdef"
	if _, err := Run(ctx, f.cfg, deps()); err == nil {
		t.Fatal("ran with credentials mapped and no secret store")
	}
}

// The tool environment must not stop a tool from reaching a loopback endpoint
// such as the Azure host's token endpoint, even when the platform routes egress
// through a proxy: Go programs (OpenTofu and its providers) never proxy loopback
// requests. The child process here is this test binary with exactly the lockdown
// environment.
func TestToolsReachLoopbackEndpointThroughLockdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("token"))
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	// A proxy that refuses connections: a proxied request would fail.
	dead := "http://127.0.0.1:1"
	l, err := newLockdown(t.TempDir(), t.TempDir(), Tools{Tofu: "/usr/local/bin/tofu"},
		passFromEnviron([]string{"HTTP_PROXY=" + dead, "HTTPS_PROXY=" + dead, "http_proxy=" + dead, "https_proxy=" + dead}))
	if err != nil {
		t.Fatal(err)
	}
	env, err := l.env(map[string]string{"ARM_MSI_ENDPOINT": "http://" + ln.Addr().String() + "/metadata/identity/oauth2/token"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := OSProc{}.Run(ctx, Cmd{
		Path: os.Args[0], Args: []string{"-test.run=^TestHelperFetchEndpoint$"},
		Env: append(env, helperEnv+"=1"), Untrusted: true,
	})
	if err != nil || res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "fetched:token") {
		t.Fatalf("the tool could not reach the loopback endpoint: exit %d, %v\n%s\n%s", res.ExitCode, err, res.Stdout, res.Stderr)
	}
}

const helperEnv = "SPECPLAN_TEST_HELPER_FETCH"

// TestHelperFetchEndpoint is the child process of the test above.
func TestHelperFetchEndpoint(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		t.Skip("helper process only")
	}
	// #nosec G704 -- the URL is the test's own loopback listener
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, os.Getenv("ARM_MSI_ENDPOINT"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) // #nosec G704 -- as above
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 16)
	n, _ := resp.Body.Read(buf)
	fmt.Printf("fetched:%s\n", buf[:n])
}
