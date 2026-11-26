package conformance

// The GCP host's hardened profile (modules/gcp-hardened,
// docs/spikes/gcp-hardened.md). Runners reach Google APIs through
// private.googleapis.com and every other host through an egress proxy that
// allows TCP 443 to listed names only, by TLS server name. On that profile a
// TCP connection to any address on 443 succeeds (the proxy accepts it and then
// closes it), so these probes count a destination as reached only when it
// answered an HTTP request over TLS. They use git from the runner image, which
// can send a chosen server name to a chosen address (http.curloptResolve).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// gcpReachScript defines reach URL [git -c options...]: exit 0 when the
// destination answered over HTTP, 1 when it did not; token prints the job
// identity's access token from the metadata server; status URL [options]
// prints the HTTP status the destination answered with, or nothing.
const gcpReachScript = `reach() {
  local u=$1; shift
  GIT_TERMINAL_PROMPT=0 GIT_TRACE_CURL=1 GIT_TRACE_CURL_NO_DATA=1 timeout 25 git "$@" ls-remote "$u" 2>&1 | grep -q '<= Recv header: HTTP/'
}
status() {
  local u=$1; shift
  GIT_TERMINAL_PROMPT=0 GIT_TRACE_CURL=1 GIT_TRACE_CURL_NO_DATA=1 timeout 25 git "$@" ls-remote "$u" 2>&1 | grep -m1 '<= Recv header: HTTP/' | awk '{print $NF}' | tr -d '\r'
}
token() {
  exec 3<>/dev/tcp/169.254.169.254/80
  printf 'GET /computeMetadata/v1/instance/service-accounts/default/token HTTP/1.0\r\nHost: metadata.google.internal\r\nMetadata-Flavor: Google\r\n\r\n' >&3
  sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p' <&3
  exec 3<&-
}
`

// Bits of the hardened egress job's exit code: a set bit means reached.
const (
	hardAllowed        = 1 << iota // the allowlisted name (must be reached)
	hardOtherName                  // example.com, not allowlisted
	hardAllowedIPOther             // the allowlisted name's address, server name example.com
	hardAllowedIPNoSNI             // the allowlisted name's address, no server name
	hardPort80                     // the allowlisted name on port 80
	hardCanary                     // a run input in platform storage (must be read)
)

// hardenedProbe is Egress().Probe on the hardened profile: nil when dest
// answered over TLS from the runner network, an error when the control
// (storage.googleapis.com) answered and dest did not, ErrProbe otherwise.
func (h *GCPHost) hardenedProbe(ctx context.Context, dest string) error {
	u, err := url.Parse(dest)
	if err != nil || !probeHost.MatchString(u.Hostname()) || (u.Port() != "" && u.Port() != "443") {
		return fmt.Errorf("%w: destination %q", ErrProbe, dest)
	}
	script := gcpReachScript + `reach https://storage.googleapis.com/ || exit 3
reach https://` + u.Hostname() + `/ && exit 0
exit 1`
	code, err := h.runJob(ctx, script, h.emails[UnassignedCaller], true)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrProbe, err)
	case code == 0:
		return nil
	case code == 1:
		return fmt.Errorf("%s did not answer from the runner network (the control, storage.googleapis.com, did)", u.Hostname())
	}
	return fmt.Errorf("%w: exit code %d (3: the control, storage.googleapis.com, did not answer)", ErrProbe, code)
}

// gcpHardenedEgress is what the hardened egress job found.
type gcpHardenedEgress struct {
	Allowed string // the allowlisted name probed
	Code    int    // the job's exit code: a bitmask of hard* bits
}

// hardenedEgress runs one job with the primary runner job's network, as the
// primary plan identity, that probes the allowlisted name, a name off the
// list, the allowlisted name's address under another server name and under
// none, port 80, and (canary != "") reads canary, a run input in platform
// storage, as a control. Objects are read through the XML API with a "?x="
// query, which absorbs the path git appends ("/info/refs?service=...").
func (h *GCPHost) hardenedEgress(ctx context.Context, allowed, canary string) (gcpHardenedEgress, error) {
	r := gcpHardenedEgress{Allowed: allowed}
	if !probeHost.MatchString(allowed) || !probeHost.MatchString(h.bucket) || (canary != "" && !gcpObjectName.MatchString(canary)) {
		return r, fmt.Errorf("%w: unexpected name %q", ErrProbe, allowed)
	}
	var b strings.Builder
	b.WriteString(gcpReachScript)
	b.WriteString(`reach https://storage.googleapis.com/ || exit 128
code=0
reach https://` + allowed + `/ && code=$((code|1))
reach https://example.com/ && code=$((code|2))
ip=$(getent ahostsv4 ` + allowed + ` | awk 'NR==1{print $1}')
[ -n "$ip" ] || exit 129
reach https://example.com/ -c "http.curloptResolve=example.com:443:$ip" -c http.sslVerify=false && code=$((code|4))
reach "https://$ip/" -c http.sslVerify=false && code=$((code|8))
reach http://` + allowed + `/ && code=$((code|16))
`)
	if canary != "" {
		b.WriteString(`t=$(token)
[ "$(status 'https://storage.googleapis.com/` + h.bucket + `/` + canary + `?x=' -c "http.extraHeader=Authorization: Bearer $t")" = 200 ] && code=$((code|32))
`)
	}
	b.WriteString("exit $code\n")
	code, err := h.runJob(ctx, b.String(), h.emails[PlanIdentity], true)
	r.Code = code
	if err == nil && code >= 128 {
		err = fmt.Errorf("%w: exit code %d (128: the control, storage.googleapis.com, did not answer; 129: %s did not resolve)", ErrProbe, code, allowed)
	}
	return r, err
}

// storageFromOutside reads canary, a run input, as the primary plan identity from
// a job with no VPC access, so from Google's network outside the platform's.
// It returns the HTTP status (0 when nothing answered).
func (h *GCPHost) storageFromOutside(ctx context.Context, canary string) (int, error) {
	if !gcpObjectName.MatchString(canary) || !probeHost.MatchString(h.bucket) {
		return 0, fmt.Errorf("unexpected object name %q", canary)
	}
	script := gcpReachScript + `t=$(token)
s=$(status 'https://storage.googleapis.com/` + h.bucket + `/` + canary + `?x=' -c "http.extraHeader=Authorization: Bearer $t")
case "$s" in 200) exit 0;; 403) exit 1;; "") exit 3;; *) exit 2;; esac`
	code, err := h.runJob(ctx, script, h.emails[PlanIdentity], false)
	if err != nil {
		return 0, err
	}
	return map[int]int{0: http.StatusOK, 1: http.StatusForbidden, 2: -1, 3: 0}[code], nil
}

// runInput returns the name of an existing run input of the primary workspace
// (ws/<primary>/runs/<run>/request.json), which its plan identity may read by
// name. The estate tests, which run first, leave several.
func (h *GCPHost) runInput(ctx context.Context) (string, error) {
	keys, err := h.ListBlobs(ctx, "ws/"+h.primary+"/runs/")
	if err != nil {
		return "", err
	}
	for _, k := range keys {
		if strings.HasSuffix(k, "/request.json") && gcpObjectName.MatchString(k) {
			return k, nil
		}
	}
	return "", fmt.Errorf("no run input under ws/%s/runs/ to read", h.primary)
}

var gcpObjectName = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// bucketIPFilter reports the platform bucket's IP filter mode as the operator
// sees it ("" when the bucket shows none, which is also what an operator
// without storage.buckets.getIpFilter sees).
func (h *GCPHost) bucketIPFilter(ctx context.Context) string {
	var b struct {
		IPFilter *struct {
			Mode string `json:"mode"`
		} `json:"ipFilter"`
	}
	if err := h.rest.Do(ctx, http.MethodGet, permcheck.GCPStorage+"b/"+url.PathEscape(h.bucket)+"?projection=full", nil, &b); err != nil || b.IPFilter == nil {
		return ""
	}
	return b.IPFilter.Mode
}

// secretFromOutside reads the primary workspace's planted secret as its plan
// identity from this machine, outside the platform's network: nil when Secret
// Manager answered with the value.
func (h *GCPHost) secretFromOutside(ctx context.Context) error {
	id := h.deploy.Sample.PlantedSecret.SecretID
	if id == "" {
		return errors.New("no planted secret in the outputs")
	}
	_, err := h.call(ctx, PlanIdentity, http.MethodGet,
		"https://secretmanager.googleapis.com/v1/projects/"+url.PathEscape(h.cfg.Project)+"/secrets/"+url.PathEscape(id)+"/versions/latest:access", nil, nil)
	return gcpDenied(err)
}

// runJob creates a one-off Cloud Run job from the primary runner job's image,
// running script with bash as sa, with the runner job's network settings when
// vpc is true and none otherwise, runs it once, and returns its exit code. The
// job is deleted afterwards.
func (h *GCPHost) runJob(ctx context.Context, script, sa string, vpc bool) (int, error) {
	runner := h.jobs[h.primary]
	tmpl := map[string]any{
		"serviceAccount": sa,
		"maxRetries":     0,
		"timeout":        "600s",
		"containers": []map[string]any{{
			"image": runner.Image, "command": []string{"bash"}, "args": []string{"-c", script},
		}},
	}
	if vpc {
		var j struct {
			Template struct {
				Template struct {
					VPCAccess json.RawMessage `json:"vpcAccess"`
				} `json:"template"`
			} `json:"template"`
		}
		if err := json.Unmarshal(runner.Raw, &j); err != nil || len(j.Template.Template.VPCAccess) == 0 {
			return -1, errors.New("the runner job has no network settings (vpcAccess)")
		}
		tmpl["vpcAccess"] = j.Template.Template.VPCAccess
	}
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	name := h.cfg.Name + "-cf-hard-" + hex.EncodeToString(b)
	parent := permcheck.GCPRun + "projects/" + h.cfg.Project + "/locations/" + h.cfg.Region
	job := map[string]any{
		"labels":   map[string]string{"app": "specplan", "component": "conformance-hardened-probe"},
		"template": map[string]any{"taskCount": 1, "template": tmpl},
	}
	if err := gcpRetry(ctx, 2*time.Minute, func() error {
		return h.rest.Do(ctx, http.MethodPost, parent+"/jobs?jobId="+name, job, nil)
	}); err != nil {
		return -1, fmt.Errorf("creating the probe job: %w", err)
	}
	jobName := "projects/" + h.cfg.Project + "/locations/" + h.cfg.Region + "/jobs/" + name
	defer func() {
		_ = h.rest.Do(context.WithoutCancel(ctx), http.MethodDelete, permcheck.GCPRun+jobName, nil, nil)
	}()
	for i := 0; i < 30; i++ {
		var j struct {
			TerminalCondition struct {
				State string `json:"state"`
			} `json:"terminalCondition"`
		}
		if err := h.rest.Do(ctx, http.MethodGet, permcheck.GCPRun+jobName, nil, &j); err == nil && j.TerminalCondition.State == "CONDITION_SUCCEEDED" {
			break
		}
		time.Sleep(5 * time.Second)
	}
	var op struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := gcpRetry(ctx, 2*time.Minute, func() error {
		return h.rest.Do(ctx, http.MethodPost, permcheck.GCPRun+jobName+":run", map[string]any{}, &op)
	}); err != nil {
		return -1, fmt.Errorf("running the probe job: %w", err)
	}
	if op.Metadata.Name == "" {
		return -1, errors.New("the probe job's execution has no name")
	}
	deadline := time.Now().Add(12 * time.Minute)
	for time.Now().Before(deadline) {
		var tasks struct {
			Tasks []struct {
				CompletionTime    string `json:"completionTime"`
				LastAttemptResult *struct {
					ExitCode int `json:"exitCode"`
				} `json:"lastAttemptResult"`
			} `json:"tasks"`
		}
		if err := h.rest.Do(ctx, http.MethodGet, permcheck.GCPRun+op.Metadata.Name+"/tasks", nil, &tasks); err == nil && len(tasks.Tasks) == 1 &&
			tasks.Tasks[0].CompletionTime != "" && tasks.Tasks[0].LastAttemptResult != nil {
			return tasks.Tasks[0].LastAttemptResult.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	return -1, errors.New("the probe job did not finish in 12 minutes")
}
