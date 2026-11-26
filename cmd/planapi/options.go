package main

import (
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

// apiOptions maps configuration onto the API's tuning options. A zero api.Options
// field means "the API's default", so a configured "off" is passed as -1.
func apiOptions(cfg config.API) api.Options {
	var o api.Options
	o.ServiceRunsPerWorkspace = cfg.Limits.ServiceMaxConcurrentPerWorkspace
	if o.ServiceRunsPerWorkspace <= 0 {
		o.ServiceRunsPerWorkspace = -1 // off
	}
	return o
}
