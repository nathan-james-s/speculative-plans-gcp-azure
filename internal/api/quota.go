package api

import (
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// quotaPrefix starts the dedupe-kind keys of per-caller quota records
// (authz.Quotas).
const quotaPrefix = authz.QuotaPrefix

// quotaRecordExpired reports whether a caller's quota record holds only runs
// past counting toward any quota, so retention can delete it.
func (s *Server) quotaRecordExpired(rec iface.Record) bool {
	var q authz.QuotaRecord
	return jsonUnmarshal(rec.Data, &q) == nil && q.Expired(s.opts.Now())
}
