package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/api/gen"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

func jsonEncoder(w io.Writer) *json.Encoder {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	return enc
}

// decodeJSON reads one JSON value from a request body. Unknown fields are ignored so
// older servers accept newer clients; trailing data is refused.
func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		if e := bodyError(err); e != err { //nolint:errorlint // identity check: was it mapped?
			return e
		}
		return invalid("The request body is not valid JSON for this operation.")
	}
	if dec.More() {
		return invalid("The request body must hold a single JSON value.")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("The request body must hold a single JSON value.")
	}
	return nil
}

// workspaceCache holds the registered workspaces, which change only on apply.
type workspaceCache struct {
	records iface.RecordStore
	now     func() time.Time
	ttl     time.Duration
	log     *slog.Logger

	mu     sync.Mutex
	loaded time.Time
	byName map[string]model.Workspace
	locs   []model.StateLocation
}

// checkLocationPrefixes refuses a state location whose prefix is not empty and
// does not end in "/". Locations match keys as plain string prefixes
// (model.StateLocation.Covers), so a prefix "payments" would also cover
// "payments-other/..."; ending every prefix in "/" makes a string prefix a
// folder. A workspace with such a location is skipped like any invalid record
// (its units are not onboarded, which fails closed), but it still counts in the
// overlap check: if it overlaps another workspace, every lookup is refused.
func checkLocationPrefixes(locs []model.StateLocation) error {
	for _, l := range locs {
		if l.Prefix != "" && !strings.HasSuffix(l.Prefix, "/") {
			return fmt.Errorf("state location prefix %q must be empty or end in \"/\"", l.Prefix)
		}
	}
	return nil
}

// get returns the workspaces by name and every registered state location. Invalid
// records are skipped and logged, so a broken record can't widen any lookup.
func (c *workspaceCache) get(ctx context.Context) (map[string]model.Workspace, []model.StateLocation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byName != nil && c.now().Sub(c.loaded) < c.ttl {
		return c.byName, c.locs, nil
	}
	recs, err := c.records.Query(ctx, iface.KindWorkspace, "")
	if err != nil {
		return nil, nil, err
	}
	byName := map[string]model.Workspace{}
	var valid, widened []model.Workspace
	for _, rec := range recs {
		var w model.Workspace
		err := json.Unmarshal(rec.Data, &w)
		if err == nil {
			err = w.Validate()
		}
		if err == nil && rec.Key != w.Name {
			err = errors.New("record key does not match the workspace name")
		}
		if err == nil {
			if perr := checkLocationPrefixes(w.StateLocations); perr != nil {
				// Not used for lookups, but still counted below: a prefix
				// that overlaps another workspace's is a claim on its state.
				c.log.Warn("ignoring invalid workspace record", "key", rec.Key, "error", perr)
				widened = append(widened, w)
				continue
			}
		}
		if err != nil {
			c.log.Warn("ignoring invalid workspace record", "key", rec.Key, "error", err)
			continue
		}
		valid = append(valid, w)
	}
	// Overlapping locations across workspaces would make ownership ambiguous.
	// Terraform prevents it at apply; if it happens anyway, refuse every lookup.
	if err := model.ValidateWorkspaces(append(slices.Clone(valid), widened...)); err != nil {
		c.log.Error("registered workspaces are inconsistent; refusing lookups", "error", err)
		return nil, nil, err
	}
	var locs []model.StateLocation
	for _, w := range valid {
		byName[w.Name] = w
		locs = append(locs, w.StateLocations...)
	}
	c.byName, c.locs, c.loaded = byName, locs, c.now()
	return byName, locs, nil
}

// toAPIRun converts a run to its contract shape. Requester and dedupe key stay
// internal.
func toAPIRun(r model.Run) gen.Run {
	status := gen.RunStatus(r.Status)
	out := gen.Run{
		Id: ptr(r.ID), Workspace: ptr(r.Workspace), Operation: ptr(string(r.Operation)),
		Status: &status, ExitCode: r.ExitCode, CreatedAt: ptr(r.CreatedAt), FinishedAt: r.FinishedAt,
	}
	if r.GroupID != "" {
		out.GroupId = ptr(r.GroupID)
	}
	if r.Denial != nil {
		out.Denial = &struct {
			Check   *string `json:"check,omitempty"`
			Message *string `json:"message,omitempty"`
		}{Check: ptr(r.Denial.Check), Message: ptr(r.Denial.Message)}
	}
	return out
}

func ptr[T any](v T) *T { return &v }
