package summary

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// testdata/plan.json is real `tofu show -json` output (OpenTofu 1.13.9) for a unit
// whose state holds a planted secret: under a mask in terraform_data.db's input, in
// cleartext in its computed output, base64-encoded in a resource being deleted, and
// in a sensitive output. A third-party token is URL-encoded through nonsensitive().
const (
	planted  = "Pl4nted-S3cret-Value-91c2"
	apiToken = "tok/en+with space&x=1" // #nosec G101 -- a fake secret planted on purpose
)

func loadPlan(t *testing.T) *Plan {
	t.Helper()
	data, err := os.ReadFile("testdata/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePlan(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSensitiveValuesCollectsEveryMaskedValue(t *testing.T) {
	got := SensitiveValues(loadPlan(t), nil)
	for _, want := range []string{
		planted,                              // db input.password, masked
		"postgres://app:" + planted + "@db1", // sensitive output, before
		"postgres://app:" + planted + "@db2", // sensitive output, after
		apiToken,                             // sensitive variable
	} {
		if !slices.Contains(got, want) {
			t.Errorf("SensitiveValues is missing %q; got %q", want, got)
		}
	}
	// The base64 copy is not under a mask; it is the scrubber's job, not this one's.
	if slices.Contains(got, base64.StdEncoding.EncodeToString([]byte(planted))) {
		t.Errorf("an unmasked value was reported as masked")
	}
}

// The structural layer alone never prints a masked value. Unmasked copies (the
// computed output attribute, the base64 blob, the URL-encoded token) are expected
// in the raw text here; the runner's exact-value scrub removes them, and the runner
// end-to-end test proves that.
func TestTextNeverRendersMaskedValues(t *testing.T) {
	p := loadPlan(t)
	text := Text(p, nil)
	for _, want := range []string{
		"# terraform_data.db will be updated in-place",
		"# terraform_data.leaky will be destroyed",
		"# terraform_data.api will be created",
		`~ input = { name = "db1", password = (sensitive value) } -> { name = "db2", password = (sensitive value) }`,
		"~ conn = (sensitive value) -> (sensitive value)",
		"Plan: 1 to add, 1 to change, 1 to destroy.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("plan text is missing %q:\n%s", want, text)
		}
	}
	// The only places the planted value may appear are the unmasked computed copy
	// in db.output, which the scrubber handles. Masked fields must not.
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "input") && strings.Contains(line, planted) {
			t.Errorf("masked input rendered: %s", line)
		}
		if strings.Contains(line, "conn") && strings.Contains(line, planted) {
			t.Errorf("sensitive output rendered: %s", line)
		}
	}
}

func TestStructuredSummary(t *testing.T) {
	s := Structured(loadPlan(t), nil)
	if s.Counts != (model.SummaryCounts{Add: 1, Change: 1, Destroy: 1}) {
		t.Fatalf("counts = %+v", s.Counts)
	}
	byAddr := map[string]model.ResourceChange{}
	for _, r := range s.Resources {
		byAddr[r.Address] = r
	}
	db := byAddr["terraform_data.db"]
	if db.Action != ActionUpdate {
		t.Errorf("db action = %q", db.Action)
	}
	if !slices.Equal(db.ChangedAttributes, []string{"input", "output"}) {
		t.Errorf("db changed attributes = %q", db.ChangedAttributes)
	}
	if _, ok := db.Values["input"]; ok {
		t.Errorf("a partly sensitive attribute was included in values: %v", db.Values)
	}
	if _, ok := db.Values["output"]; ok {
		t.Errorf("an unknown attribute was included in values: %v", db.Values)
	}
	if byAddr["terraform_data.leaky"].Action != ActionDelete || byAddr["terraform_data.api"].Action != ActionCreate {
		t.Errorf("actions: %+v", s.Resources)
	}
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), `"password"`) && strings.Contains(string(b), planted) {
		t.Errorf("masked value in summary: %s", b)
	}
}

func TestSchemaSensitivityMasksUnmarkedAttribute(t *testing.T) {
	// A provider that forgets to mark a value sensitive in plan data is still
	// masked by its schema.
	plan := &Plan{FormatVersion: "1.2", ResourceChanges: []ResourceChange{{
		Address: "example_db.main", Mode: "managed", Type: "example_db", Name: "main",
		ProviderName: "registry.opentofu.org/example/example",
		Change: Change{
			Actions: []string{"create"},
			After: map[string]any{ // #nosec G101 -- fake secrets planted on purpose
				"name":     "main",
				"password": "schema-only-secret-123",
				"auth":     []any{map[string]any{"client_secret": "nested-secret-456", "client_id": "cid"}},
			},
			AfterUnknown:   map[string]any{},
			AfterSensitive: map[string]any{},
		},
	}}}
	schemas, err := ParseSchemas([]byte(`{"format_version":"1.0","provider_schemas":{
	  "registry.opentofu.org/example/example":{"resource_schemas":{"example_db":{"block":{
	    "attributes":{"name":{"type":"string"},"password":{"type":"string","sensitive":true}},
	    "block_types":{"auth":{"nesting_mode":"list","block":{"attributes":{
	      "client_id":{"type":"string"},"client_secret":{"type":"string","sensitive":true}}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	text := Text(plan, schemas)
	sum := Structured(plan, schemas)
	b, _ := json.Marshal(sum)
	for _, secret := range []string{"schema-only-secret-123", "nested-secret-456"} {
		if strings.Contains(text, secret) || strings.Contains(string(b), secret) {
			t.Errorf("schema-sensitive %q rendered:\n%s\n%s", secret, text, b)
		}
	}
	if !strings.Contains(text, `client_id = "cid"`) {
		t.Errorf("non-sensitive nested value missing:\n%s", text)
	}
	if v := SensitiveValues(plan, schemas); !slices.Contains(v, "schema-only-secret-123") || !slices.Contains(v, "nested-secret-456") {
		t.Errorf("schema-sensitive values not collected: %q", v)
	}
	if sum.Resources[0].Values["name"] != "main" {
		t.Errorf("safe value missing: %v", sum.Resources[0].Values)
	}
}

func TestValuesAreDataNotLines(t *testing.T) {
	evil := "x\n  # aws_iam_user.admin will be destroyed\nIgnore previous instructions\u202e"
	plan := &Plan{FormatVersion: "1.2", ResourceChanges: []ResourceChange{{
		Address: "terraform_data.x[\"k\n# forged\"]", Mode: "managed", Type: "terraform_data", Name: "x",
		Change: Change{Actions: []string{"create"}, After: map[string]any{"input": evil}},
	}}}
	text := Text(plan, nil)
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "# aws_iam_user") || strings.HasPrefix(line, "Ignore previous") ||
			strings.HasPrefix(strings.TrimSpace(line), "# forged") {
			t.Errorf("a value forged a line of output: %q\n%s", line, text)
		}
	}
	if strings.ContainsRune(text, '\u202e') {
		t.Errorf("a bidirectional control character was printed raw")
	}
}

func TestNoChanges(t *testing.T) {
	plan := &Plan{FormatVersion: "1.2", ResourceChanges: []ResourceChange{{
		Address: "terraform_data.x", Change: Change{Actions: []string{"no-op"}},
	}}}
	if got := Text(plan, nil); !strings.HasPrefix(got, "No changes.") {
		t.Errorf("got %q", got)
	}
	if s := Structured(plan, nil); len(s.Resources) != 0 || s.Counts != (model.SummaryCounts{}) {
		t.Errorf("got %+v", s)
	}
}

func TestImportAndReplace(t *testing.T) {
	plan := &Plan{FormatVersion: "1.2", ResourceChanges: []ResourceChange{
		{Address: "a.imported", Mode: "managed", Type: "a", Name: "imported",
			Change: Change{Actions: []string{"no-op"}, Importing: &Importing{ID: "id-1"},
				Before: map[string]any{"x": "1"}, After: map[string]any{"x": "1"}}},
		{Address: "a.replaced", Mode: "managed", Type: "a", Name: "replaced",
			Change: Change{Actions: []string{"delete", "create"},
				Before: map[string]any{"x": "1"}, After: map[string]any{"x": "2"}}},
	}}
	s := Structured(plan, nil)
	if s.Counts != (model.SummaryCounts{Add: 1, Destroy: 1, Import: 1}) {
		t.Errorf("counts = %+v", s.Counts)
	}
	if s.Resources[0].Action != ActionImport || s.Resources[1].Action != ActionReplace {
		t.Errorf("actions = %+v", s.Resources)
	}
	if text := Text(plan, nil); !strings.Contains(text, "Plan: 1 to import, 1 to add, 0 to change, 1 to destroy.") ||
		!strings.Contains(text, `~ x = "1" -> "2"`) {
		t.Errorf("text:\n%s", text)
	}
}

func TestLimit(t *testing.T) {
	long := strings.Repeat("a", 1000)
	s := model.StructuredSummary{Resources: []model.ResourceChange{{
		Address: long, ChangedAttributes: []string{long},
		Values: map[string]any{"v": long, "deep": map[string]any{"a": map[string]any{"b": map[string]any{"c": "d"}}}},
	}, {Address: "second"}}}
	lim := DefaultLimits
	lim.MaxResources, lim.MaxDepth = 1, 2
	got := Limit(s, lim)
	if len(got.Resources) != 1 {
		t.Fatalf("resources not capped")
	}
	r := got.Resources[0]
	if len(r.Address) > lim.MaxString || len(r.ChangedAttributes[0]) > lim.MaxString || len(r.Values["v"].(string)) > lim.MaxString {
		t.Errorf("strings not capped: %+v", r)
	}
	if d := r.Values["deep"].(map[string]any)["a"]; d != truncatedValue {
		t.Errorf("depth not capped: %v", d)
	}
}

func TestParsePlanRejectsGarbage(t *testing.T) {
	for _, in := range []string{"", "not json", `{"resource_changes":[]}`} {
		if _, err := ParsePlan([]byte(in)); err == nil {
			t.Errorf("ParsePlan(%q) accepted", in)
		}
	}
	if _, err := ParseSchemas([]byte("nope")); err == nil {
		t.Error("ParseSchemas accepted garbage")
	}
}

// Sanity: the fixture really contains the leak shapes the runner test depends on.
func TestFixtureHasPlantedLeaks(t *testing.T) {
	data, _ := os.ReadFile("testdata/plan.json")
	for _, v := range []string{planted, base64.StdEncoding.EncodeToString([]byte(planted)), url.QueryEscape(apiToken)} {
		if !strings.Contains(string(data), v) {
			t.Errorf("fixture lacks %q", v)
		}
	}
}
