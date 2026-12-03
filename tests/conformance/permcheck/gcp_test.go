package permcheck

import (
	"slices"
	"strings"
	"testing"
)

const (
	pd       = "serviceAccount:cfg-ws-payments-dev@p.iam.gserviceaccount.com"
	np       = "serviceAccount:cfg-ws-network-prod@p.iam.gserviceaccount.com"
	api      = "serviceAccount:cfg-api@p.iam.gserviceaccount.com"
	apply    = "serviceAccount:cfg-sample-apply@p.iam.gserviceaccount.com"
	deployer = "serviceAccount:deployer@p.iam.gserviceaccount.com"
	caller   = "serviceAccount:cfg-cf-caller@p.iam.gserviceaccount.com"
)

// runnerCreate is the condition modules/gcp-workspace writes for a runner's
// output chunks, rendered for workspace w (the module's tftests pin the same
// string).
func runnerCreate(w string) *GCPCondition {
	o := "projects/_/buckets/plat/objects/ws/" + w + "/runs/"
	return &GCPCondition{Title: w + "-output-chunks-only", Expression: `resource.name.startsWith("` + o + `") && resource.name.extract("` + o + `{run}/out/") != "" && resource.name.extract("` + o + `{run}/out/") == resource.name.extract("` + o + `{run}/")`}
}

// runnerCreateBefore20261125 is the same condition as deployments applied
// before 2026-11-25 have it, without the clause that keeps the run ID to one
// path segment.
func runnerCreateBefore20261125(w string) *GCPCondition {
	o := "projects/_/buckets/plat/objects/ws/" + w + "/runs/"
	return &GCPCondition{Title: w + "-output-chunks-only", Expression: `resource.name.startsWith("` + o + `") && resource.name.extract("` + o + `{run}/out/") != ""`}
}

// policyArchiveOnly is the runner's read of the plan policy archive
// (modules/gcp-workspace, runner_policy_archive), on the object name given.
func policyArchiveOnly(w, name string) *GCPCondition {
	return &GCPCondition{Title: w + "-plan-policy-archive-only", Expression: `resource.name == "projects/_/buckets/plat/objects/` + name + `"`}
}

func bind(role string, cond *GCPCondition, members ...string) GCPBinding {
	return GCPBinding{Role: role, Members: members, Condition: cond}
}

func gpolicy(b ...GCPBinding) GCPPolicy { return GCPPolicy{Version: 3, Bindings: b} }

// deployed is a snapshot of deploy/gcp with the sample estate as the modules
// write it: what the drift check must pass.
func deployed() gcpSnapshot {
	return gcpSnapshot{
		Project: "p",
		Workspaces: []Workspace{
			{Name: "network-prod", PlanPrincipal: np, Locations: []Location{{Store: "st", Prefix: "network-prod/"}}},
			{Name: "payments-dev", PlanPrincipal: pd, Locations: []Location{{Store: "st", Prefix: "payments-dev/"}}, Secrets: []string{"db"}},
		},
		Jobs:           map[string]string{"payments-dev": "projects/p/locations/r/jobs/cfg-ws-payments-dev", "network-prod": "projects/p/locations/r/jobs/cfg-ws-network-prod"},
		APIPrincipal:   api,
		PlatformBucket: "plat",
		Database:       "projects/p/databases/cfg-records",
		Callers:        []string{caller},
		ProjectPolicy: gpolicy(
			bind("roles/owner", nil, deployer),
			bind("projects/p/roles/cfg_rd_payments_dev", nil, pd),
			bind("projects/p/roles/cfg_rd_network_prod", nil, np),
			bind("projects/p/roles/cfg_sample_apply", nil, apply),
			bind("roles/datastore.user", &GCPCondition{Title: "cfg-records-only", Expression: `resource.name == "projects/p/databases/cfg-records"`}, api),
		),
		Buckets: map[string]GCPPolicy{
			"plat": gpolicy(
				bind("roles/storage.legacyBucketOwner", nil, "projectOwner:p", "projectEditor:p"),
				bind("roles/storage.legacyBucketReader", nil, api),
				bind("roles/storage.legacyObjectReader", nil, api),
				bind("roles/storage.objectUser", nil, api),
				bind("roles/storage.objectCreator", runnerCreate("payments-dev"), pd),
				bind("roles/storage.objectCreator", runnerCreate("network-prod"), np),
				bind("projects/p/roles/cfg_rn_payments_dev", policyArchiveOnly("payments-dev", PlanPolicyArchiveKey), pd),
				bind("projects/p/roles/cfg_rn_network_prod", policyArchiveOnly("network-prod", PlanPolicyArchiveKey), np),
			),
			"st": gpolicy(
				bind("roles/storage.legacyBucketOwner", nil, "projectOwner:p", "projectEditor:p"),
				bind("roles/storage.legacyBucketReader", nil, apply),
				bind("roles/storage.legacyObjectReader", nil, apply),
				bind("roles/storage.objectAdmin", nil, apply),
			),
		},
		Folders: map[string]map[string]GCPPolicy{
			"plat": {
				"ws/payments-dev/": gpolicy(bind("projects/p/roles/cfg_rn_payments_dev", nil, pd)),
				"ws/network-prod/": gpolicy(bind("projects/p/roles/cfg_rn_network_prod", nil, np)),
			},
			"st": {
				"payments-dev/": gpolicy(bind("roles/storage.objectViewer", nil, pd)),
				"network-prod/": gpolicy(bind("roles/storage.objectViewer", nil, np)),
			},
		},
		Secrets: map[string]GCPPolicy{
			"db": gpolicy(bind("roles/secretmanager.secretAccessor", nil, pd)),
		},
		JobPolicies: map[string]GCPPolicy{
			"payments-dev": gpolicy(bind("roles/run.jobsExecutorWithOverrides", nil, api)),
			"network-prod": gpolicy(bind("roles/run.jobsExecutorWithOverrides", nil, api)),
		},
		Identities: map[string]GCPPolicy{api: {}, pd: {}, np: {}},
		Roles: map[string][]string{
			"roles/owner": {"storage.objects.get", "storage.objects.list", "storage.objects.create", "storage.objects.delete",
				"datastore.entities.get", "secretmanager.versions.access", "run.jobs.run", "resourcemanager.projects.setIamPolicy"},
			"roles/viewer": {"storage.buckets.get", "datastore.entities.get", "datastore.entities.list"},
			"projects/p/roles/cfg_rd_payments_dev": {"storage.buckets.get", "storage.managedFolders.get", "secretmanager.secrets.list",
				"secretmanager.versions.get", "run.jobs.get", "run.jobs.getIamPolicy", "iam.serviceAccounts.get", "iam.serviceAccounts.getIamPolicy"},
			"projects/p/roles/cfg_rd_network_prod": {"storage.buckets.get", "run.jobs.get"},
			"projects/p/roles/cfg_sample_apply":    {"iam.serviceAccounts.create", "iam.serviceAccounts.update"},
			"roles/datastore.user":                 {"datastore.entities.get", "datastore.entities.list", "datastore.entities.create", "datastore.entities.update", "datastore.entities.delete"},
			"roles/storage.legacyBucketOwner":      {"storage.buckets.get", "storage.buckets.update", "storage.buckets.setIamPolicy", "storage.objects.list", "storage.objects.create", "storage.objects.delete"},
			"roles/storage.legacyBucketReader":     {"storage.buckets.get", "storage.objects.list"},
			"roles/storage.legacyObjectReader":     {"storage.objects.get"},
			"roles/storage.objectUser":             {"storage.objects.get", "storage.objects.list", "storage.objects.create", "storage.objects.delete", "storage.objects.update"},
			"roles/storage.objectCreator":          {"storage.objects.create"},
			"roles/storage.objectViewer":           {"storage.objects.get", "storage.objects.list"},
			"roles/storage.objectAdmin":            {"storage.objects.get", "storage.objects.list", "storage.objects.create", "storage.objects.delete", "storage.objects.setIamPolicy"},
			"roles/secretmanager.secretAccessor":   {"secretmanager.versions.access"},
			"roles/run.jobsExecutorWithOverrides":  {"run.jobs.run", "run.jobs.runWithOverrides", "run.executions.get"},
			"roles/iam.serviceAccountTokenCreator": {"iam.serviceAccounts.getAccessToken", "iam.serviceAccounts.getOpenIdToken", "iam.serviceAccounts.signBlob"},
			"roles/iam.workloadIdentityUser":       {"iam.serviceAccounts.getAccessToken"},
			"roles/datastore.viewer":               {"datastore.entities.get", "datastore.entities.list"},
			"projects/p/roles/cfg_rn_payments_dev": {"storage.objects.get"},
			"projects/p/roles/cfg_rn_network_prod": {"storage.objects.get"},
		},
	}
}

func TestGCPDeployedHasNoFindings(t *testing.T) {
	inv := gcpInventory(deployed())
	if f := Check(inv); len(f) != 0 {
		t.Fatalf("findings on the deployment as built: %v", f)
	}
	// The grants that make it pass are really there: each plan identity reads its
	// own state prefix and run inputs and creates only output chunks.
	want := []struct {
		principal string
		kind      Kind
		id        string
		access    string
	}{
		{pd, KindState, "gs://st/payments-dev/", "read+list"},
		{pd, KindPlatform, "gs://plat/ws/payments-dev/", "read"},
		{pd, KindPlatform, "gs://plat", "create"},
		{pd, KindSecret, "projects/p/secrets/db", "read"},
		{api, KindRecords, "projects/p/databases/cfg-records", "read+list+create+write"},
		{api, KindQueue, "projects/p/locations/r/jobs/cfg-ws-payments-dev", "read+create"},
	}
	for _, w := range want {
		if !slices.ContainsFunc(inv.Grants, func(g Grant) bool {
			return g.Principal == w.principal && g.Resource.Kind == w.kind && g.Resource.ID == w.id && g.Access.String() == w.access
		}) {
			t.Errorf("missing grant %s %s %s %s", w.principal, w.kind, w.id, w.access)
		}
	}
	for _, g := range inv.Grants {
		if g.Principal == pd && g.Resource.Kind == KindPlatform && g.Access.Create && !slices.Equal(g.Resource.Paths, []string{"ws/payments-dev/runs/*/out/*"}) {
			t.Errorf("the runner's create condition was not read as its output chunks: %v", g.Resource.Paths)
		}
	}
}

// Each drift the check exists to catch, applied to the deployment as built.
func TestGCPDriftIsFound(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*gcpSnapshot)
		rule   string
		detail string
	}{
		{"plan identity reads the whole state bucket", func(s *gcpSnapshot) {
			s.Buckets["st"] = gpolicy(append(s.Buckets["st"].Bindings, bind("roles/storage.objectViewer", nil, pd))...)
		}, RuleCrossWorkspace, "network-prod"},
		{"plan identity reads the other workspace's prefix", func(s *gcpSnapshot) {
			s.Folders["st"]["network-prod/"] = gpolicy(bind("roles/storage.objectViewer", nil, np, pd))
		}, RuleCrossWorkspace, "state of workspace network-prod"},
		{"plan identity can create in its own state prefix (write and lock)", func(s *gcpSnapshot) {
			s.Folders["st"]["payments-dev/"] = gpolicy(bind("roles/storage.objectViewer", nil, pd), bind("roles/storage.objectCreator", nil, pd))
		}, RulePlanLock, "lock"},
		{"plan identity reads every object in the project", func(s *gcpSnapshot) {
			s.ProjectPolicy.Bindings = append(s.ProjectPolicy.Bindings, bind("roles/storage.objectViewer", nil, pd))
		}, RuleRunnerRecords, "platform storage outside ws/payments-dev/"},
		{"plan identity reads the records", func(s *gcpSnapshot) {
			s.ProjectPolicy.Bindings = append(s.ProjectPolicy.Bindings, bind("roles/datastore.viewer", nil, pd))
		}, RuleRunnerRecords, "record store"},
		{"the policy archive grant names another object", func(s *gcpSnapshot) {
			s.Buckets["plat"] = gpolicy(append(s.Buckets["plat"].Bindings,
				bind("projects/p/roles/cfg_rn_payments_dev", policyArchiveOnly("payments-dev", "policy/other.tar.gz"), pd))...)
		}, RuleRunnerRecords, "policy/other.tar.gz"},
		{"the policy archive grant is a prefix, not the one object", func(s *gcpSnapshot) {
			s.Buckets["plat"] = gpolicy(append(s.Buckets["plat"].Bindings,
				bind("projects/p/roles/cfg_rn_payments_dev", &GCPCondition{Expression: `resource.name.startsWith("projects/_/buckets/plat/objects/` + PlanPolicyArchiveKey + `")`}, pd))...)
		}, RuleRunnerRecords, "platform storage outside ws/payments-dev/"},
		{"the policy archive grant lists or writes", func(s *gcpSnapshot) {
			s.Buckets["plat"] = gpolicy(append(s.Buckets["plat"].Bindings,
				bind("roles/storage.objectAdmin", policyArchiveOnly("payments-dev", PlanPolicyArchiveKey), pd))...)
		}, RulePlanWrite, "overwrite or delete"},
		{"plan identity creates anywhere in platform storage", func(s *gcpSnapshot) {
			s.Buckets["plat"] = gpolicy(append(s.Buckets["plat"].Bindings, bind("roles/storage.objectCreator", nil, pd))...)
		}, RulePlanWrite, "outside its runs' output"},
		{"an unfamiliar condition is not trusted", func(s *gcpSnapshot) {
			c := runnerCreate("payments-dev")
			c.Expression += " || true"
			s.Buckets["plat"].Bindings[4].Condition = c
		}, RulePlanWrite, "outside its runs' output"},
		{"plan identity reads another workspace's secret", func(s *gcpSnapshot) {
			s.Secrets["other"] = gpolicy(bind("roles/secretmanager.secretAccessor", nil, pd))
		}, RuleCrossWorkspace, "secret other"},
		{"plan identity runs its own job", func(s *gcpSnapshot) {
			s.JobPolicies["payments-dev"] = gpolicy(bind("roles/run.jobsExecutorWithOverrides", nil, api, pd))
		}, RulePlanWrite, "send to or change its queue"},
		{"plan identity changes resources in the project", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_payments_dev"] = append(s.Roles["projects/p/roles/cfg_rd_payments_dev"], "iam.serviceAccounts.update")
		}, RulePlanWrite, "change resources at projects/p"},
		// FR-010, FR-012: what extra_read_actions refuses at plan time is found in
		// a live plan-reader role too, including permissions that look like reads.
		{"plan reader mints tokens", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_payments_dev"] = append(s.Roles["projects/p/roles/cfg_rd_payments_dev"], "iam.serviceAccounts.getAccessToken")
		}, RulePlanNotReadOnly, "iam.serviceAccounts.getAccessToken"},
		{"plan reader signs blobs", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_payments_dev"] = append(s.Roles["projects/p/roles/cfg_rd_payments_dev"], "iam.serviceAccounts.signBlob")
		}, RulePlanNotReadOnly, "iam.serviceAccounts.signBlob"},
		{"plan reader reads secret payloads", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_payments_dev"] = append(s.Roles["projects/p/roles/cfg_rd_payments_dev"], "secretmanager.versions.access")
		}, RulePlanNotReadOnly, "secretmanager.versions.access"},
		{"plan reader adds secret versions", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_payments_dev"] = append(s.Roles["projects/p/roles/cfg_rd_payments_dev"], "secretmanager.versions.add")
		}, RulePlanNotReadOnly, "secretmanager.versions.add"},
		{"plan reader sets instance metadata", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_network_prod"] = append(s.Roles["projects/p/roles/cfg_rd_network_prod"], "compute.instances.setMetadata")
		}, RulePlanNotReadOnly, "compute.instances.setMetadata"},
		{"plan reader runs jobs", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_network_prod"] = append(s.Roles["projects/p/roles/cfg_rd_network_prod"], "run.jobs.run")
		}, RulePlanNotReadOnly, "run.jobs.run"},
		{"plan reader reads log entries", func(s *gcpSnapshot) {
			s.Roles["projects/p/roles/cfg_rd_network_prod"] = append(s.Roles["projects/p/roles/cfg_rd_network_prod"], "logging.logEntries.list")
		}, RulePlanNotReadOnly, "logging.logEntries.list"},
		{"a caller reads a secret", func(s *gcpSnapshot) {
			s.Secrets["db"] = gpolicy(bind("roles/secretmanager.secretAccessor", nil, pd, caller))
		}, RuleCallerAccess, "secret"},
		{"a caller reads state", func(s *gcpSnapshot) {
			s.Folders["st"]["payments-dev/"] = gpolicy(bind("roles/storage.objectViewer", nil, pd, caller))
		}, RuleCallerAccess, "state"},
		{"a caller can run a job", func(s *gcpSnapshot) {
			s.JobPolicies["network-prod"] = gpolicy(bind("roles/run.jobsExecutorWithOverrides", nil, api, caller))
		}, RuleCallerAccess, "queue"},
		{"public state", func(s *gcpSnapshot) {
			s.Buckets["st"] = gpolicy(append(s.Buckets["st"].Bindings, bind("roles/storage.objectViewer", nil, "allUsers"))...)
		}, RuleCallerAccess, "state"},
		{"project viewers read state, and a plan identity is a project viewer", func(s *gcpSnapshot) {
			s.Buckets["st"] = gpolicy(append(s.Buckets["st"].Bindings, bind("roles/storage.legacyObjectReader", nil, "projectViewer:p"))...)
			s.ProjectPolicy.Bindings = append(s.ProjectPolicy.Bindings, bind("roles/viewer", nil, pd))
		}, RuleCrossWorkspace, "network-prod"},
		{"someone may mint tokens for a plan identity", func(s *gcpSnapshot) {
			s.Identities[pd] = gpolicy(bind("roles/iam.serviceAccountTokenCreator", &GCPCondition{Title: "specplan-conformance:plan", Expression: `request.time < timestamp("2030-01-01T00:00:00Z")`}, deployer))
		}, RuleCredential, "roles/iam.serviceAccountTokenCreator on this identity (condition specplan-conformance:plan)"},
		{"a plan identity trusts a federation pool", func(s *gcpSnapshot) {
			s.Identities[pd] = gpolicy(bind("roles/iam.workloadIdentityUser", nil, "principal://iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/x/subject/repo"))
		}, RuleCredential, "workloadIdentityPools/x"},
		{"the API has an HMAC key", func(s *gcpSnapshot) {
			s.Keys = append(s.Keys, Credential{Principal: api, Kind: "HMAC key", Detail: "HMAC key GOOG1E (ACTIVE)"})
		}, RuleCredential, "HMAC key"},
		{"a plan identity has a key", func(s *gcpSnapshot) {
			s.Keys = append(s.Keys, Credential{Principal: pd, Kind: "key", Detail: "user-managed key 0123"})
		}, RuleCredential, "user-managed key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := deployed()
			tc.mutate(&s)
			findings := Check(gcpInventory(s))
			if !slices.ContainsFunc(findings, func(f Finding) bool { return f.Rule == tc.rule && strings.Contains(f.Detail, tc.detail) }) {
				t.Errorf("want a %s finding containing %q, got %v", tc.rule, tc.detail, findings)
			}
		})
	}
}

func TestGCPAllowedFederationIsNotAFinding(t *testing.T) {
	s := deployed()
	s.Identities[pd] = gpolicy(bind("roles/iam.workloadIdentityUser", nil, "principal://iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/x/subject/repo"))
	s.AllowedIssuers = []string{"projects/1/locations/global/workloadIdentityPools/x"}
	if f := Check(gcpInventory(s)); len(f) != 0 {
		t.Fatalf("an allowed pool is not drift: %v", f)
	}
}

func TestGCPConditionsNarrowOnlyKnownForms(t *testing.T) {
	if g, ok := outputGlobOfCondition("plat", runnerCreate("a")); !ok || g != "ws/a/runs/*/out/*" {
		t.Errorf("runner condition: %q %v", g, ok)
	}
	if g, ok := outputGlobOfCondition("plat", runnerCreateBefore20261125("a")); !ok || g != "ws/a/runs/*/out/*" {
		t.Errorf("runner condition of an older deployment: %q %v", g, ok)
	}
	o, other := "projects/_/buckets/plat/objects/ws/a/runs/", "projects/_/buckets/plat/objects/ws/b/runs/"
	for _, third := range []string{
		`resource.name.extract("` + other + `{run}/out/") == resource.name.extract("` + o + `{run}/")`,
		`resource.name.extract("` + o + `{run}/out/") == resource.name.extract("` + other + `{run}/")`,
		`resource.name.extract("` + o + `{run}/out/") == resource.name.extract("` + o + `{id}/")`,
		`resource.name.extract("` + o + `{run}/out/") != resource.name.extract("` + o + `{run}/")`,
	} {
		c := &GCPCondition{Expression: `resource.name.startsWith("` + o + `") && resource.name.extract("` + o + `{run}/out/") != "" && ` + third}
		if _, ok := outputGlobOfCondition("plat", c); ok {
			t.Errorf("an unfamiliar third clause was trusted: %s", third)
		}
	}
	mismatch := &GCPCondition{Expression: `resource.name.startsWith("projects/_/buckets/plat/objects/ws/a/runs/") && resource.name.extract("projects/_/buckets/plat/objects/ws/b/runs/{run}/out/") != ""`}
	if _, ok := outputGlobOfCondition("plat", mismatch); ok {
		t.Error("a condition whose two prefixes differ was trusted")
	}
	if _, ok := outputGlobOfCondition("other", runnerCreate("a")); ok {
		t.Error("a condition on another bucket was trusted")
	}
	if db, ok := databaseOfCondition(&GCPCondition{Expression: `resource.name == "projects/p/databases/d"`}); !ok || db != "projects/p/databases/d" {
		t.Errorf("database condition: %q %v", db, ok)
	}
	if _, ok := databaseOfCondition(&GCPCondition{Expression: `resource.name.startsWith("projects/p/databases/")`}); ok {
		t.Error("a prefix condition was read as one database")
	}
}

func TestGCPMember(t *testing.T) {
	for in, want := range map[string]string{
		"google:dev@example.com":              "user:dev@example.com",
		"google:x@p.iam.gserviceaccount.com":  "serviceAccount:x@p.iam.gserviceaccount.com",
		"github:1/2":                          "",
		"entra:00000000-0000-0000-0000-00000": "",
	} {
		if got := GCPMember(in); got != want {
			t.Errorf("GCPMember(%q) = %q, want %q", in, got, want)
		}
	}
}
