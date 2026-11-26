package permcheck

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// The drift check and the deployment roots apply one rule: the Terraform copy
// in modules/read-actions/rules.json must equal readActionRules.
func TestReadActionRulesMatchTerraform(t *testing.T) {
	data, err := os.ReadFile("../../../modules/read-actions/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var tf ReadActionRules
	if err := json.Unmarshal(data, &tf); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tf, readActionRules) {
		t.Fatalf("modules/read-actions/rules.json and readActionRules differ:\nterraform: %+v\ngo:        %+v", tf, readActionRules)
	}
}

type readActionCorpus map[string]struct {
	Allowed []string `json:"allowed"`
	Refused []string `json:"refused"`
}

// The corpus modules/read-actions/tests/rules.tftest.hcl runs through the
// Terraform rule gives the same answers here.
func TestReadActionCorpus(t *testing.T) {
	data, err := os.ReadFile("../../../modules/read-actions/tests/corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus readActionCorpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"azure", "gcp"} {
		c := corpus[host]
		if len(c.Allowed) == 0 || len(c.Refused) == 0 {
			t.Fatalf("%s: empty corpus", host)
		}
		for _, a := range c.Allowed {
			if !adopterReadActionAllowed(host, a) || !ReadActionAllowed(host, a) {
				t.Errorf("%s: %q should be allowed", host, a)
			}
		}
		for _, a := range c.Refused {
			if adopterReadActionAllowed(host, a) {
				t.Errorf("%s: %q should be refused", host, a)
			}
			// The drift check differs only in accepting Reader-style wildcards
			// that can match nothing but /read actions.
			wildcardRead := host == "azure" && strings.Contains(a, "*") && strings.HasSuffix(a, "/read")
			if ReadActionAllowed(host, a) != wildcardRead {
				t.Errorf("%s: drift check gives %v for %q", host, ReadActionAllowed(host, a), a)
			}
		}
	}
}

func TestAzureWildcardRead(t *testing.T) {
	for _, tc := range []struct {
		a  string
		ok bool
	}{
		{"*/read", true},
		{"Microsoft.Storage/*/read", true},
		{"*", false},
		{"Microsoft.Storage/*", false},
		{"Microsoft.Storage/*read", false},
		{"*/action", false},
		{"Microsoft.Storage/storageAccounts/read", false}, // no wildcard: the plain rule's case
	} {
		if got := azureWildcardRead(tc.a); got != tc.ok {
			t.Errorf("azureWildcardRead(%q) = %v", tc.a, got)
		}
	}
}
