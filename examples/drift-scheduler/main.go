// Command drift-scheduler is a sample service caller: a scheduled job that, with
// no checkout of the repository, starts a full drift check of a workspace's
// latest recorded default-branch commit (or one named by -revision) through the
// Plan API and reports the result. It stores no secret: it gets a short-lived
// token from the workload identity of the cloud it runs in.
//
// See README.md for how to declare the caller and schedule it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"
)

// Exit codes, the same as `iac`.
const (
	exitNoDrift = 0
	exitError   = 1
	exitDrift   = 2
	exitDenied  = 3
	exitAuth    = 4
	exitUsage   = 5
)

type options struct {
	api         string
	workspace   string
	scope       string
	revision    string
	tokenSource string
	audience    string
	clientID    string
	poll        time.Duration
	timeout     time.Duration
	json        bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	var o options
	fs := flag.NewFlagSet("drift-scheduler", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.api, "api", getenv("SPECPLAN_API_URL"), "Plan API URL (default $SPECPLAN_API_URL)")
	fs.StringVar(&o.workspace, "workspace", getenv("SPECPLAN_WORKSPACE"), "workspace to check (default $SPECPLAN_WORKSPACE)")
	fs.StringVar(&o.scope, "scope", getenv("SPECPLAN_SCOPE"), "repository-relative directory of the unit to check (default $SPECPLAN_SCOPE)")
	fs.StringVar(&o.revision, "revision", "", "a recorded default-branch commit to check; default: the workspace's latest")
	fs.StringVar(&o.tokenSource, "token-source", getenv("SPECPLAN_TOKEN_SOURCE"), "where the token comes from: azure, gcp, or env (default $SPECPLAN_TOKEN_SOURCE)")
	fs.StringVar(&o.audience, "audience", getenv("SPECPLAN_AUDIENCE"), "token audience: api://<API client id> on Azure; the API URL on GCP (default $SPECPLAN_AUDIENCE, else the API URL)")
	fs.StringVar(&o.clientID, "client-id", getenv("SPECPLAN_IDENTITY_CLIENT_ID"), "Azure: client ID of the user-assigned managed identity to use (default $SPECPLAN_IDENTITY_CLIENT_ID)")
	fs.DurationVar(&o.poll, "poll", 10*time.Second, "how often to check the run's status")
	fs.DurationVar(&o.timeout, "timeout", 45*time.Minute, "how long to wait for the result")
	fs.BoolVar(&o.json, "json", false, "print the run's result as JSON")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if err := o.validate(); err != nil {
		fmt.Fprintf(stderr, "drift-scheduler: %v\n", err)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	ts, err := newTokenSource(o, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "drift-scheduler: %v\n", err)
		return exitUsage
	}
	c := &client{base: strings.TrimRight(o.api, "/"), tokens: ts, http: &http.Client{Timeout: time.Minute}}
	code, err := check(ctx, c, o, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "drift-scheduler: %v\n", err)
	}
	return code
}

func (o options) validate() error {
	u, err := url.Parse(o.api)
	switch {
	case o.api == "" || err != nil || u.Host == "":
		return errors.New("-api must be the Plan API's URL")
	case u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())):
		// The bearer token must never cross a network in the clear.
		return errors.New("-api must use https (http only to a loopback address, for local testing)")
	case o.workspace == "" || o.scope == "":
		return errors.New("-workspace and -scope are required")
	case o.revision != "" && !isHex(o.revision, 7, 64):
		return errors.New("-revision must be a commit ID: 7 to 64 lowercase hex characters")
	case o.poll <= 0 || o.timeout <= 0:
		return errors.New("-poll and -timeout must be positive")
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isHex(s string, min, max int) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// Run, DriftCode, and RunResult are the parts of the API's types this program
// reads.
type Run struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	ExitCode *int   `json:"exit_code"`
	Denial   *struct {
		Check   string `json:"check"`
		Message string `json:"message"`
	} `json:"denial"`
}

type DriftCode struct {
	Revision   string `json:"revision"`
	UploadedBy string `json:"uploaded_by"`
	UploadedAt string `json:"uploaded_at"`
	Selected   string `json:"selected"`
	Note       string `json:"note"`
}

type RunResult struct {
	Run       *Run       `json:"run"`
	DriftCode *DriftCode `json:"drift_code"`
	Units     []struct {
		Unit     string `json:"unit"`
		ExitCode *int   `json:"exit_code"`
		Summary  *struct {
			Counts struct {
				Add     int `json:"add"`
				Change  int `json:"change"`
				Destroy int `json:"destroy"`
			} `json:"counts"`
			Resources []struct {
				Address string `json:"address"`
				Action  string `json:"action"`
			} `json:"resources"`
		} `json:"summary"`
	} `json:"units"`
}

func terminal(status string) bool {
	switch status {
	case "succeeded", "failed", "denied", "timed_out", "rejected":
		return true
	}
	return false
}

// check starts the drift check, waits for it, and reports the result.
func check(ctx context.Context, c *client, o options, stdout, stderr io.Writer) (int, error) {
	req := map[string]any{
		"operation": "drift_full",
		"scope":     o.scope,
		"targets":   []map[string]string{{"unit": o.scope, "workspace": o.workspace}},
	}
	if o.revision != "" {
		req["revision"] = o.revision
	}
	var started struct {
		Runs []Run `json:"runs"`
	}
	if code, err := c.do(ctx, http.MethodPost, "/v1/runs", req, &started); err != nil {
		return code, fmt.Errorf("starting the drift check: %w", err)
	}
	if len(started.Runs) != 1 {
		return exitError, fmt.Errorf("the API started %d runs, want 1", len(started.Runs))
	}
	id := started.Runs[0].ID
	fmt.Fprintf(stderr, "run %s started in workspace %s\n", clean(id), clean(o.workspace))

	run := started.Runs[0]
	for !terminal(run.Status) {
		select {
		case <-ctx.Done():
			return exitError, fmt.Errorf("run %s did not finish in time: %w", clean(id), ctx.Err())
		case <-time.After(o.poll):
		}
		if code, err := c.do(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(id), nil, &run); err != nil {
			return code, fmt.Errorf("checking run %s: %w", clean(id), err)
		}
	}

	var raw json.RawMessage
	if code, err := c.do(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(id)+"/result", nil, &raw); err != nil {
		return code, fmt.Errorf("reading the result of run %s: %w", clean(id), err)
	}
	var res RunResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return exitError, fmt.Errorf("reading the result of run %s: %w", clean(id), err)
	}
	if o.json {
		fmt.Fprintln(stdout, string(raw))
	} else {
		report(stdout, res)
	}
	return exitFor(run), nil
}

// report prints the result. Everything in it came from plan data: it is printed
// as data, with control characters removed, and never acted on.
func report(w io.Writer, res RunResult) {
	if dc := res.DriftCode; dc != nil {
		fmt.Fprintf(w, "drift check of commit %s uploaded by %s at %s (%s)\n",
			clean(dc.Revision), clean(dc.UploadedBy), clean(dc.UploadedAt), clean(dc.Selected))
		if dc.Note != "" {
			fmt.Fprintf(w, "note: %s\n", clean(dc.Note))
		}
	}
	for _, u := range res.Units {
		code := "?"
		if u.ExitCode != nil {
			code = fmt.Sprint(*u.ExitCode)
		}
		if u.Summary == nil {
			fmt.Fprintf(w, "%s: exit %s\n", clean(u.Unit), code)
			continue
		}
		c := u.Summary.Counts
		fmt.Fprintf(w, "%s: exit %s, %d to add, %d to change, %d to destroy\n", clean(u.Unit), code, c.Add, c.Change, c.Destroy)
		for _, r := range u.Summary.Resources {
			fmt.Fprintf(w, "  %s %s\n", clean(r.Action), clean(r.Address))
		}
	}
	if r := res.Run; r != nil {
		fmt.Fprintf(w, "run %s: %s\n", clean(r.ID), clean(r.Status))
		if r.Denial != nil {
			fmt.Fprintf(w, "denied by %s: %s\n", clean(r.Denial.Check), clean(r.Denial.Message))
		}
	}
}

func exitFor(r Run) int {
	switch {
	case r.Status == "succeeded" && r.ExitCode != nil && *r.ExitCode == 2:
		return exitDrift
	case r.Status == "succeeded":
		return exitNoDrift
	case r.Status == "denied" || r.Status == "rejected":
		return exitDenied
	}
	return exitError
}

// clean removes control characters, so text from plan data can't drive the
// terminal or forge lines of this program's output.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}

// client calls the Plan API with a fresh token on every request.
type client struct {
	base   string
	tokens tokenSource
	http   *http.Client
}

// problem is the API's application/problem+json body.
type problem struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Check  string `json:"check"`
}

func (c *client) do(ctx context.Context, method, path string, in, out any) (int, error) {
	tok, err := c.tokens.token(ctx)
	if err != nil {
		return exitAuth, fmt.Errorf("getting a token: %w", err)
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return exitError, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return exitError, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req) // #nosec G704 -- the URL is the configured Plan API
	if err != nil {
		return exitError, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return exitError, err
	}
	if resp.StatusCode >= 300 {
		var p problem
		_ = json.Unmarshal(data, &p)
		msg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if p.Check != "" {
			msg = fmt.Sprintf("refused by check %q: %s %s", clean(p.Check), clean(p.Title), clean(p.Detail))
		}
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			msg += " (retry after " + clean(ra) + "s)"
		}
		return exitForStatus(resp.StatusCode), errors.New(msg)
	}
	if out == nil {
		return exitNoDrift, nil
	}
	return exitNoDrift, json.Unmarshal(data, out)
}

func exitForStatus(status int) int {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return exitAuth
	case http.StatusTooManyRequests, http.StatusUnprocessableEntity:
		return exitDenied
	}
	return exitError
}
