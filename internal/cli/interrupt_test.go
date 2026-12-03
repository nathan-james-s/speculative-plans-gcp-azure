package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/locate"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// hangingServer answers nothing: each request waits until its client goes
// away. arrived is signalled when the first request matching hang arrives;
// other requests go to next.
func hangingServer(t *testing.T, hang func(*http.Request) bool, next http.Handler) (*httptest.Server, <-chan string) {
	t.Helper()
	arrived := make(chan string, 1)
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hang(r) {
			next.ServeHTTP(w, r)
			return
		}
		once.Do(func() { arrived <- r.Method + " " + r.URL.Path })
		// net/http notices a client that went away only once the request's
		// body has been read.
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second): // bounded, so a client that never gives up fails its test
		}
	}))
	t.Cleanup(srv.Close)
	return srv, arrived
}

// runInterrupted runs the command, cancels its context (what SIGINT does in
// cmd/iac) once `when` is signalled, and returns the exit code.
func runInterrupted(t *testing.T, ta *testApp, when <-chan string, args ...string) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- ta.Run(ctx, args) }()
	select {
	case <-when:
	case code := <-done:
		t.Fatalf("iac %s ended with exit %d before it could be interrupted:\n%s", strings.Join(args, " "), code, ta.err.String())
	case <-time.After(20 * time.Second):
		t.Fatalf("iac %s never reached the point of interruption:\n%s", strings.Join(args, " "), ta.err.String())
	}
	cancel()
	select {
	case code := <-done:
		return code
	case <-time.After(20 * time.Second):
		t.Fatalf("iac %s did not stop when interrupted:\n%s", strings.Join(args, " "), ta.err.String())
		return -1
	}
}

// Every command that talks to the API exits 130 when it is interrupted while
// the server is not answering, not 1 (contracts/cli-mcp.md).
func TestInterruptExits130WhateverTheCommand(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	unit := filepath.Join(repo, "live", "app")
	for _, args := range [][]string{
		{"whoami"},
		{"whoami", "--json"},
		{"status", "run-1"},
		{"result", "run-1"},
		{"attach", "run-1"},
		{"units", "--revision", "0123abc", "--workspace", "w"},
		{"plan", "--workspace", "w", unit},
		{"plan", unit},
		{"generate", "--workspace", "w", unit},
		{"drift", "--revision", "0123abc", "--workspace", "w", unit},
	} {
		t.Run(strings.ReplaceAll(strings.Join(args, " "), unit, "<unit>"), func(t *testing.T) {
			srv, arrived := hangingServer(t, func(*http.Request) bool { return true }, nil)
			ta := newTestApp(t, srv.URL)
			ta.Locator = &fakeLocator{
				units: []locate.Unit{{Dir: "live/app", Terragrunt: true}},
				refs:  map[string]model.StateRef{"live/app": {Backend: model.BackendGCS, Bucket: "state", Key: "live/app"}},
			}
			code := runInterrupted(t, ta, arrived, args...)
			if code != ExitInterrupted {
				t.Errorf("exit %d, want %d\n%s", code, ExitInterrupted, ta.err.String())
			}
			// A followed run says so in its own words, with how to attach.
			if !strings.Contains(ta.err.String(), "iac "+args[0]+": interrupted") && !strings.Contains(ta.err.String(), "iac: interrupted; the run continues") {
				t.Errorf("stderr does not say the command was interrupted:\n%s", ta.err.String())
			}
			if strings.Contains(ta.err.String(), "context canceled") {
				t.Errorf("stderr reports the cancellation as an error:\n%s", ta.err.String())
			}
		})
	}
}

// An interrupt while the bundle's content is being uploaded exits 130.
func TestInterruptDuringUploadExits130(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, _ := newFakeAPI(t)
	f.runs = []*fakeRun{planRun("run-x", "w", "live/app", 0)}
	srv, arrived := hangingServer(t, func(r *http.Request) bool { return r.Method == http.MethodPut }, f)
	ta := newTestApp(t, srv.URL)
	code := runInterrupted(t, ta, arrived, "plan", "--workspace", "w", filepath.Join(repo, "live", "app"))
	if code != ExitInterrupted || !strings.Contains(ta.err.String(), "iac plan: interrupted") {
		t.Errorf("exit %d, want %d\n%s", code, ExitInterrupted, ta.err.String())
	}
	for _, r := range f.requestLog() {
		if r == "POST /v1/runs" {
			t.Error("a run was started after the interrupt")
		}
	}
}

// interruptedLocator stands for a local step cut short by the interrupt: the
// signal reaches the tool the CLI runs, which fails in its own words, with no
// cancellation in the error.
type interruptedLocator struct {
	fakeLocator
	reached chan string
}

func (l *interruptedLocator) StateRef(ctx context.Context, _ string, _ locate.Unit) (model.StateRef, error) {
	l.reached <- "state ref"
	<-ctx.Done()
	return model.StateRef{}, errors.New("terragrunt: signal: interrupt")
}

// An interrupt during a local step (here resolving a unit's state location,
// which runs a tool) exits 130, although the step's own error says nothing of
// a cancelled context and would otherwise be a usage error.
func TestInterruptDuringALocalStepExits130(t *testing.T) {
	repo := makeRepo(t, sampleRepo)
	f, srv := newFakeAPI(t)
	f.resolve = okResolve("w")
	ta := newTestApp(t, srv.URL)
	loc := &interruptedLocator{fakeLocator: fakeLocator{units: []locate.Unit{{Dir: "live/app", Terragrunt: true}}}, reached: make(chan string, 1)}
	ta.Locator = loc
	code := runInterrupted(t, ta, loc.reached, "plan", filepath.Join(repo, "live", "app"))
	if code != ExitInterrupted || !strings.Contains(ta.err.String(), "iac plan: interrupted") {
		t.Errorf("exit %d, want %d\n%s", code, ExitInterrupted, ta.err.String())
	}
	for _, r := range f.requestLog() {
		if strings.HasPrefix(r, "POST /v1/runs") || strings.HasPrefix(r, "PUT") {
			t.Errorf("%s was sent after the interrupt", r)
		}
	}
}

// `iac mcp` interrupted exits 130; closing its input is still a clean exit
// (the MCP harness checks that one).
func TestInterruptedMCPServerExits130(t *testing.T) {
	_, srv := newFakeAPI(t)
	ta := newTestApp(t, srv.URL)
	stdin, feed := io.Pipe()
	defer feed.Close()
	ta.Stdin = stdin
	// Give the server a moment to be reading its input, so the interrupt
	// lands on a running server either way.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- ta.Run(ctx, []string{"mcp"}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != ExitInterrupted {
			t.Errorf("exit %d, want %d\n%s", code, ExitInterrupted, ta.err.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("iac mcp did not stop when interrupted")
	}
	if out := ta.out.String(); out != "" {
		t.Errorf("the interrupt wrote to standard output, which carries only the protocol: %q", out)
	}
}

// What an interrupt does not change: a command that succeeded, an outcome the
// command already reported, an answer the API gave, a local check's denial,
// and anything at all while the context is live.
func TestInterruptionKeepsCompletedOutcomes(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	detail := "no assignment"
	apiErr := &APIError{Op: "whoami", Status: 403, Problem: &gen.Problem{Status: 403, Check: "authorization", Title: "Not allowed", Detail: &detail}}
	plain := errors.New("dial tcp: connection refused")
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want int
	}{
		{"success, interrupted afterwards", cancelled, nil, ExitNoChanges},
		{"finished runs with changes", cancelled, withCode(ExitChanges, errSilent), ExitChanges},
		{"finished runs that failed", cancelled, withCode(ExitError, errSilent), ExitError},
		{"a followed run, already reported as interrupted", cancelled, withCode(ExitInterrupted, errSilent), ExitInterrupted},
		{"the API's refusal", cancelled, apiErr, ExitAuth},
		{"the API's refusal, wrapped", cancelled, fmt.Errorf("starting the run: %w", apiErr), ExitAuth},
		{"a local check's denial", cancelled, withCode(ExitDenied, &checkFailedError{}), ExitDenied},
		{"a cancelled request", cancelled, fmt.Errorf("whoami: %w", context.Canceled), ExitInterrupted},
		{"a transport failure", cancelled, plain, ExitInterrupted},
		{"a usage error from a killed tool", cancelled, usageErrorf("git: signal: killed"), ExitInterrupted},
		{"a transport failure, not interrupted", live, plain, ExitError},
		{"a usage error, not interrupted", live, usageErrorf("unknown flag"), ExitUsage},
		{"a cancelled inner step, not interrupted", live, fmt.Errorf("waiting: %w", context.Canceled), ExitError},
	} {
		ta := newTestApp(t, "http://127.0.0.1:1")
		ta.defaults()
		got := ta.interruption(tc.ctx, "plan", tc.err)
		if code := codeOf(got); code != tc.want {
			t.Errorf("%s: exit %d, want %d", tc.name, code, tc.want)
		}
		said := strings.Contains(ta.err.String(), "iac plan: interrupted")
		changed := !errors.Is(got, tc.err) && tc.err != nil
		if said != changed {
			t.Errorf("%s: said interrupted = %v, error replaced = %v\n%s", tc.name, said, changed, ta.err.String())
		}
	}
}
