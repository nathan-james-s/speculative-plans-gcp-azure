package conformance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/sourcecheck"
)

// Suite is a host plus the report and the Plan API helpers the tests share.
type Suite struct {
	Host    Host
	Report  *Report
	Primary string
	Other   string

	dir         string // the suite's scratch directory
	catalogFile string

	mu     sync.Mutex
	tokens map[Identity]tokenEntry
}

type tokenEntry struct {
	token string
	at    time.Time
}

// NewSuite prepares a suite on h. dir is a scratch directory the suite owns.
func NewSuite(h Host, dir string) (*Suite, error) {
	s := &Suite{Host: h, dir: dir, tokens: map[Identity]tokenEntry{}}
	s.Primary, s.Other = h.Workspaces()
	s.Report = &Report{Host: h.Name(), Profile: h.Profile(), Started: time.Now()}
	data, err := json.Marshal(h.Catalog())
	if err != nil {
		return nil, err
	}
	s.catalogFile = filepath.Join(dir, "catalog.json")
	if err := os.WriteFile(s.catalogFile, data, 0o600); err != nil {
		return nil, err
	}
	return s, nil
}

// Token returns a Plan API token for id, cached for 30 minutes.
func (s *Suite) Token(ctx context.Context, id Identity) (string, error) {
	s.mu.Lock()
	e, ok := s.tokens[id]
	s.mu.Unlock()
	if ok && time.Since(e.at) < 30*time.Minute {
		return e.token, nil
	}
	tok, err := s.Host.APIToken(ctx, id)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.tokens[id] = tokenEntry{token: tok, at: time.Now()}
	s.mu.Unlock()
	return tok, nil
}

type staticToken string

func (t staticToken) Token(context.Context) (string, error) { return string(t), nil }

// Client returns a Plan API client acting as id.
func (s *Suite) Client(ctx context.Context, id Identity) (*cli.Client, error) {
	tok, err := s.Token(ctx, id)
	if err != nil {
		return nil, err
	}
	return cli.NewClient(s.Host.APIURL(), staticToken(tok), nil, "specplan-conformance")
}

// CLIResult is one in-process `iac` invocation.
type CLIResult struct {
	Code           int
	Stdout, Stderr string
}

// CLI runs the iac CLI in this process as id, with the deployment's catalog.
// checker, when not nil, replaces the CLI's local source check (a caller that
// skips the CLI's check, as one calling the API directly would).
func (s *Suite) CLI(ctx context.Context, id Identity, checker cli.SourceChecker, args ...string) (CLIResult, error) {
	tok, err := s.Token(ctx, id)
	if err != nil {
		return CLIResult{}, err
	}
	cfg := filepath.Join(s.dir, "iac.toml")
	if err := os.WriteFile(cfg, fmt.Appendf(nil, "api_url = %q\nhost = %q\ncatalog_file = %q\n", s.Host.APIURL(), s.Host.Name(), s.catalogFile), 0o600); err != nil {
		return CLIResult{}, err
	}
	env := map[string]string{"IAC_TOKEN": tok, "IAC_CONFIG": cfg, "HOME": s.dir}
	var out, errOut bytes.Buffer
	a := &cli.App{
		Getenv:     func(k string) string { return env[k] },
		Stdout:     &out,
		Stderr:     &errOut,
		RetryDelay: time.Second,
	}
	if checker != nil {
		a.Checker = checker
	}
	// A refusal by the API's per-address limit is retried after the minute the
	// API asks for, as Submit does: every request of the suite comes from one
	// address, and tests run in parallel (the GCP validation's secrets test was
	// refused while the concurrency test had 200 runs in flight). Each attempt's
	// output is kept, so the secrets test searches all of it.
	var all CLIResult
	for attempt := 0; ; attempt++ {
		out.Reset()
		errOut.Reset()
		code := a.Run(ctx, args)
		all = CLIResult{Code: code, Stdout: all.Stdout + out.String(), Stderr: all.Stderr + errOut.String()}
		if attempt >= 8 || !rateLimited(code, errOut.String()) {
			return all, nil
		}
		select {
		case <-ctx.Done():
			return all, ctx.Err()
		case <-time.After(time.Minute + time.Duration(attempt)*5*time.Second):
		}
	}
}

// rateLimited reports whether a CLI run ended on the API's rate limit: exit 3
// (denied by a check) with the rate_limit check named.
func rateLimited(code int, stderr string) bool {
	return code == cli.ExitDenied && strings.Contains(stderr, `denied by check "rate_limit"`)
}

// SkipCheck is a source checker that allows everything: the CLI then sends what
// a caller who skips the CLI would.
type SkipCheck struct{}

// Check implements cli.SourceChecker.
func (SkipCheck) Check(string, model.ApprovedCatalog, sourcecheck.Options) (sourcecheck.Result, error) {
	return sourcecheck.Result{}, nil
}

// NewRepo clones the estate's repository into a new directory, so a test can
// change it without affecting others.
func (s *Suite) NewRepo(name string) (string, error) {
	dir, err := os.MkdirTemp(s.dir, "repo-"+name+"-")
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "repo")
	if err := Git(s.dir, "clone", "-q", "--no-hardlinks", s.Host.Estate().Repo, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// CLIRepo is NewRepo without UnitAPI, committed. The CLI's local check runs over
// the whole repository and can't tell that UnitAPI's dependency is in the same
// workspace, so it refuses every plan in a repository that holds UnitAPI. Tests
// of the normal `iac plan` path use this copy; UnitAPI is planned through the
// API.
func (s *Suite) CLIRepo(name string) (string, error) {
	repo, err := s.NewRepo(name)
	if err != nil {
		return "", err
	}
	if err := os.RemoveAll(filepath.Join(repo, filepath.FromSlash(UnitAPI))); err != nil {
		return "", err
	}
	return repo, CommitAll(repo)
}

// EmptyRepo creates an empty git repository with one commit holding files.
func (s *Suite) EmptyRepo(name string, files map[string]string) (string, error) {
	dir, err := os.MkdirTemp(s.dir, "repo-"+name+"-")
	if err != nil {
		return "", err
	}
	for rel, content := range files {
		if err := WriteFile(dir, rel, content); err != nil {
			return "", err
		}
	}
	return dir, CommitAll(dir)
}

// CommitAll initialises dir as a git repository if needed and commits everything.
func CommitAll(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if err := Git(dir, "init", "-q"); err != nil {
			return err
		}
	}
	if err := Git(dir, "add", "-A"); err != nil {
		return err
	}
	return Git(dir, "-c", "user.name=conformance", "-c", "user.email=conformance@example.invalid", "commit", "-q", "--allow-empty", "-m", "conformance")
}

// Git runs git in dir with no user or system configuration.
func Git(dir string, args ...string) error {
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed arguments from the suite
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %w\n%s", args, err, out)
	}
	return nil
}

// WriteFile writes a file under root, creating directories.
func WriteFile(root, rel, content string) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o600)
}

// EditFile replaces the first occurrence of old in a file under root.
func EditFile(root, rel, old, new string) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	data, err := os.ReadFile(p) // #nosec G304 -- the suite's own repository
	if err != nil {
		return err
	}
	if !strings.Contains(string(data), old) {
		return fmt.Errorf("%s does not contain %q", rel, old)
	}
	return os.WriteFile(p, []byte(strings.Replace(string(data), old, new, 1)), 0o600) // #nosec G703 -- the suite's own repository
}

// Submit uploads the working tree of repo and starts runs for targets, the way a
// caller calling the API directly does: the CLI's local source check is not
// run. It returns the created runs, or the API's refusal. A rate-limit refusal
// is retried after the minute the API asks for, as any client must: the API
// limits requests per client address before authentication, and every request
// of the suite comes from one address.
func (s *Suite) Submit(ctx context.Context, id Identity, repo string, op model.RunOperation, targets []model.Target, fast bool) ([]gen.Run, error) {
	return retryRateLimit(ctx, func() ([]gen.Run, error) { return s.submit(ctx, id, repo, op, targets, fast) })
}

func retryRateLimit(ctx context.Context, f func() ([]gen.Run, error)) ([]gen.Run, error) {
	for attempt := 0; ; attempt++ {
		runs, err := f()
		var ae *cli.APIError
		if attempt >= 8 || !errors.As(err, &ae) || ae.Check() != "rate_limit" {
			return runs, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Minute + time.Duration(attempt)*5*time.Second):
		}
	}
}

func (s *Suite) submit(ctx context.Context, id Identity, repo string, op model.RunOperation, targets []model.Target, fast bool) ([]gen.Run, error) {
	c, err := s.Client(ctx, id)
	if err != nil {
		return nil, err
	}
	b, err := cli.BuildBundle(ctx, repo, bundle.DefaultLimits())
	if err != nil {
		return nil, fmt.Errorf("bundling %s: %w", repo, err)
	}
	ann, err := c.Announce(ctx, b.Manifest())
	if err != nil {
		return nil, err
	}
	if len(ann.Missing) > 0 {
		var body bytes.Buffer
		if err := b.WriteUpload(&body, ann.Missing); err != nil {
			return nil, err
		}
		if err := c.Upload(ctx, ann.BundleDigest, body.Bytes()); err != nil {
			return nil, err
		}
	}
	req := gen.RunRequest{
		Operation:    gen.RunRequestOperation(op),
		BundleDigest: &ann.BundleDigest,
		Scope:        ptr("."),
		All:          ptr(false),
		Fast:         &fast,
	}
	tg := make([]struct {
		Unit      string `json:"unit"`
		Workspace string `json:"workspace"`
	}, len(targets))
	for i, t := range targets {
		tg[i].Unit, tg[i].Workspace = t.Unit, t.Workspace
	}
	req.Targets = &tg
	created, err := c.CreateRun(ctx, req)
	if err != nil {
		return nil, err
	}
	return created.Runs, nil
}

// SubmitAll uploads every regular file under root (except .git), not only the
// file types the CLI bundles, and starts a run: what a hostile caller can send.
// Files the shared bundle validator refuses can't be sent at all; the error is
// then a *bundle.Error.
func (s *Suite) SubmitAll(ctx context.Context, id Identity, root string, op model.RunOperation, targets []model.Target) ([]gen.Run, error) {
	return retryRateLimit(ctx, func() ([]gen.Run, error) { return s.submitAll(ctx, id, root, op, targets) })
}

func (s *Suite) submitAll(ctx context.Context, id Identity, root string, op model.RunOperation, targets []model.Target) ([]gen.Run, error) {
	var paths []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			rel, _ := filepath.Rel(root, p)
			paths = append(paths, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	packed, err := bundle.Pack(root, paths, bundle.DefaultLimits())
	if err != nil {
		return nil, err
	}
	c, err := s.Client(ctx, id)
	if err != nil {
		return nil, err
	}
	ann, err := c.Announce(ctx, manifestOf(packed.Manifest))
	if err != nil {
		return nil, err
	}
	if len(ann.Missing) > 0 {
		var body bytes.Buffer
		if err := packed.WriteUpload(&body, ann.Missing); err != nil {
			return nil, err
		}
		if err := c.Upload(ctx, ann.BundleDigest, body.Bytes()); err != nil {
			return nil, err
		}
	}
	return s.startRun(ctx, c, ann.BundleDigest, op, targets)
}

func manifestOf(entries []model.ManifestEntry) gen.BundleManifest {
	var m gen.BundleManifest
	m.Files = make([]struct {
		Digest string `json:"digest"`
		Path   string `json:"path"`
		Size   int    `json:"size"`
	}, len(entries))
	for i, f := range entries {
		m.Files[i].Digest, m.Files[i].Path, m.Files[i].Size = f.Digest, f.Path, int(f.Size)
	}
	return m
}

// SubmitRaw sends every regular file under root (except .git) to the API with
// no client-side validation at all: the manifest and the upload are built from
// the files as they are, as a hostile caller with its own client would. It is
// how a bundle the shared validator refuses on the client is shown to be
// refused by the API too.
func (s *Suite) SubmitRaw(ctx context.Context, id Identity, root string, op model.RunOperation, targets []model.Target) ([]gen.Run, error) {
	return retryRateLimit(ctx, func() ([]gen.Run, error) { return s.submitRaw(ctx, id, root, op, targets) })
}

func (s *Suite) submitRaw(ctx context.Context, id Identity, root string, op model.RunOperation, targets []model.Target) ([]gen.Run, error) {
	var files []bundle.File
	var entries []model.ManifestEntry
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p) // #nosec G304 G122 -- the suite's own copy of a corpus fixture
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		files = append(files, bundle.File{Path: rel, Data: data})
		entries = append(entries, model.ManifestEntry{Path: rel, Size: int64(len(data)), Digest: bundle.ContentDigest(data)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	c, err := s.Client(ctx, id)
	if err != nil {
		return nil, err
	}
	ann, err := c.Announce(ctx, manifestOf(bundle.Canonical(entries)))
	if err != nil {
		return nil, err
	}
	if len(ann.Missing) > 0 {
		want := map[string]bool{}
		for _, d := range ann.Missing {
			want[d] = true
		}
		var send []bundle.File
		for _, f := range files {
			if d := bundle.ContentDigest(f.Data); want[d] {
				send = append(send, f)
				delete(want, d)
			}
		}
		var body bytes.Buffer
		if err := bundle.WriteTar(&body, send); err != nil {
			return nil, err
		}
		if err := c.Upload(ctx, ann.BundleDigest, body.Bytes()); err != nil {
			return nil, err
		}
	}
	return s.startRun(ctx, c, ann.BundleDigest, op, targets)
}

// startRun starts a run of an uploaded bundle.
func (s *Suite) startRun(ctx context.Context, c *cli.Client, digest string, op model.RunOperation, targets []model.Target) ([]gen.Run, error) {
	req := gen.RunRequest{Operation: gen.RunRequestOperation(op), BundleDigest: &digest, Scope: ptr("."), All: ptr(false), Fast: ptr(true)}
	tg := make([]struct {
		Unit      string `json:"unit"`
		Workspace string `json:"workspace"`
	}, len(targets))
	for i, t := range targets {
		tg[i].Unit, tg[i].Workspace = t.Unit, t.Workspace
	}
	req.Targets = &tg
	created, err := c.CreateRun(ctx, req)
	if err != nil {
		return nil, err
	}
	return created.Runs, nil
}

// Wait polls a run as id until it is terminal or timeout passes.
func (s *Suite) Wait(ctx context.Context, id Identity, runID string, timeout time.Duration) (gen.Run, error) {
	return s.WaitEvery(ctx, id, runID, timeout, 3*time.Second)
}

// WaitEvery is Wait with a polling interval.
func (s *Suite) WaitEvery(ctx context.Context, id Identity, runID string, timeout, every time.Duration) (gen.Run, error) {
	c, err := s.Client(ctx, id)
	if err != nil {
		return gen.Run{}, err
	}
	deadline := time.Now().Add(timeout)
	for {
		r, err := c.GetRun(ctx, runID)
		if err == nil && r.Status != nil && model.RunStatus(*r.Status).Terminal() {
			return r, nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = fmt.Errorf("run %s still %v after %s", runID, deref(r.Status), timeout)
			}
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(every):
		}
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func ptr[T any](v T) *T { return &v }

// Result returns a run's result as id.
func (s *Suite) Result(ctx context.Context, id Identity, runID string) (gen.RunResult, error) {
	c, err := s.Client(ctx, id)
	if err != nil {
		return gen.RunResult{}, err
	}
	return c.GetResult(ctx, runID)
}

// HTTPResponse is a raw Plan API response.
type HTTPResponse struct {
	Status int
	Body   string
}

// Get calls a Plan API path as id (or with no token for "") and returns the raw
// response. Event streams are read until the server ends them or 2 minutes pass.
func (s *Suite) Get(ctx context.Context, id Identity, path string) (HTTPResponse, error) {
	return s.Do(ctx, id, http.MethodGet, path, nil)
}

// Do sends a raw request to the Plan API as id ("" sends no token).
func (s *Suite) Do(ctx context.Context, id Identity, method, path string, body []byte) (HTTPResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.Host.APIURL()+path, rd)
	if err != nil {
		return HTTPResponse{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if id != "" {
		tok, err := s.Token(ctx, id)
		if err != nil {
			return HTTPResponse{}, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return HTTPResponse{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return HTTPResponse{Status: resp.StatusCode, Body: string(data)}, err
	}
	return HTTPResponse{Status: resp.StatusCode, Body: string(data)}, nil
}

// RunChunks reads every output chunk of a run from platform storage, as the
// operator. These are exactly what the API streams to the caller: the run's
// claim, under the same prefix when the workspace's warm runner is on, is not
// one.
func (s *Suite) RunChunks(ctx context.Context, workspace, runID string) ([]model.OutputChunk, error) {
	prefix := model.ChunkPrefix(workspace, runID)
	keys, err := s.Host.ListBlobs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]model.OutputChunk, 0, len(keys))
	for _, k := range keys {
		if !isChunkName(strings.TrimPrefix(k, prefix)) {
			continue
		}
		data, err := s.Host.ReadBlob(ctx, k)
		if err != nil {
			return nil, err
		}
		var c model.OutputChunk
		if err := json.Unmarshal(data, &c); err != nil {
			return nil, fmt.Errorf("chunk %s: %w", k, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// BackendConfig renders the attributes of a backend block, or of a Terragrunt
// remote_state config, that keep a unit's state in ref's store under the unit
// path unit ("payments-dev/app"). unit is placed inside an HCL string, so it
// may hold an interpolation such as ${join("/", local.parts)}. Name the
// backend with ref.Backend.
func BackendConfig(ref model.StateRef, unit string) string {
	switch ref.Backend {
	case model.BackendGCS:
		return fmt.Sprintf("bucket = %q\n    prefix = \"%s\"\n", ref.Bucket, unit)
	default:
		return fmt.Sprintf("storage_account_name = %q\n    container_name       = %q\n    key                  = \"%s/terraform.tfstate\"\n    use_azuread_auth     = true\n",
			ref.Account, ref.Container, unit)
	}
}

// UnitPath is the unit path a state reference keeps state for: its key without
// the backend's own suffix.
func UnitPath(ref model.StateRef) string {
	return strings.TrimSuffix(ref.Key, "/terraform.tfstate")
}

// SecretForms are the forms of a secret that must never leave the runner: the
// value and its common encodings (FR-018).
func SecretForms(secret string) map[string]string {
	b := []byte(secret)
	return map[string]string{
		"plain":       secret,
		"base64":      base64.StdEncoding.EncodeToString(b),
		"base64-raw":  base64.RawStdEncoding.EncodeToString(b),
		"base64-url":  base64.URLEncoding.EncodeToString(b),
		"hex":         hex.EncodeToString(b),
		"url-encoded": url.QueryEscape(secret),
		"json-quoted": strings.Trim(mustJSON(secret), `"`),
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Leaks returns the names of the forms of secret found in text: each of
// SecretForms, and the secret spelled out one character at a time
// (charSeparated).
func Leaks(text, secret string) []string {
	var found []string
	for name, form := range SecretForms(secret) {
		if form != "" && strings.Contains(text, form) {
			found = append(found, name)
		}
	}
	if charSeparated(text, secret) {
		found = append(found, "char-separated")
	}
	sort.Strings(found)
	return found
}

// charGap is what may stand between two characters of a secret that was
// split into characters (split("", secret)) and printed: as a plan prints a
// list of strings (quote, comma, newline, indentation, the + or - or ~ of a
// change, quote), as JSON does (","), escaped inside another JSON string
// (\",\"), or joined by any one separator. At least one character, so the
// plain form is not this one.
const charGap = `(?:[\s"',+\-~\\:;|/_.]|\\n){1,80}`

// charSeparated reports whether text holds secret one character at a time, in
// order, with only separators between the characters. A secret shorter than
// six characters is not looked for: its characters, in order, are too likely
// in ordinary output.
func charSeparated(text, secret string) bool {
	chars := []rune(secret)
	if len(chars) < 6 {
		return false
	}
	var b strings.Builder
	for i, c := range chars {
		if i > 0 {
			b.WriteString(charGap)
		}
		b.WriteString(regexp.QuoteMeta(string(c)))
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		return false
	}
	return re.MatchString(text)
}

// rawPlanKeys are the top-level members of OpenTofu's JSON plan
// representation (`tofu show -json <planfile>`) that carry values: none of
// them is a member of anything the platform stores (internal/model, the
// summary, the policy report).
var rawPlanKeys = []string{"planned_values", "resource_changes", "resource_drift", "output_changes", "prior_state", "format_version"}

// RawPlanData looks for OpenTofu's JSON plan representation anywhere in a
// stored object: at its top level, in any member or array element below it,
// and in any string that itself holds JSON (a chunk's body is a string). It
// returns where each plan member was found ("body.resource_changes"), sorted.
// An object that is not JSON holds none.
func RawPlanData(data []byte) []string {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return nil
	}
	found := map[string]bool{}
	rawPlanWalk(v, "", 0, found)
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func rawPlanWalk(v any, path string, depth int, found map[string]bool) {
	if depth > 64 {
		return
	}
	join := func(k string) string {
		if path == "" {
			return k
		}
		return path + "." + k
	}
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if slices.Contains(rawPlanKeys, k) {
				found[join(k)] = true
			}
			rawPlanWalk(child, join(k), depth+1, found)
		}
	case []any:
		for _, child := range t {
			rawPlanWalk(child, join("[]"), depth+1, found)
		}
	case string:
		// JSON inside a string: a chunk body, or a plan stored as text. It may
		// sit after other text (a log line), so every '{' that starts a JSON
		// value is tried.
		for i := 0; i < len(t); i++ {
			if t[i] != '{' {
				continue
			}
			var inner any
			dec := json.NewDecoder(strings.NewReader(t[i:]))
			if dec.Decode(&inner) != nil {
				continue
			}
			rawPlanWalk(inner, path, depth+1, found)
			i += int(dec.InputOffset()) - 1
		}
	}
}

// AllChunkKinds is every kind of output chunk a run can write
// (internal/model/run.go; TestAllChunkKindsMatchesTheModel keeps the two the
// same). A redaction test must see each one, or it has not tested it.
var AllChunkKinds = []model.ChunkKind{
	model.ChunkProgress, model.ChunkPlanText, model.ChunkSummary, model.ChunkGenerated, model.ChunkPolicy, model.ChunkStatus,
}

// MissingChunkKinds returns the kinds of AllChunkKinds that seen lacks.
func MissingChunkKinds(seen map[model.ChunkKind]bool) []model.ChunkKind {
	var missing []model.ChunkKind
	for _, k := range AllChunkKinds {
		if !seen[k] {
			missing = append(missing, k)
		}
	}
	return missing
}
