package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// collectGCP reads a deploy/gcp deployment. The credential is the file in
// GOOGLE_APPLICATION_CREDENTIALS and nothing else.
func collectGCP(ctx context.Context, getenv func(string) string, outputs string, cfg permcheck.GCPConfig) (permcheck.Inventory, error) {
	if outputs != "" {
		if err := fromGCPOutputs(outputs, &cfg); err != nil {
			return permcheck.Inventory{}, err
		}
	}
	if cfg.Project == "" || cfg.Region == "" || cfg.Name == "" {
		return permcheck.Inventory{}, errors.New("the project, region, and deployment name are required (-project, -region, -name, or -outputs)")
	}
	creds, err := permcheck.GCPCredentials(ctx, getenv("GOOGLE_APPLICATION_CREDENTIALS"))
	if err != nil {
		return permcheck.Inventory{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	inv, err := permcheck.CollectGCP(ctx, &permcheck.GCPREST{Tokens: creds.TokenSource}, cfg)
	if err != nil {
		return inv, fmt.Errorf("collecting permissions: %w", err)
	}
	return inv, nil
}

// The API's Cloud Run URL: https://<name>-api-<project number>.<region>.run.app.
var gcpAPIURL = regexp.MustCompile(`^([a-z][a-z0-9-]*)-api-[0-9]+\.([a-z]+-[a-z]+[0-9])\.run\.app$`)

// fromGCPOutputs fills unset fields of cfg from deploy/gcp's outputs: the
// project from crosscloud_inputs, the name and region from api_url.
func fromGCPOutputs(path string, cfg *permcheck.GCPConfig) error {
	data, err := os.ReadFile(path) // #nosec G304 -- a path the operator names
	if err != nil {
		return err
	}
	var out struct {
		APIURL struct {
			Value string `json:"value"`
		} `json:"api_url"`
		Crosscloud struct {
			Value struct {
				ProjectID string `json:"project_id"`
			} `json:"value"`
		} `json:"crosscloud_inputs"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	u, err := url.Parse(out.APIURL.Value)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s: api_url %q is not a URL", path, out.APIURL.Value)
	}
	m := gcpAPIURL.FindStringSubmatch(u.Host)
	if m == nil {
		return fmt.Errorf("%s: api_url %q is not a deploy/gcp API URL", path, out.APIURL.Value)
	}
	if cfg.Project == "" {
		cfg.Project = out.Crosscloud.Value.ProjectID
	}
	if cfg.Name == "" {
		cfg.Name = m[1]
	}
	if cfg.Region == "" {
		cfg.Region = m[2]
	}
	if cfg.Project == "" {
		return fmt.Errorf("%s: crosscloud_inputs.project_id is missing", path)
	}
	return nil
}
