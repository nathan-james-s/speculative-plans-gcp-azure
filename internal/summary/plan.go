// Package summary builds the plan text and the structured summary of one unit from
// OpenTofu plan data (`tofu show -json`), never from the human plan output.
//
// It is the structural redaction layer (research.md R6, R7): a value that sits
// under a sensitivity mask in the plan, or under an attribute the provider schema
// marks sensitive, is never rendered. It also collects every such value so the
// exact-value scrubber can remove copies of it that appear elsewhere unmasked.
//
// Every string taken from plan data is data, never an instruction. Control
// characters are escaped so a value can't forge a line of output.
package summary

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Plan is the subset of the `show -json` plan representation this package reads.
type Plan struct {
	FormatVersion   string                  `json:"format_version"`
	Variables       map[string]PlanVariable `json:"variables"`
	PlannedValues   *Values                 `json:"planned_values"`
	ResourceChanges []ResourceChange        `json:"resource_changes"`
	// ResourceDrift lists objects that changed outside OpenTofu since the last
	// apply, as refresh found them. Its before values are the state as stored,
	// which a refresh-only plan's prior_state no longer holds.
	ResourceDrift []ResourceChange  `json:"resource_drift"`
	OutputChanges map[string]Change `json:"output_changes"`
	PriorState    *State            `json:"prior_state"`
	Configuration *Configuration    `json:"configuration"`
	Errored       bool              `json:"errored"`
}

// PlanVariable is a root module input value. Sensitive ones are in cleartext.
type PlanVariable struct {
	Value any `json:"value"`
}

// ResourceChange is one entry of resource_changes.
type ResourceChange struct {
	Address       string `json:"address"`
	ModuleAddress string `json:"module_address"`
	Mode          string `json:"mode"`
	Type          string `json:"type"`
	Name          string `json:"name"`
	ProviderName  string `json:"provider_name"`
	Change        Change `json:"change"`
	ActionReason  string `json:"action_reason"`
}

// Change is a before/after pair with its masks.
type Change struct {
	Actions         []string   `json:"actions"`
	Before          any        `json:"before"`
	After           any        `json:"after"`
	AfterUnknown    any        `json:"after_unknown"`
	BeforeSensitive any        `json:"before_sensitive"`
	AfterSensitive  any        `json:"after_sensitive"`
	Importing       *Importing `json:"importing"`
}

// Importing is set when a resource is being imported.
type Importing struct {
	ID string `json:"id"`
}

// State is prior_state.
type State struct {
	Values *Values `json:"values"`
}

// Values is a state or planned-values tree.
type Values struct {
	Outputs    map[string]OutputValue `json:"outputs"`
	RootModule Module                 `json:"root_module"`
}

// OutputValue is a stored output.
type OutputValue struct {
	Sensitive bool `json:"sensitive"`
	Value     any  `json:"value"`
	// Type is the value's type in OpenTofu's JSON type notation.
	Type any `json:"type"`
}

// Module is a module in a values tree.
type Module struct {
	Resources    []Resource `json:"resources"`
	ChildModules []Module   `json:"child_modules"`
}

// Resource is a resource instance in a values tree.
type Resource struct {
	Address         string `json:"address"`
	Mode            string `json:"mode"`
	Type            string `json:"type"`
	ProviderName    string `json:"provider_name"`
	Values          any    `json:"values"`
	SensitiveValues any    `json:"sensitive_values"`
}

// Configuration is the part of the configuration block that marks variables
// sensitive.
type Configuration struct {
	RootModule ConfigModule `json:"root_module"`
}

// ConfigModule holds variable declarations.
type ConfigModule struct {
	Variables map[string]ConfigVariable `json:"variables"`
}

// ConfigVariable is a variable declaration.
type ConfigVariable struct {
	Sensitive bool `json:"sensitive"`
	// Type is the declared type in OpenTofu's JSON type notation; absent or
	// "dynamic" when the declaration has none.
	Type any `json:"type"`
}

// ParsePlan decodes `show -json` output. Numbers are kept exactly.
func ParsePlan(data []byte) (*Plan, error) {
	var p Plan
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("summary: plan data is not valid JSON: %w", err)
	}
	if p.FormatVersion == "" {
		return nil, fmt.Errorf("summary: plan data has no format_version")
	}
	return &p, nil
}
