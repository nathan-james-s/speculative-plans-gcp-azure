package sourcecheck

import (
	"sort"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/apierr"
)

func sortByFileLineRule(out []apierr.Finding) {
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Message < b.Message
	})
}
