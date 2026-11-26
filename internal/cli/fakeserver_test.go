package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/bundle"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// fakeAPI implements the parts of the Plan API contract the CLI uses.
type fakeAPI struct {
	t     *testing.T
	token string

	mu           sync.Mutex
	requests     []string   // "METHOD path"
	callerTypes  [][]string // the caller-type declaration of each request
	whoami       gen.WhoAmI
	resolve      func(locs []gen.StateLocationRef) []ResolveResult
	have         map[string]bool // content digests already stored
	uploaded     map[string][]byte
	manifest     gen.BundleManifest
	bundleDigest string
	runReq       *gen.RunRequest
	runs         []*fakeRun
	// runError, when set, answers POST /v1/runs with this problem.
	runError *gen.Problem
	// units answers GET /v1/units; unitsQuery is the last query.
	units      []string
	unitsQuery url.Values

	// Stream behaviour.
	dropAfter     int  // first connection closes after this many events (0: never)
	overlap       bool // on resume, resend the last event the client saw
	stallFirst    bool // first connection sends headers and then nothing
	silentFirst   bool // first connection sends nothing, not even headers
	notReadyCount int  // result returns not_ready this many times first
	internalCount int  // then returns an internal error this many times
	resultCalls   int  // how many times the result was asked for
	lastEventIDs  []string
	connections   int
}

type fakeRun struct {
	run    gen.Run
	chunks []model.OutputChunk
	result gen.RunResult
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{t: t, token: "test-token", have: map[string]bool{}, uploaded: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) problem(w http.ResponseWriter, status int, check, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(gen.Problem{Status: status, Check: gen.ProblemCheck(check), Title: title, Detail: &detail})
}

func (f *fakeAPI) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.callerTypes = append(f.callerTypes, r.Header.Values(callerTypeHeader))
	f.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(gen.Problem{Status: 401, Check: "authentication", Title: "Invalid token"})
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == "GET" && path == "/v1/whoami":
		f.writeJSON(w, 200, f.whoami)
	case r.Method == "POST" && path == "/v1/workspaces:resolve":
		var body gen.PostV1WorkspacesResolveJSONBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Errorf("resolve body: %v", err)
		}
		f.writeJSON(w, 200, map[string]any{"results": f.resolve(body.Locations)})
	case r.Method == "POST" && path == "/v1/bundles":
		var m gen.BundleManifest
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			f.t.Errorf("manifest: %v", err)
		}
		entries := make([]model.ManifestEntry, len(m.Files))
		f.mu.Lock()
		f.manifest = m
		missing := []string{}
		seen := map[string]bool{}
		for i, fl := range m.Files {
			entries[i] = model.ManifestEntry{Path: fl.Path, Size: int64(fl.Size), Digest: fl.Digest}
			if !f.have[fl.Digest] && !seen[fl.Digest] {
				missing = append(missing, fl.Digest)
				seen[fl.Digest] = true
			}
		}
		f.bundleDigest = bundle.Digest(entries)
		digest := f.bundleDigest
		f.mu.Unlock()
		f.writeJSON(w, 200, map[string]any{"bundle_digest": digest, "missing": missing})
	case r.Method == "PUT" && strings.HasPrefix(path, "/v1/bundles/") && strings.HasSuffix(path, "/content"):
		f.mu.Lock()
		digest := f.bundleDigest
		byPath := map[string]string{}
		for _, fl := range f.manifest.Files {
			byPath[fl.Path] = fl.Digest
		}
		f.mu.Unlock()
		if path != "/v1/bundles/"+digest+"/content" {
			f.problem(w, 404, "not_found", "Not found", "unknown bundle")
			return
		}
		// The upload format is the real one: the server's own reader checks it.
		err := bundle.ReadTar(r.Body, bundle.DefaultLimits(), func(file bundle.File) error {
			d := bundle.ContentDigest(file.Data)
			if byPath[file.Path] != d {
				f.t.Errorf("upload entry %s has digest %s, manifest says %q", file.Path, d, byPath[file.Path])
			}
			f.mu.Lock()
			f.uploaded[d] = file.Data
			f.mu.Unlock()
			return nil
		})
		if err != nil {
			f.problem(w, 422, "bundle_validation", "Bundle rejected", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "POST" && path == "/v1/runs":
		var req gen.RunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.t.Errorf("run request: %v", err)
		}
		f.mu.Lock()
		f.runReq = &req
		f.mu.Unlock()
		if f.runError != nil {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(f.runError.Status)
			_ = json.NewEncoder(w).Encode(f.runError)
			return
		}
		runs := make([]gen.Run, len(f.runs))
		for i, fr := range f.runs {
			runs[i] = fr.run
			runs[i].Status = ptr(gen.RunStatus("queued"))
		}
		f.writeJSON(w, http.StatusAccepted, map[string]any{"runs": runs})
	case r.Method == "GET" && path == "/v1/units":
		f.mu.Lock()
		f.unitsQuery = r.URL.Query()
		units := f.units
		f.mu.Unlock()
		f.writeJSON(w, 200, map[string]any{"units": units})
	case r.Method == "GET" && strings.HasPrefix(path, "/v1/runs/"):
		rest := strings.TrimPrefix(path, "/v1/runs/")
		id, sub, _ := strings.Cut(rest, "/")
		fr := f.find(id)
		if fr == nil {
			f.problem(w, 404, "not_found", "No such run", "run "+id+" does not exist or is not yours")
			return
		}
		switch sub {
		case "":
			f.writeJSON(w, 200, fr.run)
		case "result":
			f.mu.Lock()
			f.resultCalls++
			notReady := f.notReadyCount > 0
			internal := !notReady && f.internalCount > 0
			if notReady {
				f.notReadyCount--
			}
			if internal {
				f.internalCount--
			}
			f.mu.Unlock()
			if notReady {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(gen.Problem{Status: 409, Check: "not_ready", Title: "Not finished"})
				return
			}
			if internal {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(500)
				_ = json.NewEncoder(w).Encode(gen.Problem{Status: 500, Check: "internal", Title: "Internal error"})
				return
			}
			f.writeJSON(w, 200, fr.result)
		case "events":
			f.events(w, r, fr)
		default:
			http.NotFound(w, r)
		}
	default:
		f.problem(w, 404, "not_found", "No route", r.Method+" "+path)
	}
}

func (f *fakeAPI) find(id string) *fakeRun {
	for _, fr := range f.runs {
		if deref(fr.run.Id) == id {
			return fr
		}
	}
	return nil
}

func (f *fakeAPI) events(w http.ResponseWriter, r *http.Request, fr *fakeRun) {
	f.mu.Lock()
	f.connections++
	conn := f.connections
	lastHdr := r.Header.Get("Last-Event-ID")
	f.lastEventIDs = append(f.lastEventIDs, lastHdr)
	f.mu.Unlock()

	if conn == 1 && f.silentFirst {
		// Bounded, so a client that never gives up fails its test instead of
		// holding the server open.
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	fl := w.(http.Flusher)
	fl.Flush()
	if conn == 1 && f.stallFirst {
		<-r.Context().Done()
		return
	}
	start := 0
	if lastHdr != "" {
		n, err := strconv.Atoi(lastHdr)
		if err != nil {
			f.t.Errorf("Last-Event-ID %q", lastHdr)
		}
		start = n + 1
		if f.overlap {
			start = n
		}
	}
	fmt.Fprint(w, ": keep-alive\n\n")
	sent := 0
	for _, ch := range fr.chunks {
		if ch.Index < start {
			continue
		}
		if conn == 1 && f.dropAfter > 0 && sent == f.dropAfter {
			return // drop the connection mid-stream
		}
		data, _ := json.Marshal(ch)
		fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ch.Index, ch.Kind, data)
		fl.Flush()
		sent++
		time.Sleep(time.Millisecond)
	}
}

func (f *fakeAPI) requestLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

// planRun builds a run that streams progress, plan text in two pieces, a policy
// result, and a status, and whose result has changes.
func planRun(id, workspace, unit string, exitCode int) *fakeRun {
	status := gen.RunStatus("succeeded")
	body, _ := json.Marshal(model.RunOutcome{Status: model.StatusSucceeded, ExitCode: &exitCode})
	policy := `{"result":"pass","messages":["no destroys"]}`
	chunks := []model.OutputChunk{
		{Kind: model.ChunkProgress, Body: "dispatched"},
		{Kind: model.ChunkProgress, Unit: unit, Body: "init"},
		{Kind: model.ChunkProgress, Unit: unit, Body: "plan"},
		{Kind: model.ChunkPlanText, Unit: unit, Body: "  # null_resource.a will be created\n"},
		{Kind: model.ChunkPlanText, Unit: unit, Body: "Plan: 1 to add, 0 to change, 0 to destroy.\n"},
		{Kind: model.ChunkSummary, Unit: unit, Body: `{"counts":{"add":1}}`},
		{Kind: model.ChunkPolicy, Unit: unit, Body: policy},
		{Kind: model.ChunkStatus, Body: string(body)},
	}
	for i := range chunks {
		chunks[i].Index = i
	}
	run := gen.Run{Id: ptr(id), Workspace: ptr(workspace), Operation: ptr("plan"), Status: &status, ExitCode: &exitCode}
	res := gen.RunResult{Run: &run}
	units := []struct {
		ExitCode  *int    `json:"exit_code,omitempty"`
		Generated *string `json:"generated,omitempty"`
		PlanText  *string `json:"plan_text,omitempty"`
		Policy    *struct {
			Messages *[]string                       `json:"messages,omitempty"`
			Result   *gen.RunResultUnitsPolicyResult `json:"result,omitempty"`
		} `json:"policy,omitempty"`
		Summary *gen.Summary `json:"summary,omitempty"`
		Unit    *string      `json:"unit,omitempty"`
	}{{ExitCode: &exitCode, Unit: ptr(unit), PlanText: ptr("Plan: 1 to add, 0 to change, 0 to destroy.\n")}}
	res.Units = &units
	return &fakeRun{run: run, chunks: chunks, result: res}
}
