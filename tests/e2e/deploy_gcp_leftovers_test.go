package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
)

// Offline checks of TestDeployGCP's leftover check: they need no project.

// gcpRoots are the configurations a GCP deployment and its sample estate are
// made of: whatever resource types they declare, a destroy could leave.
func gcpRoots(t *testing.T) []string {
	t.Helper()
	roots := []string{"../../deploy/gcp", "../../modules/sample-estate-gcp"}
	mods, err := filepath.Glob("../../modules/gcp-*")
	if err != nil || len(mods) == 0 {
		t.Fatalf("no modules/gcp-*: %v", err)
	}
	return append(roots, mods...)
}

// gcpDeclaredTypes parses every .tf file of the GCP roots and modules and
// returns each managed resource type with the files that declare it.
func gcpDeclaredTypes(t *testing.T) map[string][]string {
	t.Helper()
	schema := &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "resource", LabelNames: []string{"type", "name"}}}}
	types := map[string][]string{}
	p := hclparse.NewParser()
	for _, root := range gcpRoots(t) {
		files, err := filepath.Glob(filepath.Join(root, "*.tf"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			src, err := os.ReadFile(f) // #nosec G304 -- the repository's modules
			if err != nil {
				t.Fatal(err)
			}
			file, diags := p.ParseHCL(src, f)
			if diags.HasErrors() {
				t.Fatalf("%s: %v", f, diags)
			}
			content, _, _ := file.Body.PartialContent(schema)
			for _, b := range content.Blocks {
				types[b.Labels[0]] = append(types[b.Labels[0]], f)
			}
		}
	}
	if len(types) == 0 {
		t.Fatal("no resources declared under the GCP roots")
	}
	return types
}

// Every resource type the GCP roots and modules declare is accounted for by
// the leftover check, and every listing it names is one the check runs. A
// module that gains a kind of resource fails here until the check can see it.
func TestGCPLeftoverChecksCoverEveryResourceType(t *testing.T) {
	declared := gcpDeclaredTypes(t)
	kinds := map[string]bool{}
	for _, g := range gcpListings {
		kinds[g.kind] = true
	}
	for typ, files := range declared {
		c, ok := gcpResourceCoverage[typ]
		switch {
		case !ok:
			t.Errorf("%s (declared in %s) is not in gcpResourceCoverage: say which listing would show one that destroy left, or why none is needed",
				typ, strings.Join(slices.Compact(files), ", "))
		case c.listing == "" && c.why == "":
			t.Errorf("%s: no listing and no reason", typ)
		case c.listing != "" && !kinds[c.listing]:
			t.Errorf("%s: listing %q is not one of gcpListings", typ, c.listing)
		}
	}
	for typ := range gcpResourceCoverage {
		if _, ok := declared[typ]; !ok {
			t.Logf("gcpResourceCoverage names %s, which no GCP module declares any more", typ)
		}
	}
	// Every listing is used by some resource type, so none is run for nothing.
	used := map[string]bool{}
	for _, c := range gcpResourceCoverage {
		used[c.listing] = true
	}
	for _, g := range gcpListings {
		if !used[g.kind] && g.kind != "address" {
			t.Errorf("listing %q covers no resource type", g.kind)
		}
	}
}

// The leftover check finds every kind the old fixed list missed, accepts the
// network only while Cloud Run's address holds it, reports each documented
// survivor by name, and leaves other deployments' resources alone.
func TestFindGCPLeftovers(t *testing.T) {
	const project, region, name = "proj", "us-central1", "e2e-tf"
	type answer struct {
		out string
		err error
	}
	base := map[string]answer{
		"run services list":               {out: `[]`},
		"run jobs list":                   {out: `[{"metadata":{"name":"e2e-tofu-ws-smoke"}}]`},
		"run worker-pools list":           {out: `[{"name":"projects/proj/locations/us-central1/workerPools/e2e-tf-wp-smoke"}]`},
		"scheduler jobs list":             {out: `[{"name":"projects/proj/locations/us-central1/jobs/e2e-tf-sweep"}]`},
		"artifacts repositories list":     {out: `[]`},
		"storage buckets list":            {out: `[{"name":"proj-e2e-tf-sample-state"},{"name":"other-bucket"}]`},
		"firestore databases list":        {out: `[{"name":"projects/proj/databases/(default)"}]`},
		"secrets list":                    {out: `[]`},
		"pubsub topics list":              {out: `[{"name":"projects/proj/topics/e2e-tf-ws-smoke-warm"}]`},
		"pubsub subscriptions list":       {out: "WARNING: something\n" + `[{"name":"projects/proj/subscriptions/e2e-tf-ws-smoke-warm"}]` + "\nUpdates are available"},
		"logging sinks list":              {out: `[{"name":"e2e-tf-audit"},{"name":"_Default"}]`},
		"logging sinks describe _Default": {out: `{"name":"_Default","exclusions":[{"name":"e2e-tf-api-requests"},{"name":"other-requests"}]}`},
		"logging buckets list":            {out: `[{"name":"projects/proj/locations/global/buckets/e2e-tf-audit-ab12","lifecycleState":"DELETE_REQUESTED"},{"name":"projects/proj/locations/global/buckets/e2e-tf-audit-cd34","lifecycleState":"ACTIVE"}]`},
		"dns managed-zones list":          {out: `[]`},
		"compute firewall-rules list":     {out: `[{"name":"default-allow-ssh"}]`},
		"compute routes list":             {out: `[{"name":"e2e-tf-egress-via-proxy"}]`},
		"compute instances list":          {out: `[]`},
		"compute networks list":           {out: `[{"name":"e2e-tf-vpc"},{"name":"default"}]`},
		"compute networks subnets list":   {out: `[{"name":"e2e-tf-runners"},{"name":"e2e-tf-api"}]`},
		"compute addresses list": {out: `[{"name":"serverless-ipv4-123","subnetwork":"https://www.googleapis.com/compute/v1/projects/proj/regions/us-central1/subnetworks/e2e-tf-runners"},` +
			`{"name":"serverless-ipv4-456","subnetwork":"https://www.googleapis.com/compute/v1/projects/proj/regions/us-central1/subnetworks/e2e-tofu-runners"}]`},
		"iam service-accounts list": {out: `[{"email":"e2e-tf-sweep@proj.iam.gserviceaccount.com"},{"email":"e2e-tofu-api@proj.iam.gserviceaccount.com"}]`},
		"iam roles list":            {out: `[{"name":"projects/proj/roles/e2e_tf_rd_smoke","deleted":true},{"name":"projects/proj/roles/e2e_tf_rn_smoke"},{"name":"projects/proj/roles/e2e_tofu_rd_smoke"}]`},
		"projects get-iam-policy": {out: `{"bindings":[{"role":"roles/run.invoker","members":["serviceAccount:e2e-tf-api@proj.iam.gserviceaccount.com","deleted:serviceAccount:e2e-tf-old@proj.iam.gserviceaccount.com?uid=1"]},` +
			`{"role":"projects/proj/roles/e2e_tf_rn_smoke","members":["deleted:serviceAccount:x"]}],"auditConfigs":[{"service":"pubsub.googleapis.com"}]}`},
	}
	lister := func(answers map[string]answer) (gcpLister, *[]string) {
		var calls []string
		return func(args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			if !slices.Contains(args, "--project="+project) || !slices.Contains(args, "--format=json") {
				t.Errorf("gcloud %v: not limited to the project, or not JSON", args)
			}
			key := []string{}
			for _, a := range args {
				if strings.HasPrefix(a, "-") || a == project {
					continue
				}
				key = append(key, a)
			}
			a, ok := answers[strings.Join(key, " ")]
			if !ok {
				t.Errorf("unexpected listing gcloud %v", args)
			}
			return a.out, a.err
		}, &calls
	}
	list, calls := lister(base)
	l, err := findGCPLeftovers(project, region, name, list)
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != len(gcpListings) {
		t.Errorf("%d listings run, want %d", len(*calls), len(gcpListings))
	}
	for _, c := range *calls {
		if strings.HasPrefix(c, "run ") && !strings.Contains(c, "--region="+region) {
			t.Errorf("a regional listing without its region: %s", c)
		}
	}
	wantUnexpected := []string{
		"Cloud Run worker pool e2e-tf-wp-smoke", "Cloud Scheduler job e2e-tf-sweep", "bucket proj-e2e-tf-sample-state",
		"Pub/Sub topic e2e-tf-ws-smoke-warm", "Pub/Sub subscription e2e-tf-ws-smoke-warm", "log sink e2e-tf-audit",
		"log exclusion e2e-tf-api-requests", "log bucket e2e-tf-audit-cd34", "route e2e-tf-egress-via-proxy",
		"subnet e2e-tf-api", "service account e2e-tf-sweep@proj.iam.gserviceaccount.com", "custom role e2e_tf_rn_smoke",
		"project binding roles/run.invoker serviceAccount:e2e-tf-api@proj.iam.gserviceaccount.com",
		"project binding of custom role projects/proj/roles/e2e_tf_rn_smoke",
	}
	slices.Sort(wantUnexpected)
	got := slices.Clone(l.unexpected)
	slices.Sort(got)
	if !slices.Equal(got, wantUnexpected) {
		t.Errorf("unexpected leftovers\n got %q\nwant %q", got, wantUnexpected)
	}
	for exc, want := range map[string][]string{
		gcpExcAddressHold:   {"address serverless-ipv4-123 in subnet e2e-tf-runners", "network e2e-tf-vpc", "subnet e2e-tf-runners"},
		gcpExcLogBucket:     {"log bucket e2e-tf-audit-ab12"},
		gcpExcDeletedRole:   {"custom role e2e_tf_rd_smoke"},
		gcpExcComputeEditor: {"no roles/editor binding of a default compute service account"},
		gcpExcAuditConfig:   {`Data Access audit configuration now covers ["pubsub.googleapis.com"]`},
	} {
		if g := l.exceptions[exc]; !slices.Equal(g, want) {
			t.Errorf("exception %q: %q, want %q", exc, g, want)
		}
	}
	if len(l.exceptions[gcpExcAPIs]) != 1 {
		t.Errorf("the enabled APIs are not reported: %v", l.exceptions)
	}

	// Without the address, the network and its subnet are plain leftovers.
	noHold := map[string]answer{}
	for k, v := range base {
		noHold[k] = v
	}
	noHold["compute addresses list"] = answer{out: `[]`}
	noHold["projects get-iam-policy"] = answer{out: `{"bindings":[{"role":"roles/editor","members":["serviceAccount:1-compute@developer.gserviceaccount.com"]}]}`}
	list, _ = lister(noHold)
	l, err = findGCPLeftovers(project, region, name, list)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"network e2e-tf-vpc", "subnet e2e-tf-runners"} {
		if !slices.Contains(l.unexpected, want) {
			t.Errorf("%s not reported as left: %q", want, l.unexpected)
		}
	}
	if len(l.exceptions[gcpExcAddressHold]) != 0 || len(l.exceptions[gcpExcComputeEditor]) != 0 {
		t.Errorf("exceptions reported that were not seen: %v", l.exceptions)
	}

	// A listing of a service whose API is off has nothing to find; any other
	// failure stops the check.
	off := map[string]answer{}
	for k, v := range base {
		off[k] = v
	}
	off["pubsub topics list"] = answer{out: "ERROR: (gcloud.pubsub.topics.list) PERMISSION_DENIED: Cloud Pub/Sub API has not been used in project 1 before or it is disabled. reason: SERVICE_DISABLED", err: errors.New("exit status 1")}
	list, _ = lister(off)
	if l, err = findGCPLeftovers(project, region, name, list); err != nil || slices.Contains(l.unexpected, "Pub/Sub topic e2e-tf-ws-smoke-warm") {
		t.Errorf("a disabled API: %v, %q", err, l.unexpected)
	}
	off["pubsub topics list"] = answer{out: "ERROR: (gcloud.pubsub.topics.list) PERMISSION_DENIED: caller lacks pubsub.topics.list", err: errors.New("exit status 1")}
	list, _ = lister(off)
	if _, err = findGCPLeftovers(project, region, name, list); err == nil {
		t.Error("a refused listing was taken as nothing left")
	}
	off["pubsub topics list"] = answer{out: "not json"}
	list, _ = lister(off)
	if _, err = findGCPLeftovers(project, region, name, list); err == nil {
		t.Error("output with no JSON was taken as nothing left")
	}
}

// A plan of an offboarded workspace's unit counts as refused only when the CLI
// says a check or authorization refused it, and nothing was planned.
func TestOffboardedRefusal(t *testing.T) {
	for _, tc := range []struct {
		code int
		out  string
		want bool
	}{
		{cli.ExitDenied, "unit live/x -> workspace smoke\nDenied by location_rule: the state location belongs to no workspace", true},
		{cli.ExitAuth, "Not authorized for workspace offboarded", true},
		{cli.ExitChanges, "terraform_data.x will be created", false},
		{cli.ExitNoChanges, "No changes.", false},
		{cli.ExitError, "Internal error", false},
		{cli.ExitDenied, "terraform_data.x will be created", false},
	} {
		if got := offboardedRefusal(tc.code, tc.out); got != tc.want {
			t.Errorf("exit %d %q: %v, want %v", tc.code, tc.out, got, tc.want)
		}
	}
}

// The offboarding step reads workspace_identities from the root's whole
// `output -json`, where every other output has another shape (a string, an
// object of other fields, null). A live run failed on that before this was
// read output by output.
func TestWorkspaceIdentityFromTheWholeOutput(t *testing.T) {
	out := `{
  "api_url": {"sensitive": false, "type": "string", "value": "https://x-api-1.us-central1.run.app"},
  "images_are_placeholders": {"sensitive": false, "type": "bool", "value": false},
  "integration_test_env": {"sensitive": false, "type": ["object", {}], "value": {"SPECPLAN_GCP_IT_PROJECT": "p"}},
  "login_config": {"sensitive": true, "type": ["object", {}], "value": {"host": "gcp"}},
  "sample_estate": {"sensitive": false, "type": "dynamic", "value": null},
  "warm_runners": {"sensitive": false, "type": "dynamic", "value": null},
  "workspace_identities": {"sensitive": false, "type": ["object", {}], "value": {
    "offboarded": {"job": "projects/p/locations/r/jobs/x-ws-offboarded", "member": "serviceAccount:a@p.iam.gserviceaccount.com", "service_account": "a@p.iam.gserviceaccount.com", "unique_id": "1"},
    "smoke": {"job": "projects/p/locations/r/jobs/x-ws-smoke", "member": "serviceAccount:b@p.iam.gserviceaccount.com", "service_account": "b@p.iam.gserviceaccount.com", "unique_id": "2"}
  }}
}`
	id, err := workspaceIdentity(out, "offboarded")
	if err != nil {
		t.Fatal(err)
	}
	if id.ServiceAccount != "a@p.iam.gserviceaccount.com" || id.Job != "projects/p/locations/r/jobs/x-ws-offboarded" {
		t.Errorf("got %+v", id)
	}
	if _, err := workspaceIdentity(out, "missing"); err == nil {
		t.Error("a workspace that is not in the output was accepted")
	}
}

// The offboarding step finds a removed service account and job by listing:
// only an exact line counts, so a longer name with the same start does not.
func TestListedNamesOnlyAnExactLine(t *testing.T) {
	out := "e2e-tofu-ws-smoke@p.iam.gserviceaccount.com\ne2e-tofu-ws-offboarded2@p.iam.gserviceaccount.com\n"
	if listed(out, "e2e-tofu-ws-offboarded@p.iam.gserviceaccount.com") {
		t.Error("a name that is not listed was found")
	}
	if !listed(out, "e2e-tofu-ws-smoke@p.iam.gserviceaccount.com") {
		t.Error("a listed name was not found")
	}
}
