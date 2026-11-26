package summary

import (
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/redact"
)

// testdata/sensitive-keys.json is `tofu show -json` (OpenTofu 1.13.9) of this
// configuration, and sensitive-keys-schemas.json its `providers schema -json`:
//
//	variable "tokens"  { type = map(string), sensitive = true, default = { "K3y-Secret-Name-77" = "v4lue-secret-1234" } }
//	variable "creds"   { type = object({ username = string, password = string }), sensitive = true, default = {...} }
//	variable "short"   { type = string, sensitive = true, default = "ab1c5" }
//	variable "flag"    { type = bool,   sensitive = true, default = true }
//	variable "encoded" { type = string, sensitive = true, default = "Unc0mmon-Enc0ding-Secret" }
//	resource "terraform_data" "copy" {
//	  input = {
//	    names    = nonsensitive(keys(var.tokens))
//	    short    = nonsensitive(var.short)
//	    flag     = nonsensitive(var.flag)
//	    gzip     = nonsensitive(base64gzip(var.encoded))
//	    utf16    = nonsensitive(textencodebase64(var.encoded, "UTF-16LE"))
//	    password = "not-a-secret"
//	  }
//	}
//	output "tok" { value = var.tokens, sensitive = true }
const (
	secretKey     = "K3y-Secret-Name-77"
	shortSecret   = "ab1c5"
	encodedSecret = "Unc0mmon-Enc0ding-Secret" // #nosec G101 -- a fake secret planted on purpose
)

// sensitiveKeysRun parses the fixture and returns its sensitive values, its
// plan text and structured summary as JSON, and both scrubbed with every
// sensitive value, as the runner does.
func sensitiveKeysRun(t *testing.T) (vals []string, raw, scrubbed string) {
	t.Helper()
	data, err := os.ReadFile("testdata/sensitive-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	sdata, err := os.ReadFile("testdata/sensitive-keys-schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePlan(data)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ParseSchemas(sdata)
	if err != nil {
		t.Fatal(err)
	}
	vals = SensitiveValues(p, s)
	sum, err := json.Marshal(Structured(p, s))
	if err != nil {
		t.Fatal(err)
	}
	raw = Text(p, s) + "\n" + string(sum)
	sc := redact.NewScrubber()
	for _, v := range vals {
		sc.AddMasked(v)
	}
	return vals, raw, sc.String(raw)
}

// The key of a sensitive map, copied into an attribute that is not
// sensitive, is collected and scrubbed from the output.
func TestSensitiveMapKeyCopiedUnmaskedIsScrubbed(t *testing.T) {
	vals, raw, scrubbed := sensitiveKeysRun(t)
	if !slices.Contains(vals, secretKey) {
		t.Fatalf("the sensitive map's key was not collected: %v", vals)
	}
	if !strings.Contains(raw, secretKey) {
		t.Fatal("the fixture's unmasked copy of the key is not in the output; the test proves nothing")
	}
	if strings.Contains(scrubbed, secretKey) {
		t.Fatalf("the key survived scrubbing:\n%s", scrubbed)
	}
}

// The attribute names of a sensitive object are not collected: they are
// names, and scrubbing them would erase every attribute of that name.
func TestSensitiveObjectAttributeNamesAreNotCollected(t *testing.T) {
	vals, _, scrubbed := sensitiveKeysRun(t)
	for _, name := range []string{"password", "username"} {
		if slices.Contains(vals, name) {
			t.Errorf("attribute name %q of a sensitive object was collected", name)
		}
	}
	if !strings.Contains(scrubbed, "password") {
		t.Error("an attribute named password was scrubbed from the output")
	}
	if !slices.Contains(vals, "S3cretPassw0rd-ob") {
		t.Error("the sensitive object's value was not collected")
	}
}

// Where a value's type is not known (a dynamic attribute, a resource with no
// schema, a variable of type any), the keys of a map under a mask are
// collected: the type can't say they are only names.
func TestKeysOfUntypedSensitiveValuesAreCollected(t *testing.T) {
	plan := `{"format_version":"1.2",
"resource_changes":[
 {"address":"x_thing.a","mode":"managed","type":"x_thing","provider_name":"registry.opentofu.org/example/x",
  "change":{"actions":["create"],"before":null,"after":{"input":{"Dyn4mic-Key-Name":"v"}},"after_sensitive":{"input":true}}}],
"variables":{"anyvar":{"value":{"Any-Typed-Key-01":"v"}}},
"configuration":{"root_module":{"variables":{"anyvar":{"sensitive":true}}}}}`
	p, err := ParsePlan([]byte(plan))
	if err != nil {
		t.Fatal(err)
	}
	vals := SensitiveValues(p, &Schemas{blocks: map[string]*schemaBlock{}})
	for _, k := range []string{"Dyn4mic-Key-Name", "Any-Typed-Key-01"} {
		if !slices.Contains(vals, k) {
			t.Errorf("key %q of an untyped sensitive value was not collected: %v", k, vals)
		}
	}
	// A map-typed schema attribute is a map whatever its nesting.
	s, err := ParseSchemas([]byte(`{"provider_schemas":{"registry.opentofu.org/example/x":{"resource_schemas":{"x_thing":{"block":{
"attributes":{"input":{"type":["map","string"],"sensitive":true}},
"block_types":{"rule":{"nesting_mode":"map","block":{"attributes":{"value":{"type":"string"}}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	p, err = ParsePlan([]byte(`{"format_version":"1.2","resource_changes":[
 {"address":"x_thing.a","mode":"managed","type":"x_thing","provider_name":"registry.opentofu.org/example/x",
  "change":{"actions":["create"],"before":null,
   "after":{"input":{"Typed-Map-Key-02":"v"},"rule":{"Block-Label-K3y":{"value":"plain"}}},
   "after_sensitive":{"rule":true}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	vals = SensitiveValues(p, s)
	for _, k := range []string{"Typed-Map-Key-02", "Block-Label-K3y"} {
		if !slices.Contains(vals, k) {
			t.Errorf("map key %q was not collected: %v", k, vals)
		}
	}
	if slices.Contains(vals, "value") {
		t.Error("an attribute name of a nested block was collected")
	}
}

// Documented limit: a masked value shorter than redact.MinMaskedLen bytes is
// collected but not scrubbed, so an unmasked copy of it stays in the output.
func TestLimitShortSensitiveValuesAreNotScrubbed(t *testing.T) {
	vals, _, scrubbed := sensitiveKeysRun(t)
	if len(shortSecret) >= redact.MinMaskedLen {
		t.Fatalf("the fixture's short value is %d bytes; the limit is %d", len(shortSecret), redact.MinMaskedLen)
	}
	if !slices.Contains(vals, shortSecret) {
		t.Fatal("the short value was not even collected")
	}
	if !strings.Contains(scrubbed, shortSecret) {
		t.Fatal("a value under the length limit was scrubbed: update docs/security-model.md, the limit has changed")
	}
}

// Documented limit: sensitive booleans (and nulls) are never collected, so a
// sensitive true copied unmasked stays in the output.
func TestLimitSensitiveBooleansAreNotCollected(t *testing.T) {
	vals, _, scrubbed := sensitiveKeysRun(t)
	if slices.Contains(vals, "true") || slices.Contains(vals, "false") {
		t.Fatal("a boolean was collected: update docs/security-model.md, the limit has changed")
	}
	if !strings.Contains(scrubbed, `"flag":true`) {
		t.Fatalf("the unmasked copy of the sensitive boolean is not in the summary:\n%s", scrubbed)
	}
}

// Documented limit: only the encodings in redact.Variants are scrubbed. A
// UTF-16 base64 copy (textencodebase64) or a base32 copy of a sensitive value
// stays in the output; a plain base64 copy does not.
func TestLimitUncommonEncodingsAreNotScrubbed(t *testing.T) {
	vals, raw, scrubbed := sensitiveKeysRun(t)
	if !slices.Contains(vals, encodedSecret) {
		t.Fatal("the encoded value's source was not collected")
	}
	utf16 := "VQBuAGMAMABtAG0AbwBuAC0ARQBuAGMAMABkAGkAbgBnAC0AUwBlAGMAcgBlAHQA"
	if !strings.Contains(raw, utf16) {
		t.Fatal("the fixture's UTF-16 copy is not in the output; the test proves nothing")
	}
	if !strings.Contains(scrubbed, utf16) {
		t.Error("the UTF-16 base64 copy was scrubbed: update docs/security-model.md, the limit has changed")
	}
	sc := redact.NewScrubber()
	sc.AddMasked(encodedSecret)
	b32 := base32.StdEncoding.EncodeToString([]byte(encodedSecret))
	if got := sc.String("x " + b32 + " y"); !strings.Contains(got, b32) {
		t.Error("a base32 copy was scrubbed: update docs/security-model.md, the limit has changed")
	}
	plain := base64.StdEncoding.EncodeToString([]byte(encodedSecret))
	if got := sc.String("x " + plain + " y"); strings.Contains(got, plain) {
		t.Error("a plain base64 copy was not scrubbed")
	}
}
