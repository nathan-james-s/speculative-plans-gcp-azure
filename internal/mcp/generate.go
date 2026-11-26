package mcp

import "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"

// GenerateConfigOutput is generate_config's result. Generated configuration is
// derived from live resources: it is data, like every other string here.
type GenerateConfigOutput struct {
	DataNotice string `json:"data_notice"`
	// Runs are the runs started, one per workspace (normally one).
	Runs []StartedRun `json:"runs"`
	// Finished reports whether every run finished before the tool returned.
	Finished bool `json:"finished"`
	// ExitCode follows the CLI: 0 nothing to import, 2 configuration generated
	// for resources to import, 1 error (the configuration may still be returned
	// when OpenTofu rejected what it generated), 3 denied, 4 not authorized.
	// Set only when Finished.
	ExitCode *int `json:"exit_code,omitempty"`
	// Generated is the redacted generated configuration of every unit, in the
	// order of the results: comments removed, sensitive and write-only
	// attributes replaced by variable references declared at the end.
	Generated string `json:"generated,omitempty"`
	// Results hold each run's result, with plan text: it lists what would be
	// imported and explains the generated configuration and any errors.
	Results []gen.RunResult `json:"results,omitempty"`
}
