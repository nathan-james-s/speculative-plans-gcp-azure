package main

import (
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

func TestAPIOptions(t *testing.T) {
	for v, want := range map[string]int{"": 3, "5": 5, " 2 ": 2, "0": -1, "-3": -1} {
		cfg, err := config.LoadAPI(func(k string) string {
			switch k {
			case "SPECPLAN_HOST":
				return "memory"
			case "SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE":
				return v
			}
			return ""
		})
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if got := apiOptions(cfg).ServiceRunsPerWorkspace; got != want {
			t.Errorf("%q: %d; want %d", v, got, want)
		}
	}
}
