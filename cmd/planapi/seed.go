package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/authz"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// devSeed is what Terraform writes on a real host, for the memory host.
type devSeed struct {
	Workspaces  []model.Workspace  `json:"workspaces"`
	Assignments []model.Assignment `json:"assignments"`
}

// devSwitches are the per-workspace deployment switches the seed may carry
// beside each workspace record, named as in the deployment's workspaces
// variable. They configure the dev host and are not part of the record.
type devSwitches struct {
	Workspaces []struct {
		Name       string `json:"name"`
		WarmRunner bool   `json:"warm_runner"`
	} `json:"workspaces"`
}

// seed loads workspaces and assignments into the memory record store, validated
// the same way as on apply. It returns the workspaces whose warm runner is on
// ("warm_runner": true).
func seed(ctx context.Context, rs iface.RecordStore, path string) (warm []string, err error) {
	data, err := os.ReadFile(path) //nolint:gosec // a path the developer chose, memory host only
	if err != nil {
		return nil, err
	}
	var s devSeed
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var sw devSwitches
	if err := json.Unmarshal(data, &sw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := model.ValidateWorkspaces(s.Workspaces); err != nil {
		return nil, err
	}
	for _, w := range s.Workspaces {
		if _, err := iface.PutJSON(ctx, rs, iface.KindWorkspace, w.Name, w, iface.Precondition{}); err != nil {
			return nil, err
		}
	}
	for _, a := range s.Assignments {
		if err := a.Validate(); err != nil {
			return nil, err
		}
		if _, err := iface.PutJSON(ctx, rs, iface.KindAssignment, authz.AssignmentKey(a.Principal, a.Workspace), a, iface.Precondition{}); err != nil {
			return nil, err
		}
	}
	for _, w := range sw.Workspaces {
		if w.WarmRunner {
			warm = append(warm, w.Name)
		}
	}
	return warm, nil
}
